package serverstore

import (
	"context"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Dataset jobs and user dataset consent (S6 §7, §8): the PostgreSQL store
// works on domain types, so these pass through.

// GetDatasetConsent returns a user's dataset consent.
func (s *Store) GetDatasetConsent(ctx context.Context, userID string) (domain.DatasetConsent, error) {
	return s.pg.GetDatasetConsent(ctx, userID)
}

// SetDatasetConsent sets a user's dataset consent.
func (s *Store) SetDatasetConsent(ctx context.Context, userID string, consent domain.DatasetConsent) error {
	return s.pg.SetDatasetConsent(ctx, userID, consent)
}

// ListDatasetConsents returns every user whose consent is not none.
func (s *Store) ListDatasetConsents(ctx context.Context) (map[string]domain.DatasetConsent, error) {
	return s.pg.ListDatasetConsents(ctx)
}

// CreateDatasetJob inserts a job within the queue limits.
func (s *Store) CreateDatasetJob(ctx context.Context, job domain.DatasetJob, limits domain.DatasetQueueLimits) (domain.DatasetJob, error) {
	return s.pg.CreateDatasetJob(ctx, job, limits)
}

// GetDatasetJob returns one job.
func (s *Store) GetDatasetJob(ctx context.Context, id string) (domain.DatasetJob, error) {
	return s.pg.GetDatasetJob(ctx, id)
}

// ListDatasetJobs lists jobs newest first.
func (s *Store) ListDatasetJobs(ctx context.Context, filter domain.DatasetJobFilter) ([]domain.DatasetJob, error) {
	return s.pg.ListDatasetJobs(ctx, filter)
}

// NextQueuedDatasetJob returns the oldest queued job.
func (s *Store) NextQueuedDatasetJob(ctx context.Context) (domain.DatasetJob, error) {
	return s.pg.NextQueuedDatasetJob(ctx)
}

// UpdateDatasetJob changes a job's status with a compare-and-set.
func (s *Store) UpdateDatasetJob(ctx context.Context, id string, update domain.DatasetJobUpdate) (domain.DatasetJob, error) {
	return s.pg.UpdateDatasetJob(ctx, id, update)
}

// DeleteDatasetJob removes a job row.
func (s *Store) DeleteDatasetJob(ctx context.Context, id string) error {
	return s.pg.DeleteDatasetJob(ctx, id)
}
