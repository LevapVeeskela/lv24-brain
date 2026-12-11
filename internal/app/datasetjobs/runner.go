// Package datasetjobs runs the dataset jobs of a server (spec S6 §8): one job
// at a time in the server process, oldest queued first, each bounded in time,
// cancellable, and swept away by retention when it expires.
//
// The queue lives in the store (domain.DatasetJob rows), so a job survives a
// restart while queued. A job that was running when the process stopped is
// marked failed (interrupted) when the next runner starts: no job stays
// running forever. Its partial files are removed by the cleanup function.
//
// The package knows nothing about HTTP, recipes or files: Execute builds the
// dataset and Cleanup removes a job's files.
package datasetjobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Store is the job table the runner needs.
type Store interface {
	GetDatasetJob(ctx context.Context, id string) (domain.DatasetJob, error)
	ListDatasetJobs(ctx context.Context, filter domain.DatasetJobFilter) ([]domain.DatasetJob, error)
	NextQueuedDatasetJob(ctx context.Context) (domain.DatasetJob, error)
	UpdateDatasetJob(ctx context.Context, id string, update domain.DatasetJobUpdate) (domain.DatasetJob, error)
	DeleteDatasetJob(ctx context.Context, id string) error
}

// Execute builds the dataset of one job. It must stop when ctx is cancelled.
// A *JobError names the failure code stored with the job; any other error is
// stored as internal (its message is logged, not stored).
type Execute func(ctx context.Context, job domain.DatasetJob) (domain.DatasetJobResult, error)

// Cleanup removes the files of a job; it must succeed when there are none.
type Cleanup func(jobID string) error

// FileJobs lists the ids of the jobs that have files (or a staging
// directory) on disk; the sweep removes those of jobs that have no row.
type FileJobs func() ([]string, error)

// JobError is a job failure with a code the API shows.
type JobError struct {
	Code    string
	Message string
	Err     error
}

func (e *JobError) Error() string {
	if e.Err != nil {
		return e.Code + ": " + e.Message + ": " + e.Err.Error()
	}
	return e.Code + ": " + e.Message
}

func (e *JobError) Unwrap() error { return e.Err }

// Defaults of a runner.
const (
	DefaultMaxDuration   = 30 * time.Minute
	DefaultSweepInterval = time.Hour
	// maxStoredMessage bounds the error message stored with a job.
	maxStoredMessage = 300
)

// Config configures a runner.
type Config struct {
	Store   Store
	Execute Execute
	Cleanup Cleanup
	// FileJobs, when set, lets the sweep remove the files of deleted jobs
	// (an account deleted with its jobs, a row removed by hand).
	FileJobs FileJobs
	// MaxDuration bounds one job; past it the job fails with timeout.
	MaxDuration time.Duration
	// SweepInterval is how often retention runs (and the queue is checked
	// without a wake-up).
	SweepInterval time.Duration
	Now           func() time.Time
	Logger        *slog.Logger
}

// Runner is the job queue of one server process.
type Runner struct {
	cfg  Config
	wake chan struct{}

	mu      sync.Mutex
	running string
	cancel  context.CancelCauseFunc
}

// errCancelled is the cause of a job context cancelled through Cancel.
var errCancelled = errors.New("dataset job cancelled")

