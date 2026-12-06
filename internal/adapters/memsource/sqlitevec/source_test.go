package sqlitevec_test

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/sqlitevec"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

var space = domain.VectorSpace{Model: "test-embed", Dim: memtest.VectorDim, Metric: domain.VectorMetricCosine, Normalised: true}

// TestConformanceKeyed: a table with an updated column (read only changes)
// and float32 BLOB vectors.
func TestConformanceKeyed(t *testing.T) {
	memtest.Run(t, memtest.SeedFunc(func(t *testing.T, m []memtest.Memory) memtest.Handle {
		return seedTable(t, m, true)
	}), memtest.Capabilities{Updates: true, Vectors: true, Space: space, HostileIDs: true})
}

// TestConformanceRescan: no updated column (every run is a full pass) and
// JSON text vectors.
func TestConformanceRescan(t *testing.T) {
	memtest.Run(t, memtest.SeedFunc(func(t *testing.T, m []memtest.Memory) memtest.Handle {
		return seedTable(t, m, false)
	}), memtest.Capabilities{Updates: true, Rescans: true, Vectors: true, Space: space, HostileIDs: true,
		Unmapped: []memtest.Field{memtest.FieldTimes}})
}

func settings(path string, keyed bool) map[string]string {
	out := map[string]string{
		"path": path, "table": "memories", "idcolumn": "mid", "textcolumn": "body", "titlecolumn": "title",
		"authorcolumn": "author", "labelscolumn": "labels", "urlcolumn": "link", "createdcolumn": "created",
		"vectorcolumn": "embedding", "model": "test-embed", "metric": "cosine", "normalised": "true",
	}
	if keyed {
		out["updatedcolumn"] = "updated"
	}
	return out
}

func connection(path string, keyed bool) domain.Connection {
	return domain.Connection{ID: "vec", Provider: sqlitevec.Name, Projects: []string{"demo"}, Settings: settings(path, keyed)}
}

func open(t *testing.T, conn domain.Connection) ports.Source {
	t.Helper()
	src, err := sqlitevec.NewSource(conn, nil)
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	return src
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

func blob(values []float32) []byte {
	out := make([]byte, 4*len(values))
	for index, value := range values {
		binary.LittleEndian.PutUint32(out[index*4:], math.Float32bits(value))
	}
	return out
}

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func stamp(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at.UTC().Format(time.RFC3339)
}

// seedTable writes the memories into an ordinary table. Keyed stores carry
// an updated column and BLOB vectors; the other variant uses JSON vectors.
func seedTable(t *testing.T, memories []memtest.Memory, keyed bool) memtest.Handle {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "memories.db")
	vector := func(values []float32) any {
		if keyed {
			return blob(values)
		}
		data, err := json.Marshal(values)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	upsert := func(db *sql.DB, m memtest.Memory) {
		if !keyed {
			// Without an updated column the fixture keeps no times at all.
			m.CreatedAt, m.UpdatedAt = time.Time{}, time.Time{}
		}
		var labels any
		if len(m.Labels) > 0 {
			data, _ := json.Marshal(m.Labels)
			labels = string(data)
		}
		mustExec(t, db, `INSERT INTO memories(mid, body, title, author, labels, link, created, updated, embedding)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(mid) DO UPDATE SET body = excluded.body, updated = excluded.updated, embedding = excluded.embedding`,
			m.ID, m.Text, nullable(m.Title), nullable(m.Author), labels, nullable(m.URL), stamp(m.CreatedAt), stamp(m.UpdatedAt), vector(m.Vector))
	}
	withDB(t, path, func(db *sql.DB) {
		mustExec(t, db, `CREATE TABLE memories(seq INTEGER PRIMARY KEY, mid TEXT NOT NULL UNIQUE, body TEXT, title TEXT,
			author TEXT, labels TEXT, link TEXT, created TEXT, updated TEXT, embedding BLOB)`)
		for _, m := range memories {
			upsert(db, m)
		}
	})
	conn := connection(path, keyed)
	return memtest.Handle{
		Source: open(t, conn), Connection: conn,
		Reopen: func(t *testing.T) ports.Source { return open(t, conn) },
		Apply: func(t *testing.T, changes []memtest.Memory) {
			withDB(t, path, func(db *sql.DB) {
				for _, m := range changes {
					if m.Deleted {
						mustExec(t, db, "DELETE FROM memories WHERE mid = ?", m.ID)
						continue
					}
					upsert(db, m)
				}
			})
		},
		ExternalID: func(m memtest.Memory) string { return sqlitevec.Name + ":memories:" + m.ID },
		StoreDir:   dir,
	}
}

func TestUnknownLayouts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	withDB(t, path, func(db *sql.DB) {
		mustExec(t, db, "CREATE TABLE plain(id INTEGER PRIMARY KEY, body TEXT, other TEXT)")
		mustExec(t, db, "CREATE TABLE dupes(id TEXT, body TEXT)")
		mustExec(t, db, "CREATE VIRTUAL TABLE fts USING fts5(body)")
		mustExec(t, db, "CREATE VIEW plain_view AS SELECT * FROM plain")
		mustExec(t, db, "PRAGMA writable_schema = ON")
		mustExec(t, db, "INSERT INTO sqlite_master(type, name, tbl_name, rootpage, sql) VALUES ('table', 'vecs', 'vecs', 0, 'CREATE VIRTUAL TABLE vecs USING vec0(body text, embedding float[4])')")
	})
	for name, tc := range map[string]struct {
		settings map[string]string
		want     string
	}{
		"missing table":  {map[string]string{"table": "absent", "textcolumn": "body"}, "not found"},
		"missing column": {map[string]string{"table": "plain", "textcolumn": "nope"}, "no column"},
		"not unique id":  {map[string]string{"table": "dupes", "idcolumn": "id", "textcolumn": "body"}, "unique"},
		"virtual":        {map[string]string{"table": "fts", "textcolumn": "body"}, "virtual table"},
		"view":           {map[string]string{"table": "plain_view", "textcolumn": "body"}, "not a table"},
		"vec0":           {map[string]string{"table": "vecs", "textcolumn": "body"}, "memory-jsonl"},
		"unstable rowid": {map[string]string{"table": "dupes", "textcolumn": "body"}, "INTEGER PRIMARY KEY"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.settings["path"] = path
			conn := domain.Connection{ID: "vec", Provider: sqlitevec.Name, Settings: tc.settings}
			memtest.UnknownLayout(t, open(t, conn), conn, dir, tc.want, "supported:")
			if err := open(t, conn).Check(context.Background()); !errors.Is(err, sqlitevec.ErrUnknownLayout) {
				t.Fatalf("Check = %v, want ErrUnknownLayout", err)
			}
		})
	}
}

