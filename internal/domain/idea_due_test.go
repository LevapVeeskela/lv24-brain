package domain

import (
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
	var cases []ideaDueFixtureCase
	if err := json.Unmarshal(raw, &cases); err != nil {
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
