package engram_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/engram"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const engramTime = "2006-01-02 15:04:05"

var unmapped = []memtest.Field{memtest.FieldAuthor, memtest.FieldURL}

func TestConformanceSQLiteWithChangeMarker(t *testing.T) {
	memtest.Run(t, memtest.SeedFunc(func(t *testing.T, m []memtest.Memory) memtest.Handle {
		return seedSQLite(t, m, true)
	}), memtest.Capabilities{Tombstones: true, Updates: true, Unmapped: unmapped})
}

func TestConformanceSQLiteWithoutChangeMarker(t *testing.T) {
	memtest.Run(t, memtest.SeedFunc(func(t *testing.T, m []memtest.Memory) memtest.Handle {
		return seedSQLite(t, m, false)
	}), memtest.Capabilities{Tombstones: true, Updates: true, Rescans: true,
		Unmapped: append([]memtest.Field{memtest.FieldTimes}, unmapped...)})
}

func TestConformanceSQLiteWAL(t *testing.T) {
	memtest.Run(t, memtest.SeedFunc(func(t *testing.T, m []memtest.Memory) memtest.Handle {
		return seedSQLiteMode(t, m, true, "wal")
	}), memtest.Capabilities{Tombstones: true, Updates: true, Unmapped: unmapped})
}

func TestConformanceJSONExport(t *testing.T) {
	memtest.Run(t, memtest.SeedFunc(seedJSON), memtest.Capabilities{Tombstones: true, Updates: true, Unmapped: unmapped})
}

func connection(path string) domain.Connection {
	return domain.Connection{ID: "eng", Provider: engram.Name, Projects: []string{"demo"}, Settings: map[string]string{"path": path}}
}

func open(t *testing.T, conn domain.Connection) ports.Source {
	t.Helper()
	src, err := engram.NewSource(conn, nil)
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	return src
}

func externalID(m memtest.Memory) string { return engram.Name + ":" + engram.Collection + ":" + m.ID }

func stamp(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at.UTC().Format(engramTime)
}

func labelAt(labels []string, index int) string {
	if index < len(labels) {
		return labels[index]
	}
	return ""
}

func execAll(t *testing.T, path string, run func(db *sql.DB)) {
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

// seedSQLite writes the memories into an engram-shaped database; keyed adds
// the updated_at and deleted_at columns.
func seedSQLite(t *testing.T, memories []memtest.Memory, keyed bool) memtest.Handle {
	t.Helper()
	return seedSQLiteMode(t, memories, keyed, "delete")
}

// seedSQLiteMode is seedSQLite with the journal mode of the store ("wal" is
// what Engram uses; the store is closed cleanly, so no side file is left).
func seedSQLiteMode(t *testing.T, memories []memtest.Memory, keyed bool, mode string) memtest.Handle {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "engram.db")
	columns := "id INTEGER PRIMARY KEY AUTOINCREMENT, sync_id TEXT, session_id TEXT, type TEXT, title TEXT, content TEXT, project TEXT, scope TEXT, topic_key TEXT, created_at TEXT, deleted_at TEXT, superseded_by_sync_id TEXT"
	if keyed {
		columns += ", updated_at TEXT"
	}
	upsert := func(db *sql.DB, m memtest.Memory) {
		if !keyed {
			// A store without updated_at keeps no times in this fixture.
			m.CreatedAt = time.Time{}
		}
		updatedCol := ""
		args := []any{m.Text, m.Title, labelAt(m.Labels, 0), labelAt(m.Labels, 1), stamp(m.CreatedAt)}
		if keyed {
			updatedCol = ", updated_at = ?"
			args = append(args, stamp(m.UpdatedAt))
		}
		result, err := db.Exec("UPDATE observations SET content = ?, title = ?, type = ?, scope = ?, created_at = ?"+updatedCol+" WHERE sync_id = ?", append(args, m.ID)...)
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := result.RowsAffected(); n > 0 {
			return
		}
		if keyed {
			mustExec(t, db, "INSERT INTO observations(sync_id, content, title, type, scope, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
				m.ID, m.Text, m.Title, labelAt(m.Labels, 0), labelAt(m.Labels, 1), stamp(m.CreatedAt), stamp(m.UpdatedAt))
			return
		}
		mustExec(t, db, "INSERT INTO observations(sync_id, content, title, type, scope, created_at) VALUES (?, ?, ?, ?, ?, ?)",
			m.ID, m.Text, m.Title, labelAt(m.Labels, 0), labelAt(m.Labels, 1), stamp(m.CreatedAt))
	}
	execAll(t, path, func(db *sql.DB) {
		mustExec(t, db, "PRAGMA journal_mode="+mode)
		mustExec(t, db, "CREATE TABLE observations("+columns+")")
		for _, m := range memories {
			upsert(db, m)
		}
	})
	conn := connection(path)
	return memtest.Handle{
		Source: open(t, conn), Connection: conn,
		Reopen: func(t *testing.T) ports.Source { return open(t, conn) },
		Apply: func(t *testing.T, changes []memtest.Memory) {
			execAll(t, path, func(db *sql.DB) {
				for _, m := range changes {
					if m.Deleted {
						// Only deleted_at moves: the change key must still see it.
						mustExec(t, db, "UPDATE observations SET deleted_at = ? WHERE sync_id = ?", time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC).Format(engramTime), m.ID)
						continue
					}
					upsert(db, m)
				}
			})
		},
		ExternalID: externalID,
		StoreDir:   dir,
		Relate: func(t *testing.T, relations []memtest.Relation) {
			execAll(t, path, func(db *sql.DB) { insertRelations(t, db, relations) })
		},
	}
}

