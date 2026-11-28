package app_test

import (
	"bytes"
	"context"
	"errors"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"os"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestSnoozeKeepsShape(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	local := now.In(time.Local)
	tomorrow := local.AddDate(0, 0, 1)
	tomorrowDate := tomorrow.Format(domain.IdeaDateLayout)
	oldTimed := time.Date(2026, 11, 20, 15, 30, 0, 0, time.Local)

	cases := []struct {
		name     string
		input    app.IdeaInput
		until    string
		wantDate string
		wantAt   time.Time
	}{
		{
			name:     "all-day stays all-day",
			input:    app.IdeaInput{DueDate: "2026-11-20"},
			until:    "tomorrow",
			wantDate: tomorrowDate,
		},
		{
			name:     "all-day takes the date of a timed until",
			input:    app.IdeaInput{DueDate: "2026-11-20"},
			until:    "tomorrow 09:00",
			wantDate: tomorrowDate,
		},
		{
			name:   "timed keeps its time of day",
			input:  app.IdeaInput{DueAt: &oldTimed},
			until:  "tomorrow",
			wantAt: time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 15, 30, 0, 0, time.Local),
		},
		{
			name:   "timed takes an explicit new time",
			input:  app.IdeaInput{DueAt: &oldTimed},
			until:  "tomorrow 09:00",
			wantAt: time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 9, 0, 0, 0, time.Local),
		},
		{
			name:     "no due takes the parsed shape (date)",
			input:    app.IdeaInput{},
			until:    "2026-12-24",
			wantDate: "2026-12-24",
		},
		{
			name:   "no due takes the parsed shape (RFC3339)",
			input:  app.IdeaInput{},
			until:  "2026-12-24T08:15:00Z",
			wantAt: time.Date(2026, 12, 24, 8, 15, 0, 0, time.UTC),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, store := newClockedIdeaApp(t, now)
			project := seedIdeaProject(t, store, domain.Project{ID: "p", Name: "P", Kind: domain.ProjectKindRepository})
			remind := 30
			tc.input.ProjectID = project.ID
			tc.input.Title = "Task"
			tc.input.RemindBeforeMinutes = &remind
			added, err := a.AddIdea(ctx, tc.input)
			if err != nil {
				t.Fatalf("AddIdea: %v", err)
			}
			got, err := a.SnoozeIdea(ctx, added.Idea.ID, tc.until, time.Time{})
			if err != nil {
				t.Fatalf("SnoozeIdea: %v", err)
			}
			if got.DueDate != tc.wantDate {
				t.Fatalf("DueDate = %q, want %q", got.DueDate, tc.wantDate)
			}
			if tc.wantAt.IsZero() != (got.DueAt == nil) || (got.DueAt != nil && !got.DueAt.Equal(tc.wantAt)) {
				t.Fatalf("DueAt = %v, want %v", got.DueAt, tc.wantAt)
			}
			if got.RemindBeforeMinutes == nil || *got.RemindBeforeMinutes != 30 {
				t.Fatalf("reminder lead changed: %v", got.RemindBeforeMinutes)
			}
			if got.Status != domain.IdeaOpen {
				t.Fatalf("status = %s, want open (never auto-done)", got.Status)
			}
			stored, err := a.GetIdea(ctx, added.Idea.ID)
			if err != nil || stored.DueDate != got.DueDate {
				t.Fatalf("stored idea = %+v, %v", stored, err)
			}
		})
	}
}

