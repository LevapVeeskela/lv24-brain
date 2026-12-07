package fsstore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestOpenExistingCreatesNothing(t *testing.T) {
	// Arrange
	dir := t.TempDir()

	// Act
	_, err := OpenExisting(dir)

	// Assert
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("OpenExisting created %s", entries[0].Name())
	}
}

func TestOpenExistingOpensADataDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, projectsDir), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := OpenExisting("  " + dir + "  ")
	if err != nil {
		t.Fatal(err)
	}
	if store.Root() != dir {
		t.Fatalf("root = %q, want %q", store.Root(), dir)
	}
}
