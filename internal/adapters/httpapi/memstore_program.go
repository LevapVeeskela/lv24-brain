package httpapi

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Relations, takeaways and proposals of the in-memory store (S4 §8). It
// mirrors the PostgreSQL store: the same reader filter on every read, the
// same compare-and-swap of a takeaway and the same proposal plans.

type memProgram struct {
	relations      map[int64]ports.ServerRelation
	nextRelationID int64
	takeaways      map[string]ports.ServerTakeaway
	// votes holds takeaway id -> user id -> helpful.
	votes map[string]map[string]bool
	// statusLog counts status trail rows per takeaway (tests read it).
	statusLog map[string][]ports.ServerTakeawayStatusChange
	// proposals holds owner id -> proposal id -> proposal.
	proposals map[string]map[string]domain.Proposal
	// claims holds the promotion claims by owner id and proposal id.
	claims map[proposalKey]proposalClaim
}

type proposalKey struct{ owner, id string }

type proposalClaim struct {
	token string
	until time.Time
}

// claimedByOther reports whether an unexpired claim other than token holds
// the proposal.
func (p *memProgram) claimedByOther(key proposalKey, token string, now time.Time) bool {
	claim, ok := p.claims[key]
	return ok && claim.token != token && claim.until.After(now)
}

// writeRefused reports whether a write carrying claim (or none) is refused:
// another unexpired claim holds the proposal, or the caller names a claim
// it no longer holds (its lease ran out and another process took or
// released it), so a slow promoter cannot mark a proposal another process
// promoted.
func (p *memProgram) writeRefused(key proposalKey, claim string, now time.Time) bool {
	if p.claimedByOther(key, claim, now) {
		return true
	}
	return claim != "" && p.claims[key].token != claim
}

// SetClock replaces the store clock (tests of leases and expiry).
func (m *MemoryStore) SetClock(now func() time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now = now
}

// programLocked returns the program tables, creating them on first use. The
// caller holds m.mu for writing.
func (m *MemoryStore) programLocked() *memProgram {
	if m.program == nil {
		m.program = &memProgram{
			relations: map[int64]ports.ServerRelation{},
			takeaways: map[string]ports.ServerTakeaway{},
			votes:     map[string]map[string]bool{},
			statusLog: map[string][]ports.ServerTakeawayStatusChange{},
			proposals: map[string]map[string]domain.Proposal{},
		}
	}
	return m.program
}

// recordRefLocked resolves one knowledge record without a reader filter.
func (m *MemoryStore) recordRefLocked(id string) (ports.ServerRecordRef, bool) {
	if record, ok := m.notes[id]; ok {
		return ports.ServerRecordRef{Kind: "note", ID: id, ProjectID: record.ProjectID, Visibility: record.Visibility.Effective(), Owner: record.CreatedBy}, true
	}
	if record, ok := m.decisions[id]; ok {
		return ports.ServerRecordRef{Kind: "decision", ID: id, ProjectID: record.ProjectID, Visibility: record.Visibility.Effective(), Owner: record.CreatedBy}, true
	}
	if record, ok := m.attempts[id]; ok {
		return ports.ServerRecordRef{Kind: "attempt", ID: id, ProjectID: record.ProjectID, Visibility: record.Visibility.Effective(), Owner: record.CreatedBy}, true
	}
	if record, ok := m.handoffs[id]; ok {
		return ports.ServerRecordRef{Kind: "handoff", ID: id, ProjectID: record.ProjectID, Visibility: record.Visibility.Effective(), Owner: record.CreatedBy}, true
	}
	return ports.ServerRecordRef{}, false
}

// visibleRefLocked resolves one record of projectID through the reader.
func (m *MemoryStore) visibleRefLocked(ctx context.Context, projectID, id string) (ports.ServerRecordRef, bool) {
	ref, ok := m.recordRefLocked(id)
	if !ok || ref.ProjectID != projectID || !visibleTo(ctx, ref.Visibility, ref.Owner) {
		return ports.ServerRecordRef{}, false
	}
	return ref, true
}

