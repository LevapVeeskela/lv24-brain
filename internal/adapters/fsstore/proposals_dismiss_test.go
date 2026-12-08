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

// DismissProposal stores the reason on a pending proposal, returns an
// already dismissed one unchanged without a write, and refuses a promoted one.
func TestDismissProposalStoresTheReasonOnce(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	proposal := testProposal(project.ID)
	if _, err := store.Put(ctx, proposal); err != nil {
		t.Fatalf("Put: %v", err)
	}
	promoted := testProposal(project.ID)
	promoted.ExternalID = "other-item"
	promoted.ID = ""
	stored, err := store.Put(ctx, promoted)
	if err != nil {
		t.Fatalf("Put promoted: %v", err)
	}
	if _, err := store.SetStatus(ctx, project.ID, stored.ID, domain.ProposalPromoted, "decision-2026-11-09-x"); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	later := testClock.Add(time.Hour)
	store.now = func() time.Time { return later }

	// Act
	dismissed, err := store.DismissProposal(ctx, project.ID, proposal.ID, " duplicate of note note-2026-11-09-x ")
	store.now = func() time.Time { return later.Add(time.Hour) }
	again, againErr := store.DismissProposal(ctx, project.ID, proposal.ID, "another reason")
	_, promotedErr := store.DismissProposal(ctx, project.ID, stored.ID, "duplicate")

	// Assert
	if err != nil || dismissed.Status != domain.ProposalDismissed || dismissed.DismissReason != "duplicate of note note-2026-11-09-x" {
		t.Fatalf("dismissed = %+v, %v", dismissed, err)
	}
	if againErr != nil || again.DismissReason != dismissed.DismissReason || !again.UpdatedAt.Equal(later) {
		t.Fatalf("again = %+v, %v; want unchanged", again, againErr)
	}
	if !errors.Is(promotedErr, domain.ErrConflict) {
		t.Fatalf("promoted: %v", promotedErr)
	}
	reread, err := store.Get(ctx, project.ID, proposal.ID)
	if err != nil || reread.DismissReason != dismissed.DismissReason || reread.Status != domain.ProposalDismissed {
		t.Fatalf("reread = %+v, %v", reread, err)
	}
	raw, err := os.ReadFile(proposalTestPath(store, project.ID, proposal.ID))
	if err != nil || !strings.Contains(string(raw), "dismiss_reason:") {
		t.Fatalf("file lacks dismiss_reason: %s, %v", raw, err)
	}
}
