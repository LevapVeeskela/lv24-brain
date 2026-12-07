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

// stubRelationApp is a local brain whose project already holds a record of
// every kind, so a new write has prior records to compare with.
func stubRelationApp(t *testing.T) *app.App {
	t.Helper()
	dataDir := t.TempDir()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = dataDir
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	application := app.New(cfg, app.Dependencies{Store: store, Now: func() time.Time { return now }})
	ctx := context.Background()
	if _, err := application.SaveProject(ctx, app.ProjectInput{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := application.Note(ctx, app.NoteInput{ProjectID: "demo", Title: "cache warmup plan", Body: "warm the cache before the release", AllowDuplicate: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := application.Attempt(ctx, app.AttemptInput{ProjectID: "demo", Title: "cache warmup", Hypothesis: "warming helps", Result: "no gain", Reason: "cold path dominates"}); err != nil {
		t.Fatal(err)
	}
	if _, err := application.Handoff(ctx, app.HandoffInput{ProjectID: "demo", Summary: "cache warmup measured", NextAction: "profile the cold path"}); err != nil {
		t.Fatal(err)
	}
	return application
}

// A stub record has no comparable form: writing one into a project with other
// records must neither panic nor propose relation candidates.
func TestStubWriteProposesNoRelationCandidates(t *testing.T) {
	cases := []struct {
		name  string
		write func(ctx context.Context, application *app.App) (domain.RelationList, error)
	}{
		{name: "note", write: func(ctx context.Context, application *app.App) (domain.RelationList, error) {
			result, err := application.Note(ctx, app.NoteInput{ProjectID: "demo", Title: "nothing new", Body: "nothing new", AllowDuplicate: true})
			return result.Note.Relations, err
		}},
		{name: "attempt", write: func(ctx context.Context, application *app.App) (domain.RelationList, error) {
			result, err := application.Attempt(ctx, app.AttemptInput{ProjectID: "demo", Title: "nothing new", Result: "nothing new"})
			return result.Attempt.Relations, err
		}},
		{name: "handoff", write: func(ctx context.Context, application *app.App) (domain.RelationList, error) {
			result, err := application.Handoff(ctx, app.HandoffInput{ProjectID: "demo", Summary: "nothing new", NextAction: "nothing new"})
			return result.Handoff.Relations, err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			application := stubRelationApp(t)

			// Act
			relations, err := tc.write(context.Background(), application)

			// Assert
			if err != nil {
				t.Fatalf("stub %s write: %v", tc.name, err)
			}
			if len(relations) != 0 {
				t.Fatalf("stub %s got relation candidates: %+v", tc.name, relations)
			}
		})
	}
}
