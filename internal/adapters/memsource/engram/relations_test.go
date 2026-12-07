package engram_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/engram"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// engramRelationsTable is the memory_relations table of the Engram schema
// (user_version 1), as Engram's store creates it.
const engramRelationsTable = `CREATE TABLE IF NOT EXISTS memory_relations (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	sync_id TEXT NOT NULL UNIQUE,
	source_id TEXT,
	target_id TEXT,
	relation TEXT NOT NULL DEFAULT 'pending',
	reason TEXT, evidence TEXT, confidence REAL,
	judgment_status TEXT NOT NULL DEFAULT 'pending',
	marked_by_actor TEXT, marked_by_kind TEXT, marked_by_model TEXT,
	session_id TEXT,
	superseded_at TEXT,
	superseded_by_relation_id INTEGER REFERENCES memory_relations(id) ON DELETE SET NULL,
	created_at TEXT NOT NULL DEFAULT (datetime('now')),
	updated_at TEXT NOT NULL DEFAULT (datetime('now'))
)`

func insertRelations(t *testing.T, db *sql.DB, relations []memtest.Relation) {
	t.Helper()
	mustExec(t, db, engramRelationsTable)
	for _, relation := range relations {
		mustExec(t, db, "INSERT INTO memory_relations(sync_id, source_id, target_id, relation, judgment_status, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
			relation.ID, relation.From, relation.To, relation.Verb, relation.Status, "2026-11-03 10:00:00", "2026-11-03 10:00:00")
	}
}

func relationSource(t *testing.T, path string) ports.RelationSource {
	t.Helper()
	source, ok := open(t, connection(path)).(ports.RelationSource)
	if !ok {
		t.Fatal("the engram source does not implement ports.RelationSource")
	}
	return source
}

func readRelations(t *testing.T, source ports.RelationSource, limit int) ([]ports.ForeignRelation, int) {
	t.Helper()
	var out []ports.ForeignRelation
	cursor, pages := "", 0
	for {
		page, err := source.ReadRelations(context.Background(), ports.RelationPageRequest{Cursor: cursor, Limit: limit})
		if err != nil {
			t.Fatalf("ReadRelations: %v", err)
		}
		pages++
		out = append(out, page.Relations...)
		if page.NextCursor == "" {
			return out, pages
		}
		cursor = page.NextCursor
	}
}

