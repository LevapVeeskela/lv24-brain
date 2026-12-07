package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestSessionShowPrintsTheOutcomeAndNoteWhenPresent(t *testing.T) {
	started := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	base := domain.Session{ID: "ses-2026-12-06-claude-ffffffffffffffff", ProjectID: "demo", Harness: "claude",
		Machine: "demo-host", Status: domain.SessionClosed, StartedAt: started, UpdatedAt: started,
		Capture: domain.CaptureMetadata}
	withNote := base
	withNote.Outcome, withNote.OutcomeNote = string(domain.SessionOutcomeFailed), "The migration needs a second pass"
	cases := []struct {
		name    string
		session domain.Session
		want    string
		absent  string
	}{
		{"no outcome", base, "capture: metadata\nupdated:", "outcome"},
		{"outcome and note", withNote, "outcome: failed\noutcome note: The migration needs a second pass\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer

			printSessionDetail(&out, tc.session)

			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("show output misses %q:\n%s", tc.want, out.String())
			}
			if tc.absent != "" && strings.Contains(out.String(), tc.absent) {
				t.Fatalf("show output holds %q:\n%s", tc.absent, out.String())
			}
		})
	}
}
