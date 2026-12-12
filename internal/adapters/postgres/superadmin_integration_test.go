package postgres

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// migrateThrough applies the embedded migrations up to and including version
// last, recording them like Migrate does, to stand up an older schema.
func migrateThrough(t *testing.T, store *Store, last int) {
	t.Helper()
	ctx := testContext(t)
	migrations, err := LoadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool().Exec(ctx, createMigrationTableSQL); err != nil {
		t.Fatalf("create migration table: %v", err)
	}
	for _, migration := range migrations {
		if migration.Version > last {
			break
		}
		if _, err := store.Pool().Exec(ctx, migration.SQL); err != nil {
			t.Fatalf("apply %04d: %v", migration.Version, err)
		}
		if _, err := store.Pool().Exec(ctx,
			`INSERT INTO brain_schema_migrations (version, name, checksum) VALUES ($1, $2, $3)`,
			migration.Version, migration.Name, migration.Checksum); err != nil {
			t.Fatalf("record %04d: %v", migration.Version, err)
		}
	}
}

// TestMigration12UpgradeKeepsRowsAndPromotesOnce upgrades a schema-11
// database with admins and a scoped token: rows keep their values, the new
// role and scope are accepted, and the oldest admin is promoted exactly once
// with one audit row.
func TestMigration12UpgradeKeepsRowsAndPromotesOnce(t *testing.T) {
	// Arrange: schema 11 with two admins, a member and an admin-scoped token.
	store := newEmptyTestStore(t)
	ctx := testContext(t)
	migrateThrough(t, store, 11)
	oldest := createAdmin(t, ctx, store, "oldest-admin@example.com")
	time.Sleep(5 * time.Millisecond)
	newer := createAdmin(t, ctx, store, "newer-admin@example.com")
	member, _, err := store.CreateUser(ctx, domain.User{Login: "member@example.com", Role: domain.RoleMember, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	// Raw SQL: the store's token queries target the current schema (0014
	// adds machine_id), so schema-11 rows are written with schema-11 columns.
	token := APITokenRecord{ID: "token_upgrade_1"}
	if _, err := store.Pool().Exec(ctx,
		`INSERT INTO api_tokens (id, user_id, name, prefix, token_hash, role, created_at, scopes)
		 VALUES ($1, $2, 'ci', 'brn_test', 'hash-upgrade-1', 'admin', now(), $3)`,
		token.ID, newer.ID, []string{"admin", "read"}); err != nil {
		t.Fatalf("insert schema-11 token: %v", err)
	}

	// Act
	result, err := store.Migrate(ctx)
	if err != nil {
		t.Fatalf("migrate to %d: %v", SchemaVersion, err)
	}
	first, err := store.BootstrapSuperadmin(ctx, domain.User{}, "")
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	again, errAgain := store.BootstrapSuperadmin(ctx, domain.User{}, "")

	// Assert
	if !slices.Contains(result.Applied, 12) || result.Version != SchemaVersion {
		t.Fatalf("migration result = %+v, want 12 applied", result)
	}
	if first.Promoted == nil || first.Promoted.ID != oldest.ID || first.Promoted.Role != domain.RoleSuperadmin {
		t.Fatalf("promoted = %+v, want the oldest admin as superadmin", first.Promoted)
	}
	if errAgain != nil || again.Promoted != nil || !again.SuperadminExisted {
		t.Fatalf("second run = %+v, %v; want no promotion", again, errAgain)
	}
	for id, want := range map[string]domain.Role{newer.ID: domain.RoleAdmin, member.ID: domain.RoleMember} {
		got, err := store.GetUser(ctx, id)
		if err != nil || got.Role != want {
			t.Fatalf("user %s = %+v, %v; want role %s", id, got.Role, err, want)
		}
	}
	gotToken, err := store.GetAPIToken(ctx, token.ID)
	if err != nil || gotToken.Role != domain.RoleAdmin || !slices.Equal(gotToken.Scopes, []string{"admin", "read"}) {
		t.Fatalf("token after upgrade = %+v, %v", gotToken, err)
	}
	events, err := store.ListAuditEvents(ctx, AuditFilter{Action: domain.AuditSuperadminPromoted})
	if err != nil || len(events) != 1 || events[0].EntityID != oldest.ID {
		t.Fatalf("promotion audit = %+v, %v; want one row for the oldest admin", events, err)
	}
	roles, err := store.ListRoles(ctx)
	if err != nil || !slices.ContainsFunc(roles, func(r RoleRecord) bool { return r.Name == domain.RoleSuperadmin }) {
		t.Fatalf("roles = %+v, %v; want superadmin", roles, err)
	}
	if _, err := store.CreateAPIToken(ctx, APITokenRecord{
		UserID: oldest.ID, Name: "root", Role: domain.RoleSuperadmin, Prefix: "brn_test",
		TokenHash: "hash-upgrade-2", CreatedAt: time.Now().UTC(), Scopes: []string{"superadmin"},
	}); err != nil {
		t.Fatalf("superadmin token after upgrade: %v", err)
	}
}

func TestBootstrapSuperadminWithoutAdminsPromotesNobody(t *testing.T) {
	store := newTestStore(t)
	ctx := testContext(t)
	if _, _, err := store.CreateUser(ctx, domain.User{Login: "viewer@example.com", Role: domain.RoleViewer, AuthSource: "local"}, ""); err != nil {
		t.Fatal(err)
	}
	if result, err := store.BootstrapSuperadmin(ctx, domain.User{}, ""); err != nil || result.Promoted != nil {
		t.Fatalf("promotion = %+v, %v; want none", result, err)
	}
}

// TestLastSuperadminGuard covers demote and delete of the last superadmin,
// and that a second superadmin lifts the guard.
func TestLastSuperadminGuard(t *testing.T) {
	store := newTestStore(t)
	ctx := testContext(t)
	root, _, err := store.CreateUser(ctx, domain.User{Login: "root@example.com", Role: domain.RoleSuperadmin, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	createAdmin(t, ctx, store, "admin@example.com")

	cases := []struct {
		name string
		act  func() error
	}{
		{"demote to admin", func() error { _, _, err := store.UpdateUserRole(ctx, root.ID, domain.RoleAdmin, 0); return err }},
		{"demote to member", func() error { _, _, err := store.UpdateUserRole(ctx, root.ID, domain.RoleMember, 0); return err }},
		{"delete", func() error { _, err := store.DeleteUser(ctx, root.ID, 0); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.act()
			if !errors.Is(err, domain.ErrLastSuperadmin) || !errors.Is(err, domain.ErrLastAdmin) {
				t.Fatalf("err = %v, want ErrLastSuperadmin (wrapping ErrLastAdmin)", err)
			}
		})
	}

	second, _, err := store.CreateUser(ctx, domain.User{Login: "root2@example.com", Role: domain.RoleSuperadmin, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.UpdateUserRole(ctx, root.ID, domain.RoleAdmin, 0); err != nil {
		t.Fatalf("demote with another superadmin: %v", err)
	}
	if _, err := store.DeleteUser(ctx, second.ID, 0); !errors.Is(err, domain.ErrLastSuperadmin) {
		t.Fatalf("delete the remaining superadmin = %v, want ErrLastSuperadmin", err)
	}
}

// TestBootstrapSuperadminPrefersBootstrapAdmin: on upgrade the configured
// bootstrap login is promoted when it is an admin, even if it is not the
// oldest admin; the existing account keeps its password hash.
func TestBootstrapSuperadminPrefersBootstrapAdmin(t *testing.T) {
	store := newTestStore(t)
	ctx := testContext(t)
	createAdmin(t, ctx, store, "oldest-admin@example.com")
	time.Sleep(5 * time.Millisecond)
	boot := createAdmin(t, ctx, store, "boot@example.com")

	result, err := store.BootstrapSuperadmin(ctx, domain.User{Login: "BOOT@example.com", AuthSource: "local"}, "new-hash")
	if err != nil {
		t.Fatal(err)
	}
	if result.Created || result.Promoted == nil || result.Promoted.ID != boot.ID {
		t.Fatalf("result = %+v, want the bootstrap admin promoted", result)
	}
	if result.Promoted.PasswordHash != "" {
		t.Fatal("bootstrap step replaced the existing account's password hash")
	}
}

// TestBootstrapSuperadminConcurrentStarts: several starts at once create one
// bootstrap superadmin, or promote exactly one admin, never more.
func TestBootstrapSuperadminConcurrentStarts(t *testing.T) {
	for _, login := range []string{"", "boot@example.com"} {
		t.Run("login="+login, func(t *testing.T) {
			store := newTestStore(t)
			ctx := testContext(t)
			createAdmin(t, ctx, store, "a1@example.com")
			createAdmin(t, ctx, store, "a2@example.com")
			var wg sync.WaitGroup
			errs := make([]error, 4)
			for i := range errs {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, errs[i] = store.BootstrapSuperadmin(ctx, domain.User{Login: login, AuthSource: "local"}, "")
				}()
			}
			wg.Wait()
			for _, err := range errs {
				if err != nil {
					t.Fatal(err)
				}
			}
			var supers int
			if err := store.Pool().QueryRow(ctx, `SELECT count(*) FROM users WHERE role = 'superadmin'`).Scan(&supers); err != nil {
				t.Fatal(err)
			}
			if supers != 1 {
				t.Fatalf("superadmins = %d, want 1", supers)
			}
			events, err := store.ListAuditEvents(ctx, AuditFilter{Action: domain.AuditSuperadminPromoted})
			want := 1
			if login != "" {
				want = 0
			}
			if err != nil || len(events) != want {
				t.Fatalf("promotion audit = %d, %v; want %d", len(events), err, want)
			}
		})
	}
}

// TestBootstrapIgnoresADisabledSuperadmin: a hand-edited database whose
// only superadmin is disabled does not block the promotion of an enabled
// admin.
func TestBootstrapIgnoresADisabledSuperadmin(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := testContext(t)
	super, _, err := store.CreateUser(ctx, domain.User{Login: "disabled-super@example.com", Role: domain.RoleSuperadmin, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	admin := createAdmin(t, ctx, store, "enabled-admin@example.com")
	if _, err := store.Pool().Exec(ctx, `UPDATE users SET disabled_at = now() WHERE id = $1`, super.ID); err != nil {
		t.Fatal(err)
	}
	// Act
	result, err := store.BootstrapSuperadmin(ctx, domain.User{}, "")
	// Assert
	if err != nil || result.SuperadminExisted || result.Promoted == nil || result.Promoted.ID != admin.ID {
		t.Fatalf("bootstrap = %+v, %v; want %s promoted", result, err, admin.ID)
	}
	again, err := store.BootstrapSuperadmin(ctx, domain.User{}, "")
	if err != nil || !again.SuperadminExisted || again.Promoted != nil {
		t.Fatalf("second bootstrap = %+v, %v", again, err)
	}
}
