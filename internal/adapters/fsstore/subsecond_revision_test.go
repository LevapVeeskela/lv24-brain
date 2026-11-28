package fsstore

import (
	"context"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// subsecondInstant carries fractional seconds, as a bundle line may.
var subsecondInstant = time.Date(2026, 11, 28, 9, 30, 15, 123456789, time.UTC)

// formattedRevision is the revision a client reads from a row: RFC3339 with
// whole seconds.
func formattedRevision(t *testing.T, at time.Time) time.Time {
	t.Helper()
	revision, err := time.Parse(time.RFC3339, at.UTC().Format(time.RFC3339))
	if err != nil {
		t.Fatalf("parse revision: %v", err)
	}
	return revision
}

// A memo appended with fractional seconds stores whole seconds, so a CAS
// update with the formatted revision a client reads succeeds.
func TestAppendMemoTruncatesSubsecondsForCAS(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	memo := seedMemo(t, store, domain.Memo{ID: memoID("subsecond"), Body: "body",
		CreatedAt: subsecondInstant, UpdatedAt: subsecondInstant})

	updated, err := store.MutateMemo(ctx, memo.ID, formattedRevision(t, memo.UpdatedAt), func(m *domain.Memo) error {
		m.Body = "edited"
		return nil
	})
	if err != nil {
		t.Fatalf("MutateMemo with formatted revision: %v", err)
	}
	if updated.Body != "edited" {
		t.Fatalf("body = %q", updated.Body)
	}
	if !memo.CreatedAt.Equal(subsecondInstant.Truncate(time.Second)) {
		t.Fatalf("created_at = %s, want whole seconds", memo.CreatedAt.Format(time.RFC3339Nano))
	}
}

// An idea appended with fractional seconds stores whole seconds, so a CAS
// update with the formatted revision a client reads succeeds.
func TestAppendIdeaTruncatesSubsecondsForCAS(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	project := seedProject(t, store)
	idea := domain.Idea{ID: ideaID("2026-11-28", "subsecond"), ProjectID: project.ID, Title: "Subsecond",
		Status: domain.IdeaOpen, CreatedAt: subsecondInstant, UpdatedAt: subsecondInstant}
	if _, err := store.AppendIdea(ctx, idea); err != nil {
		t.Fatalf("AppendIdea: %v", err)
	}
	stored, err := store.GetIdea(ctx, idea.ID)
	if err != nil {
		t.Fatalf("GetIdea: %v", err)
	}

	updated, err := store.MutateIdea(ctx, idea.ID, formattedRevision(t, stored.UpdatedAt), func(i *domain.Idea) error {
		i.Title = "Edited"
		return nil
	})
	if err != nil {
		t.Fatalf("MutateIdea with formatted revision: %v", err)
	}
	if updated.Title != "Edited" {
		t.Fatalf("title = %q", updated.Title)
	}
	if !stored.CreatedAt.Equal(subsecondInstant.Truncate(time.Second)) {
		t.Fatalf("created_at = %s, want whole seconds", stored.CreatedAt.Format(time.RFC3339Nano))
	}
}
