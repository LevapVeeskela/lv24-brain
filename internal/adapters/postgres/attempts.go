package postgres

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const attemptColumns = `id, project_id, title, hypothesis, result, reason, permalink, origin, reviewed, trust, session, harness, last_session, last_harness, revision, created_at, updated_at, created_by, visibility`

// AttemptRecord is an attempt plus its current server revision.
type AttemptRecord struct {
	domain.Attempt
	Revision int64 `json:"revision"`
	// CreatedBy is the owning user's ID from ports.ActorIDFromContext at
	// creation; immutable afterwards.
	CreatedBy string `json:"createdBy,omitempty"`
	// Visibility is who may read the record (S4 §5); "" reads as project.
	Visibility domain.Visibility `json:"visibility,omitempty"`
}

// CreateAttempt inserts an attempt record.
func (s *Store) CreateAttempt(ctx context.Context, attempt domain.Attempt) (AttemptRecord, domain.SyncRevision, error) {
	record, at, err := s.prepareAttempt(ctx, attempt)
	if err != nil {
		return AttemptRecord{}, domain.SyncRevision{}, err
	}
	var revision domain.SyncRevision
	err = s.withTx(ctx, func(tx pgx.Tx) error {
		revision, err = insertAttemptTx(ctx, tx, &record, at)
		return err
	})
	if err != nil {
		return AttemptRecord{}, domain.SyncRevision{}, err
	}
	return record, revision, nil
}

// prepareAttempt fills the id, the timestamps and the owner of an attempt to
// create and validates it.
func (s *Store) prepareAttempt(ctx context.Context, attempt domain.Attempt) (AttemptRecord, time.Time, error) {
	if attempt.ID == "" {
		id, err := newID("attempt")
		if err != nil {
			return AttemptRecord{}, time.Time{}, err
		}
		attempt.ID = id
	}
	if err := attempt.Validate(); err != nil {
		return AttemptRecord{}, time.Time{}, err
	}

	at := s.nowUTC()
	if attempt.CreatedAt.IsZero() {
		attempt.CreatedAt = at
	} else {
		attempt.CreatedAt = databaseTime(attempt.CreatedAt)
	}
	attempt.UpdatedAt = at
	return AttemptRecord{Attempt: attempt, CreatedBy: ports.ActorIDFromContext(ctx), Visibility: ports.WriteVisibilityFromContext(ctx)}, at, nil
}

// insertAttemptTx writes a prepared attempt, its revision and its audit row
// in tx.
func insertAttemptTx(ctx context.Context, tx pgx.Tx, record *AttemptRecord, at time.Time) (domain.SyncRevision, error) {
	attempt := record.Attempt
	actor := ActorFromContext(ctx)
	revisionID, err := insertRevisionTx(ctx, tx, actor, "attempt", attempt.ID, recordStamp(attempt.ProjectID, record.Visibility, record.CreatedBy, nil), at)
	if err != nil {
		return domain.SyncRevision{}, err
	}
	record.Revision = revisionID
	if _, err := tx.Exec(
		ctx,
		`INSERT INTO attempts
			 (id, project_id, title, hypothesis, result, reason, permalink, origin, reviewed, trust, session, harness, last_session, last_harness, revision, created_at, updated_at, created_by, visibility)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)`,
		attempt.ID, attempt.ProjectID, attempt.Title, attempt.Hypothesis, attempt.Result,
		attempt.Reason, attempt.Permalink, attempt.Provenance.Origin, attempt.Provenance.Reviewed, attempt.Provenance.Trust,
		attempt.Provenance.Session, attempt.Provenance.Harness, attempt.Provenance.LastSession, attempt.Provenance.LastHarness,
		revisionID, attempt.CreatedAt, attempt.UpdatedAt, record.CreatedBy, record.Visibility,
	); err != nil {
		return domain.SyncRevision{}, mapPgError("create attempt", err)
	}
	if err := insertAuditTx(ctx, tx, auditEntry{
		Revision: revisionID, Actor: actor, Action: "attempt.create",
		EntityKind: "attempt", EntityID: attempt.ID, At: at,
	}); err != nil {
		return domain.SyncRevision{}, err
	}
	return RevisionFromValue(revisionID, at), nil
}

// AppendAttempt implements ports.Store by creating an attempt.
func (s *Store) AppendAttempt(ctx context.Context, attempt domain.Attempt) (domain.SyncRevision, error) {
	_, revision, err := s.CreateAttempt(ctx, attempt)
	return revision, err
}

// GetAttempt loads one attempt.
func (s *Store) GetAttempt(ctx context.Context, id string) (AttemptRecord, error) {
	if strings.TrimSpace(id) == "" {
		return AttemptRecord{}, domain.NewValidationError("attempt.id", "is required")
	}
	return getVisibleRow(ctx, s.pool, "attempts", attemptColumns, "get attempt", id, scanAttempt)
}

// ListAttempts returns attempts, newest first, optionally filtered by project.
func (s *Store) ListAttempts(ctx context.Context, opts ListOptions) ([]AttemptRecord, error) {
	query, args := knowledgeListQuery("attempts", attemptColumns, "updated_at", opts, ports.RecordReaderFromContext(ctx))
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, mapPgError("list attempts", err)
	}
	return collectRows(rows, scanAttempt)
}

