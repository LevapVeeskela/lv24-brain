package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func newClockedIdeaApp(t *testing.T, now time.Time) (*app.App, *fsstore.Store) {
	t.Helper()
	store, err := fsstore.New(t.TempDir())
	if err != nil {
		t.Fatalf("fsstore.New: %v", err)
	}
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.User = "alice"
	return app.New(cfg, app.Dependencies{Store: store, Now: func() time.Time { return now }}), store
}

func TestAddIdeaParseDueExtractsTrailingPhrase(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	a, store := newClockedIdeaApp(t, now)
	project := seedIdeaProject(t, store, domain.Project{ID: "p", Name: "P", Kind: domain.ProjectKindRepository})
	tomorrow := now.In(time.Local).AddDate(0, 0, 1).Format(domain.IdeaDateLayout)

	result, err := a.AddIdea(ctx, app.IdeaInput{ProjectID: project.ID, Title: "Buy milk tomorrow", ParseDue: true})
	if err != nil {
		t.Fatalf("AddIdea: %v", err)
	}
	if result.Idea.Title != "Buy milk" || result.Idea.DueDate != tomorrow || result.Idea.DueAt != nil {
		t.Fatalf("idea = %q due %q/%v, want \"Buy milk\" due %s", result.Idea.Title, result.Idea.DueDate, result.Idea.DueAt, tomorrow)
	}
}

func TestAddIdeaParseDueKeepsTitleWithoutFlagOrWithExplicitDue(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	a, store := newClockedIdeaApp(t, now)
	project := seedIdeaProject(t, store, domain.Project{ID: "p", Name: "P", Kind: domain.ProjectKindRepository})

	plain, err := a.AddIdea(ctx, app.IdeaInput{ProjectID: project.ID, Title: "Buy milk tomorrow"})
	if err != nil {
		t.Fatalf("AddIdea plain: %v", err)
	}
	if plain.Idea.Title != "Buy milk tomorrow" || plain.Idea.DueDate != "" || plain.Idea.DueAt != nil {
		t.Fatalf("without parse_due = %+v", plain.Idea)
	}
	explicit, err := a.AddIdea(ctx, app.IdeaInput{
		ProjectID: project.ID, Title: "Buy milk tomorrow", DueDate: "2026-12-24", ParseDue: true,
	})
	if err != nil {
		t.Fatalf("AddIdea explicit: %v", err)
	}
	if explicit.Idea.Title != "Buy milk tomorrow" || explicit.Idea.DueDate != "2026-12-24" {
		t.Fatalf("explicit due must win = %+v", explicit.Idea)
	}
	onlyDate, err := a.AddIdea(ctx, app.IdeaInput{ProjectID: project.ID, Title: "monday", ParseDue: true})
	if err != nil {
		t.Fatalf("AddIdea date-only title: %v", err)
	}
	if onlyDate.Idea.Title != "monday" || onlyDate.Idea.DueDate != "" {
		t.Fatalf("a date-only title must stay = %+v", onlyDate.Idea)
	}
}