// relationVisibleLocked fills the endpoint access of relation and reports
// whether both ends exist and pass the reader's filter.
func (m *MemoryStore) relationVisibleLocked(ctx context.Context, relation *ports.ServerRelation) bool {
	from, ok := m.visibleRefLocked(ctx, relation.ProjectID, relation.FromID)
	if !ok {
		return false
	}
	to, ok := m.visibleRefLocked(ctx, relation.ProjectID, relation.ToID)
	if !ok {
		return false
	}
	relation.FromKind, relation.ToKind = from.Kind, to.Kind
	relation.FromVisibility, relation.FromOwner = from.Visibility, from.Owner
	relation.ToVisibility, relation.ToOwner = to.Visibility, to.Owner
	return true
}

// ListRelations returns the visible relations of one project.
func (m *MemoryStore) ListRelations(ctx context.Context, filter ports.ServerRelationFilter) ([]ports.ServerRelation, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.program == nil {
		return []ports.ServerRelation{}, nil
	}
	out := make([]ports.ServerRelation, 0)
	for _, relation := range m.program.relations {
		if relation.ProjectID != filter.ProjectID || !relationMatches(filter, relation) {
			continue
		}
		if !m.relationVisibleLocked(ctx, &relation) {
			continue
		}
		if filter.OrgOnly && (relation.FromVisibility.Effective() != domain.VisibilityOrg || relation.ToVisibility.Effective() != domain.VisibilityOrg) {
			continue
		}
		out = append(out, relation)
	}
	sortRelations(out)
	return pageOf(out, filter.Limit, filter.Offset), nil
}

// relationMatches applies the non-visibility filters of a relation listing.
func relationMatches(filter ports.ServerRelationFilter, relation ports.ServerRelation) bool {
	switch {
	case filter.SourceKind != "" && relation.FromKind != filter.SourceKind:
		return false
	case filter.SourceID != "" && relation.FromID != filter.SourceID:
		return false
	case filter.TargetID != "" && relation.ToID != filter.TargetID:
		return false
	case len(filter.Statuses) > 0 && !slices.Contains(filter.Statuses, relation.Status):
		return false
	case len(filter.Relations) > 0 && !slices.Contains(filter.Relations, relation.Relation):
		return false
	}
	return true
}

func sortRelations(relations []ports.ServerRelation) {
	sort.Slice(relations, func(i, j int) bool {
		left, right := relations[i], relations[j]
		if left.FromID != right.FromID {
			return left.FromID < right.FromID
		}
		if left.ToID != right.ToID {
			return left.ToID < right.ToID
		}
		return left.Relation < right.Relation
	})
}

// pageOf applies offset and limit (limit <= 0 keeps everything).
func pageOf[T any](items []T, limit, offset int) []T {
	if offset > 0 {
		if offset >= len(items) {
			return items[:0]
		}
		items = items[offset:]
	}
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	return items
}

// GetRelation loads one visible relation.
func (m *MemoryStore) GetRelation(ctx context.Context, id int64) (ports.ServerRelation, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.program == nil {
		return ports.ServerRelation{}, domain.ErrNotFound
	}
	relation, ok := m.program.relations[id]
	if !ok || !m.relationVisibleLocked(ctx, &relation) {
		return ports.ServerRelation{}, domain.ErrNotFound
	}
	return relation, nil
}

// LookupRecords resolves record ids of a project through the reader.
func (m *MemoryStore) LookupRecords(ctx context.Context, projectID string, ids []string) (map[string]ports.ServerRecordRef, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]ports.ServerRecordRef, len(ids))
	for _, id := range ids {
		if ref, ok := m.visibleRefLocked(ctx, projectID, id); ok {
			out[id] = ref
		}
	}
	return out, nil
}

