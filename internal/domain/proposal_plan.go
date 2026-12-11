package domain

import (
	"fmt"
	"strings"
	"time"
)

// ProposalPlan decides one proposal write from the stored proposal (nil when
// none exists). It returns the proposal to answer with and whether to write
// it. Plans are pure, so the PostgreSQL and in-memory stores apply the same
// rules under their own lock.
type ProposalPlan func(current *Proposal) (Proposal, bool, error)

// Proposal write plans of the server stores (S4 §8). They mirror the file
// store's ProposalStore, ProposalSnoozer, ProposalReopener and
// ProposalDismisser rules (internal/adapters/fsstore/proposals.go), so a
// server-mode client gets the same answers as a local one. now is the store
// clock in UTC.

// PlanProposalPut is ProposalStore.Put: proposal must already be validated
// and pending with its id and payload hash set. A terminal proposal and an
// unchanged payload hash are answered as stored; a changed payload keeps
// created_at and the snooze and drops the promotion fields.
func PlanProposalPut(proposal Proposal, now time.Time) ProposalPlan {
	return func(current *Proposal) (Proposal, bool, error) {
		if current == nil {
			proposal.CreatedAt, proposal.UpdatedAt = proposalTimes(proposal.CreatedAt, now)
			return proposal, true, nil
		}
		existing := *current
		if existing.ProjectID != proposal.ProjectID {
			return Proposal{}, false, fmt.Errorf("proposal %q belongs to another project: %w", proposal.ID, ErrConflict)
		}
		if existing.Status.Terminal() {
			return existing, false, nil
		}
		if existing.PayloadHash == proposal.PayloadHash {
			if existing.NearDuplicateOf == proposal.NearDuplicateOf {
				return existing, false, nil
			}
			existing.NearDuplicateOf = proposal.NearDuplicateOf
			return existing, true, nil
		}
		proposal.CreatedAt, proposal.UpdatedAt = proposalTimes(existing.CreatedAt, now)
		proposal.PromotedRecordID = ""
		proposal.PromotedAt = time.Time{}
		proposal.SnoozedUntil = existing.SnoozedUntil
		return proposal, true, nil
	}
}

// PlanProposalStatus is ProposalStore.SetStatus: promoted and dismissed are
// frozen; repeating a terminal status is idempotent and repairs the promoted
// record id.
func PlanProposalStatus(status ProposalStatus, recordID string, now time.Time) ProposalPlan {
	return func(current *Proposal) (Proposal, bool, error) {
		if current == nil {
			return Proposal{}, false, ErrNotFound
		}
		proposal := *current
		if proposal.Status.Terminal() {
			if proposal.Status != status {
				return Proposal{}, false, fmt.Errorf("proposal %q is %s: %w", proposal.ID, proposal.Status, ErrConflict)
			}
			if proposal.Status == ProposalPromoted && recordID != "" && recordID != proposal.PromotedRecordID {
				proposal.PromotedRecordID = recordID
				if proposal.PromotedAt.IsZero() {
					proposal.PromotedAt = now
				}
				proposal.CreatedAt, proposal.UpdatedAt = proposalTimes(proposal.CreatedAt, now)
				return proposal, true, proposal.Validate()
			}
			return proposal, false, nil
		}
		if status == ProposalPromoted {
			if recordID == "" {
				return Proposal{}, false, NewValidationError("proposal.promotedRecordId", "is required for a promoted proposal")
			}
			proposal.PromotedRecordID = recordID
			if proposal.PromotedAt.IsZero() {
				proposal.PromotedAt = now
			}
		} else {
			proposal.PromotedRecordID = ""
			proposal.PromotedAt = time.Time{}
		}
		if status.Terminal() {
			proposal.SnoozedUntil = time.Time{}
		}
		if proposal.Status == status {
			return proposal, false, nil
		}
		proposal.Status = status
		proposal.CreatedAt, proposal.UpdatedAt = proposalTimes(proposal.CreatedAt, now)
		return proposal, true, proposal.Validate()
	}
}

// PlanProposalReopen is ProposalReopener.ReopenProposal.
func PlanProposalReopen(recordID string, now time.Time) ProposalPlan {
	return func(current *Proposal) (Proposal, bool, error) {
		if current == nil {
			return Proposal{}, false, ErrNotFound
		}
		proposal := *current
		switch proposal.StatusOrPending() {
		case ProposalPending, ProposalStale:
			return proposal, false, nil
		case ProposalDismissed:
			return Proposal{}, false, fmt.Errorf("proposal %q is dismissed: %w", proposal.ID, ErrConflict)
		}
		if proposal.PromotedRecordID != recordID {
			return Proposal{}, false, fmt.Errorf("proposal %q is promoted to another record: %w", proposal.ID, ErrConflict)
		}
		proposal.Status = ProposalPending
		proposal.PromotedRecordID = ""
		proposal.PromotedAt = time.Time{}
		proposal.SnoozedUntil = time.Time{}
		proposal.CreatedAt, proposal.UpdatedAt = proposalTimes(proposal.CreatedAt, now)
		return proposal, true, proposal.Validate()
	}
}

// PlanProposalDismiss is ProposalDismisser.DismissProposal: an already
// dismissed proposal keeps its first reason; a promoted one is a conflict.
func PlanProposalDismiss(reason string, now time.Time) ProposalPlan {
	return func(current *Proposal) (Proposal, bool, error) {
		if current == nil {
			return Proposal{}, false, ErrNotFound
		}
		proposal := *current
		switch proposal.StatusOrPending() {
		case ProposalDismissed:
			return proposal, false, nil
		case ProposalPromoted:
			return Proposal{}, false, fmt.Errorf("proposal %q is promoted: %w", proposal.ID, ErrConflict)
		}
		proposal.Status = ProposalDismissed
		proposal.DismissReason = strings.TrimSpace(reason)
		proposal.PromotedRecordID = ""
		proposal.PromotedAt = time.Time{}
		proposal.SnoozedUntil = time.Time{}
		proposal.CreatedAt, proposal.UpdatedAt = proposalTimes(proposal.CreatedAt, now)
		return proposal, true, proposal.Validate()
	}
}

// PlanProposalSnooze is ProposalSnoozer.SetSnooze; the zero until clears it.
func PlanProposalSnooze(until, now time.Time) ProposalPlan {
	until = until.UTC()
	return func(current *Proposal) (Proposal, bool, error) {
		if current == nil {
			return Proposal{}, false, ErrNotFound
		}
		proposal := *current
		if proposal.Status.Terminal() {
			return Proposal{}, false, NewValidationError("proposal.snoozedUntil",
				"a promoted or dismissed proposal cannot be snoozed")
		}
		if proposal.SnoozedUntil.Equal(until) {
			return proposal, false, nil
		}
		proposal.SnoozedUntil = until
		proposal.CreatedAt, proposal.UpdatedAt = proposalTimes(proposal.CreatedAt, now)
		return proposal, true, proposal.Validate()
	}
}

// proposalTimes keeps created (now when zero) and sets updated to now, never
// before created.
func proposalTimes(created, now time.Time) (time.Time, time.Time) {
	if created.IsZero() {
		created = now
	}
	created = created.UTC()
	updated := now.UTC()
	if updated.Before(created) {
		updated = created
	}
	return created, updated
}
