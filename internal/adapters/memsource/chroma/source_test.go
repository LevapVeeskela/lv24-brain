package chroma_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/chroma"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func TestConformance(t *testing.T) {
	memtest.Run(t, memtest.SeedFunc(seedChroma), memtest.Capabilities{Updates: true, HostileIDs: true})
}

// TestConformanceWAL: Chroma keeps its database in WAL mode; a store closed
// cleanly is read through the immutable path and stays byte-identical.
func TestConformanceWAL(t *testing.T) {
	memtest.Run(t, memtest.SeedFunc(func(t *testing.T, m []memtest.Memory) memtest.Handle {
		return seedChromaMode(t, m, "wal")
	}), memtest.Capabilities{Updates: true, HostileIDs: true})
}

// schema is the subset of the Chroma SQLite layout the source reads, with
// the column shapes of rust/sqlite/migrations (metadb 00001-00006, sysdb
// 00001-00011) as checked on 2026-12-06.
var schema = []string{
	`CREATE TABLE migrations (dir TEXT NOT NULL, version INTEGER NOT NULL, filename TEXT NOT NULL, sql TEXT NOT NULL, hash TEXT NOT NULL, PRIMARY KEY (dir, version))`,
	`CREATE TABLE collections (id TEXT PRIMARY KEY, name TEXT NOT NULL, dimension INTEGER, database_id TEXT NOT NULL, config_json_str TEXT, UNIQUE (name, database_id))`,
	`CREATE TABLE segments (id TEXT PRIMARY KEY, type TEXT NOT NULL, scope TEXT NOT NULL, collection TEXT NOT NULL REFERENCES collections(id))`,
	`CREATE TABLE embeddings (id INTEGER PRIMARY KEY, segment_id TEXT NOT NULL, embedding_id TEXT NOT NULL, seq_id BLOB NOT NULL, created_at TEXT DEFAULT CURRENT_TIMESTAMP NOT NULL, UNIQUE (segment_id, embedding_id))`,
	`CREATE TABLE embedding_metadata (id INTEGER REFERENCES embeddings(id), key TEXT NOT NULL, string_value TEXT, int_value INTEGER, float_value REAL, bool_value INTEGER, PRIMARY KEY (id, key))`,
	`CREATE TABLE max_seq_id (segment_id TEXT PRIMARY KEY, seq_id INTEGER NOT NULL)`,
	`CREATE VIRTUAL TABLE embedding_fulltext_search USING fts5(string_value, tokenize='trigram')`,
}

func createStore(t *testing.T, dir string, metadb, sysdb int) string {
	t.Helper()
	return createStoreMode(t, dir, metadb, sysdb, "delete")
}

