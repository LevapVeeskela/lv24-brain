package serverstore

import (
	"context"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Relations, takeaways and proposals (S4 §8) are stored by postgres.Store in
// the ports row types the HTTP layer uses, so these are plain passthroughs.
// Visibility is applied there, in SQL.

// ListRelations implements httpapi.ProgramStore.
func (s *Store) ListRelations(ctx context.Context, filter ports.ServerRelationFilter) ([]ports.ServerRelation, error) {
	relations, err := s.pg.ListRelations(ctx, filter)
	return relations, mapError(err)
}

// GetRelation implements httpapi.ProgramStore.
func (s *Store) GetRelation(ctx context.Context, id int64) (ports.ServerRelation, error) {
	relation, err := s.pg.GetRelation(ctx, id)
	return relation, mapError(err)
}

// LookupRecords implements httpapi.ProgramStore.
func (s *Store) LookupRecords(ctx context.Context, projectID string, ids []string) (map[string]ports.ServerRecordRef, error) {
	refs, err := s.pg.LookupRecords(ctx, projectID, ids)
	return refs, mapError(err)
}

// ReplaceRelations implements httpapi.ProgramStore.
func (s *Store) ReplaceRelations(ctx context.Context, source ports.ServerRecordRef, replace []string, relations []ports.ServerRelation) error {
	return mapError(s.pg.ReplaceRelations(ctx, source, replace, relations))
}

// CreateTakeaway implements httpapi.ProgramStore.
func (s *Store) CreateTakeaway(ctx context.Context, takeaway ports.ServerTakeaway) (ports.ServerTakeaway, error) {
	stored, err := s.pg.CreateTakeaway(ctx, takeaway)
	return stored, mapError(err)
}

// TakeawayByIdempotencyKey implements httpapi.ProgramStore.
func (s *Store) TakeawayByIdempotencyKey(ctx context.Context, createdBy, key string) (ports.ServerTakeaway, error) {
	takeaway, err := s.pg.TakeawayByIdempotencyKey(ctx, createdBy, key)
	return takeaway, mapError(err)
}

// GetTakeaway implements httpapi.ProgramStore.
func (s *Store) GetTakeaway(ctx context.Context, id string) (ports.ServerTakeaway, error) {
	takeaway, err := s.pg.GetTakeaway(ctx, id)
	return takeaway, mapError(err)
}

// ListTakeaways implements httpapi.ProgramStore.
func (s *Store) ListTakeaways(ctx context.Context, filter ports.ServerTakeawayFilter) ([]ports.ServerTakeaway, error) {
	takeaways, err := s.pg.ListTakeaways(ctx, filter)
	return takeaways, mapError(err)
}

// UpdateTakeaway implements httpapi.ProgramStore.
func (s *Store) UpdateTakeaway(ctx context.Context, id string, update ports.ServerTakeawayUpdate) (ports.ServerTakeaway, error) {
	takeaway, err := s.pg.UpdateTakeaway(ctx, id, update)
	return takeaway, mapError(err)
}

// ListProposals implements httpapi.ProgramStore.
func (s *Store) ListProposals(ctx context.Context, filter ports.ServerProposalFilter) ([]ports.ServerProposal, error) {
	proposals, err := s.pg.ListProposals(ctx, filter)
	return proposals, mapError(err)
}

// GetProposal implements httpapi.ProgramStore.
func (s *Store) GetProposal(ctx context.Context, ownerID, id string) (ports.ServerProposal, error) {
	proposal, err := s.pg.GetProposal(ctx, ownerID, id)
	return proposal, mapError(err)
}

// WriteProposal implements httpapi.ProgramStore.
func (s *Store) WriteProposal(ctx context.Context, ownerID, id, claim string, plan domain.ProposalPlan) (ports.ServerProposal, error) {
	proposal, err := s.pg.WriteProposal(ctx, ownerID, id, claim, plan)
	return proposal, mapError(err)
}

// ClaimProposal implements httpapi.ProgramStore.
func (s *Store) ClaimProposal(ctx context.Context, ownerID, projectID, id, token string, until time.Time) error {
	return mapError(s.pg.ClaimProposal(ctx, ownerID, projectID, id, token, until))
}

// PromoteProposal implements httpapi.ProgramStore.
func (s *Store) PromoteProposal(ctx context.Context, ownerID, id, claim string, plan ports.ProposalPromotionPlan) (ports.ServerProposalPromotion, error) {
	promotion, err := s.pg.PromoteProposal(ctx, ownerID, id, claim, plan)
	return promotion, mapError(err)
}

// ReleaseProposal implements httpapi.ProgramStore.
func (s *Store) ReleaseProposal(ctx context.Context, ownerID, id, token string) error {
	return mapError(s.pg.ReleaseProposal(ctx, ownerID, id, token))
}
