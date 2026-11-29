package exchange

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

var optInClock = time.Date(2026, time.November, 28, 9, 0, 0, 0, time.UTC)

// seedOptInSource writes one attempt (sorts before idea/memo), one idea, one
// memo and one note (sorts after) and exports them with both opt-in flags.
func seedOptInSource(t *testing.T, ctx context.Context) (string, domain.Idea, domain.Memo) {
	t.Helper()
	src := newTestStore(t, filepath.Join(t.TempDir(), "src"))
	seedProject(t, ctx, src, "p1")
	if _, err := src.AppendAttempt(ctx, domain.Attempt{ID: "attempt-a", ProjectID: "p1", Title: "Tried", Hypothesis: "h",
		Result: "r", Reason: "x", CreatedAt: optInClock, UpdatedAt: optInClock}); err != nil {
		t.Fatal(err)
	}
	idea := domain.Idea{ID: "idea-2026-11-28-pricing-01m8e754802qery8nksv8xtajp", ProjectID: "p1",
		Title: "Pricing page", Body: "line one\nline two\n", Status: domain.IdeaOpen,
		Priority: domain.IdeaPriorityHigh, DueDate: "2026-12-01", Tags: []string{"ui"},
		CreatedAt: optInClock, UpdatedAt: optInClock}
	if _, err := src.AppendIdea(ctx, idea); err != nil {
		t.Fatalf("AppendIdea: %v", err)
	}
	memo, err := src.AppendMemo(ctx, domain.Memo{ProjectID: "p1", Title: "Scratch", Body: "# heading\n\nmemo body\n",
		Author: domain.MemoAuthorAgent, Harness: "opencode", Source: domain.MemoSourceMCP,
		Links: domain.MemoLinks{Idea: idea.ID}, Pinned: true, CreatedAt: optInClock, UpdatedAt: optInClock})
	if err != nil {
		t.Fatalf("AppendMemo: %v", err)
	}
	if _, err := src.AppendNote(ctx, domain.Note{ID: "note-z", ProjectID: "p1", Title: "Note", Body: "note body",
		CreatedAt: optInClock, UpdatedAt: optInClock}); err != nil {
		t.Fatal(err)
	}
	stored, err := src.GetIdea(ctx, idea.ID)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "bundle")
	if _, err := Export(ctx, src, ExportOptions{Out: out, IncludeIdeas: true, IncludeMemos: true}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	return out, stored, memo
}

// importRunStatuses returns the status of every import run manifest.
func importRunStatuses(t *testing.T, dataDir string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dataDir, "backups", "import-*", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var statuses []string
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var manifest importManifest
		if err := json.Unmarshal(raw, &manifest); err != nil {
			t.Fatal(err)
		}
		statuses = append(statuses, manifest.Status)
	}
	return statuses
}

func assertAppliedRuns(t *testing.T, dataDir string, want int) {
	t.Helper()
	statuses := importRunStatuses(t, dataDir)
	if len(statuses) != want {
		t.Fatalf("import runs = %v, want %d", statuses, want)
	}
	for _, status := range statuses {
		if status != "applied" {
			t.Fatalf("import run status = %q, want applied (runs %v)", status, statuses)
		}
	}
}

func assertDefaultKindsImported(t *testing.T, ctx context.Context, dst *fsstore.Store) {
	t.Helper()
	attempts, _ := dst.ListAttempts(ctx, "p1")
	notes, _ := dst.ListNotes(ctx, "p1")
	if len(attempts) != 1 || len(notes) != 1 {
		t.Fatalf("partial write: %d attempts, %d notes, want 1 each", len(attempts), len(notes))
	}
}