func createStoreMode(t *testing.T, dir string, metadb, sysdb int, mode string) string {
	t.Helper()
	path := filepath.Join(dir, chroma.DatabaseFile)
	withDB(t, path, func(db *sql.DB) {
		mustExec(t, db, "PRAGMA journal_mode="+mode)
		for _, statement := range schema {
			mustExec(t, db, statement)
		}
		for version := 1; version <= metadb; version++ {
			mustExec(t, db, "INSERT INTO migrations VALUES ('metadb', ?, 'f', 's', 'h')", version)
		}
		for version := 1; version <= sysdb; version++ {
			mustExec(t, db, "INSERT INTO migrations VALUES ('sysdb', ?, 'f', 's', 'h')", version)
		}
		mustExec(t, db, "INSERT INTO collections(id, name, database_id) VALUES ('c-1', 'notes', 'db'), ('c-2', 'empty', 'db')")
		mustExec(t, db, "INSERT INTO segments VALUES ('s-meta', 'urn:chroma:segment/metadata/sqlite', 'METADATA', 'c-1'), ('s-vec', 'urn:chroma:segment/vector/hnsw-local-persisted', 'VECTOR', 'c-1')")
	})
	// Per-segment index directories sit next to the database.
	if err := os.MkdirAll(filepath.Join(dir, "s-vec"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "s-vec", "data_level0.bin"), []byte{1, 2, 3}, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func withDB(t *testing.T, path string, run func(db *sql.DB)) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	run(db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// upsert writes a record the way Chroma does: the row keeps its id, seq_id
// takes the new log offset and the metadata rows are replaced.
func upsert(t *testing.T, db *sql.DB, m memtest.Memory, seq int64) {
	t.Helper()
	mustExec(t, db, `INSERT INTO embeddings(segment_id, embedding_id, seq_id) VALUES ('s-meta', ?, ?)
		ON CONFLICT(segment_id, embedding_id) DO UPDATE SET seq_id = excluded.seq_id`, m.ID, seq)
	var row int64
	if err := db.QueryRow("SELECT id FROM embeddings WHERE segment_id = 's-meta' AND embedding_id = ?", m.ID).Scan(&row); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, "DELETE FROM embedding_metadata WHERE id = ?", row)
	put := func(key string, value any) {
		mustExec(t, db, "INSERT INTO embedding_metadata(id, key, string_value) VALUES (?, ?, ?)", row, key, value)
	}
	put(chroma.DocumentKey, m.Text)
	if m.Title != "" {
		put("title", m.Title)
	}
	if m.Author != "" {
		put("author", m.Author)
	}
	if len(m.Labels) > 0 {
		put("labels", strings.Join(m.Labels, ","))
	}
	if m.URL != "" {
		put("url", m.URL)
	}
	if !m.CreatedAt.IsZero() {
		put("created_at", m.CreatedAt.UTC().Format(time.RFC3339))
		// Unix seconds as an int_value, the other encoding Chroma metadata allows.
		mustExec(t, db, "INSERT INTO embedding_metadata(id, key, int_value) VALUES (?, 'updated_at', ?)", row, m.UpdatedAt.Unix())
	}
}

func connection(dir string) domain.Connection {
	return domain.Connection{ID: "chr", Provider: chroma.Name, Projects: []string{"demo"}, Settings: map[string]string{"path": dir}}
}

func open(t *testing.T, conn domain.Connection) ports.Source {
	t.Helper()
	src, err := chroma.NewSource(conn, nil)
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	return src
}

func seedChroma(t *testing.T, memories []memtest.Memory) memtest.Handle {
	t.Helper()
	return seedChromaMode(t, memories, "delete")
}

func seedChromaMode(t *testing.T, memories []memtest.Memory, mode string) memtest.Handle {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "chroma")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := createStoreMode(t, dir, 6, 11, mode)
	seq := int64(0)
	withDB(t, path, func(db *sql.DB) {
		for _, m := range memories {
			seq++
			upsert(t, db, m, seq)
		}
	})
	conn := connection(dir)
	return memtest.Handle{
		Source: open(t, conn), Connection: conn,
		Reopen: func(t *testing.T) ports.Source { return open(t, conn) },
		Apply: func(t *testing.T, changes []memtest.Memory) {
			withDB(t, path, func(db *sql.DB) {
				for _, m := range changes {
					seq++
					if m.Deleted {
						mustExec(t, db, "DELETE FROM embedding_metadata WHERE id IN (SELECT id FROM embeddings WHERE embedding_id = ?)", m.ID)
						mustExec(t, db, "DELETE FROM embeddings WHERE embedding_id = ?", m.ID)
						continue
					}
					upsert(t, db, m, seq)
				}
			})
		},
		ExternalID: func(m memtest.Memory) string { return chroma.Name + ":notes:" + m.ID },
		StoreDir:   dir,
	}
}

func TestUnknownLayouts(t *testing.T) {
	for name, tc := range map[string]struct {
		metadb, sysdb int
		prepare       func(t *testing.T, path string)
	}{
		"old metadb":    {metadb: 4, sysdb: 11},
		"newer metadb":  {metadb: 7, sysdb: 11},
		"newer sysdb":   {metadb: 6, sysdb: 12},
		"blob seq_id":   {metadb: 6, sysdb: 11, prepare: func(t *testing.T, path string) { insertBlobSeq(t, path) }},
		"missing table": {metadb: 6, sysdb: 11, prepare: func(t *testing.T, path string) { dropTable(t, path, "embedding_metadata") }},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := createStore(t, dir, tc.metadb, tc.sysdb)
			if tc.prepare != nil {
				tc.prepare(t, path)
			}
			conn := connection(dir)
			memtest.UnknownLayout(t, open(t, conn), conn, dir, "metadb 5-6", "sysdb up to 11")
			if err := open(t, conn).Check(context.Background()); !errors.Is(err, chroma.ErrUnknownLayout) {
				t.Fatalf("Check = %v", err)
			}
		})
	}
	t.Run("no database", func(t *testing.T) {
		dir := t.TempDir()
		conn := connection(dir)
		memtest.UnknownLayout(t, open(t, conn), conn, dir, "metadb 5-6")
	})
}

func insertBlobSeq(t *testing.T, path string) {
	withDB(t, path, func(db *sql.DB) {
		mustExec(t, db, "INSERT INTO embeddings(segment_id, embedding_id, seq_id) VALUES ('s-meta', 'old', x'0000000000000001')")
	})
}

func dropTable(t *testing.T, path, table string) {
	withDB(t, path, func(db *sql.DB) { mustExec(t, db, "DROP TABLE "+table) })
}

