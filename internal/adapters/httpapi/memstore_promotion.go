package httpapi

import (
	"context"
	"slices"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// PromoteProposal is the one-call promotion of the in-memory store: the same
// claim rules, plan and writes as the PostgreSQL store, atomic under m.mu. A
// failed record write leaves the proposal as it was.
func (m *MemoryStore) PromoteProposal(ctx context.Context, ownerID, id, claim string, plan ports.ProposalPromotionPlan) (ports.ServerProposalPromotion, error) {
	if err := ctx.Err(); err != nil {
		return ports.ServerProposalPromotion{}, err
	}
	if strings.TrimSpace(ownerID) == "" {
		return ports.ServerProposalPromotion{}, domain.NewValidationError("proposal.owner", "is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	program := m.programLocked()
	var current *domain.Proposal
	if stored, ok := program.proposals[ownerID][id]; ok {
		current = &stored
	}
	// A promoted proposal answers its record whatever claim is held (the
	// replay writes nothing); any other state honours the claim.
	promoted := current != nil && current.StatusOrPending() == domain.ProposalPromoted
	if !promoted && program.writeRefused(proposalKey{ownerID, id}, claim, m.nowUTC()) {
		return ports.ServerProposalPromotion{}, ports.ErrProposalClaimed
	}
	step, err := plan(current, m.promotionFactsLocked(ownerID, current))
	if err != nil {
		return ports.ServerProposalPromotion{}, err
	}
	if step.Already {
		return ports.ServerProposalPromotion{
			Proposal:   ports.ServerProposal{Proposal: *current, OwnerID: ownerID},
			RecordKind: domain.RecordKindOfID(current.PromotedRecordID, current.Kind),
			RecordID:   current.PromotedRecordID,
			Already:    true,
		}, nil
	}
	record, recordID, err := withPromotedRecordID(step.Record)
	if err != nil {
		return ports.ServerProposalPromotion{}, err
	}
	// The mark is planned before the record is written, so a refused mark
	// leaves no record behind.
	next, write, err := domain.PlanProposalStatus(domain.ProposalPromoted, recordID, step.Now)(current)
	if err != nil {
		return ports.ServerProposalPromotion{}, err
	}
	result, err := m.createPromotedRecordLocked(ctx, record)
	if err != nil {
		return ports.ServerProposalPromotion{}, err
	}
	if write {
		program.proposals[ownerID][id] = next
	}
	// The promotion ends the proposal's claim, as a release after the
	// step-by-step mark does.
	delete(program.claims, proposalKey{ownerID, id})
	result.Proposal = ports.ServerProposal{Proposal: next, OwnerID: ownerID}
	return result, nil
}

// withPromotedRecordID draws the id of the record a promotion writes.
func withPromotedRecordID(record domain.ProposalRecord) (domain.ProposalRecord, string, error) {
	id, err := auth.RandomID(string(record.Kind))
	if err != nil {
		return record, "", err
	}
	switch {
	case record.Note != nil:
		note := *record.Note
		note.ID = id
		record.Note = &note
	case record.Decision != nil:
		decision := *record.Decision
		decision.ID = id
		record.Decision = &decision
	case record.Attempt != nil:
		attempt := *record.Attempt
		attempt.ID = id
		record.Attempt = &attempt
	default:
		return record, "", domain.NewValidationError("proposal.kind", "the promotion built no record")
	}
	return record, id, nil
}

// promotionFactsLocked mirrors proposalPromotionFactsTx of the PostgreSQL
// store; the caller holds m.mu.
func (m *MemoryStore) promotionFactsLocked(ownerID string, current *domain.Proposal) ports.ProposalPromotionFacts {
	if current == nil || current.Rule != domain.ProposalRuleMemory || strings.TrimSpace(current.ExternalID) == "" {
		return ports.ProposalPromotionFacts{}
	}
	forms := append([]string{current.ExternalID}, domain.LegacyExternalIDs(current.ExternalID)...)
	for _, other := range m.program.proposals[ownerID] {
		if other.ProjectID == current.ProjectID || other.StatusOrPending() != domain.ProposalPromoted ||
			other.Rule != domain.ProposalRuleMemory || !slices.Contains(forms, other.ExternalID) {
			continue
		}
		if m.recordExistsLocked(other.PromotedRecordID) {
			return ports.ProposalPromotionFacts{ImportedElsewhere: true, ImportedProjectID: other.ProjectID, ImportedRecordID: other.PromotedRecordID}
		}
	}
	return ports.ProposalPromotionFacts{}
}

func (m *MemoryStore) recordExistsLocked(id string) bool {
	if _, ok := m.notes[id]; ok {
		return true
	}
	if _, ok := m.decisions[id]; ok {
		return true
	}
	_, ok := m.attempts[id]
	return ok
}

// createPromotedRecordLocked writes the record a promotion built (its id
// drawn), filling the defaults the create routes fill; the caller holds m.mu.
func (m *MemoryStore) createPromotedRecordLocked(ctx context.Context, record domain.ProposalRecord) (ports.ServerProposalPromotion, error) {
	result := ports.ServerProposalPromotion{RecordKind: record.Kind}
	switch {
	case record.Note != nil:
		note := *record.Note
		if err := note.Validate(); err != nil {
			return result, err
		}
		stored, revision, err := m.createNoteLocked(ctx, note)
		if err != nil {
			return result, err
		}
		result.RecordID, result.Revision, result.Visibility, result.CreatedBy = stored.ID, revision, stored.Visibility, stored.CreatedBy
	case record.Decision != nil:
		decision := *record.Decision
		if decision.Status == "" {
			decision.Status = domain.DecisionProposed
		}
		if err := decision.Validate(); err != nil {
			return result, err
		}
		stored, revision, err := m.createDecisionLocked(ctx, decision)
		if err != nil {
			return result, err
		}
		result.RecordID, result.Revision, result.Visibility, result.CreatedBy = stored.ID, revision, stored.Visibility, stored.CreatedBy
	case record.Attempt != nil:
		attempt := *record.Attempt
		if err := attempt.Validate(); err != nil {
			return result, err
		}
		stored, revision, err := m.createAttemptLocked(ctx, attempt)
		if err != nil {
			return result, err
		}
		result.RecordID, result.Revision, result.Visibility, result.CreatedBy = stored.ID, revision, stored.Visibility, stored.CreatedBy
	default:
		return result, domain.NewValidationError("proposal.kind", "the promotion built no record")
	}
	return result, nil
}
