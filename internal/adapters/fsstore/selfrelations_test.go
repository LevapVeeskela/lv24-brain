package fsstore

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// damageSelfRelations writes a note and a decision whose stored relation
// lists name the record itself, as a merge of engine 0.32 left them: each is
// written with a relation to a placeholder id, then the placeholder is
// replaced in the file. It returns the decision id.
func damageSelfRelations(t *testing.T, store *Store, projectID string) string {
	t.Helper()
	ctx := context.Background()
	for _, note := range []domain.Note{
		{ID: "note-b", ProjectID: projectID, Title: "B", Body: "the other note", CreatedAt: testClock},
		{ID: "note-a", ProjectID: projectID, Title: "A", Body: "the damaged note", CreatedAt: testClock,
			Relations: domain.RelationList{
				{Target: "note-b", Relation: domain.RelationRelatesTo},
				{Target: "note-placeholder", Relation: domain.RelationRelatesTo},
			}},
	} {
		if _, err := store.AppendNote(ctx, note); err != nil {
			t.Fatalf("AppendNote %s: %v", note.ID, err)
		}
	}
	if _, err := store.AppendDecision(ctx, domain.Decision{ProjectID: projectID, Title: "D", Status: domain.DecisionAccepted,
		Context: "c", CreatedAt: testClock,
		Relations: domain.RelationList{{Target: "decision-placeholder", Relation: domain.RelationRelatesTo}}}); err != nil {
		t.Fatalf("AppendDecision: %v", err)
	}
	decisions, err := store.ListDecisions(ctx, projectID)
	if err != nil || len(decisions) != 1 {
		t.Fatalf("decisions = %+v, %v", decisions, err)
	}
	decisionID := decisions[0].ID
	replaceInFiles(t, store.root, "note-placeholder", "note-a")
	replaceInFiles(t, store.root, "decision-placeholder", decisionID)
	return decisionID
}

func replaceInFiles(t *testing.T, root, old, replacement string) {
	t.Helper()
	replaced := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".md" {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(data), old) {
			return err
		}
		replaced++
		return os.WriteFile(path, []byte(strings.ReplaceAll(string(data), old, replacement)), 0o600)
	})
	if err != nil || replaced != 1 {
		t.Fatalf("replace %s: %d files, %v", old, replaced, err)
	}
}

// A relation from a record to itself (left by an older merge) is ignored on
// read: the record, the rest of its relations and the rest of its file stay
// visible. The scan finds exactly the damaged records, and rewriting their
// relation list with what the read returns removes the damage and nothing
// else; a second scan finds nothing.
func TestSelfRelationsAreIgnoredOnReadAndFound(t *testing.T) {
	// Arrange
	ctx := context.Background()
	store := newTestStore(t)
	project := seedProject(t, store)
	decisionID := damageSelfRelations(t, store, project.ID)

	// Act
	notes, notesErr := store.ListNotes(ctx, project.ID)
	decisions, decisionsErr := store.ListDecisions(ctx, project.ID)
	found, scanErr := store.SelfRelations(ctx, project.ID)

	// Assert
	if notesErr != nil || len(notes) != 2 || decisionsErr != nil || len(decisions) != 1 {
		t.Fatalf("notes = %d %v, decisions = %d %v", len(notes), notesErr, len(decisions), decisionsErr)
	}
	for _, note := range notes {
		if note.ID == "note-a" && (len(note.Relations) != 1 || note.Relations[0].Target != "note-b") {
			t.Fatalf("note-a relations = %+v", note.Relations)
		}
	}
	if len(decisions[0].Relations) != 0 {
		t.Fatalf("decision relations = %+v", decisions[0].Relations)
	}
	want := map[ports.SelfRelationRef]bool{{Kind: ports.RecordNote, ID: "note-a"}: true, {Kind: ports.RecordDecision, ID: decisionID}: true}
	if scanErr != nil || len(found) != 2 || !want[found[0]] || !want[found[1]] {
		t.Fatalf("found = %+v, %v", found, scanErr)
	}

	// Act: the repair doctor performs.
	for _, note := range notes {
		if note.ID == "note-a" {
			if changed, err := store.SetRecordRelations(ctx, project.ID, ports.RecordNote, "note-a", note.Relations); err != nil || !changed {
				t.Fatalf("repair note: %v %v", changed, err)
			}
		}
	}
	if changed, err := store.SetRecordRelations(ctx, project.ID, ports.RecordDecision, decisionID, nil); err != nil || !changed {
		t.Fatalf("repair decision: %v %v", changed, err)
	}
	after, err := store.SelfRelations(ctx, project.ID)

	// Assert
	if err != nil || len(after) != 0 {
		t.Fatalf("after = %+v, %v", after, err)
	}
	repaired, err := store.ListNotes(ctx, project.ID)
	if err != nil || len(repaired) != 2 {
		t.Fatalf("repaired notes = %+v, %v", repaired, err)
	}
	for _, note := range repaired {
		if note.ID == "note-a" && (len(note.Relations) != 1 || note.Relations[0].Target != "note-b") {
			t.Fatalf("repaired note-a relations = %+v", note.Relations)
		}
	}
}
