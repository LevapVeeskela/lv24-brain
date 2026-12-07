package eval

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// HybridBenchEnv enables TestHybridLatency10k; the normal suite skips it.
const HybridBenchEnv = "BRAIN_HYBRID_BENCH"

const (
	benchRecords    = 10_000
	benchQueries    = 200
	benchVocabulary = 3_000
	benchBatch      = 500
)

// TestHybridLatency10k is the latency condition of the gate (spec S3 §6.5): a
// synthetic corpus of 10,000 records with 384-dimension hash-v1 vectors, and
// the p95 of a hybrid search with the query-vector time measured apart. The
// index and the sidecar are filled directly; the search runs through the use
// case exactly as brain search does.
func TestHybridLatency10k(t *testing.T) {
	if os.Getenv(HybridBenchEnv) != "1" {
		t.Skipf("set %s=1 to run the 10,000-record hybrid latency gate", HybridBenchEnv)
	}
	// Arrange
	ctx := context.Background()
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
	embedder := &timedEmbedder{inner: NewHashEmbedder(HashEmbedderDim)}
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = dataDir
	deps := app.Dependencies{Store: store, Index: index}
	if _, err := wireHybrid(ctx, &cfg, &deps, dataDir, embedder.inner); err != nil {
		t.Fatal(err)
	}
	deps.Vectors.Embedder = func(context.Context) (ports.Embedder, error) { return embedder, nil }
	t.Cleanup(func() { _ = deps.Vectors.Store.Close() })
	words := benchWords()
	random := rand.New(rand.NewPCG(6, 12))
	started := time.Now()
	fillBenchCorpus(t, ctx, index, deps.Vectors.Store, embedder.inner, words, random)
	t.Logf("corpus: %d records, %d dimensions, built in %v", benchRecords, HashEmbedderDim, time.Since(started).Round(time.Millisecond))
	useCase := app.New(cfg, deps)
	queries := make([]string, benchQueries)
	for position := range queries {
		queries[position] = words[random.IntN(len(words))] + " " + words[random.IntN(len(words))]
	}
	for _, query := range queries[:5] {
		_, _ = useCase.SearchWithReport(ctx, app.SearchOptions{Text: query, ProjectID: "bench", Hybrid: app.SearchHybridOn})
	}

	// Act: the default floor, and floor 0 so every nearest vector is loaded
	// through the index (the slowest path).
	floorless := cfg
	zero := 0.0
	floorless.Search.MinSimilarity = &zero
	measure(t, ctx, useCase, embedder, queries, "default floor")
	measure(t, ctx, app.New(floorless, deps), embedder, queries, "floor 0")
}

// measure runs every query lexical and hybrid and checks the gate bound on
// the hybrid time without the query vector.
func measure(t *testing.T, ctx context.Context, useCase *app.App, embedder *timedEmbedder, queries []string, label string) {
	t.Helper()
	var lexical, total, embed, search []float64
	vectorOnly := 0
	for _, query := range queries {
		begin := time.Now()
		if _, err := useCase.SearchWithReport(ctx, app.SearchOptions{Text: query, ProjectID: "bench", Hybrid: app.SearchHybridOff}); err != nil {
			t.Fatal(err)
		}
		lexical = append(lexical, milliseconds(time.Since(begin)))
		embedder.reset()
		begin = time.Now()
		report, err := useCase.SearchWithReport(ctx, app.SearchOptions{Text: query, ProjectID: "bench", Hybrid: app.SearchHybridOn})
		elapsed := milliseconds(time.Since(begin))
		if err != nil {
			t.Fatal(err)
		}
		if !report.Hybrid.Used {
			t.Fatalf("query %q fell back: %s", query, report.Hybrid.Fallback)
		}
		for _, hit := range report.Hits {
			if strings.Contains(strings.Join(hit.MatchReasons, ","), app.MatchReasonVector) {
				vectorOnly++
			}
		}
		total = append(total, elapsed)
		embed = append(embed, embedder.elapsedMS())
		search = append(search, max(0, elapsed-embedder.elapsedMS()))
	}

	// Assert
	for _, values := range [][]float64{lexical, total, embed, search} {
		sort.Float64s(values)
	}
	t.Logf("%s: lexical p50 %.2f ms p95 %.2f ms", label, percentile(lexical, 50), percentile(lexical, 95))
	t.Logf("%s: hybrid total p50 %.2f ms p95 %.2f ms", label, percentile(total, 50), percentile(total, 95))
	t.Logf("%s: hybrid embed p50 %.3f ms p95 %.3f ms (hash-v1)", label, percentile(embed, 50), percentile(embed, 95))
	t.Logf("%s: hybrid search without embedding p50 %.2f ms p95 %.2f ms; vector-only hits %d over %d queries",
		label, percentile(search, 50), percentile(search, 95), vectorOnly, len(queries))
	if p95 := percentile(search, 95); p95 >= GateP95BoundMS {
		t.Fatalf("%s: hybrid search p95 = %.2f ms at %d records, gate bound is %.0f ms", label, p95, benchRecords, GateP95BoundMS)
	}
}

