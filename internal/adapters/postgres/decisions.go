package postgres

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const decisionColumns = `id, project_id, title, status, decision_context, alternatives, consequences, evidence, permalink, origin, reviewed, trust, session, harness, last_session, last_harness, revision, created_at, updated_at, created_by, visibility`

// DecisionRecord is a decision plus its current server revision.
type DecisionRecord struct {
	domain.Decision
	Revision int64 `json:"revision"`
	// CreatedBy is the owning user's ID from ports.ActorIDFromContext at
	// creation; immutable afterwards.
	CreatedBy string `json:"createdBy,omitempty"`
	// Visibility is who may read the record (S4 §5); "" reads as project.
	Visibility domain.Visibility `json:"visibility,omitempty"`
}

// CreateDecision inserts a decision. An empty status defaults to proposed.
func (s *Store) CreateDecision(ctx context.Context, decision domain.Decision) (DecisionRecord, domain.SyncRevision, error) {
	record, at, err := s.prepareDecision(ctx, decision)
	if err != nil {
		return DecisionRecord{}, domain.SyncRevision{}, err
	}
	var revision domain.SyncRevision
	err = s.withTx(ctx, func(tx pgx.Tx) error {
		revision, err = insertDecisionTx(ctx, tx, &record, at)
		return err
	})
	if err != nil {
		return DecisionRecord{}, domain.SyncRevision{}, err
	}
	return record, revision, nil
}

// prepareDecision fills the id, the default status, the timestamps and the
// owner of a decision to create and validates it.
func (s *Store) prepareDecision(ctx context.Context, decision domain.Decision) (DecisionRecord, time.Time, error) {
	if decision.ID == "" {
		id, err := newID("decision")
		if err != nil {
			return DecisionRecord{}, time.Time{}, err
		}
		decision.ID = id
	}
	if decision.Status == "" {
		decision.Status = domain.DecisionProposed
	}
	if err := decision.Validate(); err != nil {
		return DecisionRecord{}, time.Time{}, err
	}
	decision.Alternatives = nonNilStrings(decision.Alternatives)
	decision.Consequences = nonNilStrings(decision.Consequences)
	decision.Evidence = nonNilStrings(decision.Evidence)

	at := s.nowUTC()
	if decision.CreatedAt.IsZero() {
		decision.CreatedAt = at
	} else {
		decision.CreatedAt = databaseTime(decision.CreatedAt)
	}
	decision.UpdatedAt = at
	return DecisionRecord{Decision: decision, CreatedBy: ports.ActorIDFromContext(ctx), Visibility: ports.WriteVisibilityFromContext(ctx)}, at, nil
}

// insertDecisionTx writes a prepared decision, its revision and its audit row
// in tx.
func insertDecisionTx(ctx context.Context, tx pgx.Tx, record *DecisionRecord, at time.Time) (domain.SyncRevision, error) {
	decision := record.Decision
	actor := ActorFromContext(ctx)
	revisionID, err := insertRevisionTx(ctx, tx, actor, "decision", decision.ID, recordStamp(decision.ProjectID, record.Visibility, record.CreatedBy, map[string]any{"status": string(decision.Status)}), at)
	if err != nil {
		return domain.SyncRevision{}, err
	}
	record.Revision = revisionID
	if _, err := tx.Exec(
		ctx,
		`INSERT INTO decisions
			 (id, project_id, title, status, decision_context, alternatives, consequences, evidence, permalink, origin, reviewed, trust, session, harness, last_session, last_harness, revision, created_at, updated_at, created_by, visibility)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)`,
		decision.ID, decision.ProjectID, decision.Title, string(decision.Status), decision.Context,
		decision.Alternatives, decision.Consequences, decision.Evidence, decision.Permalink,
		decision.Provenance.Origin, decision.Provenance.Reviewed, decision.Provenance.Trust,
		decision.Provenance.Session, decision.Provenance.Harness, decision.Provenance.LastSession, decision.Provenance.LastHarness,
		revisionID, decision.CreatedAt, decision.UpdatedAt, record.CreatedBy, record.Visibility,
	); err != nil {
		return domain.SyncRevision{}, mapPgError("create decision", err)
	}
	if err := insertAuditTx(ctx, tx, auditEntry{
		Revision: revisionID, Actor: actor, Action: "decision.create",
		EntityKind: "decision", EntityID: decision.ID,
		Detail: map[string]any{"status": string(decision.Status)}, At: at,
	}); err != nil {
		return domain.SyncRevision{}, err
	}
	return RevisionFromValue(revisionID, at), nil
}

// AppendDecision implements ports.Store by creating a decision.
func (s *Store) AppendDecision(ctx context.Context, decision domain.Decision) (domain.SyncRevision, error) {
	_, revision, err := s.CreateDecision(ctx, decision)
	return revision, err
}

// GetDecision loads one decision.
func (s *Store) GetDecision(ctx context.Context, id string) (DecisionRecord, error) {
	if strings.TrimSpace(id) == "" {
		return DecisionRecord{}, domain.NewValidationError("decision.id", "is required")
	}
	return getVisibleRow(ctx, s.pool, "decisions", decisionColumns, "get decision", id, scanDecision)
}

// ListDecisions returns decisions, newest first, optionally filtered by
// project.
func (s *Store) ListDecisions(ctx context.Context, opts ListOptions) ([]DecisionRecord, error) {
	query, args := knowledgeListQuery("decisions", decisionColumns, "updated_at", opts, ports.RecordReaderFromContext(ctx))
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, mapPgError("list decisions", err)
	}
	return collectRows(rows, scanDecision)
}

