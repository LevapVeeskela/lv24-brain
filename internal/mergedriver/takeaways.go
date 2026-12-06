package mergedriver

import (
	"bytes"
	"fmt"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/takeawayfile"
)

// takeawayConflictKind and takeawayConflictField name a status conflict
// record of the lv24-takeaways driver.
const (
	takeawayConflictKind  = "takeaway"
	takeawayConflictField = "status"
)

// MergeTakeaways merges two versions of one takeaway file
// (projects/*/takeaways/*.md, global/takeaways/*.md) with
// domain.MergeTakeaways: evidence and reinforced_by are united, seen is never
// less than the sessions named, and the text fields come from the later
// updated_at.
//
// The helpful counters are three-way: with a readable base each counter is
// base + the increase of ours + the increase of theirs, so votes cast on two
// machines both count; without one (add/add) it is the larger value.
//
// The status is three-way too. Equal statuses keep reviewed: true when either
// side has it and the stronger trust (verified, stated, inferred), whichever
// side is later. A side that changed the status from the base wins over a side
// that kept it, together with its reviewed and trust, so an accept on one
// machine survives a later reinforce on another. When both sides moved the
// status to different values, or there is no base and the statuses differ,
// the more restrictive status wins (rejected, retired, accepted, proposed)
// with that side's reviewed and trust, and a conflict record carries both
// complete versions, the kept one as Ours.
//
// The result is the same whichever side is ours. A side that is not a valid
// takeaway file of a schema this engine knows (conflict markers, malformed
// front matter, a newer schema_version, a failed validation) is an error, as
// for the notes and state drivers: git then falls back to its normal content
// conflict, so neither side is dropped silently. An unreadable base with two
// readable sides is treated as a missing base (the add/add rules).
func MergeTakeaways(base, ours, theirs []byte, opts Options) (Result, error) {
	if err := checkInputs(base, ours, theirs); err != nil {
		return Result{}, err
	}
	if shortcut, ok := unchangedSide(ours, theirs, base); ok {
		return Result{Merged: shortcut}, nil
	}
	oursDoc, err := takeawayfile.Decode(ours)
	if err != nil {
		return Result{}, fmt.Errorf("mergedriver: parse current takeaway: %w", err)
	}
	theirsDoc, err := takeawayfile.Decode(theirs)
	if err != nil {
		return Result{}, fmt.Errorf("mergedriver: parse incoming takeaway: %w", err)
	}
	baseDoc, hasBase := decodeTakeawayBase(base)
	merge, err := domain.MergeTakeaways(oursDoc, theirsDoc)
	if err != nil {
		return Result{}, fmt.Errorf("mergedriver: merge takeaway: %w", err)
	}
	merged := merge.Merged
	if hasBase {
		merged.Helpful = mergeHelpful(baseDoc.Helpful, oursDoc.Helpful, theirsDoc.Helpful)
	}
	merged, conflicted := resolveTakeawayStatus(merged, baseDoc, hasBase, oursDoc, theirsDoc)
	raw, err := takeawayfile.Encode(merged)
	if err != nil {
		return Result{}, fmt.Errorf("mergedriver: render takeaway: %w", err)
	}
	result := Result{Merged: raw}
	if conflicted {
		conflict, err := takeawayStatusConflict(merged.Status, base, hasBase, oursDoc, theirsDoc, opts)
		if err != nil {
			return Result{}, err
		}
		result.Conflicts = []Conflict{conflict}
	}
	return result, nil
}

// decodeTakeawayBase decodes the common ancestor. An empty base (an add/add of
// one path) has none, and neither has a base that does not decode: the two
// readable sides then merge by the add/add rules instead of failing.
func decodeTakeawayBase(base []byte) (domain.Takeaway, bool) {
	if len(bytes.TrimSpace(base)) == 0 {
		return domain.Takeaway{}, false
	}
	doc, err := takeawayfile.Decode(base)
	if err != nil {
		return domain.Takeaway{}, false
	}
	return doc, true
}

