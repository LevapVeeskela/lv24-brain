package postgres

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// TestMigrationsGiveEverySchemaOfOneDatabaseTheSameShape applies all
// migrations into two schemas of one database, one after the other. A
// migration that looks a constraint or an index up without scoping it to its
// own schema would skip it in the second schema; both must end up with the
// same constraints and indexes.
func TestMigrationsGiveEverySchemaOfOneDatabaseTheSameShape(t *testing.T) {
	// Arrange
	first := newEmptyTestStore(t)
	second := newEmptyTestStore(t)
	ctx := testContext(t)
	// Act
	for _, store := range []*Store{first, second} {
		if _, err := store.Migrate(ctx); err != nil {
			t.Fatalf("migrate: %v", err)
		}
	}
	// Assert
	shape := func(store *Store) []string {
		t.Helper()
		rows, err := store.Pool().Query(ctx, `
			SELECT 'constraint ' || c.relname || '.' || k.conname || ' ' || pg_get_constraintdef(k.oid)
			FROM pg_constraint k JOIN pg_class c ON c.oid = k.conrelid
			WHERE c.relnamespace = current_schema()::regnamespace
			UNION ALL
			SELECT 'index ' || tablename || '.' || indexname FROM pg_indexes WHERE schemaname = current_schema()`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			out = append(out, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		slices.Sort(out)
		return out
	}
	a, b := shape(first), shape(second)
	if !slices.Equal(a, b) {
		for _, line := range a {
			if !slices.Contains(b, line) {
				t.Errorf("only in the first schema: %s", line)
			}
		}
		for _, line := range b {
			if !slices.Contains(a, line) {
				t.Errorf("only in the second schema: %s", line)
			}
		}
	}
	for _, want := range []string{"users.users_dataset_consent_check", "api_tokens.api_tokens_scopes_check"} {
		if !slices.ContainsFunc(b, func(line string) bool { return strings.HasPrefix(line, "constraint "+want+" ") }) {
			t.Errorf("the second schema lacks %s", want)
		}
	}
}

// TestMigration21RepairsTheConsentCheck: a schema at version 20 without
// users_dataset_consent_check (the state 0020 left when another schema of
// the database already had the constraint) and one with it both end at 21
// with exactly one such constraint, which refuses an unknown consent.
func TestMigration21RepairsTheConsentCheck(t *testing.T) {
	for _, tc := range []struct {
		name string
		drop bool
	}{{"without the check", true}, {"with the check", false}} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			store := newEmptyTestStore(t)
			ctx := testContext(t)
			migrateThrough(t, store, 20)
			if tc.drop {
				if _, err := store.Pool().Exec(ctx, `ALTER TABLE users DROP CONSTRAINT users_dataset_consent_check`); err != nil {
					t.Fatal(err)
				}
			}
			// Act
			result, err := store.Migrate(ctx)
			// Assert
			if err != nil || !slices.Equal(result.Applied, []int{21, 22, 23}) || result.Version != SchemaVersion {
				t.Fatalf("migrate = %+v, %v; want 21 to 23 applied", result, err)
			}
			var count int
			if err := store.Pool().QueryRow(ctx, `SELECT count(*) FROM pg_constraint
				WHERE conrelid = 'users'::regclass AND conname = 'users_dataset_consent_check'`).Scan(&count); err != nil || count != 1 {
				t.Fatalf("constraints = %d, %v; want 1", count, err)
			}
			user, _, err := store.CreateUser(ctx, domain.User{Login: "consent-21@example.test", Role: domain.RoleMember, AuthSource: "local"}, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Pool().Exec(ctx, `UPDATE users SET dataset_consent = 'everyone' WHERE id = $1`, user.ID); err == nil {
				t.Fatal("an unknown consent was accepted")
			}
		})
	}
}

// TestMigration22UpgradeSchema21AddsDisabledAt: a schema at version 21 with a
// user ends at 22 with the user kept and enabled (disabled_at NULL).
func TestMigration22UpgradeSchema21AddsDisabledAt(t *testing.T) {
	// Arrange
	store := newEmptyTestStore(t)
	ctx := testContext(t)
	migrateThrough(t, store, 21)
	// CreateUser names its columns, so it runs on schema 21 too.
	if _, _, err := store.CreateUser(ctx, domain.User{ID: "user_m22", Login: "m22@example.test", Role: domain.RoleMember}, ""); err != nil {
		t.Fatal(err)
	}
	// Act
	result, err := store.Migrate(ctx)
	// Assert
	if err != nil || !slices.Equal(result.Applied, []int{22, 23}) || result.Version != SchemaVersion {
		t.Fatalf("migrate = %+v, %v; want 22 and 23 applied", result, err)
	}
	user, err := store.GetUser(ctx, "user_m22")
	if err != nil || user.DisabledAt != nil {
		t.Fatalf("user after 22 = %+v, %v; want it kept and enabled", user, err)
	}
}

// TestMigration23UpgradeSchema22KeepsSettingsAtVersionZero: a schema at
// version 22 with a stored setting ends at 23 with the setting kept, its
// version 0 (no row), the first guarded write at 0 accepted and a stale one
// refused, and no retention run recorded.
func TestMigration23UpgradeSchema22KeepsSettingsAtVersionZero(t *testing.T) {
	// Arrange
	store := newEmptyTestStore(t)
	ctx := testContext(t)
	migrateThrough(t, store, 22)
	if _, err := store.Pool().Exec(ctx, `INSERT INTO server_settings (key, value, updated_at) VALUES ('capture.level', '"full"', now())`); err != nil {
		t.Fatal(err)
	}
	// Act
	result, err := store.Migrate(ctx)
	// Assert
	if err != nil || !slices.Equal(result.Applied, []int{23}) || result.Version != 23 {
		t.Fatalf("migrate = %+v, %v; want 23 applied", result, err)
	}
	settings, err := store.ListSettings(ctx)
	if err != nil || len(settings) != 1 || string(settings[0].Value) != `"full"` {
		t.Fatalf("settings after 23 = %+v, %v", settings, err)
	}
	versions, err := store.SettingVersions(ctx)
	if err != nil || len(versions) != 0 {
		t.Fatalf("versions after 23 = %v, %v; want none", versions, err)
	}
	zero := int64(0)
	if _, err := store.PutSetting(ctx, SettingChange{Key: "capture.level", Value: []byte(`"metadata"`), Action: "settings.changed", ExpectedVersion: &zero}); err != nil {
		t.Fatalf("first guarded write: %v", err)
	}
	var conflict *SettingVersionConflict
	_, err = store.PutSetting(ctx, SettingChange{Key: "capture.level", Value: []byte(`"off"`), Action: "settings.changed", ExpectedVersion: &zero})
	if !errors.As(err, &conflict) || conflict.Current != 1 || !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale write = %v", err)
	}
	if run, err := store.LastRetentionRun(ctx); err != nil || run != nil {
		t.Fatalf("retention run after 23 = %+v, %v", run, err)
	}
}
