package mcpserver

import (
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/sessionsview"
)

func TestSessionDetailShowsTheOutcomeAndNoteWhenPresent(t *testing.T) {
	started := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	base := domain.Session{ID: "ses-2026-12-06-claude-ffffffffffffffff", ProjectID: "demo", Harness: "claude",
		Machine: "demo-host", Status: domain.SessionClosed, StartedAt: started, UpdatedAt: started, Summary: "kiwi summary"}
	withNote := base
	withNote.Outcome, withNote.OutcomeNote = string(domain.SessionOutcomeSuccess), "Shipped the index projection"

	plain := sessionDetailResult(base)
	noted := sessionDetailResult(withNote)

	if strings.Contains(plain.Text, "outcome") {
		t.Fatalf("detail without an outcome = %q", plain.Text)
	}
	if !strings.Contains(noted.Text, "\noutcome: success\noutcome note: Shipped the index projection\nkiwi summary") {
		t.Fatalf("detail with an outcome = %q", noted.Text)
	}
	write, ok := noted.Structured.(sessionsview.Write)
	if !ok || write.Session.OutcomeNote != "Shipped the index projection" {
		t.Fatalf("structured detail = %+v, want the outcome note", noted.Structured)
	}
}
