package server

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/adapters/postgres"
	"github.com/levapveeskela/lv24-brain/internal/adapters/serverstore"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func bootstrapTestConfig() Config {
	cfg := DefaultConfig()
	cfg.BootstrapLogin = "bootstrap@example.test"
	cfg.BootstrapPassword = "bootstrap-password-1"
	cfg.PasswordParams = auth.Argon2Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1}
	return cfg
}

func promotionEvents(t *testing.T, store httpapi.Store) []httpapi.AuditEvent {
	t.Helper()
	events, err := store.ListAuditEvents(context.Background(), httpapi.AuditFilter{Action: domain.AuditSuperadminPromoted})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}
	return events
}

// TestBootstrapCreatesSuperadminOnFreshStore: a fresh server gets its
// bootstrap account as superadmin, and no promotion happens on any start.
func TestBootstrapCreatesSuperadminOnFreshStore(t *testing.T) {
	// Arrange
	store := httpapi.NewMemoryStore()
	cfg := bootstrapTestConfig()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Act
	for range 2 {
		if err := bootstrapAccounts(context.Background(), cfg, store, logger); err != nil {
			t.Fatalf("bootstrap: %v", err)
		}
	}

	// Assert
	record, err := store.GetUserByLogin(context.Background(), cfg.BootstrapLogin)
	if err != nil || record.Role != domain.RoleSuperadmin {
		t.Fatalf("bootstrap account = %+v, %v; want superadmin", record.Role, err)
	}
	if events := promotionEvents(t, store); len(events) != 0 {
		t.Fatalf("promotion events = %d, want 0", len(events))
	}
}

// TestBootstrapPromotesOldestAdminOnUpgrade: a store from before the role
// (bootstrap account already an admin) gets one promotion, audited, and the
// next start promotes nobody.
func TestBootstrapPromotesOldestAdminOnUpgrade(t *testing.T) {
	// Arrange
	store := httpapi.NewMemoryStore()
	cfg := bootstrapTestConfig()
	ctx := context.Background()
	existing, _, err := store.CreateUser(ctx, domain.User{Login: cfg.BootstrapLogin, Role: domain.RoleAdmin, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Act
	for range 2 {
		if err := bootstrapAccounts(ctx, cfg, store, logger); err != nil {
			t.Fatalf("bootstrap: %v", err)
		}
	}

	// Assert
	record, err := store.GetUser(ctx, existing.ID)
	if err != nil || record.Role != domain.RoleSuperadmin {
		t.Fatalf("upgraded admin = %+v, %v; want superadmin", record.Role, err)
	}
	events := promotionEvents(t, store)
	if len(events) != 1 || events[0].EntityID != existing.ID || events[0].Actor != bootstrapActor {
		t.Fatalf("promotion events = %+v, want one by %s", events, bootstrapActor)
	}
}

// TestServerPostgresSuperadminUpgrade starts a server on PostgreSQL, turns
// its superadmin back into an admin as a schema-11 deployment would have it,
// and restarts twice: the first restart promotes once (audited), the second
// promotes nobody.
func TestServerPostgresSuperadminUpgrade(t *testing.T) {
	baseURL := os.Getenv(postgres.TestDatabaseURLEnv)
	if baseURL == "" {
		t.Skipf("%s is not set; skipping PostgreSQL integration test", postgres.TestDatabaseURLEnv)
	}
	cfg := postgresTestConfig(isolatedDatabaseURL(t, baseURL))
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()

	start := func() *Server {
		t.Helper()
		srv, err := New(ctx, cfg, logger)
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}
		return srv
	}

	fresh := start()
	user, err := fresh.store.GetUserByLogin(ctx, cfg.BootstrapLogin)
	if err != nil || user.Role != domain.RoleSuperadmin {
		t.Fatalf("fresh bootstrap = %+v, %v; want superadmin", user.Role, err)
	}
	if events := promotionEvents(t, fresh.store); len(events) != 0 {
		t.Fatalf("fresh promotion events = %d, want 0", len(events))
	}
	pool := fresh.store.(*serverstore.Store).Postgres().Pool()
	if _, err := pool.Exec(ctx, `UPDATE users SET role = 'admin' WHERE role = 'superadmin'`); err != nil {
		t.Fatalf("simulate pre-0.33 roles: %v", err)
	}
	_ = fresh.Close()

	for range 2 {
		srv := start()
		_ = srv.Close()
	}

	final := start()
	t.Cleanup(func() { _ = final.Close() })
	user, err = final.store.GetUserByLogin(ctx, cfg.BootstrapLogin)
	if err != nil || user.Role != domain.RoleSuperadmin {
		t.Fatalf("upgraded bootstrap = %+v, %v; want superadmin", user.Role, err)
	}
	if events := promotionEvents(t, final.store); len(events) != 1 || events[0].EntityID != user.ID {
		t.Fatalf("promotion events = %+v, want exactly one", events)
	}
}

// TestBootstrapPrefersConfiguredAdminAndWarns: on upgrade the configured
// bootstrap admin is promoted even when an older admin exists; a later start
// with the variables still set logs one warning without the login value.
func TestBootstrapPrefersConfiguredAdminAndWarns(t *testing.T) {
	// Arrange
	store := httpapi.NewMemoryStore()
	cfg := bootstrapTestConfig()
	ctx := context.Background()
	if _, _, err := store.CreateUser(ctx, domain.User{Login: "older-admin@example.test", Role: domain.RoleAdmin, AuthSource: "local"}, ""); err != nil {
		t.Fatal(err)
	}
	boot, _, err := store.CreateUser(ctx, domain.User{Login: cfg.BootstrapLogin, Role: domain.RoleAdmin, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))

	// Act
	if err := bootstrapAccounts(ctx, cfg, store, logger); err != nil {
		t.Fatal(err)
	}
	firstLogs := logs.String()
	if err := bootstrapAccounts(ctx, cfg, store, logger); err != nil {
		t.Fatal(err)
	}

	// Assert
	events := promotionEvents(t, store)
	if len(events) != 1 || events[0].EntityID != boot.ID {
		t.Fatalf("promotion events = %+v, want the bootstrap admin", events)
	}
	if strings.Contains(firstLogs, "still set") {
		t.Fatal("first start warned although no superadmin existed before it")
	}
	if strings.Count(logs.String(), "still set") != 1 {
		t.Fatalf("logs = %s; want one warning on the second start", logs.String())
	}
	if strings.Contains(logs.String(), cfg.BootstrapLogin) || strings.Contains(logs.String(), cfg.BootstrapPassword) {
		t.Fatal("bootstrap login or password logged")
	}
}
