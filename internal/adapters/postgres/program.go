package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Relations (migration 0017), takeaways (0018) and proposals (0019) on the
// server (S4 §8). Every read applies the reader's visibility predicate in SQL
// before LIMIT, like the knowledge reads in visibility.go:
//
//   - a relation is joined to both of its records through the predicate, so
//     a relation with a hidden or deleted end is not returned at all;
//   - a takeaway carries visibility and created_by like a knowledge row;
//   - a proposal is private to its owner (created_by).
//
// None of these kinds writes a revision or an audit event, so the revision
// listing and the event stream never carry them.

// knowledgeRefs is every knowledge record as a relation end sees it. The
// kinds are package constants, never caller input.
const knowledgeRefs = `(
	SELECT 'note' AS kind, id, project_id, visibility, created_by FROM notes
	UNION ALL SELECT 'decision', id, project_id, visibility, created_by FROM decisions
	UNION ALL SELECT 'attempt', id, project_id, visibility, created_by FROM attempts
	UNION ALL SELECT 'handoff', id, project_id, visibility, created_by FROM handoffs
)`

const relationColumns = `r.id, r.project_id, r.from_kind, r.from_id, r.to_kind, r.to_id, r.type, r.status,
	r.reason, r.confidence, r.verdict, r.created_by, r.created_at, r.updated_at,
	f.visibility, f.created_by, t.visibility, t.created_by`

// relationVerdict is the verdict column: the judge metadata of a relation.
type relationVerdict struct {
	JudgedAt  time.Time        `json:"judgedAt,omitzero"`
	VerdictBy domain.VerdictBy `json:"verdictBy,omitempty"`
}

func scanRelation(row rowScanner) (ports.ServerRelation, error) {
	var relation ports.ServerRelation
	var kind, status, fromVisibility, toVisibility string
	var verdictRaw []byte
	if err := row.Scan(&relation.ID, &relation.ProjectID, &relation.FromKind, &relation.FromID, &relation.ToKind,
		&relation.ToID, &kind, &status, &relation.Reason, &relation.Confidence, &verdictRaw, &relation.CreatedBy,
		&relation.CreatedAt, &relation.UpdatedAt, &fromVisibility, &relation.FromOwner, &toVisibility, &relation.ToOwner); err != nil {
		return ports.ServerRelation{}, err
	}
	verdict, err := unmarshalJSON(verdictRaw, relationVerdict{})
	if err != nil {
		return ports.ServerRelation{}, err
	}
	relation.Relation, relation.Status = domain.RelationKind(kind), domain.RelationStatus(status)
	relation.JudgedAt, relation.VerdictBy = verdict.JudgedAt.UTC(), verdict.VerdictBy
	if verdict.JudgedAt.IsZero() {
		relation.JudgedAt = time.Time{}
	}
	relation.CreatedAt, relation.UpdatedAt = relation.CreatedAt.UTC(), relation.UpdatedAt.UTC()
	relation.FromVisibility = domain.Visibility(fromVisibility).Effective()
	relation.ToVisibility = domain.Visibility(toVisibility).Effective()
	return relation, nil
}

// relationQuery is the visible-relations select with its endpoint joins.
func relationQuery(reader domain.RecordReader, args *[]any) string {
	query := "SELECT " + relationColumns + " FROM relations r" +
		" JOIN " + knowledgeRefs + " f ON f.id = r.from_id AND f.project_id = r.project_id" +
		" JOIN " + knowledgeRefs + " t ON t.id = r.to_id AND t.project_id = r.project_id WHERE TRUE"
	if clause := visibilityClause(reader, "f.", args); clause != "" {
		query += " AND " + clause
	}
	if clause := visibilityClause(reader, "t.", args); clause != "" {
		query += " AND " + clause
	}
	return query
}