// A bundle exported with --include-ideas --include-memos imports completely:
// no failed run, no partial write, the idea and memo round-trip with
// identical title and body, and a rerun is unchanged.
func TestExportWithMemosAndIdeasImportsCleanly(t *testing.T) {
	ctx := context.Background()
	bundle, idea, memo := seedOptInSource(t, ctx)
	dstDir := filepath.Join(t.TempDir(), "dst")
	dst := newTestStore(t, dstDir)

	report, err := Import(ctx, dst, ImportOptions{From: bundle, CreateProjects: true})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if report.Created != 4 || report.Skipped != 0 || report.Conflicts != 0 {
		t.Fatalf("report = %+v, want 4 created (attempt, idea, memo, note)", report)
	}
	assertAppliedRuns(t, dstDir, 1)
	assertDefaultKindsImported(t, ctx, dst)

	gotIdea, err := dst.GetIdea(ctx, idea.ID)
	if err != nil {
		t.Fatalf("GetIdea: %v", err)
	}
	if gotIdea.Title != idea.Title || gotIdea.Body != idea.Body || gotIdea.Priority != idea.Priority ||
		gotIdea.DueDate != idea.DueDate || !gotIdea.UpdatedAt.Equal(idea.UpdatedAt) {
		t.Fatalf("idea round trip = %+v, want %+v", gotIdea, idea)
	}
	gotMemo, err := dst.GetMemo(ctx, memo.ID)
	if err != nil {
		t.Fatalf("GetMemo: %v", err)
	}
	if gotMemo.Title != memo.Title || gotMemo.Body != memo.Body || gotMemo.Author != memo.Author ||
		gotMemo.Harness != memo.Harness || gotMemo.Links != memo.Links || !gotMemo.Pinned ||
		!gotMemo.UpdatedAt.Equal(memo.UpdatedAt) {
		t.Fatalf("memo round trip = %+v, want %+v", gotMemo, memo)
	}

	rerun, err := Import(ctx, dst, ImportOptions{From: bundle, CreateProjects: true})
	if err != nil {
		t.Fatalf("rerun Import: %v", err)
	}
	if rerun.Created != 0 || rerun.Conflicts != 0 || rerun.Unchanged != 4 {
		t.Fatalf("rerun report = %+v, want 4 unchanged", rerun)
	}
	assertAppliedRuns(t, dstDir, 2)
}

// An idea or memo id already stored with other content is a conflict and is
// never overwritten, like every other kind.
func TestImportedMemoConflictIsNotOverwritten(t *testing.T) {
	ctx := context.Background()
	bundle, _, memo := seedOptInSource(t, ctx)
	dstDir := filepath.Join(t.TempDir(), "dst")
	dst := newTestStore(t, dstDir)
	seedProject(t, ctx, dst, "p1")
	local := memo
	local.Body = "local edit"
	if _, err := dst.AppendMemo(ctx, local); err != nil {
		t.Fatalf("AppendMemo: %v", err)
	}
	report, err := Import(ctx, dst, ImportOptions{From: bundle})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if report.Conflicts != 1 || len(report.ConflictIDs) != 1 || report.ConflictIDs[0] != memo.ID {
		t.Fatalf("report = %+v, want the memo as the only conflict", report)
	}
	got, err := dst.GetMemo(ctx, memo.ID)
	if err != nil || got.Body != "local edit" {
		t.Fatalf("memo overwritten: %+v, %v", got, err)
	}
	assertAppliedRuns(t, dstDir, 1)
}

// noOptInStore hides the optional IdeaStore and MemoStore capabilities.
type noOptInStore struct{ Source }

// A destination without the idea and memo capabilities skips those lines in
// the plan, before any write, and imports everything else.
func TestImportSkipsOptInKindsWithoutStoreSupport(t *testing.T) {
	ctx := context.Background()
	bundle, idea, memo := seedOptInSource(t, ctx)
	dstDir := filepath.Join(t.TempDir(), "dst")
	dst := newTestStore(t, dstDir)
	var hidden Source = noOptInStore{dst}
	if _, ok := hidden.(ports.MemoStore); ok {
		t.Fatal("wrapper still exposes MemoStore")
	}

	report, err := Import(ctx, hidden, ImportOptions{From: bundle, CreateProjects: true})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if report.Created != 2 || report.Skipped != 2 {
		t.Fatalf("report = %+v, want 2 created and 2 skipped", report)
	}
	skipped := map[string]bool{}
	for _, id := range report.SkippedIDs {
		skipped[id] = true
	}
	if !skipped[idea.ID] || !skipped[memo.ID] {
		t.Fatalf("skipped ids = %v", report.SkippedIDs)
	}
	assertDefaultKindsImported(t, ctx, dst)
}