func TestSnoozeRejectsBadUntilAndStaleRevision(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	a, store := newClockedIdeaApp(t, now)
	project := seedIdeaProject(t, store, domain.Project{ID: "p", Name: "P", Kind: domain.ProjectKindRepository})
	added, err := a.AddIdea(ctx, app.IdeaInput{ProjectID: project.ID, Title: "Task", DueDate: "2026-11-20"})
	if err != nil {
		t.Fatalf("AddIdea: %v", err)
	}
	for _, until := range []string{"", "   ", "someday maybe"} {
		if _, err := a.SnoozeIdea(ctx, added.Idea.ID, until, time.Time{}); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("until %q error = %v, want validation", until, err)
		}
	}
	stale := added.Idea.UpdatedAt.Add(-time.Hour)
	if _, err := a.SnoozeIdea(ctx, added.Idea.ID, "tomorrow", stale); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale snooze error = %v, want conflict", err)
	}
	if _, err := a.SnoozeIdea(ctx, "idea-2026-11-26-missing-01jcs6zzzzzz00000000000000", "tomorrow", time.Time{}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing idea error = %v, want not found", err)
	}
	got, _ := a.GetIdea(ctx, added.Idea.ID)
	if got.DueDate != "2026-11-20" {
		t.Fatalf("rejected snooze changed the due: %q", got.DueDate)
	}
}

func TestSnoozeTerminalRefused(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	for _, status := range []domain.IdeaStatus{domain.IdeaDone, domain.IdeaDropped} {
		t.Run(string(status), func(t *testing.T) {
			a, store := newClockedIdeaApp(t, now)
			project := seedIdeaProject(t, store, domain.Project{ID: "p", Name: "P", Kind: domain.ProjectKindRepository})
			added, err := a.AddIdea(ctx, app.IdeaInput{
				ProjectID: project.ID, Title: "Task", DueDate: "2026-11-20", Status: status,
			})
			if err != nil {
				t.Fatalf("AddIdea: %v", err)
			}
			if _, err := a.SnoozeIdea(ctx, added.Idea.ID, "tomorrow", time.Time{}); !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("snooze %s error = %v, want validation", status, err)
			}
			got, _ := a.GetIdea(ctx, added.Idea.ID)
			if got.DueDate != "2026-11-20" || got.Status != status {
				t.Fatalf("terminal idea changed: %+v", got)
			}
		})
	}
}

func TestSnoozeSomedayKeepsStatus(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	a, store := newClockedIdeaApp(t, now)
	project := seedIdeaProject(t, store, domain.Project{ID: "p", Name: "P", Kind: domain.ProjectKindRepository})
	added, err := a.AddIdea(ctx, app.IdeaInput{ProjectID: project.ID, Title: "Maybe", Status: domain.IdeaSomeday})
	if err != nil {
		t.Fatalf("AddIdea: %v", err)
	}
	got, err := a.SnoozeIdea(ctx, added.Idea.ID, "2026-12-24", time.Time{})
	if err != nil {
		t.Fatalf("SnoozeIdea: %v", err)
	}
	if got.Status != domain.IdeaSomeday || got.DueDate != "2026-12-24" {
		t.Fatalf("someday snooze = %+v", got)
	}
}

func TestSnoozeRefusesProtectedWrites(t *testing.T) {
	ctx := context.Background()
	for name, limits := range map[string]config.LimitsConfig{
		"protected project": {ProtectedProjects: []string{"p"}},
		"protected glob":    {ProtectedGlobs: []string{"projects/p/ideas/**"}},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newLimitsFixture(t, config.LimitsConfig{})
			project := seedIdeaProject(t, fixture.store, domain.Project{ID: "p", Name: "P", Kind: domain.ProjectKindRepository})
			added, err := fixture.app.AddIdea(ctx, app.IdeaInput{ProjectID: project.ID, Title: "Task", DueDate: "2026-11-20"})
			if err != nil {
				t.Fatalf("AddIdea: %v", err)
			}
			file := ideaPath(fixture.store, "p", added.Idea.ID)
			before, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			guarded := newAppWithLimitsOnDir(t, fixture.dataDir, limits)
			_, err = guarded.SnoozeIdea(ctx, added.Idea.ID, "2026-12-24", time.Time{})
			protectedError(t, err)
			after, err := os.ReadFile(file)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("refused snooze changed the file: %v", err)
			}
		})
	}
}
