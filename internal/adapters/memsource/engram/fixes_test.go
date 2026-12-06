package engram_test

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/engram"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// keyedStore creates an engram-shaped table with the change marker.
func keyedStore(t *testing.T) (string, domain.Connection) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "engram.db")
	execAll(t, path, func(db *sql.DB) {
		mustExec(t, db, `CREATE TABLE observations(id INTEGER PRIMARY KEY AUTOINCREMENT, sync_id TEXT, content TEXT,
			created_at TEXT, updated_at TEXT, deleted_at TEXT)`)
	})
	return path, connection(path)
}

func TestOversizedKeysAndIDsAreSkipped(t *testing.T) {
	// Arrange
	path, conn := keyedStore(t)
	huge := strings.Repeat("9", 70<<10)
	execAll(t, path, func(db *sql.DB) {
		mustExec(t, db, "INSERT INTO observations(sync_id, content, created_at, updated_at) VALUES ('a', 'Alpha.', '2026-01-01 10:00:00', '2026-01-01 10:00:00')")
		mustExec(t, db, "INSERT INTO observations(sync_id, content, created_at, updated_at) VALUES (?, 'Long id.', '2026-01-02 10:00:00', '2026-01-02 10:00:00')", huge)
		mustExec(t, db, "INSERT INTO observations(sync_id, content, created_at, updated_at) VALUES ('c', 'Long time.', '2026-01-03 10:00:00', ?)", huge)
	})
	src := open(t, conn).(*engram.Source)

	// Act
	first, checkpoints := memtest.Drain(t, src, conn, nil, 1)
	second, _ := memtest.Drain(t, open(t, conn), conn, checkpoints, 10)

	// Assert
	if len(first) != 1 || first[0].Ref.ExternalID != "engram:observations:a" {
		t.Fatalf("first run = %+v", first)
	}
	if stats := src.Stats(); stats.BadID != 2 || stats.Items != 1 {
		t.Fatalf("stats = %+v, want 2 bad ids", stats)
	}
	for _, checkpoint := range checkpoints {
		if len(checkpoint.Data) > 4<<10 {
			t.Fatalf("checkpoint holds %d bytes", len(checkpoint.Data))
		}
	}
	if len(second) != 0 {
		t.Fatalf("second run read %d items", len(second))
	}
}

func TestSameSecondChangeBehindTheCursor(t *testing.T) {
	// Arrange
	path, conn := keyedStore(t)
	execAll(t, path, func(db *sql.DB) {
		mustExec(t, db, `INSERT INTO observations(sync_id, content, created_at, updated_at) VALUES
			('a', 'Alpha.', '2026-01-01 10:00:00', '2026-01-01 10:00:00'),
			('b', 'Beta.', '2026-01-01 10:00:05', '2026-01-01 10:00:05')`)
	})
	_, checkpoints := memtest.Drain(t, open(t, conn), conn, nil, 10)
	execAll(t, path, func(db *sql.DB) {
		mustExec(t, db, "UPDATE observations SET content = 'Alpha, edited.', updated_at = '2026-01-01 10:00:05' WHERE sync_id = 'a'")
	})

	// Act
	changed, checkpoints := memtest.Drain(t, open(t, conn), conn, checkpoints, 10)
	quiet, _ := memtest.Drain(t, open(t, conn), conn, checkpoints, 10)

	// Assert
	if len(changed) != 1 || changed[0].Ref.ExternalID != "engram:observations:a" || changed[0].Body != "Alpha, edited." {
		t.Fatalf("changed = %+v", changed)
	}
	if len(quiet) != 0 {
		t.Fatalf("a run without changes read %d items", len(quiet))
	}
}
