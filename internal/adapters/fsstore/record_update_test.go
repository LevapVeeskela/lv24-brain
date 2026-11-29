package fsstore

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func setStoreClock(store *Store, at time.Time) {
	store.now = func() time.Time { return at }
}

func TestUpdateRecordTextKeepsIdentityForEveryKind(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	created := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	review := domain.ReviewSchedule{ReviewAfter: created.Add(30 * 24 * time.Hour)}
	validity := domain.Validity{ValidFrom: created, Confidence: 0.6}
	relations := domain.RelationList{{
		Target: "decision-target", Relation: domain.RelationRelatesTo,
		Status: domain.RelationAccepted, VerdictBy: domain.VerdictByHuman,
	}}
	provenance := domain.Provenance{Origin: domain.OriginImport, Reviewed: false, Trust: domain.TrustStated}

	t.Run("note", func(t *testing.T) {
		original := domain.Note{
			ProjectID: project.ID, ID: "note-edit", Title: "Note", Body: "old text",
			Tags: []string{"a"}, Provenance: provenance, Validity: validity,
			Relations: relations, ReviewSchedule: review, CreatedAt: created,
		}
		if _, err := store.AppendNote(ctx, original); err != nil {
			t.Fatal(err)
		}
		before := onlyNote(t, store, project.ID, original.ID)
		pathBefore := onlyFile(t, filepath.Join(store.Root(), "projects", project.ID, notesDir))

		next := before
		next.Title, next.Body, next.Tags = "Note edited", "new text", []string{"b"}
		setStoreClock(store, testClock.Add(time.Minute))
		if err := store.UpdateRecordText(ctx, ports.RecordTextUpdate{Note: &next, ExpectedUpdatedAt: before.UpdatedAt}); err != nil {
			t.Fatalf("UpdateRecordText: %v", err)
		}
		after := onlyNote(t, store, project.ID, original.ID)
		if after.Title != "Note edited" || after.Body != "new text" || len(after.Tags) != 1 || after.Tags[0] != "b" {
			t.Fatalf("text = %+v", after)
		}
		if after.ID != before.ID || !after.CreatedAt.Equal(before.CreatedAt) ||
			after.Provenance != before.Provenance || after.Provenance.Reviewed ||
			after.Provenance.Origin != domain.OriginImport ||
			after.Validity.Confidence != 0.6 ||
			len(after.Relations) != 1 || !after.ReviewSchedule.ReviewAfter.Equal(review.ReviewAfter) {
			t.Fatalf("metadata changed: %+v", after)
		}
		if pathAfter := onlyFile(t, filepath.Join(store.Root(), "projects", project.ID, notesDir)); pathAfter != pathBefore {
			t.Fatalf("path changed: %q -> %q", pathBefore, pathAfter)
		}
		if !after.UpdatedAt.Equal(testClock.Add(time.Minute)) {
			t.Fatalf("updated_at = %v", after.UpdatedAt)
		}

		stale := before.UpdatedAt
		if err := store.UpdateRecordText(ctx, ports.RecordTextUpdate{Note: &after, ExpectedUpdatedAt: stale}); !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("stale note edit = %v, want ErrConflict", err)
		}
	})

	t.Run("decision", func(t *testing.T) {
		original := editTestDecision(project.ID, "dec-edit", "Decision")
		original.Provenance = provenance
		original.Validity = validity
		original.Relations = relations
		original.ReviewSchedule = review
		if _, err := store.AppendDecision(ctx, original); err != nil {
			t.Fatal(err)
		}
		before := onlyDecision(t, store, project.ID, original.ID)
		pathBefore := onlyFile(t, filepath.Join(store.Root(), "projects", project.ID, decisionsDir))

		next := before
		next.Title, next.Context = "Decision edited", "new context"
		setStoreClock(store, testClock.Add(2*time.Minute))
		if err := store.UpdateRecordText(ctx, ports.RecordTextUpdate{Decision: &next, ExpectedUpdatedAt: before.UpdatedAt}); err != nil {
			t.Fatalf("UpdateRecordText: %v", err)
		}
		after := onlyDecision(t, store, project.ID, original.ID)
		if after.Title != "Decision edited" || after.Context != "new context" || after.Status != domain.DecisionProposed {
			t.Fatalf("text/status = %+v", after)
		}
		if after.ID != before.ID || !after.CreatedAt.Equal(before.CreatedAt) ||
			after.Provenance != before.Provenance || after.Validity.Confidence != 0.6 ||
			len(after.Relations) != 1 || !after.ReviewSchedule.ReviewAfter.Equal(review.ReviewAfter) {
			t.Fatalf("metadata changed: %+v", after)
		}
		if pathAfter := onlyFile(t, filepath.Join(store.Root(), "projects", project.ID, decisionsDir)); pathAfter != pathBefore {
			t.Fatalf("path changed: %q -> %q", pathBefore, pathAfter)
		}
	})

	t.Run("attempt", func(t *testing.T) {
		original := domain.Attempt{
			ProjectID: project.ID, ID: "att-edit", Title: "Attempt",
			Hypothesis: "h", Result: "r", Reason: "why",
			Provenance: provenance, Validity: validity, Relations: relations,
			ReviewSchedule: review, CreatedAt: created,
		}
		if _, err := store.AppendAttempt(ctx, original); err != nil {
			t.Fatal(err)
		}
		before := onlyAttempt(t, store, project.ID, original.ID)
		next := before
		next.Result = "new result"
		setStoreClock(store, testClock.Add(3*time.Minute))
		if err := store.UpdateRecordText(ctx, ports.RecordTextUpdate{Attempt: &next, ExpectedUpdatedAt: before.UpdatedAt}); err != nil {
			t.Fatalf("UpdateRecordText: %v", err)
		}
		after := onlyAttempt(t, store, project.ID, original.ID)
		if after.Result != "new result" || after.Hypothesis != "h" || after.Reason != "why" {
			t.Fatalf("text = %+v", after)
		}
		if after.Provenance != before.Provenance || after.Validity.Confidence != 0.6 || len(after.Relations) != 1 {
			t.Fatalf("metadata changed: %+v", after)
		}
	})

	t.Run("handoff", func(t *testing.T) {
		original := domain.Handoff{
			ProjectID: project.ID, ID: "hand-edit", Summary: "old summary",
			NextAction: "next", GitContext: "main",
			Provenance: provenance, Validity: validity, Relations: relations,
			ReviewSchedule: review, CreatedAt: created,
		}
		if _, err := store.AppendHandoff(ctx, original); err != nil {
			t.Fatal(err)
		}
		before := onlyHandoff(t, store, project.ID, original.ID)
		next := before
		next.Summary = "new summary"
		setStoreClock(store, testClock.Add(4*time.Minute))
		if err := store.UpdateRecordText(ctx, ports.RecordTextUpdate{Handoff: &next, ExpectedUpdatedAt: before.UpdatedAt}); err != nil {
			t.Fatalf("UpdateRecordText: %v", err)
		}
		after := onlyHandoff(t, store, project.ID, original.ID)
		if after.Summary != "new summary" || after.NextAction != "next" || after.GitContext != "main" {
			t.Fatalf("text = %+v", after)
		}
		if after.Provenance != before.Provenance || after.Validity.Confidence != 0.6 || len(after.Relations) != 1 {
			t.Fatalf("metadata changed: %+v", after)
		}
		if !after.UpdatedAt.Equal(testClock.Add(4 * time.Minute)) {
			t.Fatalf("handoff updated_at = %v", after.UpdatedAt)
		}
	})
}

