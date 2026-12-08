package domain

import (
	"errors"
	"strings"
	"testing"
)

// A dismissal reason is valid only on a dismissed proposal and is bounded;
// it does not change the payload hash.
func TestProposalDismissReasonRules(t *testing.T) {
	// Arrange
	dismissed := validProposal()
	dismissed.Status = ProposalDismissed
	dismissed.DismissReason = "duplicate of note note-2026-12-06-x"
	pending := validProposal()
	pending.DismissReason = "duplicate of note note-2026-12-06-x"
	long := dismissed
	long.DismissReason = strings.Repeat("x", MaxProposalDismissReasonBytes+1)

	// Act
	okErr, pendingErr, longErr := dismissed.Validate(), pending.Validate(), long.Validate()

	// Assert
	if okErr != nil {
		t.Fatalf("dismissed with reason: %v", okErr)
	}
	for name, err := range map[string]error{"pending": pendingErr, "too long": longErr} {
		if !errors.Is(err, ErrValidation) || !strings.Contains(err.Error(), "dismissReason") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if dismissed.ComputePayloadHash() != validProposal().ComputePayloadHash() {
		t.Fatal("the dismissal reason changed the payload hash")
	}
}