// An idea or memo id that is live in another project of the destination is a
// conflict even when the bundle's project is new there: ids are global, so the
// import never creates a second file with the same id.
func TestImportIntoNewProjectRefusesCrossProjectDuplicateID(t *testing.T) {
	ctx := context.Background()
	bundle, idea, memo := seedOptInSource(t, ctx)
	dstDir := filepath.Join(t.TempDir(), "dst")
	dst := newTestStore(t, dstDir)
	seedProject(t, ctx, dst, "other")
	localIdea := idea
	localIdea.ProjectID = "other"
	if _, err := dst.AppendIdea(ctx, localIdea); err != nil {
		t.Fatalf("AppendIdea: %v", err)
	}
	localMemo := memo
	localMemo.ProjectID = "other"
	if _, err := dst.AppendMemo(ctx, localMemo); err != nil {
		t.Fatalf("AppendMemo: %v", err)
	}

	report, err := Import(ctx, dst, ImportOptions{From: bundle, CreateProjects: true})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if report.Conflicts != 2 || report.Created != 2 {
		t.Fatalf("report = %+v, want the idea and memo as conflicts and 2 created", report)
	}
	if got, err := dst.GetIdea(ctx, idea.ID); err != nil || got.ProjectID != "other" {
		t.Fatalf("GetIdea = %+v, %v, want the single copy in other", got, err)
	}
	if got, err := dst.GetMemo(ctx, memo.ID); err != nil || got.ProjectID != "other" {
		t.Fatalf("GetMemo = %+v, %v, want the single copy in other", got, err)
	}
}

// fractionTimestamps rewrites created_at and updated_at of a record file to
// carry fractional seconds, as an older or hand-written file may.
func fractionTimestamps(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	lines := strings.Split(string(raw), "\n")
	for index, line := range lines {
		for _, key := range []string{"created_at: ", "updated_at: "} {
			if value, ok := strings.CutPrefix(line, key); ok && !strings.Contains(value, ".") {
				lines[index] = key + strings.TrimSuffix(value, "Z") + ".123456789Z"
			}
		}
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// A bundle whose idea and memo carry sub-second timestamps imports with the
// timestamps truncated to whole seconds; re-importing it is "unchanged", not a
// conflict, because the comparison ignores the dropped fraction.
func TestReimportSubsecondBundleIsUnchanged(t *testing.T) {
	// Arrange
	ctx := context.Background()
	srcDir := filepath.Join(t.TempDir(), "src")
	src := newTestStore(t, srcDir)
	seedProject(t, ctx, src, "p1")
	idea := domain.Idea{ID: "idea-2026-11-28-fraction-01m8e754802qery8nksv8xtajp", ProjectID: "p1",
		Title: "Fraction", Status: domain.IdeaOpen, CreatedAt: optInClock, UpdatedAt: optInClock}
	if _, err := src.AppendIdea(ctx, idea); err != nil {
		t.Fatalf("AppendIdea: %v", err)
	}
	memo, err := src.AppendMemo(ctx, domain.Memo{ProjectID: "p1", Body: "fraction memo", Author: domain.MemoAuthorHuman,
		Source: domain.MemoSourceCLI, CreatedAt: optInClock, UpdatedAt: optInClock})
	if err != nil {
		t.Fatalf("AppendMemo: %v", err)
	}
	fractionTimestamps(t, filepath.Join(srcDir, "projects", "p1", "ideas", idea.ID+".md"))
	fractionTimestamps(t, filepath.Join(srcDir, "projects", "p1", "memos", memo.ID+".md"))
	bundle := filepath.Join(t.TempDir(), "bundle")
	if _, err := Export(ctx, src, ExportOptions{Out: bundle, IncludeIdeas: true, IncludeMemos: true}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	dst := newTestStore(t, filepath.Join(t.TempDir(), "dst"))
	first, err := Import(ctx, dst, ImportOptions{From: bundle, CreateProjects: true})
	if err != nil || first.Created != 2 {
		t.Fatalf("first Import = %+v, %v; want 2 created", first, err)
	}

	// Act
	rerun, err := Import(ctx, dst, ImportOptions{From: bundle, CreateProjects: true})

	// Assert
	if err != nil || rerun.Conflicts != 0 || rerun.Unchanged != 2 {
		t.Fatalf("rerun Import = %+v, %v; want 2 unchanged and no conflict", rerun, err)
	}
}
