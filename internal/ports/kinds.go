package ports

import "github.com/levapveeskela/lv24-brain/internal/domain"

// RecordState is the kind of the per-project state document. Unlike the
// other kinds it has no record id.
const RecordState = "state"

// RecordKinds lists every curated record kind. This is the one place to add a
// kind; the narrower lists below derive from it or from the domain.
func RecordKinds() []string {
	return []string{RecordState, RecordNote, RecordDecision, RecordAttempt, RecordHandoff, RecordIdea, RecordMemo, RecordSession, RecordTakeaway}
}

// RecordIDKinds lists the kinds whose ids are prefixed with the kind and that
// the generic record commands handle (everything except state and idea). The
// canonical list lives in domain because id validation needs it.
func RecordIDKinds() []string {
	return domain.RecordReferenceKinds()
}

// LifecycleRecordKinds lists the kinds a record lifecycle command accepts:
// every curated kind except state, memo, session and takeaway. A memo is
// personal scratch text with its own verbs (brain memo rm|restore|pin); a
// session is a machine-written activity record with its own open/closed
// status; a takeaway has its own review verbs (accept, reject, retire). None
// has the review, validity or supersede lifecycle of the generic records.
func LifecycleRecordKinds() []string {
	return withoutKinds(RecordKinds(), RecordState, RecordMemo, RecordSession, RecordTakeaway)
}

// RetrievalExcludedKinds lists curated kinds that default retrieval and
// context assembly leave out. Memos are personal by default, sessions are
// activity metadata, and takeaways reach context only through their own
// lessons layer (accepted ones, spec S2 §8), so an export leaves them out too
// unless a kind is requested explicitly.
func RetrievalExcludedKinds() []string {
	return []string{RecordIdea, RecordMemo, RecordSession, RecordTakeaway}
}

// DefaultSearchExcludedKinds lists the retrieval-excluded kinds that a search
// without an explicit kind filter also leaves out. Ideas stay in a plain
// search (they are curated records with their own planning rows); memos,
// sessions and takeaways need an explicit kind.
func DefaultSearchExcludedKinds() []string {
	return withoutKinds(RetrievalExcludedKinds(), RecordIdea)
}

// ExportDefaultKinds lists the kinds an exchange export writes by default.
func ExportDefaultKinds() []string {
	return withoutKinds(RecordKinds(), RetrievalExcludedKinds()...)
}

func withoutKinds(kinds []string, drop ...string) []string {
	out := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		if !containsKind(drop, kind) {
			out = append(out, kind)
		}
	}
	return out
}

func containsKind(kinds []string, target string) bool {
	for _, kind := range kinds {
		if kind == target {
			return true
		}
	}
	return false
}
