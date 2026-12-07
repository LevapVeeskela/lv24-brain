package serverstore

import (
	"context"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The revision trail of a record whose id is re-used (S4 §5): each revision
// is judged by the newest visibility stamp at or before it, so a private
// era stays private after a project record takes over the id. The same
// scenario runs against both stores, and their revision detail keys must
// match operation by operation.

const trailNoteID = "note_trail_reused"

type trailRun struct {
	ownerTrail []httpapi.RevisionRecord
	otherTrail []httpapi.RevisionRecord
}

// runReusedIDTrail: create private, update, share to project, share back to
// private, delete, re-create the same id as project.
func runReusedIDTrail(t *testing.T, store httpapi.Store) trailRun {
	t.Helper()
	base := ports.WithActorID(context.Background(), "u-owner")
	owner := ports.WithRecordReader(base, domain.RecordReader{UserID: "u-owner", OwnPrivate: true})
	other := ports.WithRecordReader(context.Background(), domain.RecordReader{UserID: "u-other", OwnPrivate: true})
	if _, _, err := store.CreateProject(base, domain.Project{ID: "trail", Name: "trail", Kind: domain.ProjectKindApp}); err != nil {
		t.Fatalf("create project: %v", err)
	}
	note := domain.Note{ID: trailNoteID, ProjectID: "trail", Title: "t", Body: "private era"}
	if _, _, err := store.CreateNote(ports.WithWriteVisibility(owner, domain.VisibilityPrivate), note); err != nil {
		t.Fatalf("create private: %v", err)
	}
	if _, _, err := store.UpdateNote(owner, domain.Note{ID: trailNoteID, ProjectID: "trail", Title: "t2", Body: "still private"}, 0); err != nil {
		t.Fatalf("update: %v", err)
	}
	for _, visibility := range []domain.Visibility{domain.VisibilityProject, domain.VisibilityPrivate} {
		if _, err := store.SetRecordVisibility(owner, "note", trailNoteID, visibility, 0); err != nil {
			t.Fatalf("share %s: %v", visibility, err)
		}
	}
	if _, err := store.DeleteNote(owner, trailNoteID, 0); err != nil {
		t.Fatalf("delete: %v", err)
	}
	note.Body = "project era"
	if _, _, err := store.CreateNote(ports.WithWriteVisibility(owner, domain.VisibilityProject), note); err != nil {
		t.Fatalf("re-create: %v", err)
	}
	filter := httpapi.RevisionFilter{EntityKind: "note", EntityID: trailNoteID, Ascending: true}
	var run trailRun
	var err error
	if run.ownerTrail, err = store.ListRevisions(owner, filter); err != nil {
		t.Fatalf("owner trail: %v", err)
	}
	if run.otherTrail, err = store.ListRevisions(other, filter); err != nil {
		t.Fatalf("other trail: %v", err)
	}
	return run
}

func assertReusedIDTrail(t *testing.T, run trailRun) {
	t.Helper()
	if len(run.ownerTrail) != 6 {
		t.Fatalf("owner trail has %d revisions, want 6", len(run.ownerTrail))
	}
	// Visible to the other member: the share to project (judged project)
	// and the re-create. Create, update, share back, delete stay private.
	want := []int64{run.ownerTrail[2].ID, run.ownerTrail[5].ID}
	got := make([]int64, 0, len(run.otherTrail))
	for _, record := range run.otherTrail {
		got = append(got, record.ID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("other member trail = %v, want %v", got, want)
	}
	wantVisibility := []domain.Visibility{"private", "private", "project", "private", "private", "project"}
	for i, record := range run.ownerTrail {
		if record.Visibility != wantVisibility[i] || record.Owner != "u-owner" {
			t.Fatalf("owner trail[%d] judged %q owner %q, want %q", i, record.Visibility, record.Owner, wantVisibility[i])
		}
	}
}

func TestVisibilityReusedIDTrailMemory(t *testing.T) {
	assertReusedIDTrail(t, runReusedIDTrail(t, httpapi.NewMemoryStore()))
}

func TestVisibilityReusedIDTrailPostgres(t *testing.T) {
	assertReusedIDTrail(t, runReusedIDTrail(t, newTestStore(t)))
}

// detailKeys lists the sorted detail keys of every revision.
func detailKeys(records []httpapi.RevisionRecord) []string {
	out := make([]string, 0, len(records))
	for _, record := range records {
		keys := make([]string, 0, len(record.Detail))
		for key := range record.Detail {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		out = append(out, strings.Join(keys, ","))
	}
	return out
}

// TestVisibilityRevisionDetailParity runs the same operations against both
// stores and requires the same detail keys per revision.
func TestVisibilityRevisionDetailParity(t *testing.T) {
	pg := runReusedIDTrail(t, newTestStore(t))
	memory := runReusedIDTrail(t, httpapi.NewMemoryStore())
	got, want := detailKeys(pg.ownerTrail), detailKeys(memory.ownerTrail)
	if !slices.Equal(got, want) {
		t.Fatalf("detail keys differ:\npostgres %v\nmemory   %v", got, want)
	}
	stamped := "created_by,project_id,visibility"
	wantKeys := []string{stamped, "project_id", stamped, stamped, stamped, stamped}
	if !slices.Equal(want, wantKeys) {
		t.Fatalf("detail keys = %v, want %v", want, wantKeys)
	}
}
