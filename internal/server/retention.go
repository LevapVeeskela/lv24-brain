package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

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
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		j.runOnce(ctx)
		timer.Reset(j.interval)
	}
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
