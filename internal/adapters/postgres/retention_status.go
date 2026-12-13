package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Retention outcomes stored in retention_runs (migration 0023).
const (
	RetentionCompleted = "completed"
	RetentionFailed    = "failed"
	// maxRetentionErrorRunes bounds the stored error text of a failed run.
	maxRetentionErrorRunes = 500
)

// RetentionRun is the last finished retention sweep of any replica. Removed
// counts the rows deleted per table in that run (a failed run keeps what
// it removed before the error).
type RetentionRun struct {
	StartedAt  time.Time
	FinishedAt time.Time
	Outcome    string
	Removed    RetentionResult
	Error      string
}

type retentionRemoved struct {
	AuditEvents   int64 `json:"audit_events"`
	AccessAudit   int64 `json:"access_audit"`
	Revisions     int64 `json:"revisions"`
	Revocations   int64 `json:"auth_revocations"`
	RefreshTokens int64 `json:"refresh_tokens"`
	APITokens     int64 `json:"api_tokens"`
}

// RecordRetentionRun stores run as the last retention run, replacing the
// previous one (the table keeps one row).
func (s *Store) RecordRetentionRun(ctx context.Context, run RetentionRun) error {
	if run.Outcome != RetentionCompleted && run.Outcome != RetentionFailed {
		return fmt.Errorf("postgres: retention outcome %q is not completed or failed", run.Outcome)
	}
	removed, err := json.Marshal(retentionRemoved(run.Removed))
	if err != nil {
		return fmt.Errorf("postgres: encode retention counts: %w", err)
	}
	var errorText *string
	if run.Error != "" {
		text := truncateRunes(strings.ToValidUTF8(run.Error, "?"), maxRetentionErrorRunes)
		errorText = &text
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO retention_runs (id, started_at, finished_at, outcome, removed, error)
		VALUES (1, $1, $2, $3, $4, $5)
		ON CONFLICT (id) DO UPDATE SET started_at = EXCLUDED.started_at, finished_at = EXCLUDED.finished_at,
			outcome = EXCLUDED.outcome, removed = EXCLUDED.removed, error = EXCLUDED.error`,
		run.StartedAt.UTC(), run.FinishedAt.UTC(), run.Outcome, removed, errorText)
	return mapPgError("record retention run", err)
}

// LastRetentionRun returns the last recorded retention run; nil when none
// finished since migration 0023.
func (s *Store) LastRetentionRun(ctx context.Context) (*RetentionRun, error) {
	var run RetentionRun
	var removed []byte
	var errorText *string
	err := s.pool.QueryRow(ctx,
		`SELECT started_at, finished_at, outcome, removed, error FROM retention_runs WHERE id = 1`,
	).Scan(&run.StartedAt, &run.FinishedAt, &run.Outcome, &removed, &errorText)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, mapPgError("read retention run", err)
	}
	var counts retentionRemoved
	if err := json.Unmarshal(removed, &counts); err != nil {
		return nil, fmt.Errorf("postgres: decode retention counts: %w", err)
	}
	run.Removed = RetentionResult(counts)
	run.StartedAt, run.FinishedAt = run.StartedAt.UTC(), run.FinishedAt.UTC()
	if errorText != nil {
		run.Error = *errorText
	}
	return &run, nil
}

// StatusTables are the tables GET /v1/admin/status counts, in answer order:
// the knowledge and session tables, then those the retention job prunes.
var StatusTables = []string{
	"users", "projects", "notes", "decisions", "attempts", "handoffs",
	"machines", "work_sessions", "session_events", "takeaways", "proposals",
	"audit_events", "access_audit", "revisions", "auth_revocations", "refresh_tokens", "api_tokens",
}

// TableCount is the row count of one table, capped: AtLeast reports that
// the table holds more than Rows and counting stopped there. Unknown
// reports that this table's count failed (timed out or errored); Rows is
// then 0.
type TableCount struct {
	Table   string
	Rows    int64
	AtLeast bool
	Unknown bool
}

// statusCountStatementTimeout bounds each table count of CountStatusTables.
const statusCountStatementTimeout = "500ms"

// CountStatusTables counts the rows of every StatusTables table, each
// stopping after limit rows so a large table costs at most limit+1 row
// reads (a bounded scan, never a full count). The counts run in one
// read-only transaction with a statement timeout of
// statusCountStatementTimeout per count, each under its own savepoint: a
// table whose count fails, or that ctx no longer leaves time for, is
// reported Unknown and the others are still counted. The error is only for
// a transaction that cannot start. The names come from the fixed list
// above, never from input.
func (s *Store) CountStatusTables(ctx context.Context, limit int64) ([]TableCount, error) {
	if limit < 1 {
		return nil, errors.New("postgres: count limit must be positive")
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, mapPgError("count status tables", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '"+statusCountStatementTimeout+"'"); err != nil {
		return nil, mapPgError("count status tables", err)
	}
	out := make([]TableCount, 0, len(StatusTables))
	for _, table := range StatusTables {
		out = append(out, countStatusTable(ctx, tx, table, limit))
	}
	return out, nil
}

// countStatusTable counts one table under a savepoint, so a failure leaves
// the transaction usable for the next table.
func countStatusTable(ctx context.Context, tx pgx.Tx, table string, limit int64) TableCount {
	count := TableCount{Table: table}
	if ctx.Err() != nil {
		count.Unknown = true
		return count
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		count.Unknown = true
		return count
	}
	var rows int64
	query := fmt.Sprintf(`SELECT count(*) FROM (SELECT 1 FROM %s LIMIT $1) AS bounded`, pgx.Identifier{table}.Sanitize())
	if err := savepoint.QueryRow(ctx, query, limit+1).Scan(&rows); err != nil {
		_ = savepoint.Rollback(context.WithoutCancel(ctx))
		count.Unknown = true
		return count
	}
	if err := savepoint.Commit(ctx); err != nil {
		count.Unknown = true
		return count
	}
	count.Rows = rows
	if rows > limit {
		count.Rows, count.AtLeast = limit, true
	}
	return count
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
