package domain

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Training datasets (spec S6). The types here are pure: what a recipe emits,
// how a build selects records, and the two deterministic functions every
// build shares (the example id and the split). The use case lives in
// internal/app/dataset.

// DatasetShape is the content shape of an example. A recipe emits one shape;
// a format renders one or more shapes.
type DatasetShape string

const (
	// DatasetShapeInstruction is a single instruction and its answer, with an
	// optional input and system line.
	DatasetShapeInstruction DatasetShape = "instruction"
	// DatasetShapeConversation is a list of chat turns (session trajectories).
	DatasetShapeConversation DatasetShape = "conversation"
	// DatasetShapePreference is a prompt with a chosen and a rejected answer.
	DatasetShapePreference DatasetShape = "preference"
	// DatasetShapeTriplet is a retrieval query with a positive and negatives.
	DatasetShapeTriplet DatasetShape = "triplet"
)

// Valid reports whether s is a known shape.
func (s DatasetShape) Valid() bool {
	switch s {
	case DatasetShapeInstruction, DatasetShapeConversation, DatasetShapePreference, DatasetShapeTriplet:
		return true
	default:
		return false
	}
}

// DatasetFormat is the line format of the data files (spec S6 §5).
type DatasetFormat string

const (
	DatasetFormatChat     DatasetFormat = "chat"
	DatasetFormatAlpaca   DatasetFormat = "alpaca"
	DatasetFormatShareGPT DatasetFormat = "sharegpt"
	DatasetFormatDPO      DatasetFormat = "dpo"
	DatasetFormatTriplets DatasetFormat = "triplets"
)

// DefaultDatasetFormat is the format of a build that names none.
const DefaultDatasetFormat = DatasetFormatChat

// DatasetFormats returns every format in documentation order.
func DatasetFormats() []DatasetFormat {
	return []DatasetFormat{DatasetFormatChat, DatasetFormatAlpaca, DatasetFormatShareGPT, DatasetFormatDPO, DatasetFormatTriplets}
}

// Valid reports whether f is a known format.
func (f DatasetFormat) Valid() bool { return slices.Contains(DatasetFormats(), f) }

// Supports reports whether f can render examples of shape s.
func (f DatasetFormat) Supports(s DatasetShape) bool {
	switch f {
	case DatasetFormatChat, DatasetFormatShareGPT:
		return s == DatasetShapeInstruction || s == DatasetShapeConversation
	case DatasetFormatAlpaca:
		return s == DatasetShapeInstruction
	case DatasetFormatDPO:
		return s == DatasetShapePreference
	case DatasetFormatTriplets:
		return s == DatasetShapeTriplet
	default:
		return false
	}
}

// DatasetFormatsFor returns the formats that render shape s.
func DatasetFormatsFor(s DatasetShape) []DatasetFormat {
	var out []DatasetFormat
	for _, f := range DatasetFormats() {
		if f.Supports(s) {
			out = append(out, f)
		}
	}
	return out
}

// DatasetSplit names a data file.
type DatasetSplit string

const (
	DatasetSplitTrain      DatasetSplit = "train"
	DatasetSplitValidation DatasetSplit = "validation"
)

// Chat roles of a conversation example.
const (
	DatasetRoleSystem    = "system"
	DatasetRoleUser      = "user"
	DatasetRoleAssistant = "assistant"
)

// DatasetMessage is one chat turn.
type DatasetMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// DatasetSourceRole marks how an example uses a source record.
//
//   - primary (empty): the example is built from the record; its group keys
//     join the example's split group.
//   - rejected: the record is the rejected side of a preference pair. It is
//     legal only in a preference example, and the record's text may appear
//     only in Rejected. Records the default filters admit only as the rejected
//     side of a pair (rejected and superseded decisions, rejected and retired
//     takeaways) may appear with this role only.
//   - negative: the record is a retrieval negative. It is legal only in a
//     triplet example; the negative sources, in order, are the Negatives
//     entries. A negative does not join the example's group; after the split
//     the build drops a negative whose own group fell into the other split.
type DatasetSourceRole string