// New returns a runner; Run starts it.
func New(cfg Config) *Runner {
	if cfg.MaxDuration <= 0 {
		cfg.MaxDuration = DefaultMaxDuration
	}
	if cfg.SweepInterval <= 0 {
		cfg.SweepInterval = DefaultSweepInterval
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Cleanup == nil {
		cfg.Cleanup = func(string) error { return nil }
	}
	return &Runner{cfg: cfg, wake: make(chan struct{}, 1)}
}

// Wake asks the runner to look at the queue now.
func (r *Runner) Wake() {
	if r == nil {
		return
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Cancel stops the job id if it is the one running. The caller has already
// moved the job to cancelled in the store.
func (r *Runner) Cancel(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running == id && r.cancel != nil {
		r.cancel(errCancelled)
	}
}

// Running returns the id of the running job, or "".
func (r *Runner) Running() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running
}

// Run recovers interrupted jobs, then runs queued jobs one at a time and the
// retention sweep until ctx is done.
func (r *Runner) Run(ctx context.Context) {
	if err := r.Recover(ctx); err != nil && ctx.Err() == nil {
		r.cfg.Logger.Error("dataset jobs: recovery failed", "error", err)
	}
	ticker := time.NewTicker(r.cfg.SweepInterval)
	defer ticker.Stop()
	r.Sweep(ctx)
	for {
		for r.RunNext(ctx) {
			if ctx.Err() != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
		case <-ticker.C:
			r.Sweep(ctx)
		}
	}
}

// Recover marks every running job failed (interrupted) and removes its
// files: a job runs only inside the process that started it, so at start a
// running row is an interrupted one.
func (r *Runner) Recover(ctx context.Context) error {
	jobs, err := r.cfg.Store.ListDatasetJobs(ctx, domain.DatasetJobFilter{Statuses: []domain.DatasetJobStatus{domain.DatasetJobRunning}})
	if err != nil {
		return err
	}
	for _, job := range jobs {
		now := r.cfg.Now().UTC()
		_, err := r.cfg.Store.UpdateDatasetJob(ctx, job.ID, domain.DatasetJobUpdate{
			From: []domain.DatasetJobStatus{domain.DatasetJobRunning}, Status: domain.DatasetJobFailed,
			ErrorCode: domain.DatasetJobErrInterrupted, ErrorMessage: "the server stopped while the job was running; create it again",
			FinishedAt: &now,
		})
		if err != nil && !errors.Is(err, domain.ErrConflict) && !errors.Is(err, domain.ErrNotFound) {
			return err
		}
		r.cleanup(job.ID)
		r.cfg.Logger.Warn("dataset job interrupted by a restart", "job_id", job.ID)
	}
	return nil
}

// RunNext claims the oldest queued job and runs it to the end. It reports
// whether a job was claimed.
func (r *Runner) RunNext(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	job, err := r.cfg.Store.NextQueuedDatasetJob(ctx)
	if errors.Is(err, domain.ErrNotFound) {
		return false
	}
	if err != nil {
		r.cfg.Logger.Error("dataset jobs: read the queue", "error", err)
		return false
	}
	started := r.cfg.Now().UTC()
	job, err = r.cfg.Store.UpdateDatasetJob(ctx, job.ID, domain.DatasetJobUpdate{
		From: []domain.DatasetJobStatus{domain.DatasetJobQueued}, Status: domain.DatasetJobRunning, StartedAt: &started,
	})
	if errors.Is(err, domain.ErrConflict) || errors.Is(err, domain.ErrNotFound) {
		return true // cancelled or deleted meanwhile: look again
	}
	if err != nil {
		r.cfg.Logger.Error("dataset jobs: claim", "job_id", job.ID, "error", err)
		return false
	}
	r.run(ctx, job)
	return true
}

func (r *Runner) run(ctx context.Context, job domain.DatasetJob) {
	jobCtx, cancel := context.WithCancelCause(ctx)
	jobCtx, stopTimer := context.WithTimeoutCause(jobCtx, r.cfg.MaxDuration, &JobError{Code: domain.DatasetJobErrTimeout,
		Message: fmt.Sprintf("the job ran longer than %s", r.cfg.MaxDuration)})
	r.mu.Lock()
	r.running, r.cancel = job.ID, cancel
	r.mu.Unlock()
	defer func() {
		stopTimer()
		cancel(nil)
		r.mu.Lock()
		r.running, r.cancel = "", nil
		r.mu.Unlock()
	}()
	result, err := r.execute(jobCtx, job)
	// A cancelled or timed-out job fails for that reason, whatever the build
	// returned on its way out.
	if jobCtx.Err() != nil && ctx.Err() == nil {
		err = context.Cause(jobCtx)
	}
	finished := r.cfg.Now().UTC()
	update := domain.DatasetJobUpdate{From: []domain.DatasetJobStatus{domain.DatasetJobRunning}, FinishedAt: &finished}
	switch {
	case err == nil:
		update.Status, update.Result = domain.DatasetJobSucceeded, &result
	case errors.Is(err, errCancelled):
		r.cleanup(job.ID)
		return // the cancel route already stored cancelled
	case ctx.Err() != nil:
		// The server is stopping: the job stays running and the next start
		// marks it interrupted. Its files go now.
		r.cleanup(job.ID)
		return
	default:
		code, message := failure(err)
		update.Status, update.ErrorCode, update.ErrorMessage = domain.DatasetJobFailed, code, message
		r.cleanup(job.ID)
		r.cfg.Logger.Warn("dataset job failed", "job_id", job.ID, "code", code, "error", err)
	}
	if _, err := r.cfg.Store.UpdateDatasetJob(context.WithoutCancel(ctx), job.ID, update); err != nil {
		// Cancelled or deleted while it finished: nothing of it may stay.
		r.cleanup(job.ID)
		if !errors.Is(err, domain.ErrConflict) && !errors.Is(err, domain.ErrNotFound) {
			r.cfg.Logger.Error("dataset jobs: store the outcome", "job_id", job.ID, "error", err)
		}
	}
}

// execute runs Execute and turns a panic into a failure, so one bad job does
// not stop the queue.
func (r *Runner) execute(ctx context.Context, job domain.DatasetJob) (result domain.DatasetJobResult, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = &JobError{Code: domain.DatasetJobErrInternal, Message: "the build failed unexpectedly",
				Err: fmt.Errorf("panic: %v", recovered)}
		}
	}()
	return r.cfg.Execute(ctx, job)
}

