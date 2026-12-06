package sqliteindex

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

var sessionIndexStart = time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)

func sessionIndexDocument(id, machine, status string, startedAt, endedAt time.Time) ports.Document {
	return ports.Document{
		ID: "lv24/" + id, ProjectID: "lv24", Kind: ports.RecordSession,
		Title: "claude " + startedAt.Format(time.RFC3339), Body: "kiwi session summary",
		UpdatedAt: startedAt, ContentUpdatedAt: startedAt, ValidFrom: startedAt,
		Status: status, Machine: machine, StartedAt: startedAt, EndedAt: endedAt,
	}
}

func sortedHitIDs(hits []ports.Hit) []string {
	ids := filterHitIDs(hits)
	sort.Strings(ids)
	return ids
}

func TestSearchFiltersSessionColumns(t *testing.T) {
	// Arrange
	index := newTestIndex(t)
	ctx := context.Background()
	mustUpsert(t, index,
		sessionIndexDocument("ses-a", "demo-host", "closed", sessionIndexStart.Add(-48*time.Hour), sessionIndexStart.Add(-47*time.Hour)),
		sessionIndexDocument("ses-b", "demo-host", "open", sessionIndexStart, time.Time{}),
		sessionIndexDocument("ses-c", "other-host", "open", sessionIndexStart.Add(time.Hour), time.Time{}),
		testDocument("lv24/note-kiwi", "lv24", "kiwi note"),
	)
	sessionKind := []string{ports.RecordSession}
	cases := []struct {
		name  string
		query ports.Query
		want  []string
	}{
		{"kind filter returns sessions", ports.Query{Text: "kiwi", Kinds: sessionKind}, []string{"ses-a", "ses-b", "ses-c"}},
		{"status", ports.Query{Text: "kiwi", Kinds: sessionKind, Status: "open"}, []string{"ses-b", "ses-c"}},
		{"machine", ports.Query{Text: "kiwi", Machine: "demo-host"}, []string{"ses-a", "ses-b"}},
		{"started from", ports.Query{Text: "kiwi", StartedFrom: sessionIndexStart}, []string{"ses-b", "ses-c"}},
		{"started before", ports.Query{Text: "kiwi", StartedBefore: sessionIndexStart}, []string{"ses-a"}},
		{"range and status", ports.Query{Text: "kiwi", StartedFrom: sessionIndexStart.Add(-72 * time.Hour),
			StartedBefore: sessionIndexStart.Add(time.Hour), Status: "open"}, []string{"ses-b"}},
		{"excluded kind", ports.Query{Text: "kiwi", ExcludeKinds: sessionKind}, []string{"note-kiwi"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.query.Limit = 10

			// Act
			hits, err := index.Search(ctx, tc.query)

			// Assert
			if err != nil {
				t.Fatalf("Search: %v", err)
			}
			if got := sortedHitIDs(hits); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("hits = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSessionColumnsAreStored(t *testing.T) {
	// Arrange
	index := newTestIndex(t)
	ended := sessionIndexStart.Add(90 * time.Minute)
	mustUpsert(t, index, sessionIndexDocument("ses-a", "demo-host", "closed", sessionIndexStart, ended),
		testDocument("lv24/note-1", "lv24", "note"))

	// Act
	var (
		machine          string
		started, endedAt sql.NullInt64
	)
	err := index.db.QueryRow(`SELECT machine, started_at, ended_at FROM documents WHERE id = 'lv24/ses-a'`).
		Scan(&machine, &started, &endedAt)
	var noteMachine string
	var noteStarted sql.NullInt64
	noteErr := index.db.QueryRow(`SELECT machine, started_at FROM documents WHERE id = 'lv24/note-1'`).Scan(&noteMachine, &noteStarted)

	// Assert
	if err != nil || noteErr != nil {
		t.Fatalf("read rows: %v, %v", err, noteErr)
	}
	if machine != "demo-host" || started.Int64 != sessionIndexStart.UnixNano() || endedAt.Int64 != ended.UnixNano() {
		t.Fatalf("session row = %q %v %v", machine, started, endedAt)
	}
	if noteMachine != "" || noteStarted.Valid {
		t.Fatalf("note row = %q %v, want empty machine and NULL start", noteMachine, noteStarted)
	}
}

func TestUnchangedSessionIsNotRewrittenAfterSchema12(t *testing.T) {
	// Arrange
	index := newTestIndex(t)
	ctx := context.Background()
	docs := []ports.Document{sessionIndexDocument("ses-a", "demo-host", "open", sessionIndexStart, time.Time{})}
	hashes, stubs := []string{"hash-a"}, []bool{false}
	if written, err := index.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs); err != nil || written != 1 {
		t.Fatalf("first batch wrote %d, %v", written, err)
	}

	// Act
	unchanged, unchangedErr := index.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs)
	docs[0].Status, docs[0].EndedAt = "closed", sessionIndexStart.Add(time.Hour)
	changed, changedErr := index.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs)

	// Assert
	if unchangedErr != nil || unchanged != 0 {
		t.Fatalf("unchanged session wrote %d, %v; want 0", unchanged, unchangedErr)
	}
	if changedErr != nil || changed != 1 {
		t.Fatalf("closed session wrote %d, %v; want 1", changed, changedErr)
	}
}

// TestSchema11IndexIsRebuilt opens an index left by an older engine:
// the table cannot gain the session columns in place, so it is dropped and
// recreated, empty, with the fingerprint table and its guard triggers.
func TestSchema11IndexIsRebuilt(t *testing.T) {
	// Arrange
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "index.db")
	old, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	docs, hashes, stubs := fingerprintDocs(2)
	if _, err := old.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"PRAGMA user_version = 11",
		"UPDATE meta SET value = '11' WHERE key = 'schema_version'",
	} {
		if _, err := old.db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	// Act
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()

	// Assert
	if !reopened.NeedsReindex() {
		t.Fatal("a v11 index did not ask for a reindex")
	}
	var version, documents, fingerprints, triggers int
	if err := reopened.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("user_version = %d, %v; want %d", version, err, schemaVersion)
	}
	if err := reopened.db.QueryRow("SELECT count(*) FROM documents").Scan(&documents); err != nil || documents != 0 {
		t.Fatalf("documents after rebuild = %d, %v", documents, err)
	}
	if err := reopened.db.QueryRow("SELECT count(*) FROM document_fingerprints").Scan(&fingerprints); err != nil || fingerprints != 0 {
		t.Fatalf("fingerprints after rebuild = %d, %v", fingerprints, err)
	}
	if err := reopened.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'trigger' AND name LIKE 'documents_fingerprint_%'`).
		Scan(&triggers); err != nil || triggers != len(fingerprintGuardTriggers) {
		t.Fatalf("fingerprint guard triggers = %d, %v", triggers, err)
	}
	columns := tableColumns(t, reopened, "documents")
	for name, want := range map[string]string{"machine": "TEXT", "started_at": "INTEGER", "ended_at": "INTEGER", "status": "TEXT"} {
		if columns[name] != want {
			t.Fatalf("documents.%s = %q, want %q", name, columns[name], want)
		}
	}
	// The rebuilt fingerprint table works: a refill writes, a repeat skips.
	if written, err := reopened.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs); err != nil || written != 2 {
		t.Fatalf("refill wrote %d, %v; want 2", written, err)
	}
	if written, err := reopened.UpsertChangedProjectionBatch(ctx, docs, hashes, stubs); err != nil || written != 0 {
		t.Fatalf("repeat wrote %d, %v; want 0", written, err)
	}
}
