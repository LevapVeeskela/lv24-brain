package fsstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// TestDuplicateIdeaIDIsProblem pins the global uniqueness of an idea id: the
// same id in two project directories (a git merge of a move on one machine and
// an edit on another) is a problem row in both projects, and get, update and
// trash refuse it with a typed ProblemError instead of silently picking one.
func TestDuplicateIdeaIDIsProblem(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	for _, id := range []string{"beta", "alpha"} {
		if err := store.PutProject(ctx, domain.Project{ID: id, Name: id, Kind: domain.ProjectKindOther}); err != nil {
			t.Fatalf("PutProject(%s): %v", id, err)
		}
	}
	created := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	id := ideaID("2026-11-26", "twice")
	if _, err := store.AppendIdea(ctx, domain.Idea{
		ID: id, ProjectID: "beta", Title: "Twice", Status: domain.IdeaOpen,
		Priority: domain.IdeaPriorityNormal, CreatedAt: created,
	}); err != nil {
		t.Fatalf("AppendIdea: %v", err)
	}
	betaPath := filepath.Join(store.Root(), "projects", "beta", "ideas", id+".md")
	alphaPath := filepath.Join(store.Root(), "projects", "alpha", "ideas", id+".md")
	raw, err := os.ReadFile(betaPath)
	if err != nil {
		t.Fatalf("read beta idea: %v", err)
	}
	copied := strings.Replace(string(raw), "project_id: beta", "project_id: alpha", 1)
	if err := os.MkdirAll(filepath.Dir(alphaPath), 0o755); err != nil {
		t.Fatalf("create alpha ideas dir: %v", err)
	}
	if err := os.WriteFile(alphaPath, []byte(copied), 0o644); err != nil {
		t.Fatalf("write alpha copy: %v", err)
	}
	const want = "duplicate id in projects alpha, beta"

	for project, path := range map[string]string{"alpha": alphaPath, "beta": betaPath} {
		problems, err := store.Problems(ctx, project)
		if err != nil {
			t.Fatalf("Problems(%s): %v", project, err)
		}
		found := false
		for _, problem := range problems {
			if problem.Kind == ports.RecordIdea && problem.Path == path {
				found = true
				if problem.Reason != want {
					t.Fatalf("%s problem reason = %q, want %q", project, problem.Reason, want)
				}
			}
		}
		if !found {
			t.Fatalf("%s: duplicate id not reported: %+v", project, problems)
		}
		ideaProblems, err := store.IdeaProblems(ctx, project)
		if err != nil || len(ideaProblems) != 1 || ideaProblems[0].Reason != want {
			t.Fatalf("IdeaProblems(%s) = %+v, %v", project, ideaProblems, err)
		}
	}
	listed, err := store.ListIdeas(ctx, ports.IdeaFilter{})
	if err != nil {
		t.Fatalf("ListIdeas: %v", err)
	}
	for _, idea := range listed {
		if idea.ID == id {
			t.Fatalf("a duplicated id is listed as a valid idea: %+v", idea)
		}
	}

	var problem *domain.ProblemError
	if _, err := store.GetIdea(ctx, id); !errors.As(err, &problem) || problem.Reason != want {
		t.Fatalf("GetIdea = %v, want *domain.ProblemError %q", err, want)
	}
	if !errors.Is(problem, domain.ErrConflict) {
		t.Fatalf("a duplicate id must map to a conflict: %v", problem)
	}
	if _, err := store.MutateIdea(ctx, id, time.Time{}, func(idea *domain.Idea) error {
		idea.Title = "Rewritten"
		return nil
	}); !errors.As(err, &problem) {
		t.Fatalf("MutateIdea = %v, want *domain.ProblemError", err)
	}
	if err := store.TrashIdea(ctx, "beta", id); !errors.As(err, &problem) {
		t.Fatalf("TrashIdea = %v, want *domain.ProblemError", err)
	}
	for _, path := range []string{alphaPath, betaPath} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("duplicate file was moved or removed: %v", err)
		}
	}
	after, err := os.ReadFile(betaPath)
	if err != nil || string(after) != string(raw) {
		t.Fatalf("beta file was rewritten: %v", err)
	}
}