// UpdateAttempt replaces the attempt title, hypothesis, result, reason and
// permalink. project_id is immutable. expected is the caller's last seen
// revision; zero skips the optimistic check.
func (s *Store) UpdateAttempt(ctx context.Context, attempt domain.Attempt, expected int64) (AttemptRecord, domain.SyncRevision, error) {
	if strings.TrimSpace(attempt.ID) == "" {
		return AttemptRecord{}, domain.SyncRevision{}, domain.NewValidationError("attempt.id", "is required")
	}
	if strings.TrimSpace(attempt.Title) == "" {
		return AttemptRecord{}, domain.SyncRevision{}, domain.NewValidationError("attempt.title", "is required")
	}

	at := s.nowUTC()
	actor := ActorFromContext(ctx)
	var record AttemptRecord
	var revision domain.SyncRevision

	err := s.withTx(ctx, func(tx pgx.Tx) error {
		// Lock the row first: the project (and the visibility the caller
		// publishes the event with, read back below) cannot change under a
		// concurrent share before this revision is written.
		access, err := lockEntityAccessTx(ctx, tx, "attempts", attempt.ID)
		if err != nil {
			return err
		}
		projectID := access.ProjectID
		revisionID, err := insertRevisionTx(ctx, tx, actor, "attempt", attempt.ID, projectDetail(projectID, nil), at)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(
			ctx,
			`UPDATE attempts
			 SET title = $1, hypothesis = $2, result = $3, reason = $4, permalink = $5,
			     revision = $6, updated_at = $7
			 WHERE id = $8 AND ($9 = 0 OR revision = $9)`,
			attempt.Title, attempt.Hypothesis, attempt.Result, attempt.Reason, attempt.Permalink,
			revisionID, at, attempt.ID, expected,
		)
		if err != nil {
			return mapPgError("update attempt", err)
		}
		if tag.RowsAffected() == 0 {
			return revisionConflict(ctx, tx, "attempts", attempt.ID, expected)
		}
		updated, err := getAttempt(ctx, tx, attempt.ID)
		if err != nil {
			return err
		}
		record = updated
		if err := insertAuditTx(ctx, tx, auditEntry{
			Revision: revisionID, Actor: actor, Action: "attempt.update",
			EntityKind: "attempt", EntityID: attempt.ID, At: at,
		}); err != nil {
			return err
		}
		revision = RevisionFromValue(revisionID, at)
		return nil
	})
	if err != nil {
		return AttemptRecord{}, domain.SyncRevision{}, err
	}
	return record, revision, nil
}

// DeleteAttempt removes an attempt with an optional optimistic revision check.
func (s *Store) DeleteAttempt(ctx context.Context, id string, expected int64) (domain.SyncRevision, error) {
	if strings.TrimSpace(id) == "" {
		return domain.SyncRevision{}, domain.NewValidationError("attempt.id", "is required")
	}
	at := s.nowUTC()
	actor := ActorFromContext(ctx)
	var revision domain.SyncRevision

	err := s.withTx(ctx, func(tx pgx.Tx) error {
		access, err := entityAccessTx(ctx, tx, "attempts", id)
		if err != nil {
			return err
		}
		revisionID, err := insertRevisionTx(ctx, tx, actor, "attempt", id, access.revisionDetail(), at)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM attempts WHERE id = $1 AND ($2 = 0 OR revision = $2)`, id, expected)
		if err != nil {
			return mapPgError("delete attempt", err)
		}
		if tag.RowsAffected() == 0 {
			return revisionConflict(ctx, tx, "attempts", id, expected)
		}
		if err := deleteRecordRelationsTx(ctx, tx, id); err != nil {
			return err
		}
		if err := insertAuditTx(ctx, tx, auditEntry{
			Revision: revisionID, Actor: actor, Action: "attempt.delete",
			EntityKind: "attempt", EntityID: id, At: at,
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

func getAttempt(ctx context.Context, q dbQuerier, id string) (AttemptRecord, error) {
	record, err := scanAttempt(q.QueryRow(ctx, `SELECT `+attemptColumns+` FROM attempts WHERE id = $1`, id))
	if err != nil {
		return AttemptRecord{}, mapPgError("get attempt", err)
	}
	return record, nil
}

func scanAttempt(row rowScanner) (AttemptRecord, error) {
	var record AttemptRecord
	if err := row.Scan(
		&record.ID, &record.ProjectID, &record.Title, &record.Hypothesis, &record.Result,
		&record.Reason, &record.Permalink, &record.Origin, &record.Reviewed, &record.Trust,
		&record.Session, &record.Harness, &record.LastSession, &record.LastHarness,
		&record.Revision, &record.CreatedAt, &record.UpdatedAt, &record.CreatedBy, &record.Visibility,
	); err != nil {
		return AttemptRecord{}, err
	}
	record.CreatedAt = record.CreatedAt.UTC()
	record.UpdatedAt = record.UpdatedAt.UTC()
	return record, nil
}