// ListRelations returns the visible relations of one project.
func (s *Store) ListRelations(ctx context.Context, filter ports.ServerRelationFilter) ([]ports.ServerRelation, error) {
	args := []any{}
	query := relationQuery(ports.RecordReaderFromContext(ctx), &args)
	args = append(args, filter.ProjectID)
	query += fmt.Sprintf(" AND r.project_id = $%d", len(args))
	if filter.SourceKind != "" {
		args = append(args, filter.SourceKind)
		query += fmt.Sprintf(" AND r.from_kind = $%d", len(args))
	}
	if filter.SourceID != "" {
		args = append(args, filter.SourceID)
		query += fmt.Sprintf(" AND r.from_id = $%d", len(args))
	}
	if filter.TargetID != "" {
		args = append(args, filter.TargetID)
		query += fmt.Sprintf(" AND r.to_id = $%d", len(args))
	}
	if len(filter.Statuses) > 0 {
		args = append(args, stringsOf(filter.Statuses))
		query += fmt.Sprintf(" AND r.status = ANY($%d)", len(args))
	}
	if len(filter.Relations) > 0 {
		args = append(args, stringsOf(filter.Relations))
		query += fmt.Sprintf(" AND r.type = ANY($%d)", len(args))
	}
	if filter.OrgOnly {
		query += " AND f.visibility = 'org' AND t.visibility = 'org'"
	}
	query += " ORDER BY r.from_id, r.to_id, r.type"
	if filter.Limit > 0 {
		args = append(args, filter.Limit)
		query += fmt.Sprintf(" LIMIT $%d", len(args))
	}
	if filter.Offset > 0 {
		args = append(args, filter.Offset)
		query += fmt.Sprintf(" OFFSET $%d", len(args))
	}
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, mapPgError("list relations", err)
	}
	relations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ports.ServerRelation, error) {
		return scanRelation(row)
	})
	if err != nil {
		return nil, mapPgError("list relations", err)
	}
	if relations == nil {
		relations = []ports.ServerRelation{}
	}
	return relations, nil
}

// GetRelation loads one visible relation.
func (s *Store) GetRelation(ctx context.Context, id int64) (ports.ServerRelation, error) {
	args := []any{}
	query := relationQuery(ports.RecordReaderFromContext(ctx), &args)
	args = append(args, id)
	query += fmt.Sprintf(" AND r.id = $%d", len(args))
	relation, err := scanRelation(s.pool.QueryRow(ctx, query, args...))
	if err != nil {
		return ports.ServerRelation{}, mapPgError("get relation", err)
	}
	return relation, nil
}

// LookupRecords resolves record ids of one project through the reader.
func (s *Store) LookupRecords(ctx context.Context, projectID string, ids []string) (map[string]ports.ServerRecordRef, error) {
	out := make(map[string]ports.ServerRecordRef, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	args := []any{projectID, ids}
	query := "SELECT k.kind, k.id, k.project_id, k.visibility, k.created_by FROM " + knowledgeRefs +
		" k WHERE k.project_id = $1 AND k.id = ANY($2)"
	if clause := visibilityClause(ports.RecordReaderFromContext(ctx), "k.", &args); clause != "" {
		query += " AND " + clause
	}
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, mapPgError("look up records", err)
	}
	defer rows.Close()
	for rows.Next() {
		var ref ports.ServerRecordRef
		var visibility string
		if err := rows.Scan(&ref.Kind, &ref.ID, &ref.ProjectID, &visibility, &ref.Owner); err != nil {
			return nil, mapPgError("look up records", err)
		}
		ref.Visibility = domain.Visibility(visibility).Effective()
		out[ref.ID] = ref
	}
	if err := rows.Err(); err != nil {
		return nil, mapPgError("look up records", err)
	}
	return out, nil
}

// ReplaceRelations replaces the caller-controlled relations of source. A row
// whose (target, verb) stays keeps its id and created_by and is updated in
// place; rows of other targets are not touched.
func (s *Store) ReplaceRelations(ctx context.Context, source ports.ServerRecordRef, replace []string, relations []ports.ServerRelation) error {
	targets := append([]string{}, replace...)
	keep := make([]string, 0, len(relations))
	for _, relation := range relations {
		keep = append(keep, relation.ToID+"\x1f"+string(relation.Relation))
	}
	actor := ports.ActorIDFromContext(ctx)
	now := s.nowUTC()
	return s.withTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM relations WHERE from_id = $1 AND to_id = ANY($2)
			AND NOT (to_id || chr(31) || type) = ANY($3)`,
			source.ID, nonNilStrings(targets), keep); err != nil {
			return mapPgError("replace relations", err)
		}
		for _, relation := range relations {
			verdict, err := marshalJSON(relationVerdict{JudgedAt: relation.JudgedAt, VerdictBy: relation.VerdictBy})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO relations (project_id, from_kind, from_id, to_kind, to_id, type, status,
				reason, confidence, verdict, created_by, created_at, updated_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $12)
				ON CONFLICT (from_id, to_id, type) DO UPDATE SET status = EXCLUDED.status, reason = EXCLUDED.reason,
					confidence = EXCLUDED.confidence, verdict = EXCLUDED.verdict, updated_at = EXCLUDED.updated_at
				WHERE (relations.status, relations.reason, relations.confidence, relations.verdict)
					IS DISTINCT FROM (EXCLUDED.status, EXCLUDED.reason, EXCLUDED.confidence, EXCLUDED.verdict)`,
				source.ProjectID, source.Kind, source.ID, relation.ToKind, relation.ToID, string(relation.Relation),
				string(relation.Status), relation.Reason, relation.Confidence, verdict, actor, now); err != nil {
				return mapPgError("replace relations", err)
			}
		}
		return nil
	})
}

