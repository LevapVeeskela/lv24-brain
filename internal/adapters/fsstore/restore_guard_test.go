package fsstore

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// restoreGuardKind drives the restore guards for one record kind.
type restoreGuardKind struct {
	dir     string
	seed    func(t *testing.T, store *Store, projectID string) string
	trash   func(store *Store, projectID, id string) error
	restore func(store *Store, projectID, id string) error
}

func restoreGuardKinds() map[string]restoreGuardKind {
	ctx := context.Background()
	return map[string]restoreGuardKind{
		"idea": {
			dir: ideasDir,
			seed: func(t *testing.T, store *Store, projectID string) string {
				idea := seedMutateIdea(t, store, "restore-guard")
				if idea.ProjectID != projectID {
					t.Fatalf("seeded idea in %s, want %s", idea.ProjectID, projectID)
				}
				return idea.ID
			},
			trash:   func(store *Store, projectID, id string) error { return store.TrashIdea(ctx, projectID, id) },
			restore: func(store *Store, projectID, id string) error { return store.RestoreIdea(ctx, projectID, id) },
		},
		"memo": {
			dir: memosDir,
			seed: func(t *testing.T, store *Store, projectID string) string {
				seedProject(t, store)
				return seedMemo(t, store, domain.Memo{ID: memoID("restore-guard"), ProjectID: projectID, Body: "keep"}).ID
			},
			trash:   func(store *Store, projectID, id string) error { return store.TrashMemo(ctx, projectID, id) },
			restore: func(store *Store, projectID, id string) error { return store.RestoreMemo(ctx, projectID, id) },
		},
	}
}

// trashedRecordPath is the trash file of id in projectID.
func trashedRecordPath(store *Store, projectID, dir, id string) string {
	return filepath.Join(store.Root(), "projects", projectID, trashDir, dir, id+".md")
}

// TestRestoreRefusesIDLiveInAnotherProject pins the cross-project guard: a
// trashed record whose id is live in another project is never restored,
// because both copies would then be live. The trash copy stays untouched.
func TestRestoreRefusesIDLiveInAnotherProject(t *testing.T) {
	for name, kind := range restoreGuardKinds() {
		t.Run(name, func(t *testing.T) {
			// Arrange
			store := newTestStore(t)
			project := seedProject(t, store)
			id := kind.seed(t, store, project.ID)
			livePath := filepath.Join(store.Root(), "projects", project.ID, kind.dir, id+".md")
			raw, err := os.ReadFile(livePath)
			if err != nil {
				t.Fatalf("read live file: %v", err)
			}
			if err := kind.trash(store, project.ID, id); err != nil {
				t.Fatalf("trash: %v", err)
			}
			if err := store.PutProject(context.Background(), domain.Project{ID: "other", Name: "Other", Kind: domain.ProjectKindOther}); err != nil {
				t.Fatalf("PutProject: %v", err)
			}
			otherPath := filepath.Join(store.Root(), "projects", "other", kind.dir, id+".md")
			if err := os.MkdirAll(filepath.Dir(otherPath), 0o755); err != nil {
				t.Fatalf("create other dir: %v", err)
			}
			copied := strings.Replace(string(raw), "project_id: "+project.ID, "project_id: other", 1)
			if err := os.WriteFile(otherPath, []byte(copied), 0o644); err != nil {
				t.Fatalf("write other copy: %v", err)
			}

			// Act
			err = kind.restore(store, project.ID, id)

			// Assert
			var problem *domain.ProblemError
			if !errors.As(err, &problem) || !strings.Contains(problem.Reason, "live in project other") {
				t.Fatalf("restore = %v, want a ProblemError naming project other", err)
			}
			if _, statErr := os.Stat(livePath); !os.IsNotExist(statErr) {
				t.Fatalf("the record was restored next to the other live copy: %v", statErr)
			}
			if got, _ := os.ReadFile(trashedRecordPath(store, project.ID, kind.dir, id)); !bytes.Equal(got, raw) {
				t.Fatalf("the trash copy changed")
			}
		})
	}
}

// TestRestoreRefusesInvalidTrashedContent pins the content guard: a trashed
// file that is not a valid record (here git conflict markers) is a problem,
// never published back as a live record.
func TestRestoreRefusesInvalidTrashedContent(t *testing.T) {
	for name, kind := range restoreGuardKinds() {
		t.Run(name, func(t *testing.T) {
			// Arrange
			store := newTestStore(t)
			project := seedProject(t, store)
			id := kind.seed(t, store, project.ID)
			if err := kind.trash(store, project.ID, id); err != nil {
				t.Fatalf("trash: %v", err)
			}
			trashPath := trashedRecordPath(store, project.ID, kind.dir, id)
			conflicted := []byte("<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> other\n")
			if err := os.WriteFile(trashPath, conflicted, 0o644); err != nil {
				t.Fatalf("corrupt trash copy: %v", err)
			}

			// Act
			err := kind.restore(store, project.ID, id)

			// Assert
			var problem *domain.ProblemError
			if !errors.As(err, &problem) || problem.Reason != "git conflict markers" {
				t.Fatalf("restore = %v, want a git-conflict ProblemError", err)
			}
			livePath := filepath.Join(store.Root(), "projects", project.ID, kind.dir, id+".md")
			if _, statErr := os.Stat(livePath); !os.IsNotExist(statErr) {
				t.Fatalf("an invalid trash copy was restored: %v", statErr)
			}
			if got, _ := os.ReadFile(trashPath); !bytes.Equal(got, conflicted) {
				t.Fatalf("the trash copy changed")
			}
		})
	}
}
