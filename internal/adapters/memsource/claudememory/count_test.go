package claudememory_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/claudememory"
	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/memtest"
)

// TestCountMemoriesCountsANonRegularMemoryFileAsSkipped: a ".md" entry Read
// skips whole (here a directory) is one live, skipped memory, and counting
// leaves Read's statistics alone.
func TestCountMemoriesCountsANonRegularMemoryFileAsSkipped(t *testing.T) {
	// Arrange
	h := seedDir(t, memtest.Fixture()[:2])
	if err := os.Mkdir(filepath.Join(h.StoreDir, "not-a-file.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	source := h.Source.(*claudememory.Source)

	// Act
	count, err := source.CountMemories(context.Background())

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if count.Live != 3 || count.Skipped != 1 || !count.SkipsCounted {
		t.Fatalf("count = %+v, want 3 live with 1 skipped", count)
	}
	if stats := source.Stats(); stats != (claudememory.Stats{}) {
		t.Fatalf("counting changed Read's statistics: %+v", stats)
	}
}