// onlyNote returns one stored note after an edit.
func onlyNote(t *testing.T, store *Store, projectID, id string) domain.Note {
	t.Helper()
	notes, err := store.ListNotes(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, note := range notes {
		if note.ID == id {
			return note
		}
	}
	t.Fatalf("note %q not found in %+v", id, notes)
	return domain.Note{}
}

func onlyDecision(t *testing.T, store *Store, projectID, id string) domain.Decision {
	t.Helper()
	decisions, err := store.ListDecisions(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, decision := range decisions {
		if decision.ID == id {
			return decision
		}
	}
	t.Fatalf("decision %q not found", id)
	return domain.Decision{}
}

func onlyAttempt(t *testing.T, store *Store, projectID, id string) domain.Attempt {
	t.Helper()
	attempts, err := store.ListAttempts(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, attempt := range attempts {
		if attempt.ID == id {
			return attempt
		}
	}
	t.Fatalf("attempt %q not found", id)
	return domain.Attempt{}
}

func onlyHandoff(t *testing.T, store *Store, projectID, id string) domain.Handoff {
	t.Helper()
	handoffs, err := store.ListHandoffs(context.Background(), projectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, handoff := range handoffs {
		if handoff.ID == id {
			return handoff
		}
	}
	t.Fatalf("handoff %q not found", id)
	return domain.Handoff{}
}

// TestUpdateRecordTextPreservesAttribution pins record editing against the
// topic provenance merge. A text edit goes through the same replace path as a
// topic upsert, which takes the last-writer pair from the incoming record; an
// edit that echoes the stored record must therefore leave all four attribution
// fields on disk exactly as they were.
func TestUpdateRecordTextPreservesAttribution(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	created := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	attribution := domain.Provenance{
		Origin: domain.OriginAgent, Reviewed: true, Trust: domain.TrustStated,
		Session: "ses_a", Harness: "opencode", LastSession: "ses_b", LastHarness: "claude",
	}

	t.Run("edit echoes the stored attribution", func(t *testing.T) {
		original := domain.Note{
			ProjectID: project.ID, ID: "note-attributed", Title: "Attributed",
			Body: "first body", Provenance: attribution, CreatedAt: created,
		}
		if _, err := store.AppendNote(ctx, original); err != nil {
			t.Fatal(err)
		}
		before := onlyNote(t, store, project.ID, original.ID)
		if before.Provenance != attribution {
			t.Fatalf("stored provenance = %+v, want %+v", before.Provenance, attribution)
		}

		next := before
		next.Body = "second body"
		setStoreClock(store, testClock.Add(time.Minute))
		if err := store.UpdateRecordText(ctx, ports.RecordTextUpdate{Note: &next, ExpectedUpdatedAt: before.UpdatedAt}); err != nil {
			t.Fatalf("UpdateRecordText: %v", err)
		}
		after := onlyNote(t, store, project.ID, original.ID)
		if after.Body != "second body" {
			t.Fatalf("body = %q, want the edited text", after.Body)
		}
		if after.Session != "ses_a" || after.Harness != "opencode" {
			t.Fatalf("creator pair = %q/%q, want ses_a/opencode", after.Session, after.Harness)
		}
		if after.LastSession != "ses_b" || after.LastHarness != "claude" {
			t.Fatalf("last writer = %q/%q, want ses_b/claude", after.LastSession, after.LastHarness)
		}
		if after.Origin != domain.OriginAgent || !after.Reviewed || after.Trust != domain.TrustStated {
			t.Fatalf("origin/review/trust = %+v", after.Provenance)
		}
	})

	// A zero provenance means a human write (domain.Provenance documents the
	// zero value as human/reviewed/verified), so an edit that carries no writer
	// attribution must keep the stored creator pair, origin, review state and
	// trust and record only that the body is no longer the agent's.
	t.Run("zero-provenance edit keeps the creator pair", func(t *testing.T) {
		original := domain.Note{
			ProjectID: project.ID, ID: "note-human-edit", Title: "Human edit",
			Body: "agent body", Provenance: attribution, CreatedAt: created,
		}
		if _, err := store.AppendNote(ctx, original); err != nil {
			t.Fatal(err)
		}
		before := onlyNote(t, store, project.ID, original.ID)

		next := domain.Note{
			ProjectID: project.ID, ID: original.ID, Title: "Human edit", Body: "human body",
		}
		setStoreClock(store, testClock.Add(2*time.Minute))
		if err := store.UpdateRecordText(ctx, ports.RecordTextUpdate{Note: &next, ExpectedUpdatedAt: before.UpdatedAt}); err != nil {
			t.Fatalf("UpdateRecordText: %v", err)
		}
		after := onlyNote(t, store, project.ID, original.ID)
		if after.Body != "human body" {
			t.Fatalf("body = %q, want the edited text", after.Body)
		}
		if after.Session != "ses_a" || after.Harness != "opencode" {
			t.Fatalf("creator pair = %q/%q, want ses_a/opencode", after.Session, after.Harness)
		}
		if after.Origin != domain.OriginAgent || !after.Reviewed || after.Trust != domain.TrustStated {
			t.Fatalf("origin/review/trust = %+v", after.Provenance)
		}
		if after.LastSession != "" || after.LastHarness != "" {
			t.Fatalf("last writer = %q/%q, want the human edit cleared", after.LastSession, after.LastHarness)
		}
	})
}

func TestUpdateRecordTextRejectsAmbiguousUpdate(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	if err := store.UpdateRecordText(ctx, ports.RecordTextUpdate{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("empty update = %v, want validation", err)
	}
	note := domain.Note{ProjectID: "p", ID: "n", Title: "t", Body: "b"}
	decision := domain.Decision{ProjectID: "p", ID: "d", Title: "t"}
	if err := store.UpdateRecordText(ctx, ports.RecordTextUpdate{Note: &note, Decision: &decision}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("two records = %v, want validation", err)
	}
}
