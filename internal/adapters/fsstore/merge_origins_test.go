package fsstore

import (
	"context"
	"slices"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// originIDs lists the ids of a source's external origins.
func originIDs(source *domain.SourceRef) []string {
	var out []string
	for _, origin := range sourceOrigins(source) {
		out = append(out, origin.ID)
	}
	slices.Sort(out)
	return out
}

// applyMergeOf plans and applies one merge.
func applyMergeOf(t *testing.T, store *Store, projectID, survivor, duplicate string) {
	t.Helper()
	plan, err := store.PlanMerge(context.Background(), ports.MergeRequest{
		ProjectID: projectID, Survivor: survivor, Duplicates: []string{duplicate},
	})
	if err != nil || len(plan.Conflicts) != 0 {
		t.Fatalf("PlanMerge = %+v, %v", plan, err)
	}
	if _, err := store.ApplyMerge(context.Background(), plan); err != nil {
		t.Fatalf("ApplyMerge: %v", err)
	}
}

// Follow-up F1 of spec S8: a merge keeps the union of the external ids on the
// survivor (notes and decisions), the absorbed record keeps its own in the
// trash, and a survivor that related to the duplicate it absorbs stays a
// readable record (the relation would point at itself and is dropped).
func TestMergeKeepsTheUnionOfExternalIDs(t *testing.T) {
	ctx := context.Background()
	t.Run("notes with a relation to the duplicate", func(t *testing.T) {
		// Arrange
		store := newTestStore(t)
		project := seedProject(t, store)
		for _, note := range []domain.Note{
			{ID: "note-copy", ProjectID: project.ID, Title: "Copy", Body: "a duplicate note", CreatedAt: testClock,
				Source: &domain.SourceRef{ConnectionID: "mem", ExternalID: "mem:item-2"}},
			{ID: "note-survivor", ProjectID: project.ID, Title: "Survivor", Body: "the surviving note", CreatedAt: testClock,
				Source: &domain.SourceRef{ConnectionID: "mem", ExternalID: "mem:item-1"},
				Relations: domain.RelationList{{Target: "note-copy", Relation: domain.RelationRelatesTo,
					Status: domain.RelationPending, Reason: "identical normalized text"}}},
		} {
			if _, err := store.AppendNote(ctx, note); err != nil {
				t.Fatalf("AppendNote %s: %v", note.ID, err)
			}
		}

		// Act
		applyMergeOf(t, store, project.ID, "note-survivor", "note-copy")

		// Assert
		notes, err := store.ListNotes(ctx, project.ID)
		if err != nil || len(notes) != 1 || notes[0].ID != "note-survivor" {
			t.Fatalf("live notes = %+v, %v", notes, err)
		}
		if got := originIDs(notes[0].Source); !slices.Equal(got, []string{"mem:item-1", "mem:item-2"}) {
			t.Fatalf("survivor origins = %v", got)
		}
		if len(notes[0].Relations) != 0 {
			t.Fatalf("survivor relations = %+v, want the self relation dropped", notes[0].Relations)
		}
		trashed, err := store.ListTrash(ctx, project.ID)
		if err != nil || len(trashed) != 1 || len(trashed[0].Origins) != 1 || trashed[0].Origins[0].ID != "mem:item-2" {
			t.Fatalf("trash = %+v, %v", trashed, err)
		}
	})
	t.Run("decisions", func(t *testing.T) {
		// Arrange
		store := newTestStore(t)
		project := seedProject(t, store)
		for index, id := range []string{"decision-survivor", "decision-copy"} {
			if _, err := store.AppendDecision(ctx, domain.Decision{
				ID: id, ProjectID: project.ID, Title: "Keep the cache " + id, Status: domain.DecisionAccepted,
				Context: "one store", CreatedAt: testClock,
				Source: &domain.SourceRef{ConnectionID: "mem", ExternalID: "mem:item-" + string(rune('1'+index))},
			}); err != nil {
				t.Fatalf("AppendDecision: %v", err)
			}
		}

		// Act
		applyMergeOf(t, store, project.ID, "decision-survivor", "decision-copy")

		// Assert
		decisions, err := store.ListDecisions(ctx, project.ID)
		if err != nil || len(decisions) != 1 {
			t.Fatalf("decisions = %+v, %v", decisions, err)
		}
		if got := originIDs(decisions[0].Source); !slices.Equal(got, []string{"mem:item-1", "mem:item-2"}) {
			t.Fatalf("survivor origins = %v", got)
		}
		trashed, err := store.ListTrash(ctx, project.ID)
		if err != nil || len(trashed) != 1 || len(trashed[0].Origins) != 1 || trashed[0].Origins[0].ID != "mem:item-2" {
			t.Fatalf("trash = %+v, %v", trashed, err)
		}
	})
}
