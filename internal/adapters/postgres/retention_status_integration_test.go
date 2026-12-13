package postgres

import (
	"strings"
	"testing"
	"time"
)

func TestRetentionRunIsRecordedAndReplaced(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
	if last, err := store.LastRetentionRun(ctx); err != nil || last != nil {
		t.Fatalf("before any run = %+v, %v", last, err)
	}
	started := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	first := RetentionRun{
		StartedAt: started, FinishedAt: started.Add(time.Second), Outcome: RetentionCompleted,
		Removed: RetentionResult{AuditEvents: 3, AccessAudit: 1, Revisions: 2, Revocations: 4, RefreshTokens: 5, APITokens: 6},
	}
	if err := store.RecordRetentionRun(ctx, first); err != nil {
		t.Fatal(err)
	}
	if last, err := store.LastRetentionRun(ctx); err != nil || *last != first {
		t.Fatalf("first = %+v, %v", last, err)
	}
	// A failed run replaces it; the stored error is bounded.
	failed := RetentionRun{
		StartedAt: started.Add(time.Hour), FinishedAt: started.Add(time.Hour + time.Second), Outcome: RetentionFailed,
		Removed: RetentionResult{AuditEvents: 1}, Error: strings.Repeat("e", 900),
	}
	if err := store.RecordRetentionRun(ctx, failed); err != nil {
		t.Fatal(err)
	}
	last, err := store.LastRetentionRun(ctx)
	if err != nil || last.Outcome != RetentionFailed || len(last.Error) != maxRetentionErrorRunes || last.Removed.AuditEvents != 1 || last.Removed.APITokens != 0 {
		t.Fatalf("failed = %+v, %v", last, err)
	}
	if got := countRows(t, store, `SELECT count(*) FROM retention_runs`); got != 1 {
		t.Fatalf("retention_runs rows = %d", got)
	}
	if err := store.RecordRetentionRun(ctx, RetentionRun{Outcome: "skipped"}); err == nil {
		t.Fatal("an unknown outcome was recorded")
	}
}

func TestCountStatusTablesStopsAtTheLimit(t *testing.T) {
	store := newTestStore(t)
	ctx := t.Context()
	for range 3 {
		insertRevisionAt(t, store, time.Now())
	}
	counts, err := store.CountStatusTables(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != len(StatusTables) {
		t.Fatalf("counts = %+v", counts)
	}
	for i, count := range counts {
		if count.Table != StatusTables[i] {
			t.Fatalf("order: %d = %s", i, count.Table)
		}
		if count.Table == "revisions" && (count.Rows != 2 || !count.AtLeast) {
			t.Fatalf("revisions = %+v, want 2 and atLeast", count)
		}
		if count.Table == "access_audit" && (count.Rows != 0 || count.AtLeast) {
			t.Fatalf("access_audit = %+v", count)
		}
	}
	exact, err := store.CountStatusTables(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, count := range exact {
		if count.Table == "revisions" && (count.Rows < 3 || count.AtLeast) {
			t.Fatalf("revisions under a high limit = %+v", count)
		}
	}
	if _, err := store.CountStatusTables(ctx, 0); err == nil {
		t.Fatal("a zero limit was accepted")
	}
}

func TestCountStatusTablesReportsABlockedTableAsUnknown(t *testing.T) {
	// Arrange: another transaction holds an exclusive lock on notes, so its
	// count waits past the statement timeout.
	store := newTestStore(t)
	ctx := t.Context()
	locker, err := store.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Rollback(ctx) }()
	if _, err := locker.Exec(ctx, "LOCK TABLE notes IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	// Act
	started := time.Now()
	counts, err := store.CountStatusTables(ctx, 10)
	// Assert: notes is unknown, every other table is counted.
	if err != nil || len(counts) != len(StatusTables) {
		t.Fatalf("counts = %+v, %v", counts, err)
	}
	for _, count := range counts {
		if (count.Table == "notes") != count.Unknown {
			t.Fatalf("count = %+v", count)
		}
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("a blocked table held the counts for %s", elapsed)
	}
}
