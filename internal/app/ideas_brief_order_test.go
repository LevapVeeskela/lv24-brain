package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// TestBriefTieBreakCreatedAtThenID pins a stable brief order for ideas with the
// same due: the oldest created first, then the id. updated_at (which a bulk
// import or a sync makes arbitrary) no longer decides the order.
func TestBriefTieBreakCreatedAtThenID(t *testing.T) {
	ctx := context.Background()
	a, store := newIdeaApp(t)
	seedIdeaProject(t, store, domain.Project{ID: "p", Name: "P", Kind: domain.ProjectKindRepository})
	day := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	at := func(hour int) time.Time { return day.Add(time.Duration(hour) * time.Hour) }
	const ulid = "01jcs6abcdefghjkmnpqrstvwx"
	newer := domain.NewRecordID(ports.RecordIdea, day, "bb", ulid)   // created 10:00, updated 12:00
	sibling := domain.NewRecordID(ports.RecordIdea, day, "aa", ulid) // created 10:00, updated 11:00
	oldest := domain.NewRecordID(ports.RecordIdea, day, "cc", ulid)  // created 09:00, updated 10:00
	for _, idea := range []domain.Idea{
		{ID: newer, Title: "Newer", CreatedAt: at(10), UpdatedAt: at(12)},
		{ID: sibling, Title: "Sibling", CreatedAt: at(10), UpdatedAt: at(11)},
		{ID: oldest, Title: "Oldest", CreatedAt: at(9), UpdatedAt: at(10)},
	} {
		idea.ProjectID = "p"
		idea.Status = domain.IdeaOpen
		idea.Priority = domain.IdeaPriorityNormal
		idea.DueDate = "2030-01-01"
		if _, err := store.AppendIdea(ctx, idea); err != nil {
			t.Fatalf("AppendIdea(%s): %v", idea.Title, err)
		}
	}

	brief, err := a.IdeaBrief(ctx, app.IdeaBriefOptions{ProjectID: "p", Max: 3})
	if err != nil {
		t.Fatalf("IdeaBrief: %v", err)
	}

	want := []string{oldest, sibling, newer}
	if len(brief.Ideas) != len(want) {
		t.Fatalf("brief ideas = %+v", brief.Ideas)
	}
	for i, id := range want {
		if brief.Ideas[i].ID != id {
			got := []string{brief.Ideas[0].ID, brief.Ideas[1].ID, brief.Ideas[2].ID}
			t.Fatalf("brief order = %v, want %v", got, want)
		}
	}
}
