package memutil

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestHashFilesHashesNamesSizesThenContents(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "b.jsonl"), "two")
	writeFile(t, filepath.Join(dir, "a.jsonl"), "one")
	files := []StoreFile{{Name: "b.jsonl", Path: filepath.Join(dir, "b.jsonl")}, {Name: "a.jsonl", Path: filepath.Join(dir, "a.jsonl")}}
	want := sha256.Sum256([]byte("a.jsonl\x00b.jsonl\x003\x003\x00one\x00two\x00"))

	// Act
	got, err := HashFiles(context.Background(), files)

	// Assert
	if err != nil || got != hex.EncodeToString(want[:]) {
		t.Fatalf("HashFiles = %q, %v; want %x", got, err, want)
	}
}

func TestHashFilesChangesWithContentNameAndOrderIndependence(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	path := filepath.Join(dir, "m.jsonl")
	writeFile(t, path, "same size")
	ctx := context.Background()
	first, _ := HashFiles(ctx, []StoreFile{{Name: "m.jsonl", Path: path}})

	// Act
	renamed, _ := HashFiles(ctx, []StoreFile{{Name: "n.jsonl", Path: path}})
	writeFile(t, path, "same SIZE")
	edited, _ := HashFiles(ctx, []StoreFile{{Name: "m.jsonl", Path: path}})

	// Assert
	if first == renamed || first == edited || len(first) != 64 {
		t.Fatalf("hashes did not change: %s %s %s", first, renamed, edited)
	}
}

func TestHashFilesRefusesNonRegularAndHonoursContext(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	path := filepath.Join(dir, "m.jsonl")
	writeFile(t, path, "x")
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	_, dirErr := HashFiles(context.Background(), []StoreFile{{Name: "d", Path: dir}})
	_, ctxErr := HashFiles(cancelled, []StoreFile{{Name: "m", Path: path}})

	// Assert
	if dirErr == nil {
		t.Fatal("a directory was hashed")
	}
	if !errors.Is(ctxErr, context.Canceled) {
		t.Fatalf("cancelled hash: %v", ctxErr)
	}
}

func TestFingerprintSQLiteRefusesSideFilesAndOtherFiles(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	db := filepath.Join(dir, "store.db")
	writeDB(t, db, "DELETE")
	text := filepath.Join(dir, "plain.txt")
	writeFile(t, text, "not a database")
	ctx := context.Background()

	// Act
	clean, cleanErr := FingerprintSQLite(ctx, db)
	_, textErr := FingerprintSQLite(ctx, text)
	writeFile(t, db+"-wal", "pending")
	_, sideErr := FingerprintSQLite(ctx, db)

	// Assert
	if cleanErr != nil || len(clean) != 64 {
		t.Fatalf("clean database: %q, %v", clean, cleanErr)
	}
	if !errors.Is(textErr, ErrNotSQLite) {
		t.Fatalf("plain file: %v", textErr)
	}
	if !errors.Is(sideErr, ErrSideFiles) || !errors.Is(sideErr, ports.ErrStoreInUse) {
		t.Fatalf("database with a -wal file: %v", sideErr)
	}
	// A non-empty rollback journal is refused too; an empty one is not.
	if err := os.Remove(db + "-wal"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, db+"-journal", "")
	if _, err := FingerprintSQLite(ctx, db); err != nil {
		t.Fatalf("empty journal: %v", err)
	}
	writeFile(t, db+"-journal", "pending")
	if _, err := FingerprintSQLite(ctx, db); !errors.Is(err, ports.ErrStoreInUse) {
		t.Fatalf("non-empty journal: %v", err)
	}
}
