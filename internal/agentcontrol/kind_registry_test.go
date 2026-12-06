package agentcontrol

import (
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// TestValidateSearchKindsCoversEveryRecordKind is the kind-registry guard of
// the local API search filter. Every kind in ports.RecordKinds must have an
// explicit decision here: idea, memo and session are intentionally not
// accepted by this curated-kinds filter. A new kind fails this test until someone decides.
func TestValidateSearchKindsCoversEveryRecordKind(t *testing.T) {
	accepted := map[string]bool{
		ports.RecordState:    true,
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
		want, decided := accepted[kind]
		if !decided {
			t.Fatalf("kind %q is in ports.RecordKinds but validateSearchKinds has no decision for it; add it to the switch or to the excluded set here", kind)
		}
		if got := validateSearchKinds([]string{kind}) == nil; got != want {
			t.Fatalf("validateSearchKinds(%q) accepted = %v, want %v", kind, got, want)
		}
	}
}