const takeawayColumns = `data, created_by, visibility`

// takeawayData is the stored data of a takeaway: the domain takeaway plus the
// server-internal map of reinforcing users (ports.ServerTakeaway), under a
// key the domain type does not have. Rows without the key decode with a nil
// map.
type takeawayData struct {
	domain.Takeaway
	ReinforcedUsers map[string]string `json:"serverReinforcedUsers,omitempty"`
}

func encodeTakeaway(takeaway domain.Takeaway, users map[string]string) ([]byte, error) {
	raw, err := json.Marshal(takeawayData{Takeaway: takeaway, ReinforcedUsers: users})
	if err != nil {
		return nil, fmt.Errorf("encode takeaway: %w", err)
	}
	return raw, nil
}

func scanTakeaway(row rowScanner) (ports.ServerTakeaway, error) {
	var raw []byte
	var takeaway ports.ServerTakeaway
	var visibility string
	if err := row.Scan(&raw, &takeaway.CreatedBy, &visibility); err != nil {
		return ports.ServerTakeaway{}, err
	}
	var data takeawayData
	if err := json.Unmarshal(raw, &data); err != nil {
		return ports.ServerTakeaway{}, fmt.Errorf("decode takeaway: %w", err)
	}
	takeaway.Takeaway, takeaway.ReinforcedUsers = data.Takeaway, data.ReinforcedUsers
	takeaway.Visibility = domain.Visibility(visibility).Effective()
	return takeaway, nil
}

// CreateTakeaway inserts a takeaway create-only.
func (s *Store) CreateTakeaway(ctx context.Context, takeaway ports.ServerTakeaway) (ports.ServerTakeaway, error) {
	takeaway.Visibility = takeaway.Visibility.Effective()
	raw, err := encodeTakeaway(takeaway.Takeaway, takeaway.ReinforcedUsers)
	if err != nil {
		return ports.ServerTakeaway{}, err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO takeaways (id, project_id, scope, polarity, status, origin, fingerprint,
		data, created_by, visibility, created_at, updated_at, idempotency_key, request_hash)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		takeaway.ID, takeaway.ProjectID, string(takeaway.Scope), string(takeaway.Polarity), string(takeaway.Status),
		string(takeaway.Origin), takeaway.Fingerprint, raw, takeaway.CreatedBy, string(takeaway.Visibility),
		takeaway.CreatedAt.UTC(), takeaway.UpdatedAt.UTC(), takeaway.IdempotencyKey, takeaway.RequestHash)
	if err != nil {
		return ports.ServerTakeaway{}, mapPgError("create takeaway", err)
	}
	return takeaway, nil
}

// TakeawayByIdempotencyKey returns the takeaway createdBy created with key.
func (s *Store) TakeawayByIdempotencyKey(ctx context.Context, createdBy, key string) (ports.ServerTakeaway, error) {
	if key == "" {
		return ports.ServerTakeaway{}, domain.ErrNotFound
	}
	var hash string
	row := s.pool.QueryRow(ctx, `SELECT `+takeawayColumns+`, request_hash FROM takeaways
		WHERE created_by = $1 AND idempotency_key = $2`, createdBy, key)
	var raw []byte
	var takeaway ports.ServerTakeaway
	var visibility string
	if err := row.Scan(&raw, &takeaway.CreatedBy, &visibility, &hash); err != nil {
		return ports.ServerTakeaway{}, mapPgError("get takeaway by idempotency key", err)
	}
	if err := json.Unmarshal(raw, &takeaway.Takeaway); err != nil {
		return ports.ServerTakeaway{}, fmt.Errorf("decode takeaway: %w", err)
	}
	takeaway.Visibility = domain.Visibility(visibility).Effective()
	takeaway.IdempotencyKey, takeaway.RequestHash = key, hash
	return takeaway, nil
}

