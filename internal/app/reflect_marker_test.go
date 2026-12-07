package app

import (
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The stop-hook ask and feedback votes come after the work; they must not
// move the end of the reflection window.
func TestLastEventAtSkipsMarkers(t *testing.T) {
	work := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	events := []domain.SessionEvent{
		{At: work.Add(-time.Minute), Kind: domain.SessionEventStart},
		{At: work, Kind: domain.SessionEventTool, Tool: "Bash"},
		{At: work.Add(time.Minute), Kind: domain.SessionEventReflectionAsked},
		{At: work.Add(time.Hour), Kind: domain.SessionEventTakeawayFeedback, Hash: domain.SessionTextHash("tk-1")},
	}

	if got := lastEventAt(events); !got.Equal(work) {
		t.Fatalf("lastEventAt = %v, want %v", got, work)
	}
}