type jsonObservation struct {
	ID        int64   `json:"id"`
	SyncID    string  `json:"sync_id"`
	Type      string  `json:"type,omitempty"`
	Title     string  `json:"title,omitempty"`
	Content   string  `json:"content"`
	Scope     string  `json:"scope,omitempty"`
	CreatedAt any     `json:"created_at,omitempty"`
	UpdatedAt any     `json:"updated_at,omitempty"`
	DeletedAt string  `json:"deleted_at,omitempty"`
	Project   *string `json:"project"`
}

func seedJSON(t *testing.T, memories []memtest.Memory) memtest.Handle {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "engram-export.json")
	var rows []jsonObservation
	index := map[string]int{}
	put := func(m memtest.Memory) {
		row := jsonObservation{
			SyncID: m.ID, Content: m.Text, Title: m.Title, Type: labelAt(m.Labels, 0), Scope: labelAt(m.Labels, 1),
			CreatedAt: stamp(m.CreatedAt), UpdatedAt: stamp(m.UpdatedAt),
		}
		if at, ok := index[m.ID]; ok {
			row.ID = rows[at].ID
			if m.Deleted {
				row = rows[at]
				row.DeletedAt = time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC).Format(engramTime)
			}
			rows[at] = row
			return
		}
		row.ID = int64(len(rows) + 1)
		index[m.ID] = len(rows)
		rows = append(rows, row)
	}
	var relations []map[string]any
	write := func() {
		export := map[string]any{"observations": rows}
		if relations != nil {
			export["version"], export["relations"] = "0.2.0", relations
		}
		data, err := json.Marshal(export)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range memories {
		put(m)
	}
	write()
	conn := connection(path)
	return memtest.Handle{
		Source: open(t, conn), Connection: conn,
		Reopen: func(t *testing.T) ports.Source { return open(t, conn) },
		Apply: func(t *testing.T, changes []memtest.Memory) {
			for _, m := range changes {
				put(m)
			}
			write()
		},
		ExternalID: externalID,
		StoreDir:   dir,
		Relate: func(t *testing.T, list []memtest.Relation) {
			for _, relation := range list {
				relations = append(relations, map[string]any{
					"sync_id": relation.ID, "source_id": relation.From, "target_id": relation.To,
					"relation": relation.Verb, "judgment_status": relation.Status, "reason": nil,
					"created_at": "2026-11-03 10:00:00", "updated_at": "2026-11-03 10:00:00",
				})
			}
			write()
		},
	}
}

