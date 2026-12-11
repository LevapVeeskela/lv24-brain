package fsstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The server stores write proposals through the domain plans
// (domain.PlanProposal*); the file store keeps its own implementation. This
// parity test runs both over one table of state changes and compares every
// answer: the error class and the resulting status, promoted record, snooze
// and dismiss reason.

type proposalParityStep struct {
	name string
	fs   func(ctx context.Context, s *Store, projectID, id string) (domain.Proposal, error)
	plan func(now time.Time, projectID string) domain.ProposalPlan
}

func parityStatus(status domain.ProposalStatus, recordID string) proposalParityStep {
	return proposalParityStep{
		name: "status " + string(status) + " " + recordID,
		fs: func(ctx context.Context, s *Store, projectID, id string) (domain.Proposal, error) {
			return s.SetStatus(ctx, projectID, id, status, recordID)
		},
		plan: func(now time.Time, _ string) domain.ProposalPlan {
			return domain.PlanProposalStatus(status, recordID, now)
		},
	}
}

func parityDismiss(reason string) proposalParityStep {
	return proposalParityStep{
		name: "dismiss",
		fs: func(ctx context.Context, s *Store, projectID, id string) (domain.Proposal, error) {
			return s.DismissProposal(ctx, projectID, id, reason)
		},
		plan: func(now time.Time, _ string) domain.ProposalPlan { return domain.PlanProposalDismiss(reason, now) },
	}
}

func parityReopen(recordID string) proposalParityStep {
	return proposalParityStep{
		name: "reopen " + recordID,
		fs: func(ctx context.Context, s *Store, projectID, id string) (domain.Proposal, error) {
			return s.ReopenProposal(ctx, projectID, id, recordID)
		},
		plan: func(now time.Time, _ string) domain.ProposalPlan { return domain.PlanProposalReopen(recordID, now) },
	}
}

func paritySnooze(until time.Time) proposalParityStep {
	return proposalParityStep{
		name: "snooze " + until.Format(time.RFC3339),
		fs: func(ctx context.Context, s *Store, projectID, id string) (domain.Proposal, error) {
			return s.SetSnooze(ctx, projectID, id, until)
		},
		plan: func(now time.Time, _ string) domain.ProposalPlan { return domain.PlanProposalSnooze(until, now) },
	}
}

// parityPut stores testProposal with change applied (title, body), the way
// a digest refreshes a proposal.
func parityPut(name string, change func(*domain.Proposal)) proposalParityStep {
	build := func(projectID string) domain.Proposal {
		proposal := testProposal(projectID)
		change(&proposal)
		proposal.PayloadHash = proposal.ComputePayloadHash()
		return proposal
	}
	return proposalParityStep{
		name: "put " + name,
		fs: func(ctx context.Context, s *Store, projectID, _ string) (domain.Proposal, error) {
			return s.Put(ctx, build(projectID))
		},
		plan: func(now time.Time, projectID string) domain.ProposalPlan {
			return domain.PlanProposalPut(build(projectID), now)
		},
	}
}

func parityErrorClass(err error) string {
	var validation *domain.ValidationError
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, domain.ErrConflict):
		return "conflict"
	case errors.Is(err, domain.ErrNotFound):
		return "not found"
	case errors.As(err, &validation):
		return "validation"
	default:
		return "other: " + err.Error()
	}
}

func TestProposalPlansMatchTheFileStore(t *testing.T) {
	const recordA, recordB = "note-2026-11-05-parity-a", "note-2026-11-05-parity-b"
	snooze := testClock.Add(72 * time.Hour)
	cases := map[string][]proposalParityStep{
		"promote, repeat, repair, dismiss, reopen": {
			parityStatus(domain.ProposalPromoted, recordA), parityStatus(domain.ProposalPromoted, recordA),
			parityStatus(domain.ProposalPromoted, recordB), parityDismiss("late"), parityStatus(domain.ProposalDismissed, ""),
			parityReopen(recordA), parityReopen(recordB), parityStatus(domain.ProposalPending, ""),
		},
		"promote without a record": {parityStatus(domain.ProposalPromoted, "")},
		"dismiss twice, then promote and reopen": {
			parityDismiss("noise"), parityDismiss("again"), parityStatus(domain.ProposalPromoted, recordA),
			parityReopen(recordA), paritySnooze(snooze),
		},
		"snooze, clear, stale, snooze a terminal one": {
			paritySnooze(snooze), paritySnooze(snooze), paritySnooze(time.Time{}), parityStatus(domain.ProposalStale, ""),
			parityReopen(recordA), parityStatus(domain.ProposalPromoted, recordA), paritySnooze(snooze),
		},
		"put unchanged, changed, then on a promoted proposal": {
			parityPut("same", func(*domain.Proposal) {}), parityPut("new title", func(p *domain.Proposal) { p.Title = "A refreshed title" }),
			paritySnooze(snooze), parityPut("new body", func(p *domain.Proposal) { p.Body = "A refreshed body." }),
			parityStatus(domain.ProposalPromoted, recordA), parityPut("after promotion", func(p *domain.Proposal) { p.Title = "Too late" }),
		},
		"stale back to pending": {parityStatus(domain.ProposalStale, ""), parityStatus(domain.ProposalPending, ""), parityReopen("")},
	}
	for name, steps := range cases {
		t.Run(name, func(t *testing.T) {
			// Arrange
			store := newTestStore(t)
			ctx := context.Background()
			project := seedProject(t, store)
			stored, err := store.Put(ctx, testProposal(project.ID))
			if err != nil {
				t.Fatalf("Put: %v", err)
			}
			current := stored
			for i, step := range steps {
				now := testClock.Add(time.Duration(i+1) * time.Hour)
				store.now = func() time.Time { return now }
				// Act
				fsGot, fsErr := step.fs(ctx, store, project.ID, stored.ID)
				planGot, write, planErr := step.plan(now, project.ID)(&current)
				// Assert
				if parityErrorClass(fsErr) != parityErrorClass(planErr) {
					t.Fatalf("step %d %s: file store %v, plan %v", i, step.name, fsErr, planErr)
				}
				if planErr != nil {
					continue
				}
				if fsGot.Status != planGot.Status || fsGot.PromotedRecordID != planGot.PromotedRecordID ||
					!fsGot.SnoozedUntil.Equal(planGot.SnoozedUntil) || fsGot.DismissReason != planGot.DismissReason ||
					fsGot.Title != planGot.Title || fsGot.PayloadHash != planGot.PayloadHash {
					t.Fatalf("step %d %s:\nfile store %+v\nplan       %+v", i, step.name, fsGot, planGot)
				}
				if write {
					current = planGot
				}
			}
		})
	}
}
