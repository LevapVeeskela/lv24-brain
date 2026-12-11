package httpapi

import (
	"context"
	"fmt"
	"slices"
	"sort"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// DatasetJobStore keeps dataset jobs and the users' dataset consent (S6 §7,
// §8; migration 0020). Jobs are server records, not knowledge: no
// visibility filter applies, the routes check ownership.
type DatasetJobStore interface {
	GetDatasetConsent(ctx context.Context, userID string) (domain.DatasetConsent, error)
	SetDatasetConsent(ctx context.Context, userID string, consent domain.DatasetConsent) error
	// ListDatasetConsents returns every user whose consent is not none.
	ListDatasetConsents(ctx context.Context) (map[string]domain.DatasetConsent, error)

	// CreateDatasetJob stores a queued job unless the open jobs would exceed
	// limits (domain.ErrDatasetQueueFull); the count and the insert are one
	// atomic step.
	CreateDatasetJob(ctx context.Context, job domain.DatasetJob, limits domain.DatasetQueueLimits) (domain.DatasetJob, error)
	GetDatasetJob(ctx context.Context, id string) (domain.DatasetJob, error)
	// ListDatasetJobs lists jobs newest first.
	ListDatasetJobs(ctx context.Context, filter domain.DatasetJobFilter) ([]domain.DatasetJob, error)
	// NextQueuedDatasetJob returns the oldest queued job (domain.ErrNotFound
	// when none).
	NextQueuedDatasetJob(ctx context.Context) (domain.DatasetJob, error)
	// UpdateDatasetJob is a compare-and-set on the status: the job must be in
	// one of update.From (any when empty), else domain.ErrConflict.
	UpdateDatasetJob(ctx context.Context, id string, update domain.DatasetJobUpdate) (domain.DatasetJob, error)
	DeleteDatasetJob(ctx context.Context, id string) error
}

// memDatasets is the in-memory dataset job table.
type memDatasets struct {
	consent map[string]domain.DatasetConsent
	jobs    map[string]domain.DatasetJob
}

func (m *MemoryStore) datasetState() *memDatasets {
	if m.datasets == nil {
		m.datasets = &memDatasets{consent: map[string]domain.DatasetConsent{}, jobs: map[string]domain.DatasetJob{}}
	}
	return m.datasets
}

// GetDatasetConsent returns a user's consent (none when never set).
func (m *MemoryStore) GetDatasetConsent(_ context.Context, userID string) (domain.DatasetConsent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[userID]; !ok {
		return "", domain.ErrNotFound
	}
	if consent, ok := m.datasetState().consent[userID]; ok {
		return consent, nil
	}
	return domain.DatasetConsentNone, nil
}

// SetDatasetConsent sets a user's consent.
func (m *MemoryStore) SetDatasetConsent(_ context.Context, userID string, consent domain.DatasetConsent) error {
	if !consent.Valid() {
		return domain.NewValidationError("datasetConsent", "must be none, own or org")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[userID]; !ok {
		return domain.ErrNotFound
	}
	m.datasetState().consent[userID] = consent
	return nil
}

// ListDatasetConsents returns every user whose consent is not none.
func (m *MemoryStore) ListDatasetConsents(context.Context) (map[string]domain.DatasetConsent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]domain.DatasetConsent{}
	for id, consent := range m.datasetState().consent {
		if _, ok := m.users[id]; ok && consent != domain.DatasetConsentNone {
			out[id] = consent
		}
	}
	return out, nil
}

// CreateDatasetJob stores a new job; the queue limits are checked under the
// store lock.
func (m *MemoryStore) CreateDatasetJob(_ context.Context, job domain.DatasetJob, limits domain.DatasetQueueLimits) (domain.DatasetJob, error) {
	if err := job.Validate(); err != nil {
		return domain.DatasetJob{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.datasetState()
	if _, exists := state.jobs[job.ID]; exists {
		return domain.DatasetJob{}, domain.ErrConflict
	}
	if datasetQueueFull(state.jobs, job.UserID, limits) {
		return domain.DatasetJob{}, domain.ErrDatasetQueueFull
	}
	job = cloneDatasetJob(job)
	state.jobs[job.ID] = job
	return cloneDatasetJob(job), nil
}

// GetDatasetJob returns one job.
func (m *MemoryStore) GetDatasetJob(_ context.Context, id string) (domain.DatasetJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.datasetState().jobs[id]
	if !ok {
		return domain.DatasetJob{}, domain.ErrNotFound
	}
	return cloneDatasetJob(job), nil
}

// ListDatasetJobs lists jobs newest first.
func (m *MemoryStore) ListDatasetJobs(_ context.Context, filter domain.DatasetJobFilter) ([]domain.DatasetJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.DatasetJob
	for _, job := range m.datasetState().jobs {
		if filter.UserID != "" && job.UserID != filter.UserID {
			continue
		}
		if len(filter.Statuses) > 0 && !slices.Contains(filter.Statuses, job.Status) {
			continue
		}
		if !filter.ExpiredBefore.IsZero() && !job.ExpiresAt.Before(filter.ExpiredBefore) {
			continue
		}
		if !filter.LiveAt.IsZero() && job.Expired(filter.LiveAt) {
			continue
		}
		out = append(out, cloneDatasetJob(job))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return datasetJobPage(out, filter.Limit, filter.Offset), nil
}

func datasetJobPage[T any](items []T, limit, offset int) []T {
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	offset = max(offset, 0)
	if offset >= len(items) {
		return []T{}
	}
	return items[offset:min(len(items), offset+limit)]
}

// NextQueuedDatasetJob returns the oldest queued job.
func (m *MemoryStore) NextQueuedDatasetJob(_ context.Context) (domain.DatasetJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var next *domain.DatasetJob
	for _, job := range m.datasetState().jobs {
		if job.Status != domain.DatasetJobQueued {
			continue
		}
		if next == nil || job.CreatedAt.Before(next.CreatedAt) || (job.CreatedAt.Equal(next.CreatedAt) && job.ID < next.ID) {
			candidate := job
			next = &candidate
		}
	}
	if next == nil {
		return domain.DatasetJob{}, domain.ErrNotFound
	}
	return cloneDatasetJob(*next), nil
}

// UpdateDatasetJob is a compare-and-set on the job status.
func (m *MemoryStore) UpdateDatasetJob(_ context.Context, id string, update domain.DatasetJobUpdate) (domain.DatasetJob, error) {
	if !update.Status.Valid() {
		return domain.DatasetJob{}, domain.NewValidationError("datasetJob.status", "is unknown")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.datasetState()
	job, ok := state.jobs[id]
	if !ok {
		return domain.DatasetJob{}, domain.ErrNotFound
	}
	if len(update.From) > 0 && !slices.Contains(update.From, job.Status) {
		return domain.DatasetJob{}, fmt.Errorf("update dataset job: %w", domain.ErrConflict)
	}
	job.Status, job.ErrorCode, job.ErrorMessage = update.Status, update.ErrorCode, update.ErrorMessage
	if update.Result != nil {
		result := *update.Result
		job.Result = &result
	}
	if update.StartedAt != nil {
		started := update.StartedAt.UTC()
		job.StartedAt = &started
	}
	if update.FinishedAt != nil {
		finished := update.FinishedAt.UTC()
		job.FinishedAt = &finished
	}
	state.jobs[id] = job
	return cloneDatasetJob(job), nil
}

// DeleteDatasetJob removes a job.
func (m *MemoryStore) DeleteDatasetJob(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.datasetState()
	if _, ok := state.jobs[id]; !ok {
		return domain.ErrNotFound
	}
	delete(state.jobs, id)
	return nil
}

func cloneDatasetJob(job domain.DatasetJob) domain.DatasetJob {
	job.Projects = slices.Clone(job.Projects)
	if job.Projects == nil {
		job.Projects = []string{}
	}
	job.Request.Filter.Projects = slices.Clone(job.Request.Filter.Projects)
	job.Request.Filter.Kinds = slices.Clone(job.Request.Filter.Kinds)
	if job.Result != nil {
		result := *job.Result
		result.Manifest = slices.Clone(result.Manifest)
		job.Result = &result
	}
	if job.StartedAt != nil {
		started := *job.StartedAt
		job.StartedAt = &started
	}
	if job.FinishedAt != nil {
		finished := *job.FinishedAt
		job.FinishedAt = &finished
	}
	return job
}

// datasetQueueFull reports whether one more open job of userID would exceed
// limits.
func datasetQueueFull(jobs map[string]domain.DatasetJob, userID string, limits domain.DatasetQueueLimits) bool {
	mine, open := 0, 0
	for _, job := range jobs {
		if job.Status.Terminal() {
			continue
		}
		open++
		if job.UserID == userID {
			mine++
		}
	}
	return (limits.PerUser > 0 && mine >= limits.PerUser) || (limits.PerServer > 0 && open >= limits.PerServer)
}

// deleteUserDatasets removes a deleted user's jobs and consent (the
// PostgreSQL foreign key cascades the same way). The caller holds m.mu.
func (m *MemoryStore) deleteUserDatasets(userID string) {
	if m.datasets == nil {
		return
	}
	delete(m.datasets.consent, userID)
	for id, job := range m.datasets.jobs {
		if job.UserID == userID {
			delete(m.datasets.jobs, id)
		}
	}
}
