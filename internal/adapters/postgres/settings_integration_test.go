package postgres

import (
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"
)

// Migration 0016 (server_settings, access_audit) and the retention of the
// audit of reads. Synthetic ids only.

func TestMigration16UpgradesSchema15(t *testing.T) {
	// Arrange: a schema-15 database.
	store := newEmptyTestStore(t)
	ctx := testContext(t)
	migrateThrough(t, store, 15)

	// Act
	result, err := store.Migrate(ctx)

	// Assert
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if len(result.Applied) == 0 || result.Applied[0] != 16 || result.Version != SchemaVersion {
		t.Fatalf("migration result = %+v, want 16 applied", result)
	}
	var indexes int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname = current_schema()
		AND indexname IN ('access_audit_subject_idx', 'access_audit_actor_idx', 'access_audit_at_idx')`).Scan(&indexes); err != nil || indexes != 3 {
		t.Fatalf("indexes = %d, %v", indexes, err)
	}
	for name, statement := range map[string]string{
		"zero count":     `INSERT INTO access_audit (at, actor_id, subject_user_id, entity_kind, action, count) VALUES (now(), 'a', 's', 'note', 'list', 0)`,
		"missing action": `INSERT INTO access_audit (at, actor_id, subject_user_id, entity_kind) VALUES (now(), 'a', 's', 'note')`,
		"null value":     `INSERT INTO server_settings (key, value, updated_at) VALUES ('k', NULL, now())`,
	} {
		if _, err := store.pool.Exec(ctx, statement); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	again, err := store.Migrate(ctx)
	if err != nil || len(again.Applied) != 0 {
		t.Fatalf("second Migrate = %+v, %v", again, err)
	}
}

func TestSettingsAndAccessAuditOnPostgres(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := testContext(t)
	// Act
	previous, err := store.PutSetting(ctx, SettingChange{Key: "capture.level", Value: json.RawMessage(`"full"`), UpdatedBy: "u-super", Action: "settings.changed"})
	// Assert
	if err != nil || previous != nil {
		t.Fatalf("put = %+v, %v", previous, err)
	}
	if _, err := store.PutSetting(ctx, SettingChange{Key: "capture.level", Value: json.RawMessage(`"full"`)}); err == nil {
		t.Fatal("a change without an audit action was accepted")
	}
	settings, err := store.ListSettings(ctx)
	if err != nil || len(settings) != 1 || string(settings[0].Value) != `"full"` {
		t.Fatalf("settings = %+v, %v", settings, err)
	}
	old := time.Now().UTC().Add(-400 * 24 * time.Hour)
	if err := store.RecordAccessAudit(ctx, []AccessAuditEntry{
		{At: old, ActorID: "a", SubjectUserID: "s", EntityKind: "note", Action: "read", Count: 1},
		{ActorID: "a", SubjectUserID: "s", EntityKind: "note", Action: "list", Count: 3},
	}); err != nil {
		t.Fatal(err)
	}
	pruned, err := store.PruneRetained(ctx, RetentionPolicy{AccessAudit: time.Now().UTC().Add(-180 * 24 * time.Hour)})
	if err != nil || pruned.AccessAudit != 1 {
		t.Fatalf("prune = %+v, %v", pruned, err)
	}
	rows, err := store.ListAccessAudit(ctx, AccessAuditFilter{})
	if err != nil || len(rows) != 1 || rows[0].Count != 3 || rows[0].Action != "list" {
		t.Fatalf("rows after prune = %+v, %v", rows, err)
	}
}

func TestConcurrentFirstSettingWritesSeeEachOther(t *testing.T) {
	// Arrange: two writers of a key that is not set yet. Without the key
	// lock both would read "no row" and record from: null.
	store := newTestStore(t)
	ctx := testContext(t)
	for round := range 10 {
		key := "test.concurrent." + strconv.Itoa(round)
		start := make(chan struct{})
		var wg sync.WaitGroup
		previous := make([]*StoredSetting, 2)
		errs := make([]error, 2)
		// Act
		for i := range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				previous[i], errs[i] = store.PutSetting(ctx, SettingChange{
					Key: key, Value: json.RawMessage(strconv.Itoa(i + 1)), UpdatedBy: "u-super", Action: "settings.changed",
				})
			}()
		}
		close(start)
		wg.Wait()
		// Assert: exactly one write saw the key unset; the other saw it.
		if errs[0] != nil || errs[1] != nil {
			t.Fatalf("round %d: %v, %v", round, errs[0], errs[1])
		}
		if (previous[0] == nil) == (previous[1] == nil) {
			t.Fatalf("round %d: previous = %+v, %+v; want exactly one unset", round, previous[0], previous[1])
		}
	}
}

// TestGuardedSettingWritesAdmitOneWriterPerVersion: writers racing with the
// same expected version (S5 server package 5): exactly one wins, the others
// are SettingVersionConflict at the winner's version, and every change
// (a clear included) adds one to the version.
func TestGuardedSettingWritesAdmitOneWriterPerVersion(t *testing.T) {
	store := newTestStore(t)
	ctx := testContext(t)
	const key, writers = "capture.level", 4
	for round := range 5 {
		expected := int64(round)
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, writers)
		for i := range writers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				value := json.RawMessage(`"full"`)
				if i%2 == 1 {
					value = nil // a clear
				}
				_, errs[i] = store.PutSetting(ctx, SettingChange{Key: key, Value: value, Action: "settings.changed", ExpectedVersion: &expected})
			}()
		}
		close(start)
		wg.Wait()
		won := 0
		for _, err := range errs {
			var conflict *SettingVersionConflict
			switch {
			case err == nil:
				won++
			case errors.As(err, &conflict) && conflict.Current == expected+1:
			default:
				t.Fatalf("round %d: %v", round, err)
			}
		}
		versions, err := store.SettingVersions(ctx)
		if won != 1 || err != nil || versions[key] != expected+1 {
			t.Fatalf("round %d: %d won, versions %v, %v", round, won, versions, err)
		}
	}
}
