package sessionsview

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestRowCarriesTheOutcomeNoteOnlyWhenSet(t *testing.T) {
	started := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	base := domain.Session{ID: "ses-2026-12-06-claude-ffffffffffffffff", ProjectID: "demo", Harness: "claude",
		Status: domain.SessionClosed, StartedAt: started, UpdatedAt: started}
	withNote := base
	withNote.Outcome, withNote.OutcomeNote = string(domain.SessionOutcomePartial), "The index landed; the flag did not"
	cases := []struct {
		name    string
		session domain.Session
		want    []string
		absent  []string
	}{
		{"no outcome", base, []string{`"outcome":""`}, []string{"outcome_note"}},
		{"outcome and note", withNote, []string{`"outcome":"partial"`, `"outcome_note":"The index landed; the flag did not"`}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			raw, err := json.Marshal(RowOf(tc.session, false))

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.want {
				if !strings.Contains(string(raw), want) {
					t.Fatalf("row %s misses %s", raw, want)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(string(raw), absent) {
					t.Fatalf("row %s holds %s", raw, absent)
				}
			}
		})
	}
}
