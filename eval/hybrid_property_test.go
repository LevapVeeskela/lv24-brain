package eval

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// constantEmbedder maps every text to the same unit vector: every cosine is 1,
// so every vector hit passes any floor and gets the full vector signal. It is
// the most aggressive vector side a property can face.
type constantEmbedder struct{}

func (constantEmbedder) Space(context.Context) (domain.VectorSpace, error) {
	return domain.VectorSpace{Model: "constant", Dim: 4, Metric: domain.VectorMetricCosine, Normalised: true}, nil
}

func (constantEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for index := range texts {
		out[index] = []float32{1, 0, 0, 0}
	}
	return out, nil
}

// fixtureBrain builds the repository fixture corpus into a temporary brain
// with embedder wired and every record embedded; tune adjusts the config.
func fixtureBrain(t *testing.T, embedder ports.Embedder, tune func(*config.BrainConfig)) (*app.App, []taskChoice) {
	t.Helper()
	ctx := context.Background()
	corpus, err := LoadDir("fixtures")
	if err != nil {
		t.Fatal(err)
	}
	selected, err := selectTasks(corpus, 0)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for index := range corpus.Fixtures {
		fixture := &corpus.Fixtures[index]
		project := strings.TrimSpace(fixture.Project)
		if err := store.PutProject(ctx, domain.Project{ID: project, Name: project, Kind: domain.ProjectKindOther}); err != nil {
			t.Fatal(err)
		}
		for _, record := range fixture.Records {
			if err := appendRecord(ctx, store, project, record); err != nil {
				t.Fatal(err)
			}
		}
	}
	index, err := sqliteindex.Open(filepath.Join(dataDir, "index", "brain.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = index.Close() })
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = dataDir
	deps := app.Dependencies{Store: store, Index: index}
	if _, err := wireHybrid(ctx, &cfg, &deps, dataDir, embedder); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = deps.Vectors.Store.Close() })
	if tune != nil {
		tune(&cfg)
	}
	useCase := app.New(cfg, deps)
	if _, err := useCase.Reindex(ctx, app.IndexOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := embedCorpus(ctx, useCase, false); err != nil {
		t.Fatal(err)
	}
	return useCase, selected
}

// bothReports runs one task lexical and hybrid.
func bothReports(t *testing.T, useCase *app.App, choice taskChoice) (app.SearchReport, app.SearchReport) {
	t.Helper()
	asOf, err := choice.Task.AsOfTime()
	if err != nil {
		t.Fatal(err)
	}
	options := app.SearchOptions{Text: choice.Task.Query, ProjectID: choice.Project, Limit: K, AsOf: asOf}
	lexical, err := useCase.SearchWithReport(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	options.Hybrid = app.SearchHybridOn
	hybrid, err := useCase.SearchWithReport(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if !hybrid.Hybrid.Used {
		t.Fatalf("%s: hybrid fell back (%s); the property needs the fused path", choice.Task.ID, hybrid.Hybrid.Fallback)
	}
	return lexical, hybrid
}

func tierRank(tier string) int {
	return map[string]int{app.SupportNone: 1, app.SupportRelated: 2, app.SupportSupported: 3}[tier]
}

// For every fixture query and two vector sides (hash-v1 and an embedder that
// makes every record a perfect neighbour), hybrid never ranks the answer below
// lexical: the page tier is never lower, and every supported lexical hit stays
// on the page as supported.
func TestHybridNeverRanksBelowLexicalOnFixtures(t *testing.T) {
	embedders := map[string]ports.Embedder{"hash-v1": NewHashEmbedder(HashEmbedderDim), "constant": constantEmbedder{}}
	for name, embedder := range embedders {
		t.Run(name, func(t *testing.T) {
			useCase, selected := fixtureBrain(t, embedder, nil)
			for _, choice := range selected {
				lexical, hybrid := bothReports(t, useCase, choice)
				if tierRank(hybrid.Support.Tier) < tierRank(lexical.Support.Tier) {
					t.Errorf("%s: hybrid tier %q below lexical %q", choice.Task.ID, hybrid.Support.Tier, lexical.Support.Tier)
				}
				tiers := map[string]string{}
				for _, hit := range hybrid.Hits {
					tiers[hit.ID] = hit.Tier
				}
				for _, hit := range lexical.Hits {
					if hit.Tier == app.SupportSupported && tiers[hit.ID] != app.SupportSupported {
						t.Errorf("%s: supported lexical hit %s is %q in hybrid", choice.Task.ID, hit.ID, tiers[hit.ID])
					}
				}
			}
		})
	}
}

// With a similarity floor of 1.0 no document carries a vector signal and no
// vector-only hit can pass, so hybrid must return exactly the lexical page.
func TestHybridWithoutVectorSignalEqualsLexicalOnFixtures(t *testing.T) {
	useCase, selected := fixtureBrain(t, NewHashEmbedder(HashEmbedderDim), func(cfg *config.BrainConfig) {
		floor := 1.0
		cfg.Search.MinSimilarity = &floor
	})
	for _, choice := range selected {
		lexical, hybrid := bothReports(t, useCase, choice)
		if hybrid.Support.Tier != lexical.Support.Tier {
			t.Errorf("%s: tier %q, lexical %q", choice.Task.ID, hybrid.Support.Tier, lexical.Support.Tier)
		}
		if len(hybrid.Hits) != len(lexical.Hits) {
			t.Errorf("%s: %d hits, lexical %d", choice.Task.ID, len(hybrid.Hits), len(lexical.Hits))
			continue
		}
		for index := range lexical.Hits {
			got, want := hybrid.Hits[index], lexical.Hits[index]
			if got.ID != want.ID || got.Tier != want.Tier {
				t.Errorf("%s: hit %d = %s/%s, lexical %s/%s", choice.Task.ID, index, got.ID, got.Tier, want.ID, want.Tier)
			}
		}
	}
}
