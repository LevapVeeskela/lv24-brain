package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// TestIdeaReviewGolden pins the human weekly review: section order, headings,
// counts and the shared row style, against testdata/idea-review.golden.
func TestIdeaReviewGolden(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.Local)
	mk := func(id, project, title string, status domain.IdeaStatus, due string) domain.Idea {
		return domain.Idea{ID: id, ProjectID: project, Title: title, Status: status,
			Priority: domain.IdeaPriorityNormal, DueDate: due}
	}
	review := app.IdeaReview{
		StaleDays: 14,
		Overdue: []domain.Idea{
			mk("i1", "alpha", "Ship the release notes", domain.IdeaOpen, "2026-11-20"),
			mk("i2", "beta", "Renew the certificate", domain.IdeaDoing, "2026-11-26"),
		},
		Stale:      []domain.Idea{mk("i3", "alpha", "Try the new parser", domain.IdeaOpen, "2026-12-30")},
		Undated:    []domain.Idea{mk("i4", "beta", "Sketch the dashboard", domain.IdeaOpen, "")},
		OldSomeday: []domain.Idea{mk("i5", "alpha", "Rewrite the importer", domain.IdeaSomeday, "")},
		Problems:   []ports.RecordProblem{{Path: "projects/alpha/ideas/broken.md", Kind: "conflict", Reason: "git conflict markers"}},
	}
	var out bytes.Buffer

	printIdeaReview(&out, review, "", now)

	golden, err := os.ReadFile(filepath.Join("testdata", "idea-review.golden"))
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	want := strings.ReplaceAll(string(golden), "\r\n", "\n")
	if got := out.String(); got != want {
		t.Fatalf("review output differs from the golden:\n--- got ---\n%s--- want ---\n%s", got, want)
	}
}

func TestIdeaReviewEmpty(t *testing.T) {
	var out bytes.Buffer
	printIdeaReview(&out, app.IdeaReview{StaleDays: 14}, "", time.Now())
	if out.String() != "nothing to review\n" {
		t.Fatalf("empty review = %q", out.String())
	}
}

// TestIdeaReviewCLI runs the real command: sections from a real store, the JSON
// envelope, the stale-days bounds and read-only behaviour.
func TestIdeaReviewCLI(t *testing.T) {
	f := newIdeaFixture(t)
	f.register("demo")
	overdue := f.add("demo", "Past due thing", "--due", "2020-01-01")
	f.add("demo", "No date thing")
	parked := f.add("demo", "Parked thing")
	ideaCLIOK(t, "idea", "edit", parked, "--config", f.cfg, "--status", "someday")

	text := ideaCLIOK(t, "idea", "review", "--config", f.cfg)
	if !strings.Contains(text, "OVERDUE (1)") || !strings.Contains(text, "Past due thing") ||
		!strings.Contains(text, "UNDATED (1)") || !strings.Contains(text, "No date thing") {
		t.Fatalf("review text:\n%s", text)
	}
	if strings.Contains(text, "Parked thing") {
		t.Fatalf("a fresh someday idea was reviewed:\n%s", text)
	}

	data := ideaJSONData(t, ideaCLIOK(t, "idea", "review", "--config", f.cfg, "--project", "demo", "--json", "--stale-days", "30"))
	if data["stale_days"] != float64(30) {
		t.Fatalf("stale_days = %v", data["stale_days"])
	}
	for _, key := range []string{"overdue", "stale", "undated", "old_someday", "problems"} {
		if _, ok := data[key].([]any); !ok {
			t.Fatalf("data.%s is not a list: %#v", key, data)
		}
	}
	if rows := data["overdue"].([]any); len(rows) != 1 || rows[0].(map[string]any)["id"] != overdue {
		t.Fatalf("overdue = %#v", data["overdue"])
	}
	if row := f.showRow(overdue); row["status"] != "open" {
		t.Fatalf("review changed the status: %v", row["status"])
	}

	for _, bad := range []string{"0", "366", "-3"} {
		code, _, stderr := ideaCLI(t, "idea", "review", "--config", f.cfg, "--stale-days", bad)
		if code != 2 || !strings.Contains(stderr, "--stale-days must be between 1 and 365") {
			t.Fatalf("--stale-days %s: exit %d, stderr %q", bad, code, stderr)
		}
	}
}