// failure turns an error into the stored code and message. Only a JobError's
// own message is stored; other errors may carry internals and are logged.
func failure(err error) (string, string) {
	var jobErr *JobError
	if errors.As(err, &jobErr) {
		message := jobErr.Message
		if len(message) > maxStoredMessage {
			message = message[:maxStoredMessage]
		}
		return jobErr.Code, message
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return domain.DatasetJobErrTimeout, "the job ran out of time"
	}
	return domain.DatasetJobErrInternal, "the build failed; see the server log"
}

func (r *Runner) cleanup(id string) {
	if err := r.cfg.Cleanup(id); err != nil {
		r.cfg.Logger.Error("dataset jobs: remove files", "job_id", id, "error", err)
	}
}

// Sweep deletes expired jobs that are not running, with their files, then
// the files of jobs that no longer have a row. It returns the number of
// expired jobs deleted.
func (r *Runner) Sweep(ctx context.Context) int {
	removed := r.sweepExpired(ctx)
	r.sweepOrphans(ctx)
	return removed
}

func (r *Runner) sweepExpired(ctx context.Context) int {
	now := r.cfg.Now().UTC()
	removed := 0
	for ctx.Err() == nil {
		jobs, err := r.cfg.Store.ListDatasetJobs(ctx, domain.DatasetJobFilter{ExpiredBefore: now,
			Statuses: []domain.DatasetJobStatus{domain.DatasetJobQueued, domain.DatasetJobSucceeded, domain.DatasetJobFailed, domain.DatasetJobCancelled},
			Limit:    100})
		if err != nil {
			r.cfg.Logger.Error("dataset jobs: retention", "error", err)
			return removed
		}
		if len(jobs) == 0 {
			return removed
		}
		progress := false
		for _, job := range jobs {
			if err := r.cfg.Cleanup(job.ID); err != nil {
				r.cfg.Logger.Error("dataset jobs: retention: remove files", "job_id", job.ID, "error", err)
				continue
			}
			if err := r.cfg.Store.DeleteDatasetJob(ctx, job.ID); err != nil && !errors.Is(err, domain.ErrNotFound) {
				r.cfg.Logger.Error("dataset jobs: retention: delete", "job_id", job.ID, "error", err)
				continue
			}
			removed++
			progress = true
		}
		if !progress {
			return removed
		}
	}
	return removed
}

// sweepOrphans removes the files of jobs that have no row. The running job
// is skipped: its row may be deleted while it runs, and the runner discards
// its files when it fails to store the outcome.
func (r *Runner) sweepOrphans(ctx context.Context) {
	if r.cfg.FileJobs == nil {
		return
	}
	ids, err := r.cfg.FileJobs()
	if err != nil {
		r.cfg.Logger.Error("dataset jobs: retention: list files", "error", err)
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		if id == r.Running() {
			continue
		}
		_, err := r.cfg.Store.GetDatasetJob(ctx, id)
		if !errors.Is(err, domain.ErrNotFound) {
			if err != nil {
				r.cfg.Logger.Error("dataset jobs: retention: read job", "job_id", id, "error", err)
			}
			continue
		}
		r.cleanup(id)
		r.cfg.Logger.Info("dataset jobs: removed the files of a deleted job", "job_id", id)
	}
}
