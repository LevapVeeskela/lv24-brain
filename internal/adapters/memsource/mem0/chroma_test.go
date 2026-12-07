package mem0_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/chroma"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/mem0"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// chromaSchema is the subset of the Chroma SQLite layout the chroma source
// reads (the same shapes as the chroma package fixture).
var chromaSchema = []string{
	`CREATE TABLE migrations (dir TEXT NOT NULL, version INTEGER NOT NULL, filename TEXT NOT NULL, sql TEXT NOT NULL, hash TEXT NOT NULL, PRIMARY KEY (dir, version))`,
	`CREATE TABLE collections (id TEXT PRIMARY KEY, name TEXT NOT NULL, dimension INTEGER, database_id TEXT NOT NULL, config_json_str TEXT, UNIQUE (name, database_id))`,
	`CREATE TABLE segments (id TEXT PRIMARY KEY, type TEXT NOT NULL, scope TEXT NOT NULL, collection TEXT NOT NULL REFERENCES collections(id))`,
	`CREATE TABLE embeddings (id INTEGER PRIMARY KEY, segment_id TEXT NOT NULL, embedding_id TEXT NOT NULL, seq_id BLOB NOT NULL, created_at TEXT DEFAULT CURRENT_TIMESTAMP NOT NULL, UNIQUE (segment_id, embedding_id))`,
	`CREATE TABLE embedding_metadata (id INTEGER REFERENCES embeddings(id), key TEXT NOT NULL, string_value TEXT, int_value INTEGER, float_value REAL, bool_value INTEGER, PRIMARY KEY (id, key))`,
}

type chromaStore struct {
	dir  string
	path string
	seq  int64
}

func newChromaStore(t *testing.T) *chromaStore {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "chroma")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store := &chromaStore{dir: dir, path: filepath.Join(dir, chroma.DatabaseFile)}
	store.exec(t, func(db *sql.DB) {
		for _, statement := range chromaSchema {
			mustExecDB(t, db, statement)
		}
		for version := 1; version <= 6; version++ {
			mustExecDB(t, db, "INSERT INTO migrations VALUES ('metadb', ?, 'f', 's', 'h')", version)
		}
		for version := 1; version <= 11; version++ {
			mustExecDB(t, db, "INSERT INTO migrations VALUES ('sysdb', ?, 'f', 's', 'h')", version)
		}
		mustExecDB(t, db, "INSERT INTO collections(id, name, database_id) VALUES ('c-1', 'mem0', 'db')")
		mustExecDB(t, db, "INSERT INTO segments VALUES ('s-meta', 'urn:chroma:segment/metadata/sqlite', 'METADATA', 'c-1')")
	})
	return store
}

