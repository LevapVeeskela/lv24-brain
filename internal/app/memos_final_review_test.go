package app_test

import (
	"context"
	"errors"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// An agent-created memo the owner then edited is human text: a blind agent
// update must be refused like an edit of a human-authored memo.
func TestAgentCannotBlindEditHumanEditedAgentMemo(t *testing.T) {
	ctx := context.Background()
	fixture := newIdeaIndexFixture(t)
	memo := fixture.addMemo(t, app.MemoInput{ProjectID: "p1", Body: "agent draft", Author: domain.MemoAuthorAgent})

	humanBody := "owner rewrite"
	if _, err := fixture.app.UpdateMemo(ctx, app.MemoUpdateInput{ID: memo.ID, Body: &humanBody, Author: domain.MemoAuthorHuman}); err != nil {
		t.Fatalf("human edit: %v", err)
	}

	agentBody := "agent overwrite"
	_, err := fixture.app.UpdateMemo(ctx, app.MemoUpdateInput{ID: memo.ID, Body: &agentBody, Author: domain.MemoAuthorAgent})
	var validation *domain.ValidationError
	if !errors.As(err, &validation) || validation.Field != "memo.expected_updated_at" ||
		validation.Message != "required to edit a human memo" {
		t.Fatalf("blind agent edit error = %v, want memo.expected_updated_at validation", err)
	}
	stored, err := fixture.app.GetMemo(ctx, memo.ID)
	if err != nil {
		t.Fatalf("GetMemo: %v", err)
	}
	if stored.Body != humanBody {
		t.Fatalf("blind agent edit replaced the human text with %q", stored.Body)
	}
}

// countingMemoProblemStore counts the full record problem scan separately
// from the memo-only scan.
type countingMemoProblemStore struct {
	*fsstore.Store
	fullScans int
	memoScans int
}

func (s *countingMemoProblemStore) Problems(ctx context.Context, projectID string) ([]ports.RecordProblem, error) {
	s.fullScans++
	return s.Store.Problems(ctx, projectID)
}

func (s *countingMemoProblemStore) MemoProblems(ctx context.Context, projectIDs []string) ([]ports.RecordProblem, error) {
	s.memoScans++
	return s.Store.MemoProblems(ctx, projectIDs)
}

// A memo listing (every Notes load and search keystroke) never runs the full
// record problem scan, and asks for memo problems once per listing.
func TestListMemosSkipsFullProblemScan(t *testing.T) {
	ctx := context.Background()
	_, store := newIdeaApp(t)
	seedIdeaProject(t, store, domain.Project{ID: "p", Name: "P", Kind: domain.ProjectKindRepository})
	seedIdeaProject(t, store, domain.Project{ID: "q", Name: "Q", Kind: domain.ProjectKindRepository})
	counting := &countingMemoProblemStore{Store: store}
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.User = "alice"
	a := app.New(cfg, app.Dependencies{Store: counting})
	if _, err := a.AddMemo(ctx, app.MemoInput{ProjectID: "p", Body: "list me", Author: domain.MemoAuthorHuman, Source: "cli"}); err != nil {
		t.Fatalf("AddMemo: %v", err)
	}

	if _, err := a.ListMemos(ctx, app.MemoListOptions{}); err != nil {
		t.Fatalf("ListMemos: %v", err)
	}
	if _, err := a.ListMemos(ctx, app.MemoListOptions{ProjectID: "p"}); err != nil {
		t.Fatalf("ListMemos(p): %v", err)
	}
	if counting.fullScans != 0 {
		t.Fatalf("a memo listing ran the full record scan %d times", counting.fullScans)
	}
	if counting.memoScans != 2 {
		t.Fatalf("memo-only scans = %d, want one per listing (2)", counting.memoScans)
	}
}

// A refused memo for a protected personal project never registers it.
func TestProtectedPersonalNotCreatedOnRefusedMemo(t *testing.T) {
	ctx := context.Background()
	fixture := newLimitsFixture(t, config.LimitsConfig{ProtectedProjects: []string{"personal"}})
	_, err := fixture.app.AddMemo(ctx, app.MemoInput{
		Body: "loose thought", Author: domain.MemoAuthorHuman, Source: "cli", CreatePersonal: true,
	})
	var protectedErr *domain.ProtectedError
	if !errors.As(err, &protectedErr) {
		t.Fatalf("AddMemo to protected personal = %v, want ProtectedError", err)
	}
	if _, ok, lookupErr := fixture.app.LookupProject(ctx, "personal"); lookupErr != nil || ok {
		t.Fatalf("personal project was created on refusal (ok=%v err=%v)", ok, lookupErr)
	}

	_, err = fixture.app.AddMemo(ctx, app.MemoInput{
		ProjectID: "personal", Body: "explicit", Author: domain.MemoAuthorHuman, Source: "cli",
	})
	protectedErr = nil
	if !errors.As(err, &protectedErr) {
		t.Fatalf("AddMemo to explicit protected selector = %v, want ProtectedError", err)
	}
}
