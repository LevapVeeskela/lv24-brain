package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/takeawayfile"
)

const cliTakeawayPath = "projects/demo/takeaways/tk-2026-12-06-run-them-with-p-1-01jd0000000000000000000000.md"

func cliBaseTakeaway() domain.Takeaway {
	at := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	return domain.Takeaway{
		ID: "tk-2026-12-06-run-them-with-p-1-01jd0000000000000000000000", ProjectID: "demo",
		Polarity: domain.TakeawayNegative, Category: domain.TakeawayTooling, Scope: domain.TakeawayScopeProject,
		Status:         domain.TakeawayProposed,
		Trigger:        "Running the Postgres integration packages in parallel",
		Recommendation: "Run them with -p 1; the packages share one database",
		Confidence:     0.8, Seen: 1, Origin: domain.TakeawayOriginAgent, Session: "native-1", Harness: "claude",
		Evidence:  []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "def5678"}},
		CreatedAt: at, UpdatedAt: at,
	}
}

// writeTakeawaySides writes base, ours and theirs into the current directory
// and returns their paths in git's %O %A %B order.
func writeTakeawaySides(t *testing.T, base, ours, theirs domain.Takeaway) (string, string, string) {
	t.Helper()
	paths := make([]string, 3)
	for i, side := range []domain.Takeaway{base, ours, theirs} {
		raw, err := takeawayfile.Encode(side)
		if err != nil {
			t.Fatalf("Encode: %v", err)
		}
		paths[i] = filepath.Join(t.TempDir(), "side.md")
		if err := os.WriteFile(paths[i], raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return paths[0], paths[1], paths[2]
}

func TestMergeDriverTakeawaysCommand(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", filepath.Join(t.TempDir(), "absent.yaml"))
	t.Chdir(t.TempDir())
	base := cliBaseTakeaway()
	later := base.CreatedAt.Add(time.Hour)

	t.Run("reinforcements unite", func(t *testing.T) {
		ours, _, err := domain.ReinforceTakeaway(base, "native-2", nil, later)
		if err != nil {
			t.Fatal(err)
		}
		theirs, _, err := domain.ReinforceTakeaway(base, "native-3", nil, later)
		if err != nil {
			t.Fatal(err)
		}
		basePath, oursPath, theirsPath := writeTakeawaySides(t, base, ours, theirs)
		code, _, stderr := runForTest(t, "merge-driver", "takeaways", basePath, oursPath, theirsPath, "7", cliTakeawayPath)
		if code != 0 {
			t.Fatalf("exit code = %d: %s", code, stderr)
		}
		raw, err := os.ReadFile(oursPath)
		if err != nil {
			t.Fatal(err)
		}
		merged, err := takeawayfile.Decode(raw)
		if err != nil {
			t.Fatalf("merged file does not decode: %v", err)
		}
		if merged.Seen != 3 {
			t.Fatalf("merged seen = %d, want 3", merged.Seen)
		}
	})

	t.Run("status conflict is recorded next to the takeaway", func(t *testing.T) {
		ours, err := domain.ApplyTakeawayTransition(base, domain.TakeawayAccepted, domain.TakeawayReviewerHuman, later)
		if err != nil {
			t.Fatal(err)
		}
		theirs, err := domain.ApplyTakeawayTransition(base, domain.TakeawayRejected, domain.TakeawayReviewerHuman, later)
		if err != nil {
			t.Fatal(err)
		}
		basePath, oursPath, theirsPath := writeTakeawaySides(t, base, ours, theirs)
		code, _, stderr := runForTest(t, "merge-driver", "takeaways", basePath, oursPath, theirsPath, "7", cliTakeawayPath)
		if code != 0 {
			t.Fatalf("exit code = %d: %s", code, stderr)
		}
		records, err := filepath.Glob(filepath.Join("projects", "demo", "takeaways", "merge-conflicts", "*.md"))
		if err != nil || len(records) != 1 {
			t.Fatalf("conflict records = %v (%v), want one; stderr: %s", records, err, stderr)
		}
	})

	t.Run("unreadable side falls back to git", func(t *testing.T) {
		ours, _, err := domain.ReinforceTakeaway(base, "native-2", nil, later)
		if err != nil {
			t.Fatal(err)
		}
		basePath, oursPath, theirsPath := writeTakeawaySides(t, base, ours, base)
		if err := os.WriteFile(theirsPath, []byte("not a takeaway\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, _ := runForTest(t, "merge-driver", "takeaways", basePath, oursPath, theirsPath, "7", cliTakeawayPath)
		if code != 1 {
			t.Fatalf("exit code = %d, want 1 (git keeps ours and reports a conflict)", code)
		}
	})

	t.Run("usage names the driver", func(t *testing.T) {
		code, stdout, _ := runForTest(t, "merge-driver", "help")
		if code != 0 || !strings.Contains(stdout, "merge-driver takeaways") {
			t.Fatalf("help exit=%d output=%q", code, stdout)
		}
		code, _, stderr := runForTest(t, "merge-driver", "bogus", "a", "b", "c")
		if code != 2 || !strings.Contains(stderr, "takeaways") {
			t.Fatalf("unknown driver exit=%d stderr=%q", code, stderr)
		}
	})
}