func fileHash(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func TestReadRelationsSQLiteMapsPagesAndBounds(t *testing.T) {
	// Arrange
	handle := seedSQLite(t, memtest.Fixture()[:3], true)
	path := handle.Connection.Settings["path"]
	longReason := strings.Repeat("причина ", 400) // 3,200 runes
	execAll(t, path, func(db *sql.DB) {
		mustExec(t, db, engramRelationsTable)
		mustExec(t, db, `INSERT INTO memory_relations(sync_id, source_id, target_id, relation, reason, confidence, judgment_status, marked_by_kind, superseded_at, created_at, updated_at) VALUES
			('rel-a', 'plain-en', 'ru-1', 'related', ?, 0.75, 'judged', 'human', NULL, '2026-11-03 10:00:00', '2026-11-04 11:00:00'),
			('rel-b', 'ru-1', 'mixed-scripts', 'supersedes', 'newer', 1.0, 'judged', 'agent', '2026-11-05 09:00:00', '2026-11-03 10:00:00', '2026-11-05 09:00:00'),
			('rel-c', 'mixed-scripts', 'plain-en', 'pending', NULL, NULL, 'pending', NULL, NULL, '2026-11-03 10:00:00', '2026-11-03 10:00:00'),
			('rel-d', 'bad'||char(9)||'id', 'plain-en', 'scoped', NULL, 'high', 'orphaned', NULL, NULL, '2026-11-03 10:00:00', '2026-11-03 10:00:00'),
			('rel-e', NULL, 'plain-en', 'compatible', NULL, NULL, 'judged', NULL, NULL, '2026-11-03 10:00:00', '2026-11-03 10:00:00')`, longReason)
	})
	before := fileHash(t, path)
	source := relationSource(t, path)

	// Act
	relations, pages := readRelations(t, source, 2)

	// Assert
	if len(relations) != 5 || pages != 3 {
		t.Fatalf("read %d relations in %d pages, want 5 in 3", len(relations), pages)
	}
	first := relations[0]
	if first.ID != "rel-a" || first.SourceExternalID != "engram:observations:plain-en" || first.TargetExternalID != "engram:observations:ru-1" ||
		first.Verb != "related" || first.Kind != domain.RelationRelatesTo || first.JudgedBy != domain.VerdictByHuman ||
		first.JudgmentStatus != "judged" || first.Confidence != 0.75 || first.Superseded {
		t.Fatalf("first relation = %+v", first)
	}
	if got := utf8.RuneCountInString(first.Reason); got != ports.MaxForeignRelationReasonRunes {
		t.Fatalf("reason has %d runes, want %d", got, ports.MaxForeignRelationReasonRunes)
	}
	if !first.UpdatedAt.Equal(time.Date(2026, 11, 4, 11, 0, 0, 0, time.UTC)) || !first.CreatedAt.Equal(time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("times = %v / %v", first.CreatedAt, first.UpdatedAt)
	}
	if !relations[1].Superseded {
		t.Fatal("a relation with superseded_at is not marked superseded")
	}
	if relations[1].JudgedBy != domain.VerdictByAgent || relations[2].Kind != "" || relations[4].JudgedBy != domain.VerdictByAgent {
		t.Fatalf("verbs or judges = %+v", relations)
	}
	if relations[3].SourceExternalID != "" || relations[3].Confidence != 0 {
		t.Fatalf("a refused end or a text confidence leaked: %+v", relations[3])
	}
	if relations[4].SourceExternalID != "" {
		t.Fatalf("a NULL end mapped to %q", relations[4].SourceExternalID)
	}
	if fileHash(t, path) != before {
		t.Fatal("reading relations changed the store")
	}
}

func TestReadRelationsWithoutTableIsAbsent(t *testing.T) {
	// Arrange
	handle := seedSQLite(t, memtest.Fixture()[:2], true)
	source := relationSource(t, handle.Connection.Settings["path"])

	// Act
	page, err := source.ReadRelations(context.Background(), ports.RelationPageRequest{})

	// Assert
	if err != nil || !page.Absent || len(page.Relations) != 0 {
		t.Fatalf("page = %+v, err = %v; want Absent", page, err)
	}
}

func TestReadRelationsRefusesUnknownLayout(t *testing.T) {
	// Arrange
	handle := seedSQLite(t, memtest.Fixture()[:2], true)
	path := handle.Connection.Settings["path"]
	execAll(t, path, func(db *sql.DB) {
		mustExec(t, db, "CREATE TABLE memory_relations(id INTEGER PRIMARY KEY, source_id TEXT, target_id TEXT, relation TEXT)")
	})
	source := relationSource(t, path)

	// Act
	_, err := source.ReadRelations(context.Background(), ports.RelationPageRequest{})

	// Assert
	if !errors.Is(err, engram.ErrUnknownLayout) || !strings.Contains(err.Error(), "judgment_status") ||
		!strings.Contains(err.Error(), "supported") || strings.Contains(err.Error(), handle.StoreDir) {
		t.Fatalf("err = %v, want ErrUnknownLayout naming the supported layout", err)
	}
}

func TestReadRelationsRefusesRunningStore(t *testing.T) {
	// Arrange
	handle := seedSQLite(t, memtest.Fixture()[:2], true)
	path := handle.Connection.Settings["path"]
	execAll(t, path, func(db *sql.DB) { insertRelations(t, db, memtest.FixtureRelations()[:1]) })
	if err := os.WriteFile(path+"-wal", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := relationSource(t, path).ReadRelations(context.Background(), ports.RelationPageRequest{})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "copy") {
		t.Fatalf("ReadRelations on a store with a -wal file: %v", err)
	}
}

func TestReadRelationsExportForms(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	observations := `"observations":[{"id":1,"sync_id":"a","content":"Memory a."},{"id":2,"sync_id":"b","content":"Memory b."}]`
	t.Run("version 0.2.0 relations", func(t *testing.T) {
		// Arrange
		path := write("v2.json", `{"version":"0.2.0",`+observations+`,"relations":[`+
			`{"sync_id":"r1","source_id":"a","target_id":"b","relation":"compatible","reason":null,"confidence":null,"judgment_status":"judged","created_at":"2026-11-03 10:00:00","updated_at":"2026-11-03 10:00:00"},`+
			`{"sync_id":"r2","source_id":"b","target_id":"a","relation":"supersedes","judgment_status":"judged","superseded_by_relation_sync_id":"r3","created_at":"x","updated_at":"y"},`+
			`{"sync_id":"r3","source_id":"b","target_id":"a","relation":"related","reason":"same topic","judgment_status":"pending","created_at":"2026-11-03 10:00:00","updated_at":"2026-11-03 10:00:00"}]}`)

		// Act
		relations, pages := readRelations(t, relationSource(t, path), 2)

		// Assert
		if len(relations) != 3 || pages != 2 {
			t.Fatalf("read %d relations in %d pages", len(relations), pages)
		}
		if relations[0].SourceExternalID != "engram:observations:a" || relations[0].Confidence != 0 || relations[0].Reason != "" {
			t.Fatalf("first = %+v", relations[0])
		}
		if !relations[1].Superseded || !relations[1].UpdatedAt.IsZero() || relations[2].Reason != "same topic" {
			t.Fatalf("relations = %+v", relations)
		}
	})
	t.Run("version 0.1.0 without relations", func(t *testing.T) {
		path := write("v1.json", `{"version":"0.1.0",`+observations+`}`)
		page, err := relationSource(t, path).ReadRelations(context.Background(), ports.RelationPageRequest{})
		if err != nil || !page.Absent {
			t.Fatalf("page = %+v, err = %v", page, err)
		}
	})
	t.Run("relations of another shape", func(t *testing.T) {
		path := write("bad.json", `{`+observations+`,"relations":"none"}`)
		_, err := relationSource(t, path).ReadRelations(context.Background(), ports.RelationPageRequest{})
		if !errors.Is(err, engram.ErrUnknownLayout) {
			t.Fatalf("err = %v, want ErrUnknownLayout", err)
		}
	})
}

func TestReadRelationsRejectsForeignCursor(t *testing.T) {
	handle := seedSQLite(t, memtest.Fixture()[:2], true)
	_, err := relationSource(t, handle.Connection.Settings["path"]).ReadRelations(context.Background(), ports.RelationPageRequest{Cursor: "abc"})
	if err == nil {
		t.Fatal("a foreign cursor was accepted")
	}
}
