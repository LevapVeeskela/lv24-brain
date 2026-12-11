package domain

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// TakeawayAutoAcceptMinDaySpan is the minimum number of UTC calendar days
// between the first and the last of the sessions that let a takeaway be
// auto-accepted (spec S2 §7: "at least two calendar days apart").
const TakeawayAutoAcceptMinDaySpan = 2

// CanTransitionTo reports whether a takeaway may move from s to next:
//
//	proposed -> accepted | rejected
//	accepted -> retired
//
// rejected and retired are terminal: they are labels for training data, and
// like a dismissed proposal or a closed session they are not reopened.
// Keeping the same status is not a transition and returns false.
func (s TakeawayStatus) CanTransitionTo(next TakeawayStatus) bool {
	switch s {
	case TakeawayProposed:
		return next == TakeawayAccepted || next == TakeawayRejected
	case TakeawayAccepted:
		return next == TakeawayRetired
	default:
		return false
	}
}

// ApplyTakeawayTransition returns t moved to next at now by reviewer, with
// UpdatedAt the later of now and the stored value:
//
//   - a human accept, reject or retire sets Reviewed; a human accept also
//     sets Trust to verified (as Provenance.Normalized does for a human
//     write); a human reject or retire keeps Trust;
//   - an auto accept (spec S2 §7) sets Reviewed false and Trust inferred;
//     auto may only accept.
//
// An unknown reviewer or an auto move other than accept returns
// TakeawayCodeInvalidReviewer; a forbidden move returns
// TakeawayCodeInvalidTransition. On error t is returned unchanged.
func ApplyTakeawayTransition(t Takeaway, next TakeawayStatus, reviewer TakeawayReviewer, now time.Time) (Takeaway, error) {
	if !reviewer.Valid() {
		return t, newTakeawayError(TakeawayCodeInvalidReviewer, "takeaway.reviewer",
			fmt.Sprintf("must be human or auto, got %q", reviewer))
	}
	if reviewer == TakeawayReviewerAuto && next != TakeawayAccepted {
		return t, newTakeawayError(TakeawayCodeInvalidReviewer, "takeaway.reviewer",
			fmt.Sprintf("auto may only accept, not move to %q", next))
	}
	if !t.Status.CanTransitionTo(next) {
		return t, newTakeawayError(TakeawayCodeInvalidTransition, "takeaway.status",
			fmt.Sprintf("cannot move from %q to %q", t.Status, next))
	}
	t.Status = next
	switch reviewer {
	case TakeawayReviewerHuman:
		t.Reviewed = true
		if next == TakeawayAccepted {
			t.Trust = TrustVerified
		}
	case TakeawayReviewerAuto:
		t.Reviewed, t.Trust = false, TrustInferred
	}
	t.UpdatedAt = laterTime(t.UpdatedAt.UTC(), now.UTC())
	return t, nil
}

// ReinforceTakeaway adds a session that produced the same takeaway again.
//
//   - A rejected or retired takeaway is a label after its verdict and is
//     refused with TakeawayCodeClosed.
//   - Evidence ids are trimmed, then validated (the rule of NormalizeTakeaway).
//   - seen grows by one only when the session is neither the first producer
//     nor already in reinforced_by and reinforced_by is below its cap
//     (counted reports that). With a full list a new session is neither
//     listed nor counted, so seen stays bounded and nothing is counted twice.
//     seen never ends below TakeawaySeenFloor.
//   - New evidence is added while the list is below MaxTakeawayEvidence; at
//     the cap the existing entries are kept and the new ones dropped.
//   - UpdatedAt becomes the later of now and the stored value only when the
//     session was counted or the evidence content changed.
//
// The input is never modified; the lists come back in canonical order.
func ReinforceTakeaway(t Takeaway, session string, evidence []TakeawayEvidence, now time.Time) (Takeaway, bool, error) {
	if t.Status == TakeawayRejected || t.Status == TakeawayRetired {
		return t, false, newTakeawayError(TakeawayCodeClosed, "takeaway.status",
			fmt.Sprintf("a %s takeaway is not reinforced", t.Status))
	}
	if session == "" {
		return t, false, newTakeawayError(TakeawayCodeInvalidAttribution, "takeaway.session", "is required to reinforce")
	}
	if err := validateTakeawayAttribution("takeaway.session", session, maxProvenanceSessionBytes); err != nil {
		return t, false, err
	}
	added := trimEvidence(evidence)
	for _, item := range added {
		if err := item.Validate(); err != nil {
			return t, false, err
		}
	}
	listed := canonicalSessions(t.ReinforcedBy, t.Session)
	counted := session != t.Session && !slices.Contains(listed, session) && len(listed) < MaxTakeawayReinforcedBy
	out := t
	out.ReinforcedBy = listed
	if counted {
		out.ReinforcedBy = canonicalSessions(append(slices.Clone(listed), session), t.Session)
		out.Seen = t.Seen + 1
	}
	out.Seen = max(out.Seen, TakeawaySeenFloor(out))
	before := canonicalEvidence(t.Evidence)
	out.Evidence = addEvidenceUpToCap(before, added)
	if counted || !slices.Equal(out.Evidence, before) {
		out.UpdatedAt = laterTime(t.UpdatedAt.UTC(), now.UTC())
	}
	return out, counted, nil
}

