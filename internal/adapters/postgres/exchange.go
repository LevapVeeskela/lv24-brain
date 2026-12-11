package postgres

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// CreateStateIfAbsent inserts project state only when the project has none
// (LvEF import, S4 §10): existing state is domain.ErrConflict and nothing,
// not even a revision, is written.
func (s *Store) CreateStateIfAbsent(ctx context.Context, state domain.State) (StateRecord, domain.SyncRevision, error) {
	if strings.TrimSpace(state.ProjectID) == "" {
		return StateRecord{}, domain.SyncRevision{}, domain.NewValidationError("state.projectId", "is required")
	}
	if err := state.Validate(); err != nil {
		return StateRecord{}, domain.SyncRevision{}, err
	}
	state.Active = nonNilStrings(state.Active)
	state.Blocked = nonNilStrings(state.Blocked)
	state.OpenQuestions = nonNilStrings(state.OpenQuestions)
	at := s.nowUTC()
	var freshUntil *time.Time
	if !state.FreshUntil.IsZero() {
		fresh := databaseTime(state.FreshUntil)
		freshUntil = &fresh
	}
	actor := ActorFromContext(ctx)
	var record StateRecord
	var revision domain.SyncRevision
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		revisionID, err := insertRevisionTx(ctx, tx, actor, "project_state", state.ProjectID, nil, at)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(
			ctx,
			`INSERT INTO project_state
			 (project_id, goal, active, blocked, next_action, open_questions, fresh_until, revision, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			 ON CONFLICT (project_id) DO NOTHING`,
			state.ProjectID, state.Goal, state.Active, state.Blocked, state.NextAction,
			state.OpenQuestions, freshUntil, revisionID, at,
		)
		if err != nil {
			return mapPgError("create project state", err)
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrConflict
		}
		if record, err = getState(ctx, tx, state.ProjectID); err != nil {
			return err
		}
		if err := insertAuditTx(ctx, tx, auditEntry{
			Revision: revisionID, Actor: actor, Action: "state.put",
			EntityKind: "project_state", EntityID: state.ProjectID, At: at,
		}); err != nil {
			return err
		}
		revision = RevisionFromValue(revisionID, at)
		return nil
	})
	if err != nil {
		return StateRecord{}, domain.SyncRevision{}, err
	}
	return record, revision, nil
}