const (
	DatasetSourcePrimary  DatasetSourceRole = ""
	DatasetSourceRejected DatasetSourceRole = "rejected"
	DatasetSourceNegative DatasetSourceRole = "negative"
)

// Dataset source kinds: the record kinds a build reads.
const (
	DatasetKindNote     = "note"
	DatasetKindDecision = "decision"
	DatasetKindAttempt  = "attempt"
	DatasetKindHandoff  = "handoff"
	DatasetKindTakeaway = "takeaway"
	DatasetKindSession  = "session"
)

// DatasetKinds returns every kind a build can select. Memos, raw connector
// items, dumps and project states are never read (spec S6 §7).
func DatasetKinds() []string {
	return []string{DatasetKindNote, DatasetKindDecision, DatasetKindAttempt, DatasetKindHandoff,
		DatasetKindTakeaway, DatasetKindSession}
}

// DatasetSourceRef names one record an example was built from.
type DatasetSourceRef struct {
	Kind      string            `json:"kind"`
	ProjectID string            `json:"projectId"`
	ID        string            `json:"id"`
	Role      DatasetSourceRole `json:"role,omitempty"`
}

// Key is the identity of the record, without its role.
func (r DatasetSourceRef) Key() string { return r.ProjectID + "\x00" + r.Kind + "\x00" + r.ID }

// DatasetExample is what a recipe emits. Exactly the fields of its shape are
// set:
//
//	instruction   Instruction, Output (required); System, Input (optional)
//	conversation  Messages (at least one user and one assistant turn)
//	preference    Prompt, Chosen, Rejected
//	triplet       Query, Positive (required); Negatives (optional)
//
// The build computes the id from the recipe, Variant and Sources, adds the
// group keys of every source, scrubs every text (Meta values included) and
// applies the quality rules. Meta keys "id", "group", "recipe", "language" and
// "tokens" are set by the build and override a recipe value.
type DatasetExample struct {
	Sources []DatasetSourceRef
	// Variant separates two examples a recipe builds from the same sources.
	Variant string
	// GroupKeys are extra keys that must keep this example in one split with
	// every other example sharing a key (for example a session id). The keys
	// of the sources are added by the build.
	GroupKeys []string
	// Weight ranks near-duplicates: the higher one is kept. Zero means one.
	Weight float64

	System      string
	Instruction string
	Input       string
	Output      string
	Messages    []DatasetMessage
	Prompt      string
	Chosen      string
	Rejected    string
	Query       string
	Positive    string
	Negatives   []string

	Meta map[string]string
}

// EffectiveWeight returns Weight, or one when it is not positive.
func (e DatasetExample) EffectiveWeight() float64 {
	if e.Weight <= 0 {
		return 1
	}
	return e.Weight
}

