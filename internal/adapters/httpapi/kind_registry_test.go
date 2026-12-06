package httpapi

import (
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// TestRecordMemoryKindCoversEveryRecordKind is the kind-registry guard of the
// in-memory provenance store. Every kind in ports.RecordKinds must have an
// explicit decision here: state, idea, memo and session intentionally carry
// no provenance in this store. A new kind fails this test until someone decides.
func TestRecordMemoryKindCoversEveryRecordKind(t *testing.T) {
	handled := map[string]bool{
		ports.RecordState:    false,
		ports.RecordNote:     true,
		ports.RecordDecision: true,
		ports.RecordAttempt:  true,
		ports.RecordHandoff:  true,
		ports.RecordIdea:     false,
		ports.RecordMemo:     false,
		ports.RecordSession:  false,
		ports.RecordTakeaway: false,
	}
	for _, kind := range ports.RecordKinds() {
		want, decided := handled[kind]
		if !decided {
			t.Fatalf("kind %q is in ports.RecordKinds but recordMemoryKind has no decision for it; add it to the switch or to the excluded set here", kind)
		}
		if _, got := recordMemoryKind(kind); got != want {
			t.Fatalf("recordMemoryKind(%q) = %v, want %v", kind, got, want)
		}
	}
}
