package memutil

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// writeDB creates a database with one table in journal mode mode and closes
// it cleanly.
func writeDB(t *testing.T, path, mode string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"PRAGMA journal_mode=" + mode,
		"CREATE TABLE notes(id INTEGER PRIMARY KEY, text TEXT)",
		"INSERT INTO notes(text) VALUES ('one'), ('two')",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func dirState(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		lines = append(lines, entry.Name()+" "+hex.EncodeToString(sum[:]))
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func TestOpenSQLiteWritesNothing(t *testing.T) {
	for _, mode := range []string{"delete", "wal"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			path := filepath.Join(dir, "store.db")
			writeDB(t, path, mode)
			before := dirState(t, dir)
			ctx := context.Background()

			// Act
			db, err := OpenSQLite(ctx, path)
			if err != nil {
				t.Fatalf("OpenSQLite: %v", err)
			}
			var count int
			queryErr := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM notes").Scan(&count)
			stable := db.Stable()
			closeErr := db.Close()

			// Assert
			if queryErr != nil || count != 2 || stable != nil || closeErr != nil {
				t.Fatalf("count=%d query=%v stable=%v close=%v", count, queryErr, stable, closeErr)
			}
			if after := dirState(t, dir); after != before {
				t.Fatalf("store directory changed:\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

func TestOpenSQLiteRefusesSideFilesAndForeignFiles(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	writeDB(t, path, "wal")
	if err := os.WriteFile(path+"-wal", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	text := filepath.Join(dir, "plain.db")
	if err := os.WriteFile(text, []byte("not a database at all, just text"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Act
	_, sideErr := OpenSQLite(context.Background(), path)
	_, textErr := OpenSQLite(context.Background(), text)

	// Assert
	if !errors.Is(sideErr, ErrSideFiles) || !strings.Contains(sideErr.Error(), "copy") {
		t.Fatalf("side file: err = %v", sideErr)
	}
	if strings.Contains(sideErr.Error(), dir) {
		t.Fatalf("error leaks the directory: %v", sideErr)
	}
	if !errors.Is(textErr, ErrNotSQLite) {
		t.Fatalf("text file: err = %v", textErr)
	}
}

func TestStableDetectsChange(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	writeDB(t, path, "wal")
	db, err := OpenSQLite(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	// Act
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}

	// Assert
	if err := db.Stable(); !errors.Is(err, ErrChanged) {
		t.Fatalf("Stable = %v, want ErrChanged", err)
	}
}

func TestParseTimeAndTitle(t *testing.T) {
	want := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	for _, raw := range []string{"2026-11-01T09:00:00Z", "2026-11-01 09:00:00", "1793523600", "1793523600000"} {
		if got := ParseTime(raw); !got.Equal(want) {
			t.Errorf("ParseTime(%q) = %v", raw, got)
		}
	}
	if got := ParseTime("yesterday"); !got.IsZero() {
		t.Errorf("ParseTime(yesterday) = %v", got)
	}
	if got := Title("", "\n  first\tline \nsecond"); got != "first line" {
		t.Errorf("Title = %q", got)
	}
	if _, ok := ExternalID("p", "c", "tab\tid"); ok {
		t.Error("control characters accepted")
	}
}