func TestCollectionFilterAndSkips(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	path := createStore(t, dir, 5, 9)
	withDB(t, path, func(db *sql.DB) {
		upsert(t, db, memtest.Memory{ID: "keep", Text: "Kept record."}, 1)
		mustExec(t, db, "INSERT INTO embeddings(segment_id, embedding_id, seq_id) VALUES ('s-meta', 'no-document', 2)")
		upsert(t, db, memtest.Memory{ID: "big", Text: strings.Repeat("x", chroma.MaxTextBytes+1)}, 3)
		upsert(t, db, memtest.Memory{ID: "bad\nid", Text: "Control character in the id."}, 4)
		mustExec(t, db, "INSERT INTO collections(id, name, database_id) VALUES ('c-3', 'other', 'db')")
		mustExec(t, db, "INSERT INTO segments VALUES ('s-other', 'urn:chroma:segment/metadata/sqlite', 'METADATA', 'c-3')")
		mustExec(t, db, "INSERT INTO embeddings(segment_id, embedding_id, seq_id) VALUES ('s-other', 'elsewhere', 5)")
		mustExec(t, db, "INSERT INTO embedding_metadata(id, key, string_value) VALUES (last_insert_rowid(), 'chroma:document', 'In the other collection.')")
	})
	conn := connection(dir)
	conn.Settings["collection"] = "notes"
	src, err := chroma.NewSource(conn, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	items, _ := memtest.Drain(t, src, conn, nil, 10)

	// Assert
	if len(items) != 1 || items[0].Ref.ExternalID != "chroma:notes:keep" {
		t.Fatalf("items = %+v", items)
	}
	if stats := src.Stats(); stats.NoText != 1 || stats.TooLong != 1 || stats.BadID != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	if _, ok := any(src).(ports.VectorSource); ok {
		t.Fatal("chroma must not claim vectors")
	}
	conn.Settings["collection"] = "absent"
	missing, err := chroma.NewSource(conn, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := missing.Check(context.Background()); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("missing collection: %v", err)
	}
}

func TestMappingHook(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	path := createStore(t, dir, 6, 11)
	withDB(t, path, func(db *sql.DB) {
		upsert(t, db, memtest.Memory{ID: "m1", Text: "Prefers dark mode."}, 1)
		mustExec(t, db, "INSERT INTO embedding_metadata(id, key, string_value) VALUES (1, 'user_id', 'alice'), (1, 'data', 'ignored')")
	})
	conn := connection(dir)
	mapping := chroma.DefaultMapping()
	mapping.LabelRules = []chroma.LabelRule{{Key: "user_id", Prefix: "user:"}}
	src, err := chroma.NewSourceWithMapping(conn, nil, mapping)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	items, _ := memtest.Drain(t, src, conn, nil, 10)

	// Assert
	if len(items) != 1 || strings.Join(items[0].Labels, ",") != "user:alice" {
		t.Fatalf("items = %+v", items)
	}
	if _, err := chroma.NewSourceWithMapping(conn, nil, chroma.Mapping{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("empty mapping: %v", err)
	}
}

func TestRefusesRunningStore(t *testing.T) {
	handle := seedChroma(t, memtest.Fixture()[:1])
	if err := os.WriteFile(filepath.Join(handle.StoreDir, chroma.DatabaseFile+"-wal"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := handle.Source.Check(context.Background())
	if err == nil || !strings.Contains(err.Error(), "copy") || strings.Contains(err.Error(), handle.StoreDir) {
		t.Fatalf("Check with a -wal file: %v", err)
	}
}

func TestSettingsValidation(t *testing.T) {
	file := filepath.Join(t.TempDir(), chroma.DatabaseFile)
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, settings := range map[string]map[string]string{
		"missing":    {},
		"relative":   {"path": "chroma"},
		"file":       {"path": file},
		"collection": {"path": t.TempDir(), "collection": "a:b"},
		"model":      {"path": t.TempDir(), "model": "m"},
	} {
		conn := domain.Connection{ID: "chr", Provider: chroma.Name, Settings: settings}
		if _, err := chroma.NewSource(conn, nil); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: err = %v, want validation error", name, err)
		}
	}
}

func TestNonIntegerSeqIDLaterRefusesTheRead(t *testing.T) {
	// Arrange
	handle := seedChroma(t, memtest.Fixture()[:2])
	_, checkpoints := memtest.Drain(t, handle.Source, handle.Connection, nil, 10)
	insertBlobSeq(t, filepath.Join(handle.StoreDir, chroma.DatabaseFile))

	// Act
	batch, err := handle.Reopen(t).Read(context.Background(), ports.ReadRequest{Connection: handle.Connection, Checkpoints: checkpoints})

	// Assert
	if !errors.Is(err, chroma.ErrUnknownLayout) || len(batch.Items) != 0 || len(batch.Checkpoints) != 0 {
		t.Fatalf("Read = %d items, %v; want ErrUnknownLayout and nothing", len(batch.Items), err)
	}
}