// IsSingleReinforcement reports whether next differs from current in its
// reinforcement fields (seen, reinforced_by, evidence) only as one
// ReinforceTakeaway step can: at most one new session appended (seen up by
// exactly one, a session already listed or the producer not counted again)
// and evidence only added, up to the cap, never removed or replaced. It is
// the bound on a reinforcement by someone other than the takeaway's owner
// (S4 review item B); the other fields are not compared.
func IsSingleReinforcement(current, next Takeaway) bool {
	before := canonicalSessions(current.ReinforcedBy, current.Session)
	after := canonicalSessions(next.ReinforcedBy, current.Session)
	var added []string
	for _, session := range after {
		if !slices.Contains(before, session) {
			added = append(added, session)
		}
	}
	for _, session := range before {
		if !slices.Contains(after, session) {
			return false
		}
	}
	oldEvidence, newEvidence := canonicalEvidence(current.Evidence), canonicalEvidence(next.Evidence)
	var addedEvidence []TakeawayEvidence
	for _, item := range newEvidence {
		if !slices.Contains(oldEvidence, item) {
			addedEvidence = append(addedEvidence, item)
		}
	}
	if len(added) > 1 || !slices.Equal(addEvidenceUpToCap(oldEvidence, addedEvidence), newEvidence) {
		return false
	}
	if len(added) == 0 {
		return next.Seen == current.Seen
	}
	want, counted, err := ReinforceTakeaway(current, added[0], addedEvidence, current.UpdatedAt)
	return err == nil && counted && next.Seen == want.Seen && slices.Equal(after, want.ReinforcedBy)
}

// addEvidenceUpToCap returns existing plus the entries of added it does not
// hold yet, while the list is below MaxTakeawayEvidence, in canonical order.
// Existing entries are never dropped.
func addEvidenceUpToCap(existing, added []TakeawayEvidence) []TakeawayEvidence {
	out := slices.Clone(existing)
	for _, item := range canonicalEvidence(added) {
		if len(out) >= MaxTakeawayEvidence {
			break
		}
		if !slices.Contains(out, item) {
			out = append(out, item)
		}
	}
	slices.SortFunc(out, compareEvidence)
	return out
}

// TakeawayStatusDivergence reports two versions of a takeaway whose statuses
// differ. MergeTakeaways never resolves it; the merge driver writes a
// conflict artifact.
type TakeawayStatusDivergence struct {
	Ours   TakeawayStatus
	Theirs TakeawayStatus
}

// TakeawayMerge is the result of MergeTakeaways. Divergence is nil when the
// statuses agree.
type TakeawayMerge struct {
	Merged     Takeaway
	Divergence *TakeawayStatusDivergence
}

// MergeTakeaways merges two versions of the same takeaway (spec S2 §4):
//
//   - reinforced_by and evidence are united (canonical order, capped); a first
//     producer that differs between the versions is kept in reinforced_by;
//   - seen is the larger value and never less than the sessions the merged
//     record names (TakeawaySeenFloor, counted before the reinforced_by cap);
//   - each helpful counter takes the maximum (the git merge driver, which
//     also has the common ancestor, adds the increases of both sides to
//     the base instead);
//   - every other field comes from the version with the later UpdatedAt, ties
//     broken by a fixed comparison of the scalar fields; the fingerprint is
//     recomputed for the merged trigger and recommendation;
//   - CreatedAt is the earlier non-zero value; both times are in UTC.
//
// Merged is the same whichever version is ours (commutative), and
// merge(a, a) is a. Merging three versions in any grouping gives the same
// result while every list stays below its cap; once a union passes 256
// sessions or 32 evidence entries the truncation makes the merge
// non-associative (seen still counts the full union of the two inputs). A status
// difference is reported in Divergence and not resolved; Merged then carries
// the status of the later version. Two different ids are refused.
func MergeTakeaways(ours, theirs Takeaway) (TakeawayMerge, error) {
	if ours.ID != theirs.ID {
		return TakeawayMerge{}, newTakeawayError(TakeawayCodeInvalidID, "takeaway.id",
			fmt.Sprintf("cannot merge %q with %q", ours.ID, theirs.ID))
	}
	ours, theirs = takeawayInUTC(ours), takeawayInUTC(theirs)
	later, earlier := ours, theirs
	if takeawayIsLater(theirs, ours) {
		later, earlier = theirs, ours
	}
	merged := later
	merged.Evidence = capEvidence(canonicalEvidence(append(append([]TakeawayEvidence(nil), ours.Evidence...),
		theirs.Evidence...)))
	sessions := append(append([]string{earlier.Session}, ours.ReinforcedBy...), theirs.ReinforcedBy...)
	united := canonicalSessions(sessions, merged.Session)
	merged.Seen = max(ours.Seen, theirs.Seen, takeawaySessionCount(merged.Session, united))
	merged.ReinforcedBy = capSessions(united)
	if fingerprint := TakeawayFingerprint(merged.Trigger, merged.Recommendation); fingerprint != "" {
		merged.Fingerprint = fingerprint
	}
	merged.Helpful = TakeawayHelpful{
		Up:   max(ours.Helpful.Up, theirs.Helpful.Up),
		Down: max(ours.Helpful.Down, theirs.Helpful.Down),
	}
	merged.CreatedAt = earlierNonZero(ours.CreatedAt, theirs.CreatedAt)
	result := TakeawayMerge{Merged: merged}
	if ours.Status != theirs.Status {
		result.Divergence = &TakeawayStatusDivergence{Ours: ours.Status, Theirs: theirs.Status}
	}
	return result, nil
}