// ReplaceRelations replaces the caller-controlled relations of source; a row
// whose (target, verb) stays keeps its id and created_by.
func (m *MemoryStore) ReplaceRelations(ctx context.Context, source ports.ServerRecordRef, replace []string, relations []ports.ServerRelation) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	program := m.programLocked()
	type pair struct {
		to   string
		verb domain.RelationKind
	}
	touched := make(map[string]bool, len(replace)+len(relations))
	for _, target := range replace {
		touched[target] = true
	}
	wanted := make(map[pair]ports.ServerRelation, len(relations))
	for _, relation := range relations {
		wanted[pair{relation.ToID, relation.Relation}] = relation
	}
	now := m.nowUTC()
	for id, stored := range program.relations {
		if stored.FromID != source.ID {
			continue
		}
		next, keep := wanted[pair{stored.ToID, stored.Relation}]
		if !keep {
			if touched[stored.ToID] {
				delete(program.relations, id)
			}
			continue
		}
		delete(wanted, pair{stored.ToID, stored.Relation})
		if stored.Status != next.Status || stored.Reason != next.Reason || stored.Confidence != next.Confidence ||
			!stored.JudgedAt.Equal(next.JudgedAt) || stored.VerdictBy != next.VerdictBy {
			stored.Status, stored.Reason, stored.Confidence = next.Status, next.Reason, next.Confidence
			stored.JudgedAt, stored.VerdictBy, stored.UpdatedAt = next.JudgedAt, next.VerdictBy, now
			program.relations[id] = stored
		}
	}
	for _, relation := range relations {
		if _, pending := wanted[pair{relation.ToID, relation.Relation}]; !pending {
			continue
		}
		program.nextRelationID++
		relation.ID = program.nextRelationID
		relation.ProjectID, relation.FromKind, relation.FromID = source.ProjectID, source.Kind, source.ID
		relation.CreatedBy = ports.ActorIDFromContext(ctx)
		relation.CreatedAt, relation.UpdatedAt = now, now
		program.relations[relation.ID] = relation
	}
	return nil
}

