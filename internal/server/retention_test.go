package server

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/postgres"
)

func TestRetentionJobNilIsNoOp(t *testing.T) {
	var job *retentionJob
	done := make(chan struct{})
	go func() {
		job.Run(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("nil retention job must return immediately (memory mode)")
	}
}

func TestRetentionJobStopsOnCancel(t *testing.T) {
	job := &retentionJob{interval: time.Hour}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		job.Run(ctx)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("retention job must stop when its context is cancelled")
	}
}

func TestRetentionJobRunOnceAgainstPostgres(t *testing.T) {
	baseURL := os.Getenv(postgres.TestDatabaseURLEnv)
	if baseURL == "" {
		t.Skipf("%s is not set; skipping PostgreSQL integration test", postgres.TestDatabaseURLEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pg, err := postgres.Open(ctx, isolatedDatabaseURL(t, baseURL), postgres.Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(pg.Close)
	if _, err := pg.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	var logs bytes.Buffer
	job := newRetentionJob(pg, DefaultConfig(), slog.New(slog.NewTextHandler(&logs, nil)))
	before := time.Now().UTC().Add(-time.Second)
	job.runOnce(ctx)
	if !strings.Contains(logs.String(), "retention completed") {
		t.Fatalf("runOnce logs = %q, want a completed record", logs.String())
	}
	// The run is recorded for GET /v1/admin/status.
	last, err := pg.LastRetentionRun(ctx)
	if err != nil || last == nil {
		t.Fatalf("last run = %+v, %v", last, err)
	}
	if last.Outcome != postgres.RetentionCompleted || last.StartedAt.Before(before) || last.FinishedAt.Before(last.StartedAt) || last.Error != "" {
		t.Fatalf("last run = %+v", last)
	}
	// An outcome other than completed or failed is refused.
	if err := pg.RecordRetentionRun(ctx, postgres.RetentionRun{}); err == nil {
		t.Fatal("an empty outcome was recorded")
	}
}

func TestRetentionScheduleReportsTheNextRun(t *testing.T) {
	var none *retentionJob
	if none.schedule() != nil {
		t.Fatal("a nil job reports a schedule")
	}
	at := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	job := &retentionJob{interval: 6 * time.Hour, now: func() time.Time { return at }}
	if got := job.schedule(); got == nil || got.Interval != 6*time.Hour || got.NextRunAt != nil {
		t.Fatalf("before Run = %+v", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		job.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for job.schedule().NextRunAt == nil {
		if time.Now().After(deadline) {
			t.Fatal("Run did not set the next run")
		}
		time.Sleep(time.Millisecond)
	}
	if got := *job.schedule().NextRunAt; !got.Equal(at.Add(retentionInitialDelay)) {
		t.Fatalf("next run = %v", got)
	}
	cancel()
	<-done
	if job.schedule().NextRunAt != nil {
		t.Fatal("a stopped job still reports a next run")
	}
}

func TestRetentionErrorTextIsRedactedLikeTheLogs(t *testing.T) {
	jwt := fakeSecret("eyJ", "hbGciOiJIUzI1NiJ9", ".eyJ", "zdWIiOiJ1c2VyIn0", ".", "c2lnbmF0dXJlLXZhbHVl")
	got := retentionErrorText(errors.New("prune audit_events: upstream said " + jwt))
	if strings.Contains(got, jwt) || !strings.Contains(got, "[redacted]") || !strings.HasPrefix(got, "prune audit_events") {
		t.Fatalf("stored error = %q", got)
	}
	if got := retentionErrorText(errors.New("prune revisions: context deadline exceeded")); got != "prune revisions: context deadline exceeded" {
		t.Fatalf("plain error = %q", got)
	}
}
