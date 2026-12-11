package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Dataset jobs and the user dataset consent (S6 §7, §8; migration 0020).

const datasetJobColumns = `id, user_id, scope, status, projects, request, reason, error_code, error_message,
	result, created_at, started_at, finished_at, expires_at`

// GetDatasetConsent returns a user's dataset consent.
func (s *Store) GetDatasetConsent(ctx context.Context, userID string) (domain.DatasetConsent, error) {
	var consent string
	err := s.pool.QueryRow(ctx, `SELECT dataset_consent FROM users WHERE id = $1`, userID).Scan(&consent)
	if err != nil {
		return "", mapPgError("get dataset consent", err)
	}
	return domain.DatasetConsent(consent), nil
}

// SetDatasetConsent sets a user's dataset consent.
func (s *Store) SetDatasetConsent(ctx context.Context, userID string, consent domain.DatasetConsent) error {
	if !consent.Valid() {
		return domain.NewValidationError("datasetConsent", "must be none, own or org")
	}
	tag, err := s.pool.Exec(ctx, `UPDATE users SET dataset_consent = $2 WHERE id = $1`, userID, string(consent))
	if err != nil {
		return mapPgError("set dataset consent", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set dataset consent: %w", domain.ErrNotFound)
	}
	return nil
}

// ListDatasetConsents returns the consent of every user whose consent is not
// none, keyed by user id.
func (s *Store) ListDatasetConsents(ctx context.Context) (map[string]domain.DatasetConsent, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, dataset_consent FROM users WHERE dataset_consent <> 'none'`)
	if err != nil {
		return nil, mapPgError("list dataset consents", err)
	}
	defer rows.Close()
	out := map[string]domain.DatasetConsent{}
	for rows.Next() {
		var id, consent string
		if err := rows.Scan(&id, &consent); err != nil {
			return nil, mapPgError("scan dataset consent", err)
		}
		out[id] = domain.DatasetConsent(consent)
	}
	return out, mapPgError("list dataset consents", rows.Err())
}

// CreateDatasetJob inserts a job unless the open (queued or running) jobs
// would exceed limits. One advisory lock serialises every create, so the
// count and the insert are one atomic step across server processes.
func (s *Store) CreateDatasetJob(ctx context.Context, job domain.DatasetJob, limits domain.DatasetQueueLimits) (domain.DatasetJob, error) {
	if err := job.Validate(); err != nil {
		return domain.DatasetJob{}, err
	}
	request, err := json.Marshal(job.Request)
	if err != nil {
		return domain.DatasetJob{}, err
	}
	result, err := marshalJobResult(job.Result)
	if err != nil {
		return domain.DatasetJob{}, err
	}
	projects := job.Projects
	if projects == nil {
		projects = []string{}
	}
	err = s.withTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, datasetQueueLockSQL); err != nil {
			return mapPgError("lock dataset queue", err)
		}
		if err := datasetQueueRoom(ctx, tx, job.UserID, limits); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO dataset_jobs (id, user_id, scope, status, recipe, projects, request, reason,
			error_code, error_message, result, created_at, started_at, finished_at, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
			job.ID, job.UserID, string(job.Scope), string(job.Status), job.Request.Recipe, projects, request, job.Reason,
			job.ErrorCode, job.ErrorMessage, result, databaseTime(job.CreatedAt), optionalTime(job.StartedAt),
			optionalTime(job.FinishedAt), databaseTime(job.ExpiresAt))
		return mapPgError("create dataset job", err)
	})
	if err != nil {
		return domain.DatasetJob{}, err
	}
	return s.GetDatasetJob(ctx, job.ID)
}

// GetDatasetJob returns one job.
func (s *Store) GetDatasetJob(ctx context.Context, id string) (domain.DatasetJob, error) {
	job, err := scanDatasetJob(s.pool.QueryRow(ctx, `SELECT `+datasetJobColumns+` FROM dataset_jobs WHERE id = $1`, id))
	if err != nil {
		return domain.DatasetJob{}, mapPgError("get dataset job", err)
	}
	return job, nil
}

// ListDatasetJobs lists jobs newest first (the queue reads them oldest
// first: filter by status and reverse, or use NextQueuedDatasetJob).
func (s *Store) ListDatasetJobs(ctx context.Context, filter domain.DatasetJobFilter) ([]domain.DatasetJob, error) {
	where := []string{"TRUE"}
	args := []any{}
	add := func(clause string, value any) {
		args = append(args, value)
		where = append(where, fmt.Sprintf(clause, len(args)))
	}
	if filter.UserID != "" {
		add("user_id = $%d", filter.UserID)
	}
	if len(filter.Statuses) > 0 {
		statuses := make([]string, len(filter.Statuses))
		for i, status := range filter.Statuses {
			statuses[i] = string(status)
		}
		add("status = ANY($%d)", statuses)
	}
	if !filter.ExpiredBefore.IsZero() {
		add("expires_at < $%d", databaseTime(filter.ExpiredBefore))
	}
	if !filter.LiveAt.IsZero() {
		add("expires_at > $%d", databaseTime(filter.LiveAt))
	}
	limit := filter.Limit
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	args = append(args, limit, max(filter.Offset, 0))
	query := `SELECT ` + datasetJobColumns + ` FROM dataset_jobs WHERE ` + strings.Join(where, " AND ") +
		fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args))
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, mapPgError("list dataset jobs", err)
	}
	jobs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.DatasetJob, error) {
		return scanDatasetJob(row)
	})
	if err != nil {
		return nil, mapPgError("list dataset jobs", err)
	}
	return jobs, nil
}

// NextQueuedDatasetJob returns the oldest queued job.
func (s *Store) NextQueuedDatasetJob(ctx context.Context) (domain.DatasetJob, error) {
	job, err := scanDatasetJob(s.pool.QueryRow(ctx, `SELECT `+datasetJobColumns+` FROM dataset_jobs
		WHERE status = 'queued' ORDER BY created_at, id LIMIT 1`))
	if err != nil {
		return domain.DatasetJob{}, mapPgError("next queued dataset job", err)
	}
	return job, nil
}

// UpdateDatasetJob changes a job in one compare-and-set step: the job must be
// in one of update.From (any status when empty), else domain.ErrConflict.
func (s *Store) UpdateDatasetJob(ctx context.Context, id string, update domain.DatasetJobUpdate) (domain.DatasetJob, error) {
	if !update.Status.Valid() {
		return domain.DatasetJob{}, domain.NewValidationError("datasetJob.status", "is unknown")
	}
	result, err := marshalJobResult(update.Result)
	if err != nil {
		return domain.DatasetJob{}, err
	}
	from := make([]string, len(update.From))
	for i, status := range update.From {
		from[i] = string(status)
	}
	tag, err := s.pool.Exec(ctx, `UPDATE dataset_jobs SET status = $2, error_code = $3, error_message = $4,
		result = COALESCE($5, result), started_at = COALESCE($6, started_at), finished_at = COALESCE($7, finished_at)
		WHERE id = $1 AND (cardinality($8::text[]) = 0 OR status = ANY($8::text[]))`,
		id, string(update.Status), update.ErrorCode, update.ErrorMessage, result,
		optionalTime(update.StartedAt), optionalTime(update.FinishedAt), from)
	if err != nil {
		return domain.DatasetJob{}, mapPgError("update dataset job", err)
	}
	if tag.RowsAffected() == 0 {
		if _, err := s.GetDatasetJob(ctx, id); err != nil {
			return domain.DatasetJob{}, err
		}
		return domain.DatasetJob{}, fmt.Errorf("update dataset job: %w", domain.ErrConflict)
	}
	return s.GetDatasetJob(ctx, id)
}

// DeleteDatasetJob removes a job row.
func (s *Store) DeleteDatasetJob(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM dataset_jobs WHERE id = $1`, id)
	if err != nil {
		return mapPgError("delete dataset job", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("delete dataset job: %w", domain.ErrNotFound)
	}
	return nil
}

func marshalJobResult(result *domain.DatasetJobResult) ([]byte, error) {
	if result == nil {
		return nil, nil
	}
	return json.Marshal(result)
}

func optionalTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	value := databaseTime(*t)
	return &value
}