// GetTakeaway loads one takeaway through the reader's filter.
func (s *Store) GetTakeaway(ctx context.Context, id string) (ports.ServerTakeaway, error) {
	return getVisibleRow(ctx, s.pool, "takeaways", takeawayColumns, "get takeaway", id, scanTakeaway)
}

// ListTakeaways returns takeaways newest updated first.
func (s *Store) ListTakeaways(ctx context.Context, filter ports.ServerTakeawayFilter) ([]ports.ServerTakeaway, error) {
	args := []any{}
	query := "SELECT " + takeawayColumns + " FROM takeaways WHERE TRUE"
	add := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	if filter.ProjectID != "" {
		if filter.IncludeGlobal {
			query += " AND project_id IN (" + add(filter.ProjectID) + ", '')"
		} else {
			query += " AND project_id = " + add(filter.ProjectID)
		}
	}
	if filter.Scope != "" {
		query += " AND scope = " + add(string(filter.Scope))
	}
	if filter.Polarity != "" {
		query += " AND polarity = " + add(string(filter.Polarity))
	}
	if filter.Status != "" {
		query += " AND status = " + add(string(filter.Status))
	}
	if filter.CreatedBy != "" {
		query += " AND created_by = " + add(filter.CreatedBy)
	}
	// The producing session lives in the stored record (data); no column or
	// index, so this filter narrows rows the other conditions already chose.
	// A stored harness is not normalised on every write path, so it is
	// compared case-insensitively. The forms of one session are ORed.
	if matches := filter.SessionMatches(); len(matches) > 0 {
		forms := make([]string, 0, len(matches))
		for _, match := range matches {
			form := "data->>'session' = " + add(match.Session)
			if match.Harness != "" {
				form += " AND lower(data->>'harness') = " + add(strings.ToLower(match.Harness))
			}
			forms = append(forms, "("+form+")")
		}
		query += " AND (" + strings.Join(forms, " OR ") + ")"
	}
	order := " ORDER BY updated_at DESC, id"
	if filter.Query != "" {
		// The configuration of the record search (0007, 0018). Every filter
		// is in the WHERE clause, so ranking and LIMIT see visible rows only.
		tsquery := "websearch_to_tsquery('simple', " + add(filter.Query) + "::text)"
		query += " AND search_tsv @@ " + tsquery
		order = " ORDER BY ts_rank_cd(search_tsv, " + tsquery + ") DESC, updated_at DESC, id"
	}
	// The project part of the filter. It binds the caller's own takeaways
	// too: ownership lifts only the visibility rule (visibilityClause).
	var limits []string
	if filter.NoGlobal {
		limits = append(limits, "project_id <> ''")
	}
	if len(filter.Allowed) > 0 {
		limits = append(limits, "(project_id = '' OR project_id = ANY("+add(filter.Allowed)+"))")
	}
	if len(filter.Unreadable) > 0 {
		limits = append(limits, "(visibility = 'org' OR NOT project_id = ANY("+add(filter.Unreadable)+"))")
	}
	if len(limits) > 0 {
		query += " AND " + strings.Join(limits, " AND ")
	}
	if clause := visibilityClause(ports.RecordReaderFromContext(ctx), "", &args); clause != "" {
		query += " AND " + clause
	}
	query += order
	if filter.Limit > 0 {
		query += " LIMIT " + add(filter.Limit)
	}
	if filter.Offset > 0 {
		query += " OFFSET " + add(filter.Offset)
	}
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, mapPgError("list takeaways", err)
	}
	takeaways, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ports.ServerTakeaway, error) {
		return scanTakeaway(row)
	})
	if err != nil {
		return nil, mapPgError("list takeaways", err)
	}
	if takeaways == nil {
		takeaways = []ports.ServerTakeaway{}
	}
	return takeaways, nil
}