func milliseconds(elapsed time.Duration) float64 {
	return float64(elapsed) / float64(time.Millisecond)
}

// benchWords is a deterministic vocabulary of pronounceable words.
func benchWords() []string {
	syllables := []string{"ka", "lo", "mi", "ne", "ru", "sa", "ti", "vo", "ze", "pa", "de", "gu", "ho", "ji", "be"}
	words := make([]string, 0, benchVocabulary)
	for first := 0; len(words) < benchVocabulary; first++ {
		a := syllables[first%len(syllables)]
		b := syllables[(first/len(syllables))%len(syllables)]
		c := syllables[(first/(len(syllables)*len(syllables)))%len(syllables)]
		words = append(words, a+b+c)
	}
	return words
}

// fillBenchCorpus writes benchRecords notes into the index and their hash-v1
// vectors into the sidecar, in batches.
func fillBenchCorpus(t *testing.T, ctx context.Context, index *sqliteindex.Index, vectors ports.VectorIndex,
	embedder ports.Embedder, words []string, random *rand.Rand) {
	t.Helper()
	space, err := embedder.Space(ctx)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	phrase := func(count int) string {
		parts := make([]string, count)
		for position := range parts {
			parts[position] = words[random.IntN(len(words))]
		}
		return strings.Join(parts, " ")
	}
	for start := 0; start < benchRecords; start += benchBatch {
		docs := make([]ports.Document, 0, benchBatch)
		hashes := make([]string, 0, benchBatch)
		stubs := make([]bool, 0, benchBatch)
		texts := make([]string, 0, benchBatch)
		for number := start; number < start+benchBatch && number < benchRecords; number++ {
			at := base.Add(time.Duration(number) * time.Minute)
			doc := ports.Document{
				ID: fmt.Sprintf("bench/note-%05d", number), ProjectID: "bench", Kind: ports.RecordNote,
				Title: phrase(5), Body: phrase(40), UpdatedAt: at, ValidFrom: at,
			}
			docs = append(docs, doc)
			hashes = append(hashes, fmt.Sprintf("hash-%05d", number))
			stubs = append(stubs, false)
			texts = append(texts, doc.Title+"\n"+doc.Body)
		}
		if err := index.UpsertProjectionBatch(ctx, docs, hashes, stubs); err != nil {
			t.Fatal(err)
		}
		rows := make([]ports.VectorRow, 0, len(docs))
		for offset := 0; offset < len(texts); offset += ports.MaxEmbedBatch {
			end := min(offset+ports.MaxEmbedBatch, len(texts))
			embedded, err := embedder.Embed(ctx, texts[offset:end])
			if err != nil {
				t.Fatal(err)
			}
			for position, values := range embedded {
				doc := docs[offset+position]
				rows = append(rows, ports.VectorRow{
					VectorKey: ports.VectorKey{DocKey: doc.ID, ContentHash: hashes[offset+position]},
					ProjectID: doc.ProjectID, Kind: doc.Kind, Values: values, Origin: ports.VectorOriginEmbedded,
				})
			}
		}
		if err := vectors.Upsert(ctx, space, rows); err != nil {
			t.Fatal(err)
		}
	}
}