// UpdateDecision replaces the decision title, status, context, alternatives,
// consequences, evidence and permalink. project_id is immutable. expected is
// the caller's last seen revision; zero skips the optimistic check.
func (s *Store) UpdateDecision(ctx context.Context, decision domain.Decision, expected int64) (DecisionRecord, domain.SyncRevision, error) {
	if strings.TrimSpace(decision.ID) == "" {
		return DecisionRecord{}, domain.SyncRevision{}, domain.NewValidationError("decision.id", "is required")
	}
	if strings.TrimSpace(decision.Title) == "" {
		return DecisionRecord{}, domain.SyncRevision{}, domain.NewValidationError("decision.title", "is required")
	}
	if decision.Status == "" {
		decision.Status = domain.DecisionProposed
	}
	if !decision.Status.Valid() {
		return DecisionRecord{}, domain.SyncRevision{}, domain.NewValidationError("decision.status", "unknown status")
	}
	decision.Alternatives = nonNilStrings(decision.Alternatives)
	decision.Consequences = nonNilStrings(decision.Consequences)
	decision.Evidence = nonNilStrings(decision.Evidence)

	at := s.nowUTC()
	actor := ActorFromContext(ctx)
	var record DecisionRecord
	var revision domain.SyncRevision

	err := s.withTx(ctx, func(tx pgx.Tx) error {
		// Lock the row first: the project (and the visibility the caller
		// publishes the event with, read back below) cannot change under a
		// concurrent share before this revision is written.
		access, err := lockEntityAccessTx(ctx, tx, "decisions", decision.ID)
		if err != nil {
			return err
		}
		projectID := access.ProjectID
		revisionID, err := insertRevisionTx(ctx, tx, actor, "decision", decision.ID, projectDetail(projectID, map[string]any{"status": string(decision.Status)}), at)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(
			ctx,
			`UPDATE decisions
			 SET title = $1, status = $2, decision_context = $3, alternatives = $4, consequences = $5,
			     evidence = $6, permalink = $7, revision = $8, updated_at = $9
			 WHERE id = $10 AND ($11 = 0 OR revision = $11)`,
			decision.Title, string(decision.Status), decision.Context, decision.Alternatives,
			decision.Consequences, decision.Evidence, decision.Permalink, revisionID, at,
			decision.ID, expected,
		)
		if err != nil {
			return mapPgError("update decision", err)
		}
		if tag.RowsAffected() == 0 {
			return revisionConflict(ctx, tx, "decisions", decision.ID, expected)
		}
		updated, err := getDecision(ctx, tx, decision.ID)
		if err != nil {
			return err
		}
		record = updated
		if err := insertAuditTx(ctx, tx, auditEntry{
			Revision: revisionID, Actor: actor, Action: "decision.update",
			EntityKind: "decision", EntityID: decision.ID,
			Detail: map[string]any{"status": string(decision.Status)}, At: at,
		}); err != nil {
			return err
		}
		revision = RevisionFromValue(revisionID, at)
		return nil
	})
	if err != nil {
		return DecisionRecord{}, domain.SyncRevision{}, err
	}
	return record, revision, nil
}

// DeleteDecision removes a decision with an optional optimistic revision check.
func (s *Store) DeleteDecision(ctx context.Context, id string, expected int64) (domain.SyncRevision, error) {
	if strings.TrimSpace(id) == "" {
		return domain.SyncRevision{}, domain.NewValidationError("decision.id", "is required")
	}
	at := s.nowUTC()
	actor := ActorFromContext(ctx)
	var revision domain.SyncRevision

	err := s.withTx(ctx, func(tx pgx.Tx) error {
		access, err := entityAccessTx(ctx, tx, "decisions", id)
		if err != nil {
			return err
		}
		revisionID, err := insertRevisionTx(ctx, tx, actor, "decision", id, access.revisionDetail(), at)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM decisions WHERE id = $1 AND ($2 = 0 OR revision = $2)`, id, expected)
		if err != nil {
			return mapPgError("delete decision", err)
		}
		if tag.RowsAffected() == 0 {
			return revisionConflict(ctx, tx, "decisions", id, expected)
		}
		if err := deleteRecordRelationsTx(ctx, tx, id); err != nil {
			return err
		}
		if err := insertAuditTx(ctx, tx, auditEntry{
			Revision: revisionID, Actor: actor, Action: "decision.delete",
			EntityKind: "decision", EntityID: id, At: at,
		}); err != nil {
			return err
		}
		revision = RevisionFromValue(revisionID, at)
		return nil
	})
	if err != nil {
		return domain.SyncRevision{}, err
	}
	return revision, nil
}

func getDecision(ctx context.Context, q dbQuerier, id string) (DecisionRecord, error) {
	record, err := scanDecision(q.QueryRow(ctx, `SELECT `+decisionColumns+` FROM decisions WHERE id = $1`, id))
	if err != nil {
		return DecisionRecord{}, mapPgError("get decision", err)
	}
	return record, nil
}

func scanDecision(row rowScanner) (DecisionRecord, error) {
	var record DecisionRecord
	var status string
	if err := row.Scan(
		&record.ID, &record.ProjectID, &record.Title, &status, &record.Context,
		&record.Alternatives, &record.Consequences, &record.Evidence, &record.Permalink,
		&record.Origin, &record.Reviewed, &record.Trust,
		&record.Session, &record.Harness, &record.LastSession, &record.LastHarness,
		&record.Revision, &record.CreatedAt, &record.UpdatedAt, &record.CreatedBy, &record.Visibility,
	); err != nil {
		return DecisionRecord{}, err
	}
	record.Status = domain.DecisionStatus(status)
	record.CreatedAt = record.CreatedAt.UTC()
	record.UpdatedAt = record.UpdatedAt.UTC()
	return record, nil
}