// DatasetExampleID is the stable id of an example: the first 16 bytes of
// sha256(recipe, variant, sources in order) in hex. The source order is kept
// because it carries meaning (chosen before rejected).
func DatasetExampleID(recipe, variant string, sources []DatasetSourceRef) string {
	h := sha256.New()
	writeField := func(value string) {
		h.Write([]byte(strconv.Itoa(len(value))))
		h.Write([]byte{':'})
		h.Write([]byte(value))
	}
	writeField(recipe)
	writeField(variant)
	for _, src := range sources {
		writeField(src.Key())
		writeField(string(src.Role))
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// DatasetSplitFor assigns a group to a split: validation when
// uint64(sha256(seed, group)[:8]) mod 100 < validationPercent, train
// otherwise. It depends on nothing but its arguments.
func DatasetSplitFor(seed int64, group string, validationPercent int) DatasetSplit {
	if DatasetSplitBucket(seed, group) < validationPercent {
		return DatasetSplitValidation
	}
	return DatasetSplitTrain
}

// DatasetSplitBucket returns the bucket 0..99 of a group under a seed.
func DatasetSplitBucket(seed int64, group string) int {
	sum := sha256.Sum256([]byte(strconv.FormatInt(seed, 10) + "\x00" + group))
	return int(binary.BigEndian.Uint64(sum[:8]) % 100)
}

// DatasetGroupHash is the public form of a group key: 16 hex characters of
// HMAC-SHA256(key = the seed, message = the group). Group keys hold session ids
// and topic keys; keying the hash by the seed means a guessed key cannot be
// confirmed without the seed's dataset, and two datasets built with different
// seeds cannot be linked through their group hashes. The same seed gives the
// same hash.
func DatasetGroupHash(seed int64, group string) string {
	mac := hmac.New(sha256.New, []byte("lv24-dataset-group:"+strconv.FormatInt(seed, 10)))
	mac.Write([]byte(group))
	return hex.EncodeToString(mac.Sum(nil)[:8])
}

// DatasetFilter selects the records of a build (spec S6 §7). Every empty field
// keeps every value. The defaults keep unreviewed material, proposed
// decisions and takeaways, quarantined records, memos and raw items out.
type DatasetFilter struct {
	// Projects are project ids; empty means every project with consent.
	Projects []string `json:"projects,omitempty"`
	// Since is inclusive and Until exclusive; both compare the content time
	// of a record (content update, else update, else creation), the update
	// time of a takeaway and the start time of a session.
	Since time.Time `json:"since,omitzero"`
	Until time.Time `json:"until,omitzero"`
	// Kinds are DatasetKinds values; empty means all of them.
	Kinds []string `json:"kinds,omitempty"`
	// MinTrust drops records below the level (verified > stated > inferred).
	MinTrust Trust `json:"minTrust,omitempty"`
	// Harness and Model are exact matches. A curated record has no model of
	// its own: it matches through the session that wrote it.
	Harness string `json:"harness,omitempty"`
	Model   string `json:"model,omitempty"`
	// IncludeUnreviewed admits accepted material nobody reviewed (an
	// auto-accepted takeaway). Quarantined records never enter.
	IncludeUnreviewed bool `json:"includeUnreviewed,omitempty"`
	// IncludeProposed admits proposed decisions and takeaways as primary
	// sources.
	IncludeProposed bool `json:"includeProposed,omitempty"`
}

// Normalized trims, de-duplicates and sorts the lists and converts the times
// to UTC, so equal filters serialize equally.
func (f DatasetFilter) Normalized() DatasetFilter {
	f.Projects = sortedUnique(f.Projects)
	f.Kinds = sortedUnique(f.Kinds)
	f.Harness = strings.TrimSpace(f.Harness)
	f.Model = strings.TrimSpace(f.Model)
	if !f.Since.IsZero() {
		f.Since = f.Since.UTC()
	}
	if !f.Until.IsZero() {
		f.Until = f.Until.UTC()
	}
	return f
}

// Validate checks the kinds, the trust level and the date range.
func (f DatasetFilter) Validate() error {
	for _, kind := range f.Kinds {
		if !slices.Contains(DatasetKinds(), kind) {
			return NewValidationError("dataset.kinds", fmt.Sprintf("unknown kind %q (%s)", kind, strings.Join(DatasetKinds(), ", ")))
		}
	}
	if f.MinTrust != "" && !f.MinTrust.Valid() {
		return NewValidationError("dataset.minTrust", fmt.Sprintf("unknown trust %q (verified, stated, inferred)", f.MinTrust))
	}
	if !f.Since.IsZero() && !f.Until.IsZero() && !f.Until.After(f.Since) {
		return NewValidationError("dataset.until", "must be after since")
	}
	return nil
}

// WantsKind reports whether the filter selects kind.
func (f DatasetFilter) WantsKind(kind string) bool {
	return len(f.Kinds) == 0 || slices.Contains(f.Kinds, kind)
}

// InWindow reports whether t lies in [Since, Until).
func (f DatasetFilter) InWindow(t time.Time) bool {
	if !f.Since.IsZero() && t.Before(f.Since) {
		return false
	}
	return f.Until.IsZero() || t.Before(f.Until)
}

// TrustRank orders trust levels: verified 3, stated 2, inferred 1. An empty
// value is verified and an unknown one inferred, as Trust.Effective says.
func TrustRank(t Trust) int {
	switch t.Effective() {
	case TrustVerified:
		return 3
	case TrustStated:
		return 2
	default:
		return 1
	}
}

func sortedUnique(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			out = append(out, value)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
