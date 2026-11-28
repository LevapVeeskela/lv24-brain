package app_test

import (
	"context"
	"errors"
	"strings"
	"testing"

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

func (s failingProblemStore) IdeaProblems(context.Context, string) ([]ports.RecordProblem, error) {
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

func (s *countingProblemStore) IdeaProblems(ctx context.Context, projectID string) ([]ports.RecordProblem, error) {
	s.ideaScans++
	return s.Store.IdeaProblems(ctx, projectID)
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
	if counting.ideaScans != 2 {
		t.Fatalf("idea-only scans = %d, want one per project (2)", counting.ideaScans)
	}
}
