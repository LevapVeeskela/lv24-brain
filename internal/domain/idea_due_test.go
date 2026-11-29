package domain

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
	"time"
	_ "time/tzdata"
)

// ideaDueFixtureCase is one row of testdata/idea-due-state.v1.json, the
// language-neutral contract that the desktop UI and the reminders replay.
type ideaDueFixtureCase struct {
	Name    string `json:"name"`
	Now     string `json:"now"`
	TZ      string `json:"tz"`
	Status  string `json:"status"`
	DueAt   string `json:"due_at"`
	DueDate string `json:"due_date"`
	Want    string `json:"want"`
}

func TestIdeaDueStateAtFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/idea-due-state.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	// The fixture stays a bare array (the desktop TypeScript and Rust tests
	// copy it verbatim); an unknown key is a contract change, not noise.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var cases []ideaDueFixtureCase
	if err := decoder.Decode(&cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 14 {
		t.Fatalf("fixture has %d cases, want at least 14", len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tc.Now)
			if err != nil {
				t.Fatal(err)
			}
			loc, err := time.LoadLocation(tc.TZ)
			if err != nil {
				t.Fatal(err)
			}
			idea := Idea{Status: IdeaStatus(tc.Status), DueDate: tc.DueDate}
			if tc.DueAt != "" {
				due, err := time.Parse(time.RFC3339, tc.DueAt)
				if err != nil {
					t.Fatal(err)
				}
				idea.DueAt = &due
			}
			if got := IdeaDueStateAt(idea, now, loc); string(got) != tc.Want {
				t.Fatalf("IdeaDueStateAt = %q, want %q", got, tc.Want)
			}
		})
	}
}

// TestIdeaDueStateMalformedDateIsNone pins the documented fallback: a
// due_date that is not YYYY-MM-DD classifies as none, never as an error.
func TestIdeaDueStateMalformedDateIsNone(t *testing.T) {
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	idea := Idea{Status: IdeaOpen, DueDate: "28.11.2026"}
	if got := IdeaDueStateAt(idea, now, time.UTC); got != IdeaDueNone {
		t.Fatalf("IdeaDueStateAt(malformed) = %q, want none", got)
	}
}
