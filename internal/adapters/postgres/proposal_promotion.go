package postgres

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// PromoteProposal is the one-call promotion of one of ownerID's proposals
// (S5 §5.4). In one transaction it locks the proposal (the advisory lock and
// the row lock of WriteProposal, with its claim rules), re-reads it, asks
// plan what to do, writes the record plan built with its revision and audit
// row, marks the proposal promoted to that record and adds a proposal.promote
// audit row. Any error rolls everything back, so a failed record write leaves
// the proposal as it was; a concurrent promotion of the same proposal waits
// for the lock and then finds it promoted.
func (s *Store) PromoteProposal(ctx context.Context, ownerID, id, claim string, plan ports.ProposalPromotionPlan) (ports.ServerProposalPromotion, error) {
	if strings.TrimSpace(ownerID) == "" {
		return ports.ServerProposalPromotion{}, domain.NewValidationError("proposal.owner", "is required")
	}
	var result ports.ServerProposalPromotion
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		current, claimed, err := lockProposalRowTx(ctx, tx, ownerID, id, claim, s.nowUTC())
		if err != nil {
			return err
		}
		// A promoted proposal answers its record whatever claim is held:
		// the replay writes nothing, so another client's claim does not
		// stand in its way. Any other state honours the claim.
		if claimed && (current == nil || current.StatusOrPending() != domain.ProposalPromoted) {
			return ports.ErrProposalClaimed
		}
		facts, err := proposalPromotionFactsTx(ctx, tx, ownerID, current)
		if err != nil {
			return err
		}
		step, err := plan(current, facts)
		if err != nil {
			return err
		}
		if step.Already {
			result = alreadyPromoted(ownerID, *current)
			return nil
		}
		result, err = s.insertPromotedRecordTx(ctx, tx, step.Record)
		if err != nil {
			return err
		}
		next, write, err := domain.PlanProposalStatus(domain.ProposalPromoted, result.RecordID, step.Now)(current)
		if err != nil {
			return err
		}
		result.Proposal = ports.ServerProposal{Proposal: next, OwnerID: ownerID}
		if write {
			if err := upsertProposalTx(ctx, tx, ownerID, id, next); err != nil {
				return err
			}
		}
		// The promotion ends the proposal's claim (the caller's own, or an
		// expired one), as a release after the step-by-step mark does.
		if _, err := tx.Exec(ctx, `UPDATE proposals SET claim_token = '', claimed_until = NULL
			WHERE created_by = $1 AND id = $2`, ownerID, id); err != nil {
			return mapPgError("clear proposal claim", err)
		}
		revision, _ := strconv.ParseInt(result.Revision.Value, 10, 64)
		return insertAuditTx(ctx, tx, auditEntry{
			Revision: revision, Actor: ActorFromContext(ctx), Action: "proposal.promote",
			EntityKind: "proposal", EntityID: id,
			Detail: map[string]any{"project": next.ProjectID, "recordKind": string(result.RecordKind), "recordId": result.RecordID},
			At:     s.nowUTC(),
		})
	})
	if err != nil {
		return ports.ServerProposalPromotion{}, err
	}
	return result, nil
}

// alreadyPromoted is the answer for a proposal promoted before: its record is
// the one the proposal names.
func alreadyPromoted(ownerID string, proposal domain.Proposal) ports.ServerProposalPromotion {
	return ports.ServerProposalPromotion{
		Proposal:   ports.ServerProposal{Proposal: proposal, OwnerID: ownerID},
		RecordKind: domain.RecordKindOfID(proposal.PromotedRecordID, proposal.Kind),
		RecordID:   proposal.PromotedRecordID,
		Already:    true,
	}
}

// insertPromotedRecordTx writes the record a promotion built, as the actor
// and with the write visibility of ctx.
func (s *Store) insertPromotedRecordTx(ctx context.Context, tx pgx.Tx, record domain.ProposalRecord) (ports.ServerProposalPromotion, error) {
	result := ports.ServerProposalPromotion{RecordKind: record.Kind}
	switch {
	case record.Note != nil:
		prepared, at, err := s.prepareNote(ctx, *record.Note)
		if err != nil {
			return result, err
		}
		if result.Revision, err = insertNoteTx(ctx, tx, &prepared, at); err != nil {
			return result, err
		}
		result.RecordID, result.Visibility, result.CreatedBy = prepared.ID, prepared.Visibility, prepared.CreatedBy
	case record.Decision != nil:
		prepared, at, err := s.prepareDecision(ctx, *record.Decision)
		if err != nil {
			return result, err
		}
		if result.Revision, err = insertDecisionTx(ctx, tx, &prepared, at); err != nil {
			return result, err
		}
		result.RecordID, result.Visibility, result.CreatedBy = prepared.ID, prepared.Visibility, prepared.CreatedBy
	case record.Attempt != nil:
		prepared, at, err := s.prepareAttempt(ctx, *record.Attempt)
		if err != nil {
			return result, err
		}
		if result.Revision, err = insertAttemptTx(ctx, tx, &prepared, at); err != nil {
			return result, err
		}
		result.RecordID, result.Visibility, result.CreatedBy = prepared.ID, prepared.Visibility, prepared.CreatedBy
	default:
		return result, domain.NewValidationError("proposal.kind", "the promotion built no record")
	}
	return result, nil
}

// proposalPromotionFactsTx reads what the plan of a promotion cannot: for a
// memory proposal with an external id, whether the owner promoted the same
// memory (its external id or a legacy form) in another project and that
// record still exists.
func proposalPromotionFactsTx(ctx context.Context, tx pgx.Tx, ownerID string, current *domain.Proposal) (ports.ProposalPromotionFacts, error) {
	var facts ports.ProposalPromotionFacts
	if current == nil || current.Rule != domain.ProposalRuleMemory || strings.TrimSpace(current.ExternalID) == "" {
		return facts, nil
	}
	forms := append([]string{current.ExternalID}, domain.LegacyExternalIDs(current.ExternalID)...)
	err := tx.QueryRow(ctx, `SELECT p.project_id, p.data->>'promotedRecordId'
		FROM proposals p
		WHERE p.created_by = $1 AND p.project_id <> $2 AND p.status = $3 AND p.rule = $4
			AND p.data->>'externalId' = ANY($5)
			AND (EXISTS (SELECT 1 FROM notes WHERE id = p.data->>'promotedRecordId')
				OR EXISTS (SELECT 1 FROM decisions WHERE id = p.data->>'promotedRecordId')
				OR EXISTS (SELECT 1 FROM attempts WHERE id = p.data->>'promotedRecordId'))
		ORDER BY p.project_id, p.id
		LIMIT 1`,
		ownerID, current.ProjectID, string(domain.ProposalPromoted), domain.ProposalRuleMemory, forms,
	).Scan(&facts.ImportedProjectID, &facts.ImportedRecordID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ports.ProposalPromotionFacts{}, nil
	}
	if err != nil {
		return facts, mapPgError("check imported elsewhere", err)
	}
	facts.ImportedElsewhere = true
	return facts, nil
}
