package app_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// failingProblemStore makes the problem scan observable. The session brief must
// never call it: a broken scanner cannot break a session start.
type failingProblemStore struct {
	*fsstore.Store
}

func (s failingProblemStore) Problems(context.Context, string) ([]ports.RecordProblem, error) {
	return nil, errors.New("problem scan should not run")
}

func (s failingProblemStore) IdeaProblems(context.Context, []string) ([]ports.RecordProblem, error) {
	return nil, errors.New("idea problem scan should not run")
}

func TestIdeaBriefSkipsProblemScan(t *testing.T) {
	ctx := context.Background()
	_, store := newIdeaApp(t)
	seedIdeaProject(t, store, domain.Project{ID: "p", Name: "P", Kind: domain.ProjectKindRepository})
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.User = "alice"
	a := app.New(cfg, app.Dependencies{Store: failingProblemStore{Store: store}})
	if _, err := a.AddIdea(ctx, app.IdeaInput{ProjectID: "p", Title: "Brief me"}); err != nil {
		t.Fatalf("AddIdea: %v", err)
	}

	if _, err := a.ListIdeas(ctx, app.IdeaListOptions{ProjectID: "p"}); err == nil {
		t.Fatalf("ListIdeas did not call the problem reporter")
	}
	if _, err := a.ListIdeas(ctx, app.IdeaListOptions{ProjectID: "p", SkipProblems: true}); err != nil {
		t.Fatalf("ListIdeas(SkipProblems) = %v", err)
	}
	brief, err := a.IdeaBrief(ctx, app.IdeaBriefOptions{ProjectID: "p", Scope: app.IdeaBriefScopeCurrent})
	if err != nil {
		t.Fatalf("IdeaBrief ran the problem scan: %v", err)
	}
	if brief.Open != 1 || !strings.Contains(brief.Text, "Brief me") {
		t.Fatalf("brief = %+v", brief)
	}
}

// countingProblemStore counts the full record problem scan (which reads
// notes, decisions, attempts and handoffs) separately from the idea-only scan.
type countingProblemStore struct {
	*fsstore.Store
	fullScans int
	ideaScans int
}

func (s *countingProblemStore) Problems(ctx context.Context, projectID string) ([]ports.RecordProblem, error) {
	s.fullScans++
	return s.Store.Problems(ctx, projectID)
}

func (s *countingProblemStore) IdeaProblems(ctx context.Context, projectIDs []string) ([]ports.RecordProblem, error) {
	s.ideaScans++
	return s.Store.IdeaProblems(ctx, projectIDs)
}

// TestListIdeasProblemsFalseSkipsNoteScan pins the reminder-poller cost: an
// idea listing never runs the full record problem scan (no note scan), and
// SkipProblems (the API's problems=false) runs no problem scan at all.
func TestListIdeasProblemsFalseSkipsNoteScan(t *testing.T) {
	ctx := context.Background()
	_, store := newIdeaApp(t)
	seedIdeaProject(t, store, domain.Project{ID: "p", Name: "P", Kind: domain.ProjectKindRepository})
	seedIdeaProject(t, store, domain.Project{ID: "q", Name: "Q", Kind: domain.ProjectKindRepository})
	counting := &countingProblemStore{Store: store}
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.User = "alice"
	a := app.New(cfg, app.Dependencies{Store: counting})
	if _, err := a.AddIdea(ctx, app.IdeaInput{ProjectID: "p", Title: "Poll me"}); err != nil {
		t.Fatalf("AddIdea: %v", err)
	}

	if _, err := a.ListIdeas(ctx, app.IdeaListOptions{All: true, SkipProblems: true}); err != nil {
		t.Fatalf("ListIdeas(SkipProblems): %v", err)
	}
	if counting.fullScans != 0 || counting.ideaScans != 0 {
		t.Fatalf("problems=false scans: full=%d idea=%d, want 0 and 0", counting.fullScans, counting.ideaScans)
	}
	if _, err := a.ListIdeas(ctx, app.IdeaListOptions{All: true}); err != nil {
		t.Fatalf("ListIdeas: %v", err)
	}
	if counting.fullScans != 0 {
		t.Fatalf("an idea listing ran the full record scan (notes) %d times", counting.fullScans)
	}
	if counting.ideaScans != 1 {
		t.Fatalf("idea-only scans = %d, want one per listing, not per project", counting.ideaScans)
	}
}

