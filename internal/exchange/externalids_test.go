package exchange

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// TestExportImportKeepsExternalOrigins checks that the identity map list
// travels through an LvEF bundle: the source is plain JSON, so the
// externalIds field survives export and import unchanged.
func TestExportImportKeepsExternalOrigins(t *testing.T) {
	ctx := context.Background()
	src := newTestStore(t, filepath.Join(t.TempDir(), "src"))
	if err := src.PutProject(ctx, domain.Project{ID: "p1", Name: "P one", Kind: domain.ProjectKindApp}); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	source := &domain.SourceRef{
		ExternalID:  "engram:sync-1",
		ExternalIDs: []domain.ExternalOrigin{{System: "chroma", ID: "c-1", FirstSeen: at}, {System: "qdrant", ID: "q-1"}},
	}
	if _, err := src.AppendDecision(ctx, domain.Decision{
		ID: "decision-1", ProjectID: "p1", Title: "Cache plan", Status: domain.DecisionAccepted,
		Context: "one store", Source: source, CreatedAt: at, UpdatedAt: at,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := src.AppendNote(ctx, domain.Note{
		ID: "note-1", ProjectID: "p1", Title: "Note", Body: "body", Source: source, CreatedAt: at, UpdatedAt: at,
	}); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(t.TempDir(), "bundle")
	if _, err := Export(ctx, src, ExportOptions{Out: bundle}); err != nil {
		t.Fatalf("Export: %v", err)
	}

	dst := newTestStore(t, filepath.Join(t.TempDir(), "dst"))
	if _, err := Import(ctx, dst, ImportOptions{From: bundle, CreateProjects: true}); err != nil {
		t.Fatalf("Import: %v", err)
	}

	decisions, err := dst.ListDecisions(ctx, "p1")
	if err != nil || len(decisions) != 1 {
		t.Fatalf("decisions = %+v, %v", decisions, err)
	}
	notes, err := dst.ListNotes(ctx, "p1")
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes = %+v, %v", notes, err)
	}
	for kind, got := range map[string]*domain.SourceRef{"decision": decisions[0].Source, "note": notes[0].Source} {
		if got == nil || !reflect.DeepEqual(got.Origins(), source.Origins()) {
			t.Fatalf("%s origins after import = %+v, want %+v", kind, got, source.Origins())
		}
	}
}