func TestRowRules(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	withDB(t, path, func(db *sql.DB) {
		mustExec(t, db, "CREATE TABLE notes(id INTEGER PRIMARY KEY, text TEXT, tags TEXT, at INTEGER)")
		mustExec(t, db, "INSERT INTO notes(rowid, text, tags, at) VALUES (1, 'Comma labels and a Unix time.', 'a, b ,a', 1793523600), (2, NULL, NULL, NULL), (3, ?, NULL, NULL), (4, x'00ff', NULL, NULL)",
			strings.Repeat("x", sqlitevec.MaxTextBytes+1))
	})
	conn := domain.Connection{ID: "vec", Provider: sqlitevec.Name, Settings: map[string]string{
		"path": path, "table": "notes", "textcolumn": "text", "labelscolumn": "tags", "createdcolumn": "at",
	}}
	src, err := sqlitevec.NewSource(conn, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	items, _ := memtest.Drain(t, src, conn, nil, 10)

	// Assert
	if len(items) != 1 || items[0].Ref.ExternalID != "sqlite-vec:notes:1" || strings.Join(items[0].Labels, "|") != "a|b" {
		t.Fatalf("items = %+v", items)
	}
	if want := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC); !items[0].CreatedAt.Equal(want) || !items[0].UpdatedAt.Equal(want) {
		t.Fatalf("times = %v %v", items[0].CreatedAt, items[0].UpdatedAt)
	}
	if stats := src.Stats(); stats.TooLong != 1 || stats.NoText != 2 || stats.Items != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	if _, ok := any(src).(ports.VectorSource); !ok {
		t.Fatal("source does not implement VectorSource")
	}
	if got, err := src.VectorSpace(context.Background()); err != nil || !got.IsZero() {
		t.Fatalf("VectorSpace without model = %+v, %v", got, err)
	}
}

func TestMixedDimensionsReportZeroSpace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	withDB(t, path, func(db *sql.DB) {
		mustExec(t, db, "CREATE TABLE notes(id INTEGER PRIMARY KEY, text TEXT, v BLOB)")
		mustExec(t, db, "INSERT INTO notes(text, v) VALUES ('one', ?), ('two', ?)", blob([]float32{1, 0}), blob([]float32{1, 0, 0}))
	})
	conn := domain.Connection{ID: "vec", Provider: sqlitevec.Name, Settings: map[string]string{
		"path": path, "table": "notes", "textcolumn": "text", "vectorcolumn": "v", "model": "m",
	}}
	src, err := sqlitevec.NewSource(conn, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := src.VectorSpace(context.Background()); err != nil || !got.IsZero() {
		t.Fatalf("VectorSpace = %+v, %v; want zero", got, err)
	}
}

func TestSettingsValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	base := func(extra map[string]string) map[string]string {
		out := map[string]string{"path": path, "table": "memories", "textcolumn": "body"}
		for key, value := range extra {
			out[key] = value
		}
		return out
	}
	for name, settings := range map[string]map[string]string{
		"missing table":     {"path": path, "textcolumn": "body"},
		"relative path":     base(map[string]string{"path": "store.db"}),
		"injected table":    base(map[string]string{"table": "memories; DROP TABLE memories"}),
		"quoted column":     base(map[string]string{"textcolumn": `body"`}),
		"model, no vectors": base(map[string]string{"model": "m"}),
		"bad metric":        base(map[string]string{"vectorcolumn": "v", "model": "m", "metric": "manhattan"}),
		"where filter":      base(map[string]string{"where": "1=1"}),
	} {
		conn := domain.Connection{ID: "vec", Provider: sqlitevec.Name, Settings: settings}
		if _, err := sqlitevec.NewSource(conn, nil); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: err = %v, want validation error", name, err)
		}
	}
}