// mergeHelpful adds the increases of both sides to the base. A side that
// lowered a counter (a hand edit) contributes nothing.
func mergeHelpful(base, ours, theirs domain.TakeawayHelpful) domain.TakeawayHelpful {
	return domain.TakeawayHelpful{
		Up:   mergeCounter(base.Up, ours.Up, theirs.Up),
		Down: mergeCounter(base.Down, ours.Down, theirs.Down),
	}
}

func mergeCounter(base, ours, theirs int) int {
	return base + max(0, ours-base) + max(0, theirs-base)
}

// resolveTakeawayStatus applies the three-way status rule to merged and
// reports a real conflict. The review fields travel with the status, so the
// result keeps the review state of the side whose status it carries.
func resolveTakeawayStatus(merged, base domain.Takeaway, hasBase bool, ours, theirs domain.Takeaway) (domain.Takeaway, bool) {
	if ours.Status == theirs.Status {
		merged.Status = ours.Status
		merged.Reviewed = ours.Reviewed || theirs.Reviewed
		merged.Trust = strongerTrust(ours.Trust, theirs.Trust)
		return merged, false
	}
	if hasBase {
		oursChanged, theirsChanged := ours.Status != base.Status, theirs.Status != base.Status
		switch {
		case oursChanged && !theirsChanged:
			return withReviewState(merged, ours), false
		case theirsChanged && !oursChanged:
			return withReviewState(merged, theirs), false
		}
	}
	if statusRank(theirs.Status) > statusRank(ours.Status) {
		return withReviewState(merged, theirs), true
	}
	return withReviewState(merged, ours), true
}

func withReviewState(merged, from domain.Takeaway) domain.Takeaway {
	merged.Status, merged.Reviewed, merged.Trust = from.Status, from.Reviewed, from.Trust
	return merged
}

// statusRank orders the statuses from the least to the most restrictive: a
// diverging status keeps the verdict that withdraws the takeaway further.
func statusRank(status domain.TakeawayStatus) int {
	switch status {
	case domain.TakeawayRejected:
		return 4
	case domain.TakeawayRetired:
		return 3
	case domain.TakeawayAccepted:
		return 2
	case domain.TakeawayProposed:
		return 1
	default:
		return 0
	}
}

// strongerTrust returns the stronger of two trust levels: verified, stated,
// inferred, then unset.
func strongerTrust(a, b domain.Trust) domain.Trust {
	if trustRank(b) > trustRank(a) {
		return b
	}
	return a
}

func trustRank(trust domain.Trust) int {
	switch trust {
	case domain.TrustVerified:
		return 3
	case domain.TrustStated:
		return 2
	case domain.TrustInferred:
		return 1
	default:
		return 0
	}
}

// takeawayStatusConflict records both versions: the one whose status the
// merged file kept as Ours, the other as Theirs, each in its canonical
// encoding, so the record is the same whichever side git called ours.
func takeawayStatusConflict(kept domain.TakeawayStatus, base []byte, hasBase bool, ours, theirs domain.Takeaway,
	opts Options) (Conflict, error) {
	if theirs.Status == kept {
		ours, theirs = theirs, ours
	}
	keptRaw, err := takeawayfile.Encode(ours)
	if err != nil {
		return Conflict{}, fmt.Errorf("mergedriver: render kept takeaway: %w", err)
	}
	otherRaw, err := takeawayfile.Encode(theirs)
	if err != nil {
		return Conflict{}, fmt.Errorf("mergedriver: render other takeaway: %w", err)
	}
	conflict := Conflict{
		Kind: takeawayConflictKind, Field: takeawayConflictField, Path: opts.Path,
		Ours: string(keptRaw), Theirs: string(otherRaw),
	}
	if hasBase {
		conflict.Base = string(base)
	}
	return conflict, nil
}
