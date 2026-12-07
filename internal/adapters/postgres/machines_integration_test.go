package postgres

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Migration 0014 and the machine registry on PostgreSQL (S4 §6.1). The
// store contract itself runs in serverstore against both stores.

func TestMachinesMigratorUpgradesSchema13(t *testing.T) {
	// Arrange: a schema-13 database with a user and an unbound API token.
	store := newEmptyTestStore(t)
	ctx := testContext(t)
	migrations, err := LoadMigrations()
	if err != nil {
		t.Fatalf("LoadMigrations: %v", err)
	}
	if _, err := store.pool.Exec(ctx, createMigrationTableSQL); err != nil {
		t.Fatalf("create migration table: %v", err)
	}
	for _, migration := range migrations {
		if migration.Version > 13 {
			break
		}
		tx, err := store.pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if _, err := tx.Exec(ctx, migration.SQL); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("apply %d: %v", migration.Version, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO brain_schema_migrations (version, name, checksum) VALUES ($1, $2, $3)`,
			migration.Version, migration.Name, migration.Checksum); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("record %d: %v", migration.Version, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %d: %v", migration.Version, err)
		}
	}
	user, _, err := store.CreateUser(ctx, domain.User{Login: "legacy@example.test", Role: domain.RoleMember, AuthSource: "local"}, "")
	if err != nil {
		t.Fatalf("create user on schema 13: %v", err)
	}
	if _, err := store.pool.Exec(ctx,
		`INSERT INTO api_tokens (id, user_id, name, prefix, token_hash, role) VALUES ('token_legacy', $1, 'legacy', 'brn_', 'hash-legacy', 'member')`,
		user.ID); err != nil {
		t.Fatalf("seed schema-13 token: %v", err)
	}

	// Act
	result, err := store.Migrate(ctx)

	// Assert
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if len(result.Applied) != 1 || result.Applied[0] != 14 || result.Version != SchemaVersion || SchemaVersion != 14 {
		t.Fatalf("migration result = %+v, want [14] applied", result)
	}
	legacy, err := store.FindAPITokenByHash(ctx, "hash-legacy", time.Now())
	if err != nil || legacy.MachineID != "" {
		t.Fatalf("legacy token after 0014 = %+v, %v", legacy, err)
	}
	if _, err := store.pool.Exec(ctx,
		`INSERT INTO machines (id, user_id, name, status, first_seen, last_seen) VALUES ('NOT-A-ULID', $1, 'x', 'active', now(), now())`,
		user.ID); err == nil {
		t.Fatal("machines accepted an id that is not a ULID")
	}
	again, err := store.Migrate(ctx)
	if err != nil || len(again.Applied) != 0 {
		t.Fatalf("second Migrate = %+v, %v", again, err)
	}
}

// TestConcurrentEnrolmentHasOneOwner: two users enrolling the same new id at
// once end with exactly one owner and one machine_owned refusal.
func TestConcurrentEnrolmentHasOneOwner(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := testContext(t)
	users := make([]UserRecord, 2)
	for i, login := range []string{"a@example.test", "b@example.test"} {
		record, _, err := store.CreateUser(ctx, domain.User{Login: login, Role: domain.RoleMember, AuthSource: "local"}, "")
		if err != nil {
			t.Fatal(err)
		}
		users[i] = record
	}
	const id = "01jd0000000000000000000001"
	errs := make([]error, 2)
	var wg sync.WaitGroup

	// Act
	for i := range users {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			machine := domain.EnrolledMachine{ID: id, UserID: users[i].ID, Name: "box", OS: "linux", Arch: "amd64"}
			token := APITokenRecord{UserID: users[i].ID, Name: "machine box", Role: domain.RoleMember, TokenHash: "hash-" + users[i].ID}
			_, _, _, errs[i] = store.EnrollMachine(ctx, machine, token, time.Now())
		}(i)
	}
	wg.Wait()

	// Assert
	owned, ok := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, domain.ErrMachineOwned):
			owned++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if ok != 1 || owned != 1 {
		t.Fatalf("results = %v, want one owner and one refusal", errs)
	}
}
