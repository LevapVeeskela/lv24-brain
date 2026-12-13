package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/adapters/postgres"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const (
	// apiTokenExpiredGrace keeps expired API tokens visible to owners and
	// admins for this long after their expiry before they are removed.
	apiTokenExpiredGrace = 30 * 24 * time.Hour
	// retentionInitialDelay postpones the first run so startup stays quick.
	retentionInitialDelay = time.Minute
	// retentionRunTimeout bounds one sweep. A cut-off sweep resumes next run.
	retentionRunTimeout = 30 * time.Minute
)

// retentionJob periodically deletes data past its retention window. It runs
// only against PostgreSQL. Replicas coordinate through an advisory lock inside
// PruneRetained, so at most one sweep runs at a time.
type retentionJob struct {
	store             *postgres.Store
	auditRetention    time.Duration
	revisionRetention time.Duration
	// refreshLifetime is the maximum refresh-token lifetime. Auth tombstones
	// older than this cannot guard any token that is still valid.
	refreshLifetime time.Duration
	interval        time.Duration
	logger          *slog.Logger
	now             func() time.Time

	// mu guards nextRun, when this process's timer fires next (zero while
	// a sweep runs or after Run returned).
	mu      sync.Mutex
	nextRun time.Time
}

func newRetentionJob(store *postgres.Store, cfg Config, logger *slog.Logger) *retentionJob {
	return &retentionJob{
		store:             store,
		auditRetention:    cfg.AuditRetention,
		revisionRetention: cfg.RevisionRetention,
		refreshLifetime:   cfg.RefreshTTL,
		interval:          cfg.RetentionInterval,
		logger:            logger,
		now:               time.Now,
	}
}

// Run sweeps on a fixed interval until ctx is cancelled. A nil job is a no-op
// so memory-mode servers can call it unconditionally.
func (j *retentionJob) Run(ctx context.Context) {
	if j == nil {
		return
	}
	timer := time.NewTimer(retentionInitialDelay)
	defer timer.Stop()
	defer j.setNextRun(time.Time{})
	j.setNextRun(j.clock().Add(retentionInitialDelay))
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		j.setNextRun(time.Time{})
		j.runOnce(ctx)
		timer.Reset(j.interval)
		j.setNextRun(j.clock().Add(j.interval))
	}
}

// clock is j.now, or time.Now when unset.
func (j *retentionJob) clock() time.Time {
	if j.now == nil {
		return time.Now()
	}
	return j.now()
}

func (j *retentionJob) setNextRun(at time.Time) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.nextRun = at.UTC()
}

// schedule is the httpapi.Config.RetentionSchedule hook: the interval and
// this process's next run. A nil job (memory mode, retention disabled)
// reports nil.
func (j *retentionJob) schedule() *httpapi.RetentionSchedule {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	out := &httpapi.RetentionSchedule{Interval: j.interval}
	if !j.nextRun.IsZero() {
		next := j.nextRun
		out.NextRunAt = &next
	}
	return out
}

func (j *retentionJob) runOnce(ctx context.Context) {
	now := j.now().UTC()
	audit, revisions := j.effectiveRetention(ctx)
	policy := postgres.RetentionPolicy{
		Audit:         now.Add(-audit),
		AccessAudit:   now.Add(-audit),
		Revisions:     now.Add(-revisions),
		Revocations:   now.Add(-j.refreshLifetime),
		RefreshTokens: now,
		APITokens:     now.Add(-apiTokenExpiredGrace),
	}
	runCtx, cancel := context.WithTimeout(ctx, retentionRunTimeout)
	defer cancel()
	started := time.Now()
	result, err := j.store.PruneRetained(runCtx, policy)
	if !errors.Is(err, postgres.ErrRetentionBusy) {
		j.recordRun(ctx, now, result, err)
	}
	switch {
	case errors.Is(err, postgres.ErrRetentionBusy):
		j.logger.Debug("retention skipped: another replica is running it")
	case err != nil:
		j.logger.Error("retention failed",
			"error", err,
			"audit_events", result.AuditEvents,
			"access_audit", result.AccessAudit,
			"revisions", result.Revisions,
			"auth_revocations", result.Revocations,
			"refresh_tokens", result.RefreshTokens,
			"api_tokens", result.APITokens,
		)
	default:
		j.logger.Info("retention completed",
			"audit_events", result.AuditEvents,
			"access_audit", result.AccessAudit,
			"revisions", result.Revisions,
			"auth_revocations", result.Revocations,
			"refresh_tokens", result.RefreshTokens,
			"api_tokens", result.APITokens,
			"duration_ms", time.Since(started).Milliseconds(),
		)
	}
}