// UpdateTakeaway applies one compare-and-swap write in a transaction.
func (s *Store) UpdateTakeaway(ctx context.Context, id string, update ports.ServerTakeawayUpdate) (ports.ServerTakeaway, error) {
	next := update.Next
	now := s.nowUTC()
	var stored ports.ServerTakeaway
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		var current time.Time
		var owner, visibility string
		var storedUsers []byte
		if err := tx.QueryRow(ctx, `SELECT updated_at, created_by, visibility, data->'serverReinforcedUsers'
			FROM takeaways WHERE id = $1 FOR UPDATE`, id).
			Scan(&current, &owner, &visibility, &storedUsers); err != nil {
			return mapPgError("update takeaway", err)
		}
		users := update.ReinforcedUsers
		if users == nil && len(storedUsers) > 0 {
			if err := json.Unmarshal(storedUsers, &users); err != nil {
				return fmt.Errorf("decode takeaway reinforcing users: %w", err)
			}
		}
		raw, err := encodeTakeaway(next, users)
		if err != nil {
			return err
		}
		if !update.Expected.IsZero() && !update.Expected.UTC().Equal(current.UTC()) {
			return domain.NewRevisionConflictError(ports.RecordTakeaway, id, current.UTC())
		}
		if vote := update.Vote; vote != nil {
			tag, err := tx.Exec(ctx, `INSERT INTO takeaway_votes (takeaway_id, user_id, helpful, at) VALUES ($1, $2, $3, $4)
				ON CONFLICT (takeaway_id, user_id) DO NOTHING`, id, vote.UserID, vote.Helpful, now)
			if err != nil {
				return mapPgError("vote on takeaway", err)
			}
			if tag.RowsAffected() == 0 {
				return ports.ErrTakeawayAlreadyVoted
			}
		}
		if change := update.StatusChange; change != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO takeaway_status_log (takeaway_id, from_status, to_status, actor_id, reason, at)
				VALUES ($1, $2, $3, $4, $5, $6)`, id, string(change.From), string(change.To), update.ActorID, change.Reason, now); err != nil {
				return mapPgError("log takeaway status", err)
			}
		}
		if update.Visibility != "" {
			visibility = string(update.Visibility)
		}
		if _, err := tx.Exec(ctx, `UPDATE takeaways SET project_id = $2, scope = $3, polarity = $4, status = $5, origin = $6,
			fingerprint = $7, data = $8, visibility = $9, updated_at = $10 WHERE id = $1`,
			id, next.ProjectID, string(next.Scope), string(next.Polarity), string(next.Status), string(next.Origin),
			next.Fingerprint, raw, visibility, next.UpdatedAt.UTC()); err != nil {
			return mapPgError("update takeaway", err)
		}
		stored = ports.ServerTakeaway{Takeaway: next, CreatedBy: owner, Visibility: domain.Visibility(visibility).Effective(), ReinforcedUsers: users}
		return nil
	})
	if err != nil {
		return ports.ServerTakeaway{}, err
	}
	return stored, nil
}

// TakeawayStatusTrail returns the status trail of one takeaway, oldest first
// (operators and tests; no route reads it).
func (s *Store) TakeawayStatusTrail(ctx context.Context, id string) ([]ports.ServerTakeawayStatusChange, error) {
	rows, err := s.pool.Query(ctx, `SELECT from_status, to_status, reason, actor_id FROM takeaway_status_log WHERE takeaway_id = $1 ORDER BY id`, id)
	if err != nil {
		return nil, mapPgError("takeaway status trail", err)
	}
	trail, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ports.ServerTakeawayStatusChange, error) {
		var from, to, reason, actor string
		if err := row.Scan(&from, &to, &reason, &actor); err != nil {
			return ports.ServerTakeawayStatusChange{}, err
		}
		return ports.ServerTakeawayStatusChange{From: domain.TakeawayStatus(from), To: domain.TakeawayStatus(to), Reason: reason, ActorID: actor}, nil
	})
	if err != nil {
		return nil, mapPgError("takeaway status trail", err)
	}
	return trail, nil
}

func scanProposal(row rowScanner) (ports.ServerProposal, error) {
	var raw []byte
	var proposal ports.ServerProposal
	if err := row.Scan(&proposal.OwnerID, &raw); err != nil {
		return ports.ServerProposal{}, err
	}
	if err := json.Unmarshal(raw, &proposal.Proposal); err != nil {
		return ports.ServerProposal{}, fmt.Errorf("decode proposal: %w", err)
	}
	return proposal, nil
}

// proposalReadable applies the reader to a proposal: private to its owner.
func proposalReadable(ctx context.Context, ownerID string) bool {
	return ports.RecordReaderFromContext(ctx).CanSee(domain.VisibilityPrivate, ownerID)
}

// ListProposals returns the proposals of one owner and project.
func (s *Store) ListProposals(ctx context.Context, filter ports.ServerProposalFilter) ([]ports.ServerProposal, error) {
	if !proposalReadable(ctx, filter.OwnerID) {
		return []ports.ServerProposal{}, nil
	}
	args := []any{filter.OwnerID, filter.ProjectID}
	add := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	query := "SELECT created_by, data FROM proposals WHERE created_by = $1 AND project_id = $2"
	if len(filter.Statuses) > 0 {
		query += " AND status = ANY(" + add(stringsOf(filter.Statuses)) + ")"
	}
	if filter.Kind != "" {
		query += " AND kind = " + add(string(filter.Kind))
	}
	if filter.ConnectionID != "" {
		query += " AND connection_id = " + add(filter.ConnectionID)
	}
	if filter.Rule != "" {
		query += " AND rule = " + add(filter.Rule)
	}
	query += " ORDER BY updated_at DESC, id"
	if filter.Limit > 0 {
		query += " LIMIT " + add(filter.Limit)
	}
	if filter.Offset > 0 {
		query += " OFFSET " + add(filter.Offset)
	}
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, mapPgError("list proposals", err)
	}
	proposals, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ports.ServerProposal, error) {
		return scanProposal(row)
	})
	if err != nil {
		return nil, mapPgError("list proposals", err)
	}
	if proposals == nil {
		proposals = []ports.ServerProposal{}
	}
	return proposals, nil
}

// GetProposal loads one proposal of ownerID through the reader.
func (s *Store) GetProposal(ctx context.Context, ownerID, id string) (ports.ServerProposal, error) {
	if !proposalReadable(ctx, ownerID) {
		return ports.ServerProposal{}, fmt.Errorf("get proposal: %w", domain.ErrNotFound)
	}
	proposal, err := scanProposal(s.pool.QueryRow(ctx,
		`SELECT created_by, data FROM proposals WHERE created_by = $1 AND id = $2`, ownerID, id))
	if err != nil {
		return ports.ServerProposal{}, mapPgError("get proposal", err)
	}
	return proposal, nil
}

// WriteProposal runs plan on the stored proposal under a row lock.
func (s *Store) WriteProposal(ctx context.Context, ownerID, id, claim string, plan domain.ProposalPlan) (ports.ServerProposal, error) {
	if strings.TrimSpace(ownerID) == "" {
		return ports.ServerProposal{}, domain.NewValidationError("proposal.owner", "is required")
	}
	var stored ports.ServerProposal
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		current, err := lockProposalTx(ctx, tx, ownerID, id, claim, s.nowUTC())
		if err != nil {
			return err
		}
		next, write, err := plan(current)
		if err != nil {
			return err
		}
		stored = ports.ServerProposal{Proposal: next, OwnerID: ownerID}
		if !write {
			return nil
		}
		return upsertProposalTx(ctx, tx, ownerID, id, next)
	})
	if err != nil {
		return ports.ServerProposal{}, err
	}
	return stored, nil
}

// lockProposalTx locks one proposal of ownerID for the rest of tx and
// returns it (nil when there is none). It is ports.ErrProposalClaimed while
// another unexpired claim holds the proposal, and when the caller names a
// claim it no longer holds.
func lockProposalTx(ctx context.Context, tx pgx.Tx, ownerID, id, claim string, now time.Time) (*domain.Proposal, error) {
	current, claimed, err := lockProposalRowTx(ctx, tx, ownerID, id, claim, now)
	if err != nil {
		return nil, err
	}
	if claimed {
		return nil, ports.ErrProposalClaimed
	}
	return current, nil
}

// lockProposalRowTx takes the proposal's locks and loads it (nil when it does
// not exist). claimed reports what lockProposalTx refuses: another client
// holds an unexpired claim, or the caller names a claim it no longer holds.
// The caller decides; the promotion route answers an already promoted
// proposal before it looks at the claim.
func lockProposalRowTx(ctx context.Context, tx pgx.Tx, ownerID, id, claim string, now time.Time) (*domain.Proposal, bool, error) {
	// The advisory lock serialises the first write of an id, which has no
	// row to lock yet.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "proposal:"+ownerID+":"+id); err != nil {
		return nil, false, mapPgError("lock proposal", err)
	}
	// FOR UPDATE holds the row, so a claim cannot land between this check
	// and the write.
	var claimed bool
	err := tx.QueryRow(ctx, `SELECT coalesce(claim_token <> '' AND claim_token <> $3 AND claimed_until > $4, false)
			OR ($3 <> '' AND claim_token <> $3)
		FROM proposals WHERE created_by = $1 AND id = $2 FOR UPDATE`, ownerID, id, claim, now).Scan(&claimed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, mapPgError("check proposal claim", err)
	}
	existing, err := scanProposal(tx.QueryRow(ctx, `SELECT created_by, data FROM proposals WHERE created_by = $1 AND id = $2`, ownerID, id))
	switch {
	case err == nil:
		return &existing.Proposal, claimed, nil
	case errors.Is(err, pgx.ErrNoRows):
		return nil, claimed, nil
	default:
		return nil, false, mapPgError("load proposal", err)
	}
}

// upsertProposalTx stores proposal as ownerID's proposal id.
func upsertProposalTx(ctx context.Context, tx pgx.Tx, ownerID, id string, proposal domain.Proposal) error {
	raw, err := json.Marshal(proposal)
	if err != nil {
		return fmt.Errorf("encode proposal: %w", err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO proposals (created_by, id, project_id, kind, status, connection_id, rule, data, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (created_by, id) DO UPDATE SET project_id = EXCLUDED.project_id, kind = EXCLUDED.kind,
			status = EXCLUDED.status, connection_id = EXCLUDED.connection_id, rule = EXCLUDED.rule,
			data = EXCLUDED.data, updated_at = EXCLUDED.updated_at`,
		ownerID, id, proposal.ProjectID, string(proposal.Kind), string(proposal.StatusOrPending()), proposal.ConnectionID, proposal.Rule,
		raw, proposal.CreatedAt.UTC(), proposal.UpdatedAt.UTC())
	return mapPgError("write proposal", err)
}

