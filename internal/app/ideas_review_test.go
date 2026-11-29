package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func reviewIDs(ideas []domain.Idea) []string {
	ids := make([]string, 0, len(ideas))
	for _, idea := range ideas {
		ids = append(ids, idea.ID)
	}
	return ids
}

func equalIDs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// TestReviewSectionsExclusiveAndOrdered pins the weekly review: every section,
// the first-match exclusivity, the documented order and the stale_days bounds.
func TestReviewSectionsExclusiveAndOrdered(t *testing.T) {
	ctx := context.Background()
	a, store := newIdeaApp(t)
	seedIdeaProject(t, store, domain.Project{ID: "p", Name: "P", Kind: domain.ProjectKindRepository})
	seedIdeaProject(t, store, domain.Project{ID: "q", Name: "Q", Kind: domain.ProjectKindRepository})
	now := time.Now().UTC()
	day := func(offset int) time.Time { return now.Add(time.Duration(offset) * 24 * time.Hour) }
	const ulid = "01jcs6abcdefghjkmnpqrstvwx"
	idFor := func(n string) string { return domain.NewRecordID(ports.RecordIdea, day(-60), n, ulid) }
	date := func(offset int) string { return time.Now().AddDate(0, 0, offset).Format(domain.IdeaDateLayout) }

	type seed struct {
		key     string
		project string
		status  domain.IdeaStatus
		due     string
		created time.Time
		updated time.Time
	}
	seeds := []seed{
		// Overdue: ordered by due, oldest first; an overdue idea that is also
		// stale stays in Overdue only.
		{"over-late", "p", domain.IdeaOpen, date(-2), day(-50), day(-1)},
		{"over-early", "q", domain.IdeaDoing, date(-9), day(-50), day(-40)},
		// Stale: updated >= 14 days ago, ordered by updated_at then created, id.
		{"stale-new", "p", domain.IdeaOpen, date(30), day(-30), day(-15)},
		{"stale-old", "p", domain.IdeaDoing, "", day(-80), day(-20)},
		{"stale-tie-b", "p", domain.IdeaOpen, "", day(-30), day(-16)},
		{"stale-tie-a", "p", domain.IdeaOpen, "", day(-30), day(-16)},
		// Undated: fresh, no due; ordered by updated_at.
		{"undated-2", "p", domain.IdeaOpen, "", day(-5), day(-2)},
		{"undated-1", "q", domain.IdeaOpen, "", day(-9), day(-8)},
		// Fresh and dated: in no section.
		{"fresh-dated", "p", domain.IdeaOpen, date(3), day(-5), day(-1)},
		// Someday: old goes to OldSomeday, a fresh one is ignored, and an old
		// someday with a past due is never overdue.
		{"someday-old", "p", domain.IdeaSomeday, "", day(-90), day(-45)},
		{"someday-past-due", "q", domain.IdeaSomeday, date(-20), day(-100), day(-31)},
		{"someday-fresh", "p", domain.IdeaSomeday, "", day(-5), day(-3)},
		// Terminal ideas never appear.
		{"done-old", "p", domain.IdeaDone, date(-9), day(-90), day(-60)},
		{"dropped-old", "p", domain.IdeaDropped, "", day(-90), day(-60)},
	}
	for _, s := range seeds {
		// Three key characters make a unique, ordered id suffix (tie-a < tie-b).
		id := idFor(s.key[:2] + s.key[len(s.key)-1:])
		idea := domain.Idea{
			ID: id, ProjectID: s.project, Title: s.key, Status: s.status,
			Priority: domain.IdeaPriorityNormal, DueDate: s.due, CreatedAt: s.created, UpdatedAt: s.updated,
		}
		if s.status == domain.IdeaDone {
			completed := s.updated
			idea.CompletedAt = &completed
		}
		if _, err := store.AppendIdea(ctx, idea); err != nil {
			t.Fatalf("AppendIdea(%s): %v", s.key, err)
		}
	}

	review, err := a.ReviewIdeas(ctx, app.IdeaReviewOptions{})
	if err != nil {
		t.Fatalf("ReviewIdeas: %v", err)
	}
	titles := func(ideas []domain.Idea) []string {
		out := make([]string, 0, len(ideas))
		for _, idea := range ideas {
			out = append(out, idea.Title)
		}
		return out
	}
	if review.StaleDays != app.DefaultIdeaReviewStaleDays {
		t.Fatalf("StaleDays = %d, want default %d", review.StaleDays, app.DefaultIdeaReviewStaleDays)
	}
	cases := []struct {
		name string
		got  []domain.Idea
		want []string
	}{
		{"overdue", review.Overdue, []string{"over-early", "over-late"}},
		{"stale", review.Stale, []string{"stale-old", "stale-tie-a", "stale-tie-b", "stale-new"}},
		{"undated", review.Undated, []string{"undated-1", "undated-2"}},
		{"old someday", review.OldSomeday, []string{"someday-old", "someday-past-due"}},
	}
	for _, c := range cases {
		if got := titles(c.got); !equalIDs(got, c.want) {
			t.Errorf("%s = %v, want %v", c.name, got, c.want)
		}
	}
	seen := map[string]string{}
	for _, c := range cases {
		for _, idea := range c.got {
			if prev, dup := seen[idea.ID]; dup {
				t.Errorf("%s appears in %s and %s", idea.Title, prev, c.name)
			}
			seen[idea.ID] = c.name
		}
	}

	// A wider stale window moves 15..20 day old ideas out of Stale.
	wide, err := a.ReviewIdeas(ctx, app.IdeaReviewOptions{StaleDays: 365})
	if err != nil {
		t.Fatalf("ReviewIdeas(365): %v", err)
	}
	if len(wide.Stale) != 0 || len(wide.OldSomeday) != 2 {
		t.Errorf("stale_days=365: stale=%v oldSomeday=%v", titles(wide.Stale), titles(wide.OldSomeday))
	}
	// A project filter narrows every section.
	one, err := a.ReviewIdeas(ctx, app.IdeaReviewOptions{ProjectID: "q"})
	if err != nil {
		t.Fatalf("ReviewIdeas(q): %v", err)
	}
	if got := titles(one.Overdue); !equalIDs(got, []string{"over-early"}) || len(one.Stale) != 0 {
		t.Errorf("project q overdue=%v stale=%v", got, titles(one.Stale))
	}

	// Bounds: 1 and 365 are valid; 0 means default; out of range is rejected.
	for _, days := range []int{-1, 366} {
		if _, err := a.ReviewIdeas(ctx, app.IdeaReviewOptions{StaleDays: days}); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("StaleDays=%d err = %v, want validation", days, err)
		}
	}
	if _, err := a.ReviewIdeas(ctx, app.IdeaReviewOptions{StaleDays: 1}); err != nil {
		t.Errorf("StaleDays=1: %v", err)
	}
}

// TestReviewIsReadOnly pins that the review never changes a status.
func TestReviewIsReadOnly(t *testing.T) {
	ctx := context.Background()
	a, store := newIdeaApp(t)
	seedIdeaProject(t, store, domain.Project{ID: "p", Name: "P", Kind: domain.ProjectKindRepository})
	added, err := a.AddIdea(ctx, app.IdeaInput{ProjectID: "p", Title: "Keep me open", DueDate: "2020-01-01"})
	if err != nil {
		t.Fatalf("AddIdea: %v", err)
	}
	review, err := a.ReviewIdeas(ctx, app.IdeaReviewOptions{})
	if err != nil || len(review.Overdue) != 1 {
		t.Fatalf("review = %+v, err %v", review, err)
	}
	got, err := a.GetIdea(ctx, added.Idea.ID)
	if err != nil || got.Status != domain.IdeaOpen || !got.UpdatedAt.Equal(added.Idea.UpdatedAt) {
		t.Fatalf("idea changed by review: %+v err %v", got, err)
	}
}
