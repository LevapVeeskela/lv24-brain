package postgres

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Migration 0015 and the work-session store on PostgreSQL (S4 §6.2). The
// store contract itself runs in serverstore against both stores.

const workMachine = "01jd0000000000000000000001"

func workSession(t *testing.T, native string, started time.Time) domain.Session {
	t.Helper()
	id, err := domain.NewSessionID("claude", native, workMachine, started)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Session{
		ID: id, ProjectID: "p1", SchemaVersion: 1, Harness: "claude", NativeID: native, Machine: "devbox",
		MachineID: workMachine, Status: domain.SessionOpen, StartedAt: started, Capture: domain.CaptureMetadata,
		UpdatedAt: started,
	}
}

func TestWorkSessionsMigratorUpgradesSchema14(t *testing.T) {
	// Arrange: a schema-14 database with a project and a note attributed to a
	// harness session.
	store := newEmptyTestStore(t)
	ctx := testContext(t)
	migrateThrough(t, store, 14)
	if _, _, err := store.CreateProject(ctx, domain.Project{ID: "p1", Name: "P1", Kind: domain.ProjectKindApp}); err != nil {
		t.Fatalf("create project on schema 14: %v", err)
	}
	if _, _, err := store.CreateNote(ctx, domain.Note{ProjectID: "p1", Title: "kept", Body: "b",
		Provenance: domain.Provenance{Session: "native-legacy", Harness: "claude"}}); err != nil {
		t.Fatalf("create note on schema 14: %v", err)
	}

	// Act
	result, err := store.Migrate(ctx)

	// Assert
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if len(result.Applied) != 1 || result.Applied[0] != 15 || result.Version != SchemaVersion || SchemaVersion != 15 {
		t.Fatalf("migration result = %+v, want [15] applied", result)
	}
	reader := ports.WithRecordReader(ctx, domain.SystemReader())
	records, err := store.ListSessionRecords(reader, []string{"native-legacy"}, "", "p1", 10)
	if err != nil || len(records) != 1 || records[0].Title != "kept" {
		t.Fatalf("records attributed before 0015 = %+v, %v", records, err)
	}
	var indexes int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname = current_schema()
		AND indexname IN ('notes_session_idx', 'decisions_session_idx', 'attempts_session_idx', 'handoffs_session_idx',
		'work_sessions_user_started_idx', 'work_sessions_machine_idx', 'work_sessions_project_idx', 'work_sessions_native_idx',
		'idx_work_sessions_status_started', 'idx_work_sessions_harness_started')`).Scan(&indexes); err != nil || indexes != 10 {
		t.Fatalf("indexes = %d, %v", indexes, err)
	}
	for name, statement := range map[string]string{
		"org visibility": `INSERT INTO work_sessions (id, user_id, machine_id, harness, native_id, status, started_at, updated_at, visibility)
			VALUES ('s-org', 'u', 'm', 'claude', 'n', 'open', now(), now(), 'org')`,
		"unknown status": `INSERT INTO work_sessions (id, user_id, machine_id, harness, native_id, status, started_at, updated_at)
			VALUES ('s-bad', 'u', 'm', 'claude', 'n', 'paused', now(), now())`,
		"orphan event": `INSERT INTO session_events (session_id, seq, at, event) VALUES ('missing', 1, now(), 'tool')`,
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

func TestWorkSessionsStoreOnPostgres(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := testContext(t)
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	session := workSession(t, "native-1", base)
	put := ports.WorkSessionPut{Session: ports.WorkSession{Session: session, UserID: "user-a"}, Now: base}

	t.Run("concurrent creates store one session", func(t *testing.T) {
		var wg sync.WaitGroup
		created := make([]bool, 8)
		errs := make([]error, 8)
		for i := range created {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, created[i], errs[i] = store.PutWorkSession(ctx, ports.WorkSessionPut{
					Session: put.Session, CreateOnly: true, Now: base,
				})
			}()
		}
		wg.Wait()
		count := 0
		for i := range created {
			if errs[i] != nil {
				t.Fatalf("create %d: %v", i, errs[i])
			}
			if created[i] {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("created %d times, want once", count)
		}
	})

	t.Run("events past the byte limit are dropped", func(t *testing.T) {
		text := make([]byte, domain.MaxSessionPromptBytes)
		for i := range text {
			text[i] = 'x'
		}
		var events []ports.WorkSessionEvent
		for seq := int64(1); seq <= 40; seq++ {
			events = append(events, ports.WorkSessionEvent{Seq: seq, SessionEvent: domain.SessionEvent{
				At: base, Kind: domain.SessionEventPrompt, Text: string(text), Chars: len(text),
			}})
		}
		result, err := store.AppendWorkSessionEvents(ctx, session.ID, events)
		if err != nil || result.Inserted == 0 || result.Dropped == 0 || result.Inserted+result.Dropped != 40 {
			t.Fatalf("append = %+v, %v", result, err)
		}
		var stored int64
		if err := store.pool.QueryRow(ctx, `SELECT coalesce(sum(octet_length(data::text)), 0) FROM session_events WHERE session_id = $1`, session.ID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if stored > ports.MaxWorkSessionEventBytes+int64(len(text)) {
			t.Fatalf("stored %d bytes, limit %d", stored, ports.MaxWorkSessionEventBytes)
		}
	})

	t.Run("a deleted session takes its events", func(t *testing.T) {
		if _, err := store.pool.Exec(ctx, `DELETE FROM work_sessions WHERE id = $1`, session.ID); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM session_events WHERE session_id = $1`, session.ID).Scan(&left); err != nil || left != 0 {
			t.Fatalf("events left = %d, %v", left, err)
		}
		if _, _, err := store.WorkSessionOwner(ctx, session.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("owner after delete = %v", err)
		}
	})
}
