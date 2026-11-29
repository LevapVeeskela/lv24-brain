package fsstore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

// TestHandWrittenSubsecondFilesReadAsWholeSeconds pins the read-side
// normalization: an existing idea or memo file whose updated_at carries a
// fraction (hand-written, or written before the write-side truncation) reads
// as whole seconds, so a CAS update with the RFC3339 token a client sees
// succeeds instead of failing forever.
func TestHandWrittenSubsecondFilesReadAsWholeSeconds(t *testing.T) {
	// Arrange
	ctx := context.Background()
	store := newTestStore(t)
	idea := seedMutateIdea(t, store, "handwritten")
	memo := seedMemo(t, store, domain.Memo{ID: memoID("handwritten"), ProjectID: idea.ProjectID, Body: "body"})
	fraction := "updated_at: " + subsecondInstant.Format(time.RFC3339Nano)
	for _, path := range []string{
		filepath.Join(store.Root(), "projects", idea.ProjectID, "ideas", idea.ID+".md"),
		memoPath(store, memo.ProjectID, memo.ID),
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		lines := strings.Split(string(raw), "\n")
		replaced := false
		for index, line := range lines {
			if strings.HasPrefix(line, "updated_at: ") {
				lines[index], replaced = fraction, true
			}
		}
		if !replaced {
			t.Fatalf("no updated_at line in %s", path)
		}
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	token := formattedRevision(t, subsecondInstant)

	// Act
	readIdea, ideaErr := store.GetIdea(ctx, idea.ID)
	readMemo, memoErr := store.GetMemo(ctx, memo.ID)
	_, mutateIdeaErr := store.MutateIdea(ctx, idea.ID, token, func(stored *domain.Idea) error {
		stored.Title = "Edited"
		return nil
	})
	_, mutateMemoErr := store.MutateMemo(ctx, memo.ID, token, func(stored *domain.Memo) error {
		stored.Body = "edited"
		return nil
	})

	// Assert
	if ideaErr != nil || !readIdea.UpdatedAt.Equal(token) {
		t.Fatalf("GetIdea updated_at = %s, %v; want %s", readIdea.UpdatedAt.Format(time.RFC3339Nano), ideaErr, token)
	}
	if memoErr != nil || !readMemo.UpdatedAt.Equal(token) {
		t.Fatalf("GetMemo updated_at = %s, %v; want %s", readMemo.UpdatedAt.Format(time.RFC3339Nano), memoErr, token)
	}
	if mutateIdeaErr != nil || mutateMemoErr != nil {
		t.Fatalf("CAS with the RFC3339 token: idea %v, memo %v", mutateIdeaErr, mutateMemoErr)
	}
}