// TakeawaySeenFloor is the number of sessions t names: its first producer
// (when Session is set) plus every session in reinforced_by. seen is never
// lower after NormalizeTakeaway, ReinforceTakeaway or MergeTakeaways. A
// takeaway a person wrote without a session has no producing session, so its
// floor is len(reinforced_by) rather than one more.
func TakeawaySeenFloor(t Takeaway) int {
	return takeawaySessionCount(t.Session, canonicalSessions(t.ReinforcedBy, t.Session))
}

func takeawaySessionCount(producer string, reinforcedBy []string) int {
	count := len(reinforcedBy)
	if producer != "" {
		count++
	}
	return count
}

// TakeawaySighting is one session that produced or reinforced a takeaway, at
// the time the caller attributes to it (for example the session start).
type TakeawaySighting struct {
	Session string
	At      time.Time
}

// takeawayInUTC returns t with CreatedAt and UpdatedAt in UTC, so both merge
// orders serialise identically.
func takeawayInUTC(t Takeaway) Takeaway {
	t.CreatedAt, t.UpdatedAt = t.CreatedAt.UTC(), t.UpdatedAt.UTC()
	return t
}

// TakeawayAutoAcceptReady reports whether the sightings satisfy the
// auto-accept rule of spec S2 §7 for reflection.auto_accept_seen = required:
// at least required distinct non-empty sessions, and the UTC calendar dates
// of the earliest and the latest of them at least
// TakeawayAutoAcceptMinDaySpan days apart. Calendar dates are compared, not
// elapsed hours: 23:00 on day 1 and 00:00 on day 3 qualify (25 hours), 00:00
// on day 1 and 23:00 on day 2 do not (47 hours). A session listed twice counts once,
// at its earliest time; sightings without a time are ignored. required <= 0
// means never. The caller checks the status (only proposed takeaways are
// auto-accepted) and the quarantine setting.
func TakeawayAutoAcceptReady(sightings []TakeawaySighting, required int) bool {
	if required <= 0 {
		return false
	}
	first := make(map[string]time.Time, len(sightings))
	for _, sighting := range sightings {
		if sighting.Session == "" || sighting.At.IsZero() {
			continue
		}
		if at, ok := first[sighting.Session]; !ok || sighting.At.Before(at) {
			first[sighting.Session] = sighting.At
		}
	}
	if len(first) < required {
		return false
	}
	var earliest, latest time.Time
	for _, at := range first {
		if earliest.IsZero() || at.Before(earliest) {
			earliest = at
		}
		if at.After(latest) {
			latest = at
		}
	}
	return utcDayNumber(latest)-utcDayNumber(earliest) >= TakeawayAutoAcceptMinDaySpan
}

// utcDayNumber is the number of whole days from the Unix epoch to the UTC
// calendar date of at.
func utcDayNumber(at time.Time) int64 {
	year, month, day := at.UTC().Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Unix() / int64(24*time.Hour/time.Second)
}

// takeawayIsLater reports whether a wins the scalar fields over b: the later
// UpdatedAt, or on a tie the larger scalar key.
func takeawayIsLater(a, b Takeaway) bool {
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		return a.UpdatedAt.After(b.UpdatedAt)
	}
	return takeawayScalarKey(a) > takeawayScalarKey(b)
}

// takeawayScalarKey joins the fields taken from one side of a merge, so a tie
// of UpdatedAt is broken the same way in either argument order.
func takeawayScalarKey(t Takeaway) string {
	return strings.Join([]string{
		string(t.Status), string(t.Polarity), string(t.Category), string(t.Scope),
		t.ProjectID, t.Trigger, t.Recommendation, t.Fingerprint, t.Body,
		strconv.FormatFloat(t.Confidence, 'g', -1, 64), string(t.Origin),
		strconv.FormatBool(t.Reviewed), string(t.Trust), t.Session, t.Harness, t.Model,
		strconv.Itoa(t.SchemaVersion),
	}, "\x00")
}

func capEvidence(list []TakeawayEvidence) []TakeawayEvidence {
	if len(list) > MaxTakeawayEvidence {
		return list[:MaxTakeawayEvidence]
	}
	return list
}

func capSessions(list []string) []string {
	if len(list) > MaxTakeawayReinforcedBy {
		return list[:MaxTakeawayReinforcedBy]
	}
	return list
}

func laterTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func earlierNonZero(a, b time.Time) time.Time {
	switch {
	case a.IsZero():
		return b
	case b.IsZero() || a.Before(b):
		return a
	default:
		return b
	}
}
