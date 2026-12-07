package app_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// TestIndexRepairTimingOnLargeCorpus times a search-time repair on a synthetic
// corpus the size of a busy data directory (20,000 raw items, 2,000 notes).
// It writes about 100 MB into a temp directory and takes a minute, so it runs
// only with BRAIN_INDEX_BENCH=1:
//
//	BRAIN_INDEX_BENCH=1 go test -run TestIndexRepairTimingOnLargeCorpus -v ./internal/app/
func TestIndexRepairTimingOnLargeCorpus(t *testing.T) {
	if os.Getenv("BRAIN_INDEX_BENCH") != "1" {
		t.Skip("set BRAIN_INDEX_BENCH=1 to time the repair on a 22,000-document corpus")
	}
	const (
		itemCount = 20000
		noteCount = 2000
	)
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := store.PutProject(ctx, domain.Project{ID: "p1", Name: "p1", Kind: domain.ProjectKindRepository, CreatedAt: created}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for i := 0; i < noteCount; i++ {
		note := domain.Note{
			ID: fmt.Sprintf("note-2026-01-01-bench-%05d", i), ProjectID: "p1",
			Title: fmt.Sprintf("Bench note %d", i), Body: benchBody(i), CreatedAt: created.Add(time.Duration(i) * time.Minute),
		}
		if _, err := store.AppendNote(ctx, note); err != nil {
			t.Fatalf("AppendNote %d: %v", i, err)
		}
	}
	items := make([]domain.Item, 0, 1000)
	for i := 0; i < itemCount; i++ {
		items = append(items, rawItem("tracker", fmt.Sprintf("ISSUE-%05d", i), fmt.Sprintf("Issue %d", i), benchBody(i)))
		if len(items) == cap(items) {
			if _, err := store.Items().Apply(ctx, items); err != nil {
				t.Fatalf("Apply items: %v", err)
			}
			items = items[:0]
		}
	}
	t.Logf("corpus written in %s", time.Since(start).Round(time.Millisecond))

	index, err := sqliteindex.Open(filepath.Join(dataDir, "index", "brain.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = index.Close() }()
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = dataDir
	application := app.New(cfg, app.Dependencies{Store: store, Index: index})

	timed := func(label string, fn func() error) time.Duration {
		t.Helper()
		began := time.Now()
		if err := fn(); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		elapsed := time.Since(began)
		t.Logf("%-40s %s", label, elapsed.Round(time.Millisecond))
		return elapsed
	}
	reindex := func() error {
		result, err := application.Reindex(ctx, app.IndexOptions{})
		t.Logf("  documents=%d written=%d pruned=%d compacted=%v", result.Documents, result.Written, result.Pruned, result.Compacted)
		return err
	}
	timed("first full reindex (empty index)", reindex)
	timed("reindex of an unchanged corpus", reindex)
	timed("search-time repair, unchanged corpus", func() error {
		if err := app.MarkIndexDirty(dataDir); err != nil {
			return err
		}
		_, err := application.SearchWith(ctx, app.SearchOptions{Text: "bench note"})
		return err
	})
	timed("search without a repair", func() error {
		_, err := application.SearchWith(ctx, app.SearchOptions{Text: "bench note"})
		return err
	})

	// Compaction threshold: what a full optimize costs on this corpus, and
	// what N incremental rewrites without it cost a query.
	timed("Optimize of the whole index", func() error { return index.Optimize(ctx) })
	query := func() time.Duration {
		const runs = 20
		began := time.Now()
		for i := 0; i < runs; i++ {
			if _, err := application.SearchWith(ctx, app.SearchOptions{Text: fmt.Sprintf("token%d alpha", i*37)}); err != nil {
				t.Fatal(err)
			}
		}
		return time.Since(began) / runs
	}
	t.Logf("%-40s %s", "query after optimize (avg of 20)", query().Round(time.Microsecond))
	for _, rewrites := range []int{500, 2000, 5000} {
		items := make([]domain.Item, 0, rewrites)
		for i := 0; i < rewrites; i++ {
			items = append(items, rawItem("tracker", fmt.Sprintf("ISSUE-%05d", i), fmt.Sprintf("Issue %d", i), benchBody(i)+fmt.Sprintf(" rewrite%d", rewrites)))
		}
		if _, err := store.Items().Apply(ctx, items); err != nil {
			t.Fatal(err)
		}
		timed(fmt.Sprintf("reindex after %d changed items", rewrites), func() error {
			result, err := application.Reindex(ctx, app.IndexOptions{})
			t.Logf("  written=%d compacted=%v", result.Written, result.Compacted)
			return err
		})
		t.Logf("%-40s %s", fmt.Sprintf("query after %d rewrites (avg of 20)", rewrites), query().Round(time.Microsecond))
		timed("  Optimize afterwards", func() error { return index.Optimize(ctx) })
		t.Logf("%-40s %s", "  query after that optimize", query().Round(time.Microsecond))
	}
}

func benchBody(i int) string {
	return fmt.Sprintf("Body %d of the synthetic corpus: lorem ipsum dolor sit amet, consectetur adipiscing elit, "+
		"sed do eiusmod tempor incididunt ut labore et dolore magna aliqua. Ut enim ad minim veniam, quis nostrud "+
		"exercitation ullamco laboris nisi ut aliquip ex ea commodo consequat; token%d alpha%d beta%d.", i, i, i%97, i%13)
}