// stringsOf converts a slice of string-typed values.
func stringsOf[T ~string](values []T) []string {
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = string(value)
	}
	return out
}

// ClaimProposal is the compare-and-set promotion claim: one UPDATE that
// succeeds only when no other unexpired claim holds the proposal.
func (s *Store) ClaimProposal(ctx context.Context, ownerID, projectID, id, token string, until time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE proposals SET claim_token = $4, claimed_until = $5
		WHERE created_by = $1 AND id = $2 AND project_id = $3
			AND (claim_token = '' OR claim_token = $4 OR claimed_until IS NULL OR claimed_until <= $6)`,
		ownerID, id, projectID, token, until.UTC(), s.nowUTC())
	if err != nil {
		return mapPgError("claim proposal", err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM proposals WHERE created_by = $1 AND id = $2 AND project_id = $3)`,
		ownerID, id, projectID).Scan(&exists); err != nil {
		return mapPgError("claim proposal", err)
	}
	if !exists {
		return domain.ErrNotFound
	}
	return ports.ErrProposalClaimed
}

// ReleaseProposal clears a claim token holds.
func (s *Store) ReleaseProposal(ctx context.Context, ownerID, id, token string) error {
	_, err := s.pool.Exec(ctx, `UPDATE proposals SET claim_token = '', claimed_until = NULL
		WHERE created_by = $1 AND id = $2 AND claim_token = $3`, ownerID, id, token)
	return mapPgError("release proposal", err)
}

// deleteRecordRelationsTx removes the relation rows from and to a record the
// transaction deletes, so a later record with the same id (another owner)
// never inherits them.
func deleteRecordRelationsTx(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `DELETE FROM relations WHERE from_id = $1 OR to_id = $1`, id)
	return mapPgError("delete record relations", err)
}

// deleteProjectProgramTx removes the relations, takeaways (their votes and
// status log cascade) and proposals of a project the transaction deletes.
// None of them has a foreign key to projects, so without this a restricted
// project's takeaways would outlive its access rows, and a later project
// with the same id would inherit them.
func deleteProjectProgramTx(ctx context.Context, tx pgx.Tx, projectID string) error {
	for _, statement := range []string{
		`DELETE FROM relations WHERE project_id = $1`,
		`DELETE FROM takeaways WHERE project_id = $1`,
		`DELETE FROM proposals WHERE project_id = $1`,
	} {
		if _, err := tx.Exec(ctx, statement, projectID); err != nil {
			return mapPgError("delete project program rows", err)
		}
	}
	return nil
}
