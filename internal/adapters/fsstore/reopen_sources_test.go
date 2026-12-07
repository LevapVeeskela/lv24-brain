package fsstore

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// ArchivedRecords maps the single-record archive ops of applied manifests of
// the project to their manifest; merge ops, other projects and rolled back
// manifests are left out.
func TestArchivedRecordsListsAppliedArchives(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	applied, err := store.SaveConsolidationManifest(ctx, ports.ConsolidationManifest{
		Version: 1, CreatedAt: testClock, Status: ports.ConsolidationApplied,
		Ops: []ports.ConsolidationOp{
			{Op: "archive-note-a", Kind: "archive", ProjectID: project.ID, RecordKind: ports.RecordNote, IDs: []string{"note-a"}},
			{Op: "archive-note-x", Kind: "archive", ProjectID: "other", RecordKind: ports.RecordNote, IDs: []string{"note-x"}},
			{Op: "merge-note-b", Kind: "merge", ProjectID: project.ID, RecordKind: ports.RecordNote, IDs: []string{"note-b", "note-c"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rolledBack, err := store.SaveConsolidationManifest(ctx, ports.ConsolidationManifest{
		Version: 1, CreatedAt: testClock.Add(1), Status: ports.ConsolidationApplied,
		Ops: []ports.ConsolidationOp{
			{Op: "archive-note-d", Kind: "archive", ProjectID: project.ID, RecordKind: ports.RecordNote, IDs: []string{"note-d"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkConsolidationRolledBack(ctx, rolledBack, testClock); err != nil {
		t.Fatal(err)
	}

	// Act
	archived, err := store.ArchivedRecords(ctx, project.ID)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"note-a": applied}; !reflect.DeepEqual(archived, want) {
		t.Fatalf("archived = %v, want %v", archived, want)
	}
}

// RecordLive reads one record by id: a decision by its file name, a note in
// the daily file of its id date or a neighbouring day, a legacy id by a scan
// of its kind; a trashed or unknown record is not live.
func TestRecordLiveReadsOneRecordByID(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	day := time.Date(2026, 12, 6, 23, 59, 0, 0, time.UTC)
	decisionID := domain.NewRecordID(ports.RecordDecision, day, "keep-cache", "01m95kkag0x214mhjqn1sskrac")
	noteID := domain.NewRecordID(ports.RecordNote, day, "sync-retries", "01m95kkag0tdtcw7n0j40s1rs6")
	decision := editTestDecision(project.ID, decisionID, "Keep cache")
	if _, err := store.AppendDecision(ctx, decision); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendDecision(ctx, editTestDecision(project.ID, "dec-legacy", "Legacy")); err != nil {
		t.Fatal(err)
	}
	// Created just past midnight: the daily file is the day after the id date.
	if _, err := store.AppendNote(ctx, domain.Note{
		ID: noteID, ProjectID: project.ID, Title: "Sync retries", Body: "Sync retries.", CreatedAt: day.Add(2 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	live := func(kind, id string) bool {
		t.Helper()
		got, err := store.RecordLive(ctx, project.ID, kind, id)
		if err != nil {
			t.Fatalf("RecordLive %s %s: %v", kind, id, err)
		}
		return got
	}

	// Act + Assert: live.
	if !live(ports.RecordDecision, decisionID) || !live(ports.RecordNote, noteID) || !live(ports.RecordDecision, "dec-legacy") {
		t.Fatal("a live record was reported not live")
	}
	// Unknown ids and a trashed record are not live.
	unknown := domain.NewRecordID(ports.RecordNote, day, "other", "01m95kkag0qvzd8gs30qnd4ryb")
	if live(ports.RecordNote, unknown) || live(ports.RecordDecision, "dec-missing") {
		t.Fatal("an unknown record was reported live")
	}
	for kind, id := range map[string]string{ports.RecordDecision: decisionID, ports.RecordNote: noteID} {
		if err := store.TrashRecord(ctx, project.ID, kind, id); err != nil {
			t.Fatal(err)
		}
		if live(kind, id) {
			t.Fatalf("trashed %s %s reported live", kind, id)
		}
	}
}

// A manifest that cannot be parsed is an error naming its data-directory
// reference, never skipped.
func TestArchivedRecordsFailsClosedOnABrokenManifest(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	dir := filepath.Join(store.Root(), "backups", "consolidate-broken")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}

	archived, err := store.ArchivedRecords(ctx, project.ID)

	if err == nil || archived != nil || !strings.Contains(err.Error(), "backups/consolidate-broken/manifest.json") ||
		strings.Contains(err.Error(), store.Root()) {
		t.Fatalf("ArchivedRecords = %v, %v; want an error naming the manifest reference only", archived, err)
	}
}
