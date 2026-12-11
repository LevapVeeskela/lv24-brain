package datasetjobs_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/app/datasetjobs"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The job queue on the in-memory store. Synthetic ids only.

var base = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

func queued(t *testing.T, store *httpapi.MemoryStore, id string, created time.Time) {
	t.Helper()
	_, err := store.CreateDatasetJob(context.Background(), domain.DatasetJob{
		ID: id, UserID: "user_1", Scope: domain.DatasetJobScopeMe, Status: domain.DatasetJobQueued,
		Request: domain.DatasetJobRequest{Recipe: "decision-rationale"}, CreatedAt: created, ExpiresAt: created.Add(7 * 24 * time.Hour),
	}, domain.DatasetQueueLimits{})
	if err != nil {
		t.Fatal(err)
	}
}

func status(t *testing.T, store *httpapi.MemoryStore, id string) domain.DatasetJob {
	t.Helper()
	job, err := store.GetDatasetJob(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

type cleanupLog struct {
	mu  sync.Mutex
	ids []string
}

func (c *cleanupLog) cleanup(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ids = append(c.ids, id)
	return nil
}

func (c *cleanupLog) has(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, got := range c.ids {
		if got == id {
			return true
		}
	}
	return false
}

func TestRunnerRunsQueuedJobsOldestFirstOneAtATime(t *testing.T) {
	// Arrange
	store := httpapi.NewMemoryStore()
	queued(t, store, "job_b", base.Add(time.Second))
	queued(t, store, "job_a", base)
	queued(t, store, "job_c", base.Add(2*time.Second))
	var running, peak atomic.Int32
	var order []string
	var mu sync.Mutex
	runner := datasetjobs.New(datasetjobs.Config{Store: store, Now: func() time.Time { return base },
		Execute: func(ctx context.Context, job domain.DatasetJob) (domain.DatasetJobResult, error) {
			now := running.Add(1)
			if now > peak.Load() {
				peak.Store(now)
			}
			defer running.Add(-1)
			mu.Lock()
			order = append(order, job.ID)
			mu.Unlock()
			if current := status(t, store, job.ID); current.Status != domain.DatasetJobRunning || current.StartedAt == nil {
				t.Errorf("job %s during the run = %+v", job.ID, current)
			}
			return domain.DatasetJobResult{Examples: 3, Train: 2, Validation: 1}, nil
		}})
	// Act
	for runner.RunNext(context.Background()) {
	}
	// Assert
	if fmt.Sprint(order) != "[job_a job_b job_c]" || peak.Load() != 1 {
		t.Fatalf("order = %v, peak = %d", order, peak.Load())
	}
	for _, id := range order {
		job := status(t, store, id)
		if job.Status != domain.DatasetJobSucceeded || job.Result == nil || job.Result.Examples != 3 || job.FinishedAt == nil {
			t.Fatalf("job %s = %+v", id, job)
		}
	}
}

func TestRunnerCancelStopsTheRunningJob(t *testing.T) {
	// Arrange
	store := httpapi.NewMemoryStore()
	queued(t, store, "job_a", base)
	files := &cleanupLog{}
	started := make(chan struct{})
	runner := datasetjobs.New(datasetjobs.Config{Store: store, Cleanup: files.cleanup,
		Execute: func(ctx context.Context, job domain.DatasetJob) (domain.DatasetJobResult, error) {
			close(started)
			<-ctx.Done()
			return domain.DatasetJobResult{}, ctx.Err()
		}})
	done := make(chan bool)
	go func() { done <- runner.RunNext(context.Background()) }()
	<-started
	// Act: the route moves the job to cancelled, then stops it.
	if _, err := store.UpdateDatasetJob(context.Background(), "job_a", domain.DatasetJobUpdate{
		From: []domain.DatasetJobStatus{domain.DatasetJobQueued, domain.DatasetJobRunning}, Status: domain.DatasetJobCancelled}); err != nil {
		t.Fatal(err)
	}
	if runner.Running() != "job_a" {
		t.Fatalf("running = %q", runner.Running())
	}
	runner.Cancel("job_a")
	// Assert
	if !<-done {
		t.Fatal("RunNext claimed nothing")
	}
	if job := status(t, store, "job_a"); job.Status != domain.DatasetJobCancelled {
		t.Fatalf("job = %+v", job)
	}
	if !files.has("job_a") || runner.Running() != "" {
		t.Fatalf("cleanup = %v, running = %q", files.ids, runner.Running())
	}
}

func TestRunnerTimeoutFailsTheJob(t *testing.T) {
	store := httpapi.NewMemoryStore()
	queued(t, store, "job_a", base)
	files := &cleanupLog{}
	runner := datasetjobs.New(datasetjobs.Config{Store: store, Cleanup: files.cleanup, MaxDuration: 20 * time.Millisecond,
		Execute: func(ctx context.Context, job domain.DatasetJob) (domain.DatasetJobResult, error) {
			<-ctx.Done()
			return domain.DatasetJobResult{}, ctx.Err()
		}})
	runner.RunNext(context.Background())
	job := status(t, store, "job_a")
	if job.Status != domain.DatasetJobFailed || job.ErrorCode != domain.DatasetJobErrTimeout || !files.has("job_a") {
		t.Fatalf("job = %+v, cleanup = %v", job, files.ids)
	}
}

func TestRunnerFailureStoresOnlyTheJobErrorMessage(t *testing.T) {
	store := httpapi.NewMemoryStore()
	queued(t, store, "job_a", base)
	queued(t, store, "job_b", base.Add(time.Second))
	queued(t, store, "job_c", base.Add(2*time.Second))
	runner := datasetjobs.New(datasetjobs.Config{Store: store,
		Execute: func(ctx context.Context, job domain.DatasetJob) (domain.DatasetJobResult, error) {
			switch job.ID {
			case "job_a":
				return domain.DatasetJobResult{}, &datasetjobs.JobError{Code: domain.DatasetJobErrConsent, Message: "no consent"}
			case "job_b":
				return domain.DatasetJobResult{}, errors.New("disk path /srv/synthetic/secret leaked")
			default:
				panic("synthetic panic")
			}
		}})
	for runner.RunNext(context.Background()) {
	}
	if job := status(t, store, "job_a"); job.ErrorCode != domain.DatasetJobErrConsent || job.ErrorMessage != "no consent" {
		t.Fatalf("job_a = %+v", job)
	}
	if job := status(t, store, "job_b"); job.ErrorCode != domain.DatasetJobErrInternal || job.ErrorMessage == "" ||
		job.ErrorMessage == "disk path /srv/synthetic/secret leaked" {
		t.Fatalf("job_b = %+v", job)
	}
	if job := status(t, store, "job_c"); job.Status != domain.DatasetJobFailed || job.ErrorCode != domain.DatasetJobErrInternal {
		t.Fatalf("job_c (panic) = %+v", job)
	}
}

func TestRunnerRecoverFailsJobsLeftRunningByARestart(t *testing.T) {
	// Arrange: a job claimed by a process that stopped, and one still queued.
	store := httpapi.NewMemoryStore()
	queued(t, store, "job_old", base)
	queued(t, store, "job_next", base.Add(time.Second))
	if _, err := store.UpdateDatasetJob(context.Background(), "job_old", domain.DatasetJobUpdate{Status: domain.DatasetJobRunning}); err != nil {
		t.Fatal(err)
	}
	files := &cleanupLog{}
	ran := make(chan string, 2)
	runner := datasetjobs.New(datasetjobs.Config{Store: store, Cleanup: files.cleanup, Now: func() time.Time { return base },
		Execute: func(ctx context.Context, job domain.DatasetJob) (domain.DatasetJobResult, error) {
			ran <- job.ID
			return domain.DatasetJobResult{}, nil
		}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	// Act: a new runner starts.
	go func() { runner.Run(ctx); close(done) }()
	got := <-ran
	cancel()
	<-done
	// Assert
	old := status(t, store, "job_old")
	if old.Status != domain.DatasetJobFailed || old.ErrorCode != domain.DatasetJobErrInterrupted || !files.has("job_old") {
		t.Fatalf("job_old = %+v", old)
	}
	if got != "job_next" {
		t.Fatalf("ran %q, want the queued job only", got)
	}
}

func TestRunnerStopMidJobLeavesItForRecovery(t *testing.T) {
	store := httpapi.NewMemoryStore()
	queued(t, store, "job_a", base)
	started := make(chan struct{})
	runner := datasetjobs.New(datasetjobs.Config{Store: store,
		Execute: func(ctx context.Context, job domain.DatasetJob) (domain.DatasetJobResult, error) {
			close(started)
			<-ctx.Done()
			return domain.DatasetJobResult{}, ctx.Err()
		}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { runner.RunNext(ctx); close(done) }()
	<-started
	cancel()
	<-done
	if job := status(t, store, "job_a"); job.Status != domain.DatasetJobRunning {
		t.Fatalf("job = %+v, want running until the next start", job)
	}
	if err := datasetjobs.New(datasetjobs.Config{Store: store}).Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if job := status(t, store, "job_a"); job.Status != domain.DatasetJobFailed || job.ErrorCode != domain.DatasetJobErrInterrupted {
		t.Fatalf("after recovery = %+v", job)
	}
}

func TestRunnerSweepRemovesExpiredJobsButNotRunningOnes(t *testing.T) {
	// Arrange
	store := httpapi.NewMemoryStore()
	queued(t, store, "job_expired", base.Add(-8*24*time.Hour))
	queued(t, store, "job_running", base.Add(-8*24*time.Hour))
	queued(t, store, "job_fresh", base)
	if _, err := store.UpdateDatasetJob(context.Background(), "job_running", domain.DatasetJobUpdate{Status: domain.DatasetJobRunning}); err != nil {
		t.Fatal(err)
	}
	files := &cleanupLog{}
	runner := datasetjobs.New(datasetjobs.Config{Store: store, Cleanup: files.cleanup, Now: func() time.Time { return base }})
	// Act
	removed := runner.Sweep(context.Background())
	// Assert
	if removed != 1 || !files.has("job_expired") {
		t.Fatalf("removed = %d, cleanup = %v", removed, files.ids)
	}
	if _, err := store.GetDatasetJob(context.Background(), "job_expired"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expired job still there: %v", err)
	}
	status(t, store, "job_running")
	status(t, store, "job_fresh")
}

func TestRunnerWakeRunsANewJob(t *testing.T) {
	store := httpapi.NewMemoryStore()
	ran := make(chan string, 1)
	runner := datasetjobs.New(datasetjobs.Config{Store: store, SweepInterval: time.Hour, Now: func() time.Time { return base },
		Execute: func(ctx context.Context, job domain.DatasetJob) (domain.DatasetJobResult, error) {
			ran <- job.ID
			return domain.DatasetJobResult{}, nil
		}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go runner.Run(ctx)
	queued(t, store, "job_a", base)
	runner.Wake()
	select {
	case id := <-ran:
		if id != "job_a" {
			t.Fatalf("ran %q", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the woken runner did not run the job")
	}
}

func TestRunnerRecoversAPanickingBuild(t *testing.T) {
	// Arrange
	store := httpapi.NewMemoryStore()
	queued(t, store, "job_panic", base)
	queued(t, store, "job_next", base.Add(time.Second))
	files := &cleanupLog{}
	runner := datasetjobs.New(datasetjobs.Config{Store: store, Cleanup: files.cleanup, Now: func() time.Time { return base },
		Execute: func(_ context.Context, job domain.DatasetJob) (domain.DatasetJobResult, error) {
			if job.ID == "job_panic" {
				panic("synthetic recipe failure")
			}
			return domain.DatasetJobResult{Examples: 1}, nil
		}})
	// Act
	for runner.RunNext(context.Background()) {
	}
	// Assert: the panic fails its job only; the queue goes on.
	failed := status(t, store, "job_panic")
	if failed.Status != domain.DatasetJobFailed || failed.ErrorCode != domain.DatasetJobErrInternal || !files.has("job_panic") {
		t.Fatalf("panicking job = %+v", failed)
	}
	if next := status(t, store, "job_next"); next.Status != domain.DatasetJobSucceeded {
		t.Fatalf("next job = %+v", next)
	}
}

func TestRunnerDiscardsTheFilesOfAJobDeletedWhileRunning(t *testing.T) {
	// Arrange: the row vanishes while the build runs (its account was
	// deleted).
	store := httpapi.NewMemoryStore()
	queued(t, store, "job_gone", base)
	files := &cleanupLog{}
	runner := datasetjobs.New(datasetjobs.Config{Store: store, Cleanup: files.cleanup, Now: func() time.Time { return base },
		Execute: func(ctx context.Context, job domain.DatasetJob) (domain.DatasetJobResult, error) {
			if err := store.DeleteDatasetJob(ctx, job.ID); err != nil {
				return domain.DatasetJobResult{}, err
			}
			return domain.DatasetJobResult{Examples: 1}, nil
		}})
	// Act
	runner.RunNext(context.Background())
	// Assert: no row, and the files were removed.
	if _, err := store.GetDatasetJob(context.Background(), "job_gone"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("row: %v", err)
	}
	if !files.has("job_gone") {
		t.Fatalf("cleanup = %v", files.ids)
	}
}

func TestRunnerSweepRemovesFilesOfJobsWithoutARow(t *testing.T) {
	// Arrange: files of a live job and of a deleted one.
	store := httpapi.NewMemoryStore()
	queued(t, store, "job_live", base)
	files := &cleanupLog{}
	runner := datasetjobs.New(datasetjobs.Config{Store: store, Cleanup: files.cleanup, Now: func() time.Time { return base },
		FileJobs: func() ([]string, error) { return []string{"job_live", "job_orphan"}, nil }})
	// Act
	runner.Sweep(context.Background())
	// Assert
	if !files.has("job_orphan") || files.has("job_live") {
		t.Fatalf("cleanup = %v", files.ids)
	}
}
