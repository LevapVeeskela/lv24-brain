package fsstore

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// A promoted proposal reopens to an ordinary pending proposal: no promoted
// record id, no promoted_at in the file, a fresh updated_at and the same
// created_at. Repeating it writes nothing; SetStatus still freezes promoted
// and dismissed for everyone else.
func TestProposalReopenStateTransitions(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	proposal := testProposal(project.ID)
	if _, err := store.Put(ctx, proposal); err != nil {
		t.Fatalf("Put: %v", err)
	}
	const recordID = "decision-2026-11-09-retry-budget"
	if _, err := store.SetStatus(ctx, project.ID, proposal.ID, domain.ProposalPromoted, recordID); err != nil {
		t.Fatalf("SetStatus promoted: %v", err)
	}
	later := testClock.Add(2 * time.Hour)
	store.now = func() time.Time { return later }

	// Act
	reopened, err := store.ReopenProposal(ctx, project.ID, proposal.ID, recordID)

	// Assert
	if err != nil {
		t.Fatalf("ReopenProposal: %v", err)
	}
	if reopened.Status != domain.ProposalPending || reopened.PromotedRecordID != "" || !reopened.PromotedAt.IsZero() {
		t.Fatalf("reopened = %+v, want pending without promoted fields", reopened)
	}
	if !reopened.CreatedAt.Equal(proposal.CreatedAt) || !reopened.UpdatedAt.Equal(later) {
		t.Fatalf("times = created %v updated %v", reopened.CreatedAt, reopened.UpdatedAt)
	}
	stored, err := store.Get(ctx, project.ID, proposal.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if stored.Status != domain.ProposalPending || stored.PromotedRecordID != "" || stored.PayloadHash != proposal.PayloadHash {
		t.Fatalf("stored = %+v", stored)
	}
	raw, err := os.ReadFile(proposalTestPath(store, project.ID, proposal.ID))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"promoted_record_id:", "promoted_at:", "snooze_until:"} {
		if strings.Contains(string(raw), field) {
			t.Fatalf("reopened file still carries %s:\n%s", field, raw)
		}
	}
	if !strings.Contains(string(raw), `status: "pending"`) {
		t.Fatalf("reopened file is not pending:\n%s", raw)
	}

	// Pending again: idempotent, no write.
	store.now = func() time.Time { return later.Add(time.Hour) }
	again, err := store.ReopenProposal(ctx, project.ID, proposal.ID, recordID)
	if err != nil || !again.UpdatedAt.Equal(later) {
		t.Fatalf("second reopen = %+v, %v; want unchanged", again, err)
	}

	// The proposal promotes again to a new record through SetStatus.
	promoted, err := store.SetStatus(ctx, project.ID, proposal.ID, domain.ProposalPromoted, "decision-new")
	if err != nil || promoted.PromotedRecordID != "decision-new" {
		t.Fatalf("promote again = %+v, %v", promoted, err)
	}
}

func TestProposalReopenRefusals(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	proposal := testProposal(project.ID)
	if _, err := store.Put(ctx, proposal); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if _, err := store.SetStatus(ctx, project.ID, proposal.ID, domain.ProposalPromoted, "decision-one"); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}

	// A record id that is not the stored one is a conflict and writes nothing.
	if _, err := store.ReopenProposal(ctx, project.ID, proposal.ID, "decision-other"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("mismatched record id error = %v, want ErrConflict", err)
	}
	if kept, _ := store.Get(ctx, project.ID, proposal.ID); kept.Status != domain.ProposalPromoted {
		t.Fatalf("status after refused reopen = %q", kept.Status)
	}
	// Terminal statuses stay frozen through SetStatus.
	if _, err := store.SetStatus(ctx, project.ID, proposal.ID, domain.ProposalPending, ""); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("SetStatus promoted -> pending error = %v, want ErrConflict", err)
	}

	// A dismissed proposal is not reopened.
	other := testProposal(project.ID)
	other.ExternalID = "acme/widgets#issue-8"
	other.ID = domain.ProposalID(other.ProjectID, other.ConnectionID, other.ExternalID)
	other.PayloadHash = other.ComputePayloadHash()
	if _, err := store.Put(ctx, other); err != nil {
		t.Fatalf("Put other: %v", err)
	}
	if _, err := store.SetStatus(ctx, project.ID, other.ID, domain.ProposalDismissed, ""); err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	if _, err := store.ReopenProposal(ctx, project.ID, other.ID, ""); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("dismissed reopen error = %v, want ErrConflict", err)
	}
	if _, err := store.SetStatus(ctx, project.ID, other.ID, domain.ProposalPending, ""); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("SetStatus dismissed -> pending error = %v, want ErrConflict", err)
	}

	// Unknown proposal.
	missing := domain.ProposalID(project.ID, "gh-acme", "acme/widgets#issue-9")
	if _, err := store.ReopenProposal(ctx, project.ID, missing, "x"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing reopen error = %v, want ErrNotFound", err)
	}
}