// CreateTakeaway inserts a takeaway create-only.
func (m *MemoryStore) CreateTakeaway(ctx context.Context, takeaway ports.ServerTakeaway) (ports.ServerTakeaway, error) {
	if err := ctx.Err(); err != nil {
		return ports.ServerTakeaway{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	program := m.programLocked()
	if _, exists := program.takeaways[takeaway.ID]; exists {
		return ports.ServerTakeaway{}, fmt.Errorf("takeaway %q: %w", takeaway.ID, domain.ErrConflict)
	}
	if _, err := program.takeawayByKey(takeaway.CreatedBy, takeaway.IdempotencyKey); err == nil {
		return ports.ServerTakeaway{}, fmt.Errorf("takeaway idempotency key: %w", domain.ErrConflict)
	}
	takeaway.Visibility = takeaway.Visibility.Effective()
	program.takeaways[takeaway.ID] = cloneServerTakeaway(takeaway)
	return cloneServerTakeaway(takeaway), nil
}

// TakeawayByIdempotencyKey returns the takeaway createdBy created with key.
func (m *MemoryStore) TakeawayByIdempotencyKey(ctx context.Context, createdBy, key string) (ports.ServerTakeaway, error) {
	if err := ctx.Err(); err != nil {
		return ports.ServerTakeaway{}, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.program == nil {
		return ports.ServerTakeaway{}, domain.ErrNotFound
	}
	takeaway, err := m.program.takeawayByKey(createdBy, key)
	return cloneServerTakeaway(takeaway), err
}

func (p *memProgram) takeawayByKey(createdBy, key string) (ports.ServerTakeaway, error) {
	if key == "" {
		return ports.ServerTakeaway{}, domain.ErrNotFound
	}
	for _, takeaway := range p.takeaways {
		if takeaway.CreatedBy == createdBy && takeaway.IdempotencyKey == key {
			return takeaway, nil
		}
	}
	return ports.ServerTakeaway{}, domain.ErrNotFound
}

// GetTakeaway loads one takeaway through the reader's filter.
func (m *MemoryStore) GetTakeaway(ctx context.Context, id string) (ports.ServerTakeaway, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.program == nil {
		return ports.ServerTakeaway{}, domain.ErrNotFound
	}
	takeaway, ok := m.program.takeaways[id]
	if !ok || !visibleTo(ctx, takeaway.Visibility, takeaway.CreatedBy) {
		return ports.ServerTakeaway{}, domain.ErrNotFound
	}
	return cloneServerTakeaway(takeaway), nil
}

// ListTakeaways returns takeaways newest updated first.
func (m *MemoryStore) ListTakeaways(ctx context.Context, filter ports.ServerTakeawayFilter) ([]ports.ServerTakeaway, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]ports.ServerTakeaway, 0)
	if m.program == nil {
		return out, nil
	}
	for _, takeaway := range m.program.takeaways {
		if !takeawayFilterAllows(filter, takeaway) || !visibleTo(ctx, takeaway.Visibility, takeaway.CreatedBy) {
			continue
		}
		out = append(out, cloneServerTakeaway(takeaway))
	}
	rank := map[string]int{}
	if filter.Query != "" {
		for _, takeaway := range out {
			rank[takeaway.ID] = takeawayQueryRank(takeaway.Takeaway, filter.Query)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if rank[out[i].ID] != rank[out[j].ID] {
			return rank[out[i].ID] > rank[out[j].ID]
		}
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return pageOf(out, filter.Limit, filter.Offset), nil
}

// UpdateTakeaway applies one compare-and-swap write.
func (m *MemoryStore) UpdateTakeaway(ctx context.Context, id string, update ports.ServerTakeawayUpdate) (ports.ServerTakeaway, error) {
	if err := ctx.Err(); err != nil {
		return ports.ServerTakeaway{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	program := m.programLocked()
	current, ok := program.takeaways[id]
	if !ok {
		return ports.ServerTakeaway{}, domain.ErrNotFound
	}
	if !update.Expected.IsZero() && !update.Expected.Equal(current.UpdatedAt) {
		return ports.ServerTakeaway{}, domain.NewRevisionConflictError(ports.RecordTakeaway, id, current.UpdatedAt)
	}
	if vote := update.Vote; vote != nil {
		if _, voted := program.votes[id][vote.UserID]; voted {
			return ports.ServerTakeaway{}, ports.ErrTakeawayAlreadyVoted
		}
		if program.votes[id] == nil {
			program.votes[id] = map[string]bool{}
		}
		program.votes[id][vote.UserID] = vote.Helpful
	}
	if update.StatusChange != nil {
		change := *update.StatusChange
		change.ActorID = update.ActorID
		program.statusLog[id] = append(program.statusLog[id], change)
	}
	next := ports.ServerTakeaway{Takeaway: update.Next, CreatedBy: current.CreatedBy, Visibility: current.Visibility,
		IdempotencyKey: current.IdempotencyKey, RequestHash: current.RequestHash, ReinforcedUsers: current.ReinforcedUsers}
	if update.ReinforcedUsers != nil {
		next.ReinforcedUsers = update.ReinforcedUsers
	}
	if update.Visibility != "" {
		next.Visibility = update.Visibility
	}
	program.takeaways[id] = cloneServerTakeaway(next)
	return cloneServerTakeaway(next), nil
}

// takeawayStatusTrail returns the status trail of one takeaway (tests).
func (m *MemoryStore) takeawayStatusTrail(id string) []ports.ServerTakeawayStatusChange {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.program == nil {
		return nil
	}
	return slices.Clone(m.program.statusLog[id])
}

func cloneServerTakeaway(takeaway ports.ServerTakeaway) ports.ServerTakeaway {
	takeaway.Evidence = slices.Clone(takeaway.Evidence)
	takeaway.ReinforcedBy = slices.Clone(takeaway.ReinforcedBy)
	takeaway.ReinforcedUsers = maps.Clone(takeaway.ReinforcedUsers)
	return takeaway
}

// proposalVisible applies the reader to a proposal: private to its owner.
func proposalVisible(ctx context.Context, ownerID string) bool {
	return visibleTo(ctx, domain.VisibilityPrivate, ownerID)
}

// ListProposals returns proposals of one owner and project.
func (m *MemoryStore) ListProposals(ctx context.Context, filter ports.ServerProposalFilter) ([]ports.ServerProposal, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]ports.ServerProposal, 0)
	if m.program == nil || !proposalVisible(ctx, filter.OwnerID) {
		return out, nil
	}
	for _, proposal := range m.program.proposals[filter.OwnerID] {
		if proposal.ProjectID != filter.ProjectID || !proposalMatches(filter, proposal) {
			continue
		}
		out = append(out, ports.ServerProposal{Proposal: proposal, OwnerID: filter.OwnerID})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return pageOf(out, filter.Limit, filter.Offset), nil
}

// proposalMatches applies the non-owner filters of a proposal listing.
func proposalMatches(filter ports.ServerProposalFilter, proposal domain.Proposal) bool {
	switch {
	case len(filter.Statuses) > 0 && !slices.Contains(filter.Statuses, proposal.StatusOrPending()):
		return false
	case filter.Kind != "" && proposal.Kind != filter.Kind:
		return false
	case filter.ConnectionID != "" && proposal.ConnectionID != filter.ConnectionID:
		return false
	case filter.Rule != "" && proposal.Rule != filter.Rule:
		return false
	}
	return true
}

// GetProposal loads one proposal of ownerID through the reader.
func (m *MemoryStore) GetProposal(ctx context.Context, ownerID, id string) (ports.ServerProposal, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.program == nil || !proposalVisible(ctx, ownerID) {
		return ports.ServerProposal{}, domain.ErrNotFound
	}
	proposal, ok := m.program.proposals[ownerID][id]
	if !ok {
		return ports.ServerProposal{}, domain.ErrNotFound
	}
	return ports.ServerProposal{Proposal: proposal, OwnerID: ownerID}, nil
}

// WriteProposal runs plan under the store lock.
func (m *MemoryStore) WriteProposal(ctx context.Context, ownerID, id, claim string, plan domain.ProposalPlan) (ports.ServerProposal, error) {
	if err := ctx.Err(); err != nil {
		return ports.ServerProposal{}, err
	}
	if strings.TrimSpace(ownerID) == "" {
		return ports.ServerProposal{}, domain.NewValidationError("proposal.owner", "is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	program := m.programLocked()
	if program.writeRefused(proposalKey{ownerID, id}, claim, m.nowUTC()) {
		return ports.ServerProposal{}, ports.ErrProposalClaimed
	}
	var current *domain.Proposal
	if stored, ok := program.proposals[ownerID][id]; ok {
		current = &stored
	}
	next, write, err := plan(current)
	if err != nil {
		return ports.ServerProposal{}, err
	}
	if write {
		if program.proposals[ownerID] == nil {
			program.proposals[ownerID] = map[string]domain.Proposal{}
		}
		program.proposals[ownerID][id] = next
	}
	return ports.ServerProposal{Proposal: next, OwnerID: ownerID}, nil
}

// memNow is the store clock in whole seconds (takeaway revisions).
func (m *MemoryStore) memNow() time.Time { return m.nowUTC().Truncate(time.Second) }

// ClaimProposal is the compare-and-set promotion claim.
func (m *MemoryStore) ClaimProposal(ctx context.Context, ownerID, projectID, id, token string, until time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	program := m.programLocked()
	stored, ok := program.proposals[ownerID][id]
	if !ok || stored.ProjectID != projectID {
		return domain.ErrNotFound
	}
	key := proposalKey{ownerID, id}
	if program.claimedByOther(key, token, m.nowUTC()) {
		return ports.ErrProposalClaimed
	}
	if program.claims == nil {
		program.claims = map[proposalKey]proposalClaim{}
	}
	program.claims[key] = proposalClaim{token: token, until: until}
	return nil
}

// ReleaseProposal clears a claim token holds.
func (m *MemoryStore) ReleaseProposal(ctx context.Context, ownerID, id, token string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	program := m.programLocked()
	if claim, ok := program.claims[proposalKey{ownerID, id}]; ok && claim.token == token {
		delete(program.claims, proposalKey{ownerID, id})
	}
	return nil
}

// deleteRecordRelationsLocked removes the relations from and to a deleted
// record (the caller holds m.mu), so a later record with the same id never
// inherits them.
func (m *MemoryStore) deleteRecordRelationsLocked(id string) {
	if m.program == nil {
		return
	}
	for key, relation := range m.program.relations {
		if relation.FromID == id || relation.ToID == id {
			delete(m.program.relations, key)
		}
	}
}

// deleteProjectProgramLocked removes the relations, takeaways (with votes,
// status log) and proposals of a deleted project (the caller holds m.mu).
func (m *MemoryStore) deleteProjectProgramLocked(projectID string) {
	if m.program == nil {
		return
	}
	program := m.program
	for key, relation := range program.relations {
		if relation.ProjectID == projectID {
			delete(program.relations, key)
		}
	}
	for id, takeaway := range program.takeaways {
		if takeaway.ProjectID == projectID {
			delete(program.takeaways, id)
			delete(program.votes, id)
			delete(program.statusLog, id)
		}
	}
	for owner, proposals := range program.proposals {
		for id, proposal := range proposals {
			if proposal.ProjectID == projectID {
				delete(proposals, id)
				delete(program.claims, proposalKey{owner, id})
			}
		}
	}
}