func (s *chromaStore) exec(t *testing.T, run func(db *sql.DB)) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(s.path))
	if err != nil {
		t.Fatal(err)
	}
	run(db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func mustExecDB(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// put writes one record the way mem0's Chroma adapter does through Chroma:
// collection.add(ids, embeddings, metadatas=payload) with no document, so
// every payload key becomes a metadata row.
func (s *chromaStore) put(t *testing.T, id string, metadata map[string]string) {
	t.Helper()
	s.seq++
	s.exec(t, func(db *sql.DB) {
		mustExecDB(t, db, `INSERT INTO embeddings(segment_id, embedding_id, seq_id) VALUES ('s-meta', ?, ?)
			ON CONFLICT(segment_id, embedding_id) DO UPDATE SET seq_id = excluded.seq_id`, id, s.seq)
		var row int64
		if err := db.QueryRow("SELECT id FROM embeddings WHERE embedding_id = ?", id).Scan(&row); err != nil {
			t.Fatal(err)
		}
		mustExecDB(t, db, "DELETE FROM embedding_metadata WHERE id = ?", row)
		for key, value := range metadata {
			mustExecDB(t, db, "INSERT INTO embedding_metadata(id, key, string_value) VALUES (?, ?, ?)", row, key, value)
		}
	})
}

func (s *chromaStore) remove(t *testing.T, id string) {
	t.Helper()
	s.exec(t, func(db *sql.DB) {
		mustExecDB(t, db, "DELETE FROM embedding_metadata WHERE id IN (SELECT id FROM embeddings WHERE embedding_id = ?)", id)
		mustExecDB(t, db, "DELETE FROM embeddings WHERE embedding_id = ?", id)
	})
}

func chromaPayload(m memtest.Memory) map[string]string {
	out := map[string]string{"data": m.Text, "hash": "h"}
	if at := isoTime(m.CreatedAt); at != "" {
		out["created_at"] = at
	}
	if at := isoTime(m.UpdatedAt); at != "" {
		out["updated_at"] = at
	}
	return out
}

func chromaConnection(dir string) domain.Connection {
	return domain.Connection{ID: "mem", Provider: mem0.Name, Projects: []string{"demo"},
		Settings: map[string]string{"store": "chroma", "path": dir}}
}

func openMem0(t *testing.T, conn domain.Connection) *mem0.Source {
	t.Helper()
	src, err := mem0.NewSource(conn, nil, nil)
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	return src
}

func seedMem0Chroma(t *testing.T, memories []memtest.Memory) memtest.Handle {
	t.Helper()
	store := newChromaStore(t)
	apply := func(t *testing.T, changes []memtest.Memory) {
		for _, m := range changes {
			if m.Deleted {
				store.remove(t, m.ID)
				continue
			}
			store.put(t, m.ID, chromaPayload(m))
		}
	}
	apply(t, memories)
	conn := chromaConnection(store.dir)
	return memtest.Handle{
		Source: openMem0(t, conn), Connection: conn,
		Reopen:     func(t *testing.T) ports.Source { return openMem0(t, conn) },
		Apply:      apply,
		ExternalID: func(m memtest.Memory) string { return "mem0:mem0:" + m.ID },
		StoreDir:   store.dir,
	}
}

// TestConformanceChroma: the preset over the chroma source. Chroma deletes
// physically (no tombstones) and the chroma source reads no vectors.
func TestConformanceChroma(t *testing.T) {
	memtest.Run(t, memtest.SeedFunc(seedMem0Chroma), memtest.Capabilities{
		Updates: true, HostileIDs: true, Unmapped: unmapped,
	})
}

// TestChromaRealShapedRecord reads a record shaped like mem0's own: a UUID
// id, the scope keys as labels and ISO times with an offset.
func TestChromaRealShapedRecord(t *testing.T) {
	// Arrange
	store := newChromaStore(t)
	id := "6f9619ff-8b86-4011-b42d-00cf4fc964ff"
	store.put(t, id, map[string]string{
		"data": "Likes green tea.", "hash": "abc", "user_id": "alice", "agent_id": "helper", "run_id": "r1",
		"created_at": "2026-11-02T10:30:00.123456-08:00", "updated_at": "2026-11-03T08:00:00-08:00", "text_lemmatized": "like green tea",
	})
	conn := chromaConnection(store.dir)
	src := openMem0(t, conn)

	// Act
	items, _ := memtest.Drain(t, src, conn, nil, 10)

	// Assert
	if len(items) != 1 || items[0].Ref.ExternalID != "mem0:mem0:"+id || items[0].Body != "Likes green tea." {
		t.Fatalf("items = %+v", items)
	}
	if want := []string{"agent:helper", "run:r1", "user:alice"}; !slices.Equal(sortedCopy(items[0].Labels), want) {
		t.Fatalf("labels = %v", items[0].Labels)
	}
	if !items[0].CreatedAt.Equal(time.Date(2026, 11, 2, 18, 30, 0, 123456000, time.UTC)) {
		t.Fatalf("created = %v", items[0].CreatedAt)
	}
	if stats := src.Stats(); stats.Store != "chroma" || stats.Chroma == nil || stats.Chroma.Items != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	space, err := src.VectorSpace(context.Background())
	if err != nil || !space.IsZero() {
		t.Fatalf("VectorSpace = %+v, %v; want the unknown space", space, err)
	}
	if vectors, err := src.Vectors(context.Background(), []string{items[0].Ref.ExternalID}); err != nil || len(vectors) != 0 {
		t.Fatalf("Vectors = %v, %v", vectors, err)
	}
}

// TestChromaUnknownLayout: a Chroma collection whose records carry no "data"
// key (plain Chroma documents) is refused, not read as empty memories.
func TestChromaUnknownLayout(t *testing.T) {
	store := newChromaStore(t)
	for index := range chroma.ProbeRecords + 1 {
		store.put(t, string(rune('a'+index)), map[string]string{chroma.DocumentKey: "a plain Chroma document"})
	}
	conn := chromaConnection(store.dir)

	memtest.UnknownLayout(t, openMem0(t, conn), conn, store.dir, `"data"`, "metadb 5-6")

	_, err := openMem0(t, conn).Read(context.Background(), ports.ReadRequest{Connection: conn})
	if !errors.Is(err, chroma.ErrUnknownLayout) {
		t.Fatalf("Read = %v", err)
	}
}

func TestChromaSettingsValidation(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]map[string]string{
		"chroma without path":    {"store": "chroma"},
		"relative path":          {"store": "chroma", "path": "chroma"},
		"qdrant key on chroma":   {"store": "chroma", "path": dir, "idkey": "x"},
		"model on chroma":        {"store": "chroma", "path": dir, "model": "m"},
		"path on qdrant":         {"store": "qdrant", "path": dir},
		"bad collection":         {"store": "chroma", "path": dir, "collection": "a:b"},
		"document key on chroma": {"store": "chroma", "path": dir, "textkey": "memory"},
	}
	for name, settings := range cases {
		conn := domain.Connection{ID: "mem", Provider: mem0.Name, Settings: settings}
		if _, err := mem0.NewSource(conn, nil, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	conn := domain.Connection{ID: "mem", Provider: mem0.Name, Settings: map[string]string{"store": "chroma", "path": dir}}
	if _, err := mem0.NewSource(conn, nil, nil); err != nil {
		t.Fatalf("valid chroma settings refused: %v", err)
	}
}