func TestUnknownLayout(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "other.db")
	execAll(t, dbPath, func(db *sql.DB) { mustExec(t, db, "CREATE TABLE notes(id INTEGER PRIMARY KEY, text TEXT)") })
	jsonPath := filepath.Join(dir, "other.json")
	if err := os.WriteFile(jsonPath, []byte(`{"notes": []}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Act / Assert
	for _, path := range []string{dbPath, jsonPath} {
		conn := connection(path)
		memtest.UnknownLayout(t, open(t, conn), conn, dir, "engram SQLite", "engram JSON export")
		_, err := open(t, conn).Read(context.Background(), ports.ReadRequest{Connection: conn})
		if !errors.Is(err, engram.ErrUnknownLayout) {
			t.Errorf("%s: Read err = %v, want ErrUnknownLayout", filepath.Base(path), err)
		}
	}
}

func TestRefusesRunningStore(t *testing.T) {
	// Arrange
	handle := seedSQLite(t, memtest.Fixture()[:2], true)
	path := handle.Connection.Settings["path"]
	if err := os.WriteFile(path+"-wal", nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := handle.Source.Read(context.Background(), ports.ReadRequest{Connection: handle.Connection})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "copy") || strings.Contains(err.Error(), handle.StoreDir) {
		t.Fatalf("Read on a store with a -wal file: %v", err)
	}
}

func TestIDsLabelsAndSkips(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	path := filepath.Join(dir, "engram.db")
	execAll(t, path, func(db *sql.DB) {
		mustExec(t, db, "CREATE TABLE observations(id INTEGER PRIMARY KEY, sync_id TEXT, type TEXT, scope TEXT, topic_key TEXT, project TEXT, content TEXT, superseded_by_sync_id TEXT, updated_at TEXT)")
		mustExec(t, db, "INSERT INTO observations(id, sync_id, type, scope, topic_key, project, content, superseded_by_sync_id, updated_at) VALUES "+
			"(1, NULL, 'decision', 'project', 'arch/db', 'demo', 'No sync id falls back to the row id.', 'obs-9', '2026-11-01 09:00:00'),"+
			"(2, 'bad'||char(9)||'id', NULL, NULL, NULL, NULL, 'A control character in the id.', NULL, '2026-11-01 09:00:01'),"+
			"(3, 'empty', NULL, NULL, NULL, NULL, '   ', NULL, '2026-11-01 09:00:02')")
	})
	conn := connection(path)
	conn.Projects = nil
	src, err := engram.NewSource(conn, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	items, _ := memtest.Drain(t, src, conn, nil, 10)

	// Assert
	if len(items) != 1 || items[0].Ref.ExternalID != "engram:observations:local-1" {
		t.Fatalf("items = %+v", items)
	}
	want := []string{"decision", "project", "arch/db", "demo", engram.SupersededLabel}
	if strings.Join(items[0].Labels, ",") != strings.Join(want, ",") || items[0].ProjectID != "" {
		t.Fatalf("labels = %q project = %q", items[0].Labels, items[0].ProjectID)
	}
	if stats := src.Stats(); stats.BadID != 1 || stats.NoText != 1 || stats.Items != 1 {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestSettingsValidation(t *testing.T) {
	for name, settings := range map[string]map[string]string{
		"missing":  {},
		"relative": {"path": "engram.db"},
		"absent":   {"path": filepath.Join(t.TempDir(), "absent.db")},
		"unknown":  {"path": filepath.Join(t.TempDir(), "x.db"), "model": "m"},
	} {
		conn := domain.Connection{ID: "eng", Provider: engram.Name, Settings: settings}
		if _, err := engram.NewSource(conn, nil); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: err = %v, want validation error", name, err)
		}
	}
}
