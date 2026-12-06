package memutil

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestErrorsNameTheBaseNameOnly(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	missing := filepath.Join(dir, "absent.db")

	// Act
	_, openErr := OpenSQLite(context.Background(), missing)
	_, headerErr := IsSQLite(missing)

	// Assert
	for _, err := range []error{openErr, headerErr} {
		if err == nil || strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "absent.db") {
			t.Fatalf("err = %v; want the base name without the directory", err)
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("err = %v; want os.ErrNotExist kept", err)
		}
	}
}

func TestEmptyJournalIsAccepted(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	writeDB(t, path, "truncate")
	info, err := os.Stat(path + "-journal")
	if err != nil || info.Size() != 0 {
		t.Fatalf("TRUNCATE mode left no empty journal: %v", err)
	}
	before := dirState(t, dir)

	// Act
	db, openErr := OpenSQLite(context.Background(), path)
	var count int
	if openErr == nil {
		openErr = db.QueryRow("SELECT COUNT(*) FROM notes").Scan(&count)
		if err := db.Stable(); err != nil {
			openErr = err
		}
		_ = db.Close()
	}

	// Assert
	if openErr != nil || count != 2 {
		t.Fatalf("open with an empty journal: count=%d err=%v", count, openErr)
	}
	if after := dirState(t, dir); after != before {
		t.Fatalf("store directory changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestNonEmptyJournalIsRefused(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	writeDB(t, path, "delete")
	if err := os.WriteFile(path+"-journal", []byte("hot journal bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := OpenSQLite(context.Background(), path)

	// Assert
	if !errors.Is(err, ErrSideFiles) {
		t.Fatalf("err = %v, want ErrSideFiles", err)
	}
}