func scanDatasetJob(row pgx.Row) (domain.DatasetJob, error) {
	var (
		job                     domain.DatasetJob
		scope, status           string
		request, result         []byte
		created, expires        time.Time
		started, finished       *time.Time
		errorCode, errorMessage string
	)
	if err := row.Scan(&job.ID, &job.UserID, &scope, &status, &job.Projects, &request, &job.Reason, &errorCode,
		&errorMessage, &result, &created, &started, &finished, &expires); err != nil {
		return domain.DatasetJob{}, err
	}
	job.Scope, job.Status = domain.DatasetJobScope(scope), domain.DatasetJobStatus(status)
	job.ErrorCode, job.ErrorMessage = errorCode, errorMessage
	if err := json.Unmarshal(request, &job.Request); err != nil {
		return domain.DatasetJob{}, fmt.Errorf("decode dataset job request: %w", err)
	}
	if len(result) > 0 {
		job.Result = &domain.DatasetJobResult{}
		if err := json.Unmarshal(result, job.Result); err != nil {
			return domain.DatasetJob{}, fmt.Errorf("decode dataset job result: %w", err)
		}
	}
	job.CreatedAt, job.ExpiresAt = created.UTC(), expires.UTC()
	job.StartedAt, job.FinishedAt = utcPointer(started), utcPointer(finished)
	if job.Projects == nil {
		job.Projects = []string{}
	}
	return job, nil
}

func utcPointer(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	value := t.UTC()
	return &value
}

// datasetQueueLockSQL serialises job creation (the queue limits).
const datasetQueueLockSQL = `SELECT pg_advisory_xact_lock(hashtextextended('brain.dataset_jobs:queue', 0))`

// datasetQueueRoom returns domain.ErrDatasetQueueFull when one more open job
// of userID would exceed limits. The caller holds datasetQueueLockSQL.
func datasetQueueRoom(ctx context.Context, tx pgx.Tx, userID string, limits domain.DatasetQueueLimits) error {
	if limits.PerUser <= 0 && limits.PerServer <= 0 {
		return nil
	}
	var mine, open int
	err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE user_id = $1), count(*) FROM dataset_jobs
		WHERE status IN ('queued', 'running')`, userID).Scan(&mine, &open)
	if err != nil {
		return mapPgError("count open dataset jobs", err)
	}
	if (limits.PerUser > 0 && mine >= limits.PerUser) || (limits.PerServer > 0 && open >= limits.PerServer) {
		return domain.ErrDatasetQueueFull
	}
	return nil
}
