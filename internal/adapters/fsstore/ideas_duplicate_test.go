package fsstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
		ideaProblems, err := store.IdeaProblems(ctx, []string{project})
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

// TestIdeaMoveGapIsNotADuplicate pins the cross-project move race: between
// publishing the target file and removing the old one the id exists twice.
// A concurrent GetIdea or MutateIdea that looks it up inside that gap must
// wait for the move to settle and succeed on the moved file, not refuse with a
// "resolve the file in git" duplicate problem.
func TestIdeaMoveGapIsNotADuplicate(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	for _, id := range []string{"alpha", "beta"} {
		if err := store.PutProject(ctx, domain.Project{ID: id, Name: id, Kind: domain.ProjectKindOther}); err != nil {
			t.Fatalf("PutProject(%s): %v", id, err)
		}
	}
	id := ideaID("2026-11-26", "moving")
	if _, err := store.AppendIdea(ctx, domain.Idea{
		ID: id, ProjectID: "alpha", Title: "Moving", Status: domain.IdeaOpen,
		Priority: domain.IdeaPriorityNormal, CreatedAt: time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("AppendIdea: %v", err)
	}

	settled := make(chan struct{}, 2)
	ideaDuplicateSettleHook = func() { settled <- struct{}{} }
	var (
		once     sync.Once
		wg       sync.WaitGroup
		got      domain.Idea
		getErr   error
		edited   domain.Idea
		editErr  error
		gapError string
	)
	ideaMoveGapHook = func() {
		once.Do(func() {
			wg.Add(2)
			go func() {
				defer wg.Done()
				got, getErr = store.GetIdea(ctx, id)
			}()
			go func() {
				defer wg.Done()
				edited, editErr = store.MutateIdea(ctx, id, time.Time{}, func(idea *domain.Idea) error {
					idea.Title = "Edited during the move"
					return nil
				})
			}()
			// Both lookups must observe the two files before the move ends.
			for i := 0; i < 2; i++ {
				select {
				case <-settled:
				case <-time.After(10 * time.Second):
					gapError = "a concurrent lookup never reached the move gap"
					return
				}
			}
		})
	}
	t.Cleanup(func() { ideaMoveGapHook, ideaDuplicateSettleHook = nil, nil })

	moved, err := store.MutateIdea(ctx, id, time.Time{}, func(idea *domain.Idea) error {
		idea.ProjectID = "beta"
		return nil
	})
	if err != nil || moved.ProjectID != "beta" {
		t.Fatalf("move = %+v, %v", moved, err)
	}
	wg.Wait()
	if gapError != "" {
		t.Fatal(gapError)
	}

	var problem *domain.ProblemError
	if errors.As(getErr, &problem) || getErr != nil || got.ProjectID != "beta" {
		t.Fatalf("GetIdea in the move gap = %+v, %v; want the moved idea", got, getErr)
	}
	if errors.As(editErr, &problem) || editErr != nil || edited.ProjectID != "beta" || edited.Title != "Edited during the move" {
		t.Fatalf("MutateIdea in the move gap = %+v, %v; want success on the moved file", edited, editErr)
	}
	if _, err := os.Stat(filepath.Join(store.Root(), "projects", "alpha", "ideas", id+".md")); !os.IsNotExist(err) {
		t.Fatalf("old file still exists after the move: %v", err)
	}
	if final := readIdea(t, store, id); final.ProjectID != "beta" || final.Title != "Edited during the move" {
		t.Fatalf("final idea = %+v", final)
	}
}

// TestIdeaProblemsIgnoresOtherKinds pins the idea-only scan: a conflicted
// note and decision next to a good idea are full-scan problems, but
// IdeaProblems reports none of them.
func TestIdeaProblemsIgnoresOtherKinds(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	idea := seedMutateIdea(t, store, "good")
	conflict := []byte("<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> other\n")
	for _, rel := range []string{"notes/2026-11-28.md", "decisions/decision-2026-11-28-conflicted.md"} {
		path := filepath.Join(store.Root(), "projects", idea.ProjectID, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create %s: %v", rel, err)
		}
		if err := os.WriteFile(path, conflict, 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	// Act
	ideaProblems, ideaErr := store.IdeaProblems(ctx, []string{idea.ProjectID})
	allProblems, allErr := store.Problems(ctx, idea.ProjectID)

	// Assert
	if ideaErr != nil || len(ideaProblems) != 0 {
		t.Fatalf("IdeaProblems = %+v, %v; want none", ideaProblems, ideaErr)
	}
	if allErr != nil || len(allProblems) != 2 {
		t.Fatalf("Problems = %+v, %v; want the note and the decision (control)", allProblems, allErr)
	}
	if listed := readIdea(t, store, idea.ID); listed.ID != idea.ID {
		t.Fatalf("good idea unreadable: %+v", listed)
	}
}

// TestGetDuplicateIdeaCreatesNoLock pins the read-only lookup: waiting for an
// in-flight move to settle must not create a lock file, so GetIdea on a
// duplicated id writes nothing into the data directory.
func TestGetDuplicateIdeaCreatesNoLock(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	for _, id := range []string{"alpha", "beta"} {
		if err := store.PutProject(ctx, domain.Project{ID: id, Name: id, Kind: domain.ProjectKindOther}); err != nil {
			t.Fatalf("PutProject(%s): %v", id, err)
		}
	}
	id := ideaID("2026-11-26", "nolock")
	if _, err := store.AppendIdea(ctx, domain.Idea{
		ID: id, ProjectID: "beta", Title: "No lock", Status: domain.IdeaOpen,
		Priority: domain.IdeaPriorityNormal, CreatedAt: time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("AppendIdea: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(store.Root(), "projects", "beta", "ideas", id+".md"))
	if err != nil {
		t.Fatalf("read idea: %v", err)
	}
	alphaPath := filepath.Join(store.Root(), "projects", "alpha", "ideas", id+".md")
	if err := os.MkdirAll(filepath.Dir(alphaPath), 0o755); err != nil {
		t.Fatalf("create alpha ideas dir: %v", err)
	}
	copied := strings.Replace(string(raw), "project_id: beta", "project_id: alpha", 1)
	if err := os.WriteFile(alphaPath, []byte(copied), 0o644); err != nil {
		t.Fatalf("write alpha copy: %v", err)
	}
	var created []string
	lockCreateHook = func(lockPath string) { created = append(created, lockPath) }
	t.Cleanup(func() { lockCreateHook = nil })

	// Act
	_, getErr := store.GetIdea(ctx, id)

	// Assert
	var problem *domain.ProblemError
	if !errors.As(getErr, &problem) {
		t.Fatalf("GetIdea = %v, want the duplicate ProblemError", getErr)
	}
	if len(created) != 0 {
		t.Fatalf("a read-only lookup created lock files: %v", created)
	}
}
