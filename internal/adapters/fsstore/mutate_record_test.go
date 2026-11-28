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

// TestMutateRecordFileRetriesVanishedFile pins the retry path: a file that
// vanished between the lookup and the lock (a concurrent move or trash) is
// located again and the mutation runs once on the new location.
func TestMutateRecordFileRetriesVanishedFile(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	gone := filepath.Join(dir, "gone.md")
	moved := filepath.Join(dir, "moved.md")
	if err := os.WriteFile(moved, []byte("content"), 0o644); err != nil {
		t.Fatalf("write moved file: %v", err)
	}
	locates, applies := 0, 0
	locate := func() (string, string, error) {
		locates++
		if locates == 1 {
			return "p1", gone, nil
		}
		return "p2", moved, nil
	}
	apply := func(projectID, path string) (string, error) {
		applies++
		return projectID + ":" + filepath.Base(path), nil
	}

	// Act
	got, err := mutateRecordFile(context.Background(), ports.RecordIdea, "id", 3, locate, apply)

	// Assert
	if err != nil {
		t.Fatalf("mutateRecordFile: %v", err)
	}
	if got != "p2:moved.md" || locates != 2 || applies != 1 {
		t.Fatalf("got %q after %d locates and %d applies; want p2:moved.md, 2, 1", got, locates, applies)
	}
}

// TestMutateRecordFileAttemptsExhaustedIsConflict pins the bound: a file that
// keeps vanishing is reported as ErrConflict after the given attempts, and the
// mutation never runs.
func TestMutateRecordFileAttemptsExhaustedIsConflict(t *testing.T) {
	// Arrange
	gone := filepath.Join(t.TempDir(), "gone.md")
	locates, applies := 0, 0
	locate := func() (string, string, error) {
		locates++
		return "p1", gone, nil
	}
	apply := func(string, string) (string, error) {
		applies++
		return "", nil
	}

	// Act
	_, err := mutateRecordFile(context.Background(), ports.RecordIdea, "id", 4, locate, apply)

	// Assert
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	if locates != 4 || applies != 0 {
		t.Fatalf("locates = %d, applies = %d; want 4 and 0", locates, applies)
	}
}

// TestMutateRecordFileRefusesEmptyFile pins the interrupted-write guard: a
// zero-byte file is a typed problem, never parsed, rewritten or deleted.
func TestMutateRecordFileRefusesEmptyFile(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "empty.md")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatalf("write empty file: %v", err)
	}
	applies := 0
	locate := func() (string, string, error) { return "p1", path, nil }
	apply := func(string, string) (string, error) {
		applies++
		return "", nil
	}

	// Act
	_, err := mutateRecordFile(context.Background(), ports.RecordIdea, "id", 3, locate, apply)

	// Assert
	var problem *domain.ProblemError
	if !errors.As(err, &problem) || problem.Reason != interruptedWriteReason || problem.Path != path {
		t.Fatalf("err = %v, want a ProblemError %q for %s", err, interruptedWriteReason, path)
	}
	if applies != 0 {
		t.Fatalf("apply ran %d times on an empty file", applies)
	}
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatalf("empty file was changed or removed: %v", err)
	}
}

// TestMutateIdeaRefusesEmptyAndConflictedFile pins the same refusals through
// MutateIdea: an empty or conflicted idea file is a ProblemError, the mutation
// never runs and the bytes stay as they are.
func TestMutateIdeaRefusesEmptyAndConflictedFile(t *testing.T) {
	for name, content := range map[string]string{
		"empty":      "",
		"conflicted": "<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> other\n",
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			store := newTestStore(t)
			seeded := seedMutateIdea(t, store, name)
			path := filepath.Join(store.Root(), "projects", seeded.ProjectID, "ideas", seeded.ID+".md")
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatalf("overwrite idea: %v", err)
			}
			ran := false

			// Act
			_, err := store.MutateIdea(context.Background(), seeded.ID, time.Time{}, func(idea *domain.Idea) error {
				ran = true
				return nil
			})

			// Assert
			var problem *domain.ProblemError
			if !errors.As(err, &problem) || !strings.HasSuffix(problem.Path, seeded.ID+".md") {
				t.Fatalf("MutateIdea = %v, want a ProblemError for the idea file", err)
			}
			if ran {
				t.Fatalf("the mutation ran on a problem file")
			}
			if got, _ := os.ReadFile(path); string(got) != content {
				t.Fatalf("problem file was rewritten: %q", got)
			}
		})
	}
}

// TestMutateReadBackFailureReturnsWrittenCopy pins the committed-write
// contract: when the written file cannot be read back, MutateIdea and
// MutateMemo return the record as written together with the error, so the app
// can still refresh the index.
func TestMutateReadBackFailureReturnsWrittenCopy(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	idea := seedMutateIdea(t, store, "readback")
	memo := seedMemo(t, store, domain.Memo{ID: memoID("readback"), ProjectID: idea.ProjectID, Body: "old"})
	recordReadBackHook = func(path string) {
		_ = os.WriteFile(path, []byte("<<<<<<< HEAD\n"), 0o644)
	}
	t.Cleanup(func() { recordReadBackHook = nil })

	// Act
	writtenIdea, ideaErr := store.MutateIdea(ctx, idea.ID, time.Time{}, func(stored *domain.Idea) error {
		stored.Title = "Written"
		return nil
	})
	writtenMemo, memoErr := store.MutateMemo(ctx, memo.ID, time.Time{}, func(stored *domain.Memo) error {
		stored.Body = "written"
		return nil
	})

	// Assert
	if ideaErr == nil || !strings.Contains(ideaErr.Error(), "was written but could not be read back") {
		t.Fatalf("MutateIdea error = %v, want the read-back failure", ideaErr)
	}
	if writtenIdea.ID != idea.ID || writtenIdea.Title != "Written" || !writtenIdea.UpdatedAt.After(idea.UpdatedAt) {
		t.Fatalf("MutateIdea returned %+v, want the written copy", writtenIdea)
	}
	if memoErr == nil || !strings.Contains(memoErr.Error(), "was written but could not be read back") {
		t.Fatalf("MutateMemo error = %v, want the read-back failure", memoErr)
	}
	if writtenMemo.ID != memo.ID || writtenMemo.Body != "written" {
		t.Fatalf("MutateMemo returned %+v, want the written copy", writtenMemo)
	}
}
