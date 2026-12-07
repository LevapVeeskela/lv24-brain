package main

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/adapters/vectorindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/mcpserver"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// writeHintSpace is the active space of the write-hint tests.
var writeHintSpace = domain.VectorSpace{Model: "count-embed", Dim: 4, Metric: domain.VectorMetricCosine, Normalised: true}

// countingEmbedder answers one fixed unit vector and counts query requests
// (single-text calls).
type countingEmbedder struct {
	mu      sync.Mutex
	queries int
}

func (c *countingEmbedder) Space(context.Context) (domain.VectorSpace, error) {
	return writeHintSpace, nil
}

func (c *countingEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	c.mu.Lock()
	if len(texts) == 1 {
		c.queries++
	}
	c.mu.Unlock()
	out := make([][]float32, len(texts))
	for index := range texts {
		out[index] = []float32{1, 0, 0, 0}
	}
	return out, nil
}

func (c *countingEmbedder) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.queries
}

// hybridOnApp is a local brain with search.hybrid: on, an embedded corpus and
// a counting embedder.
func hybridOnApp(t *testing.T) (*app.App, *countingEmbedder) {
	t.Helper()
	dataDir := t.TempDir()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	index, err := sqliteindex.Open(filepath.Join(dataDir, "index", "brain.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = index.Close() })
	vectors := vectorindex.New(filepath.Join(dataDir, "index", "vectors.db"))
	t.Cleanup(func() { _ = vectors.Close() })
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = dataDir
	cfg.Embeddings = config.EmbeddingsConfig{Enabled: true, BaseURL: "http://127.0.0.1:1/v1", Model: writeHintSpace.Model, Dim: writeHintSpace.Dim}
	cfg.Search.Hybrid = config.SearchHybridOn
	embedder := &countingEmbedder{}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	application := app.New(cfg, app.Dependencies{
		Store: store, Index: index, Now: func() time.Time { return now },
		Vectors: app.VectorDependencies{
			Store:    vectors,
			Embedder: func(context.Context) (ports.Embedder, error) { return embedder, nil },
		},
	})
	ctx := context.Background()
	if _, err := application.SaveProject(ctx, app.ProjectInput{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"deploy pipeline checklist", "release rollout steps"} {
		if _, err := application.Note(ctx, app.NoteInput{ProjectID: "demo", Title: title, Body: "deploy notes", AllowDuplicate: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := application.Reindex(ctx, app.IndexOptions{}); err != nil {
		t.Fatal(err)
	}
	if result, err := application.IndexVectors(ctx, app.IndexVectorsOptions{}); err != nil || result.Embedded == 0 {
		t.Fatalf("embed corpus: %+v, %v", result, err)
	}
	return application, embedder
}

func TestCLIWriteHintStaysLexicalWithHybridOn(t *testing.T) {
	// Arrange
	application, embedder := hybridOnApp(t)
	before := embedder.count()

	// Act
	similar, err := similarRecords(application, "demo", "deploy pipeline", "")

	// Assert
	if err != nil || len(similar) == 0 {
		t.Fatalf("similar = %v, err %v", similar, err)
	}
	if got := embedder.count() - before; got != 0 {
		t.Fatalf("a CLI write hint asked the embedder %d times", got)
	}
	// Control: the user search entry point does follow the setting.
	if _, err := application.SearchWithReport(context.Background(), app.SearchOptions{Text: "deploy pipeline", ProjectID: "demo", Hybrid: app.SearchHybridConfig}); err != nil {
		t.Fatal(err)
	}
	if embedder.count()-before != 1 {
		t.Fatalf("control search did not embed: %d calls", embedder.count()-before)
	}
}

func TestMCPWriteHintStaysLexicalWithHybridOn(t *testing.T) {
	// Arrange
	application, embedder := hybridOnApp(t)
	backend := mcpBackend{app: application}
	before := embedder.count()

	// Act: the write hint search (Lexical set by mcpserver.similarRecords).
	hits, err := backend.Search(context.Background(), mcpserver.SearchInput{Query: "deploy pipeline", ProjectID: "demo", Limit: 10, Lexical: true})

	// Assert
	if err != nil || len(hits) == 0 {
		t.Fatalf("hits = %v, err %v", hits, err)
	}
	if got := embedder.count() - before; got != 0 {
		t.Fatalf("an MCP write hint asked the embedder %d times", got)
	}
	// Control: brain_search follows search.hybrid.
	if _, err := backend.Search(context.Background(), mcpserver.SearchInput{Query: "deploy pipeline", ProjectID: "demo", Limit: 10}); err != nil {
		t.Fatal(err)
	}
	if embedder.count()-before != 1 {
		t.Fatalf("brain_search did not embed: %d calls", embedder.count()-before)
	}
}