// retentionErrorText is the stored text of a failed run's error, redacted
// as the log ring redacts an error attribute (tokens, passwords, download
// links), since GET /v1/admin/status shows it.
func retentionErrorText(err error) string {
	if text, changed := redactError(err); changed {
		return text
	}
	return err.Error()
}

// recordRun stores the sweep as the last retention run for GET
// /v1/admin/status. The write is detached from the run's deadline, so a
// sweep cut by its timeout is still recorded; a failed write is logged
// only. A sweep that panics, or a process that dies during one, records
// nothing: the previous run's row stays, and its finishedAt shows how old
// it is.
func (j *retentionJob) recordRun(ctx context.Context, started time.Time, result postgres.RetentionResult, runErr error) {
	run := postgres.RetentionRun{
		StartedAt: started, FinishedAt: j.clock().UTC(), Outcome: postgres.RetentionCompleted, Removed: result,
	}
	if runErr != nil {
		run.Outcome, run.Error = postgres.RetentionFailed, retentionErrorText(runErr)
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := j.store.RecordRetentionRun(recordCtx, run); err != nil {
		j.logger.Warn("retention run not recorded", "error", err)
	}
}

// effectiveRetention returns the audit and revision retention of one sweep
// (S4 §7): the setting retention.audit_days / retention.revisions_days when
// set, else the environment value (BRAIN_AUDIT_RETENTION,
// BRAIN_REVISION_RETENTION), else the built-in default. An unreadable
// settings store keeps the environment values. retention.audit_days covers
// audit_events and access_audit.
func (j *retentionJob) effectiveRetention(ctx context.Context) (audit, revisions time.Duration) {
	audit, revisions = j.auditRetention, j.revisionRetention
	stored, err := j.store.ListSettings(ctx)
	if err != nil {
		j.logger.Warn("retention uses the environment values: settings unavailable", "error", err)
		return audit, revisions
	}
	values := make(map[string]any, len(stored))
	for _, setting := range stored {
		var value any
		if json.Unmarshal(setting.Value, &value) == nil {
			values[setting.Key] = value
		}
	}
	resolved, err := domain.ResolveSettings(values, nil)
	if err != nil {
		return audit, revisions
	}
	return settingDays(resolved, domain.SettingRetentionAuditDays, audit),
		settingDays(resolved, domain.SettingRetentionRevisionDays, revisions)
}

// settingDays is the retention of key when it is set, else fallback.
func settingDays(values domain.SettingValues, key string, fallback time.Duration) time.Duration {
	if _, set := values.Value(key); !set {
		return fallback
	}
	return time.Duration(values.Int(key)) * 24 * time.Hour
}

// retentionSettingDefaults are the environment retention values as setting
// defaults, so GET /v1/settings shows what applies while a key is unset
// (whole days, rounded up). A zero duration keeps the built-in default.
func retentionSettingDefaults(cfg Config) map[string]any {
	const day = 24 * time.Hour
	out := map[string]any{}
	for key, d := range map[string]time.Duration{
		domain.SettingRetentionAuditDays:    cfg.AuditRetention,
		domain.SettingRetentionRevisionDays: cfg.RevisionRetention,
	} {
		if d > 0 {
			out[key] = int(min((d+day-1)/day, 3650))
		}
	}
	return out
}