// writeOrphanConflict writes a conflicted record file into a project
// directory the registry does not know.
func writeOrphanConflict(t *testing.T, store *fsstore.Store, kindDir, id string) string {
	t.Helper()
	dir := filepath.Join(store.Root(), "projects", "orphan", kindDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create orphan dir: %v", err)
	}
	path := filepath.Join(dir, id+".md")
	if err := os.WriteFile(path, []byte("<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> other\n"), 0o644); err != nil {
		t.Fatalf("write orphan conflict: %v", err)
	}
	return path
}

// An all-projects listing keeps orphan project directories visible, so their
// problem rows are reported too, for ideas and for memos alike.
func TestListAllReportsOrphanProblems(t *testing.T) {
	// Arrange
	ctx := context.Background()
	a, store := newIdeaApp(t)
	seedIdeaProject(t, store, domain.Project{ID: "p", Name: "P", Kind: domain.ProjectKindRepository})
	created := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	ideaPath := writeOrphanConflict(t, store, "ideas", domain.NewRecordID(ports.RecordIdea, created, "orphan", "01jcs6abcdefghjkmnpqrstvwx"))
	memoPath := writeOrphanConflict(t, store, "memos", domain.NewRecordID(ports.RecordMemo, created, "orphan", "01jcs6abcdefghjkmnpqrstvwx"))

	// Act
	ideas, ideaErr := a.ListIdeas(ctx, app.IdeaListOptions{All: true})
	memos, memoErr := a.ListMemos(ctx, app.MemoListOptions{})

	// Assert
	if ideaErr != nil || len(ideas.Problems) != 1 || ideas.Problems[0].Path != ideaPath {
		t.Fatalf("ListIdeas(all) problems = %+v, %v; want the orphan idea", ideas.Problems, ideaErr)
	}
	if memoErr != nil || len(memos.Problems) != 1 || memos.Problems[0].Path != memoPath {
		t.Fatalf("ListMemos(all) problems = %+v, %v; want the orphan memo", memos.Problems, memoErr)
	}
}

// countingMultiProblemStore counts per-project and multi-project problem
// scans.
type countingMultiProblemStore struct {
	*fsstore.Store
	perProject int
	multi      int
}

func (s *countingMultiProblemStore) Problems(ctx context.Context, projectID string) ([]ports.RecordProblem, error) {
	s.perProject++
	return s.Store.Problems(ctx, projectID)
}

func (s *countingMultiProblemStore) ProblemsFor(ctx context.Context, projectIDs []string) ([]ports.RecordProblem, error) {
	s.multi++
	return s.Store.ProblemsFor(ctx, projectIDs)
}

// Doctor scans the problem rows of every project in one call, so the
// duplicate idea and memo ids are computed once, not once per project.
func TestDoctorScansProblemsOnce(t *testing.T) {
	// Arrange
	ctx := context.Background()
	_, store := newIdeaApp(t)
	for _, id := range []string{"p", "q", "r"} {
		seedIdeaProject(t, store, domain.Project{ID: id, Name: id, Kind: domain.ProjectKindRepository})
	}
	counting := &countingMultiProblemStore{Store: store}
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.User = "alice"
	cfg.DataDir = store.Root()
	a := app.New(cfg, app.Dependencies{Store: counting})

	// Act
	if _, err := a.Doctor(ctx, app.DoctorOptions{}); err != nil {
		t.Fatalf("Doctor: %v", err)
	}

	// Assert
	if counting.perProject != 0 || counting.multi != 1 {
		t.Fatalf("doctor scans: per-project=%d multi=%d, want 0 and 1", counting.perProject, counting.multi)
	}
}
