package sqlitevec_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/internal/memutil"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/sqlitevec"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// keyedStore creates notes(seq, mid, body, updated); mid has no type
// affinity, so integers, text and blobs stay what they are.
func keyedStore(t *testing.T, mode string) (string, domain.Connection) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	withDB(t, path, func(db *sql.DB) {
		mustExec(t, db, "PRAGMA journal_mode="+mode)
		mustExec(t, db, "CREATE TABLE notes(seq INTEGER PRIMARY KEY, mid UNIQUE, body TEXT, updated TEXT, v BLOB)")
	})
	return path, domain.Connection{ID: "vec", Provider: sqlitevec.Name, Settings: map[string]string{
		"path": path, "table": "notes", "idcolumn": "mid", "textcolumn": "body", "updatedcolumn": "updated",
	}}
}

func TestOversizedIDsAndKeysAreSkipped(t *testing.T) {
	// Arrange
	path, conn := keyedStore(t, "delete")
	huge := strings.Repeat("x", 70<<10)
	withDB(t, path, func(db *sql.DB) {
		mustExec(t, db, "INSERT INTO notes(mid, body, updated) VALUES ('a', 'Alpha.', '2026-01-01T00:00:00Z')")
		mustExec(t, db, "INSERT INTO notes(mid, body, updated) VALUES ('b', 'Beta.', ?)", huge)
		mustExec(t, db, "INSERT INTO notes(mid, body, updated) VALUES (?, 'Text id.', '2026-01-02T00:00:00Z')", huge)
		mustExec(t, db, "INSERT INTO notes(mid, body, updated) VALUES (?, 'Blob id.', '2026-01-03T00:00:00Z')", []byte(huge))
	})
	src := open(t, conn).(*sqlitevec.Source)

	// Act
	first, checkpoints := memtest.Drain(t, src, conn, nil, 1)
	again := open(t, conn)
	second, _ := memtest.Drain(t, again, conn, checkpoints, 10)

	// Assert
	if len(first) != 1 || first[0].Ref.ExternalID != "sqlite-vec:notes:a" {
		t.Fatalf("first run = %+v", first)
	}
	if stats := src.Stats(); stats.BadID != 3 || stats.Items != 1 {
		t.Fatalf("stats = %+v, want 3 bad ids", stats)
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
	path, conn := keyedStore(t, "delete")
	withDB(t, path, func(db *sql.DB) {
		mustExec(t, db, "INSERT INTO notes(mid, body, updated) VALUES ('a', 'Alpha.', '2026-01-01 10:00:00'), ('b', 'Beta.', '2026-01-01 10:00:05')")
	})
	_, checkpoints := memtest.Drain(t, open(t, conn), conn, nil, 10)
	withDB(t, path, func(db *sql.DB) {
		mustExec(t, db, "UPDATE notes SET body = 'Alpha, edited.', updated = '2026-01-01 10:00:05' WHERE mid = 'a'")
	})

	// Act
	changed, checkpoints := memtest.Drain(t, open(t, conn), conn, checkpoints, 10)
	quiet, _ := memtest.Drain(t, open(t, conn), conn, checkpoints, 10)

	// Assert
	if len(changed) != 1 || changed[0].Ref.ExternalID != "sqlite-vec:notes:a" || changed[0].Body != "Alpha, edited." {
		t.Fatalf("changed = %+v", changed)
	}
	if len(quiet) != 0 {
		t.Fatalf("a run without changes read %d items", len(quiet))
	}
}

func TestVectorsMatchIntegerIDsWithoutAffinity(t *testing.T) {
	// Arrange
	path, conn := keyedStore(t, "delete")
	withDB(t, path, func(db *sql.DB) {
		mustExec(t, db, "INSERT INTO notes(mid, body, updated, v) VALUES (7, 'Seven.', '2026-01-01', ?)", blob([]float32{0.6, 0.8}))
	})
	conn.Settings["vectorcolumn"], conn.Settings["model"] = "v", "m"
	src := open(t, conn)
	items, _ := memtest.Drain(t, src, conn, nil, 10)
	if len(items) != 1 || items[0].Ref.ExternalID != "sqlite-vec:notes:7" {
		t.Fatalf("items = %+v", items)
	}

	// Act
	vectors, err := src.(ports.VectorSource).Vectors(context.Background(), []string{items[0].Ref.ExternalID})

	// Assert
	if err != nil || len(vectors) != 1 || len(vectors[0].Values) != 2 {
		t.Fatalf("Vectors = %+v, %v", vectors, err)
	}
}

func TestSideFileDuringReadDiscardsTheBatch(t *testing.T) {
	// Arrange
	path, conn := keyedStore(t, "wal")
	withDB(t, path, func(db *sql.DB) {
		mustExec(t, db, "INSERT INTO notes(mid, body, updated) VALUES ('a', 'Alpha.', '2026-01-01')")
	})
	restore := sqlitevec.SetAfterScan(func() error { return os.WriteFile(path+"-wal", nil, 0o600) })
	defer restore()

	// Act
	batch, err := open(t, conn).Read(context.Background(), ports.ReadRequest{Connection: conn})

	// Assert
	if !errors.Is(err, memutil.ErrChanged) || len(batch.Items) != 0 || len(batch.Checkpoints) != 0 {
		t.Fatalf("Read = %d items, %d checkpoints, %v; want ErrChanged and nothing", len(batch.Items), len(batch.Checkpoints), err)
	}
}
