package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/postgres"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The effective retention (S4 §7): the setting when set, else the
// environment value, else the built-in default.

func TestRetentionSettingDefaultsFromEnvironment(t *testing.T) {
	cfg := DefaultConfig()
	cfg.AuditRetention = 36 * time.Hour
	cfg.RevisionRetention = 0
	got := retentionSettingDefaults(cfg)
	if got[domain.SettingRetentionAuditDays] != 2 {
		t.Fatalf("audit days = %v, want 2 (rounded up)", got[domain.SettingRetentionAuditDays])
	}
	if _, ok := got[domain.SettingRetentionRevisionDays]; ok {
		t.Fatalf("a zero duration overrides the default: %v", got)
	}
	if _, err := domain.ResolveSettings(nil, retentionSettingDefaults(DefaultConfig())); err != nil {
		t.Fatalf("default config gives invalid setting defaults: %v", err)
	}
}

func TestSettingDaysPrefersTheSetValue(t *testing.T) {
	set, err := domain.ResolveSettings(map[string]any{domain.SettingRetentionAuditDays: float64(40)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := settingDays(set, domain.SettingRetentionAuditDays, time.Hour); got != 40*24*time.Hour {
		t.Fatalf("set = %v", got)
	}
	if got := settingDays(set, domain.SettingRetentionRevisionDays, time.Hour); got != time.Hour {
		t.Fatalf("unset = %v, want the fallback", got)
	}
}

func TestRetentionJobReadsSettingsAgainstPostgres(t *testing.T) {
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
	job := newRetentionJob(pg, DefaultConfig(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if audit, revisions := job.effectiveRetention(ctx); audit != job.auditRetention || revisions != job.revisionRetention {
		t.Fatalf("unset = %v %v, want the environment values", audit, revisions)
	}
	if _, err := pg.PutSetting(ctx, postgres.SettingChange{
		Key: domain.SettingRetentionAuditDays, Value: json.RawMessage(`30`), Action: "settings.changed",
	}); err != nil {
		t.Fatal(err)
	}
	if audit, revisions := job.effectiveRetention(ctx); audit != 30*24*time.Hour || revisions != job.revisionRetention {
		t.Fatalf("set = %v %v", audit, revisions)
	}
}
