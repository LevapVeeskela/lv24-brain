package app_test

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/adapters/vectorindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// hybridSpace is the active space of the hybrid tests: four axes, so every
// cosine is chosen exactly by the keyword table below.
var hybridSpace = domain.VectorSpace{Model: "keyword-embed", Dim: 4, Metric: domain.VectorMetricCosine, Normalised: true}

// keywordEmbedder maps a text to the axis of the first keyword it contains:
// "deploy", "launch" and "rollout" share the release axis, "weak" is a
// neighbour at cosine 0.3, anything else lies on the noise axis. block makes
// every call wait for the context (or forever when ignoreContext is set); fail
// makes every call fail.
type keywordEmbedder struct {
	mu            sync.Mutex
	queries       int
	block         bool
	ignoreContext bool
	fail          bool
	// spaces counts Space probes; truncate cuts every vector to that length.
	spaces   int
	truncate int
}

func (k *keywordEmbedder) Space(context.Context) (domain.VectorSpace, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.spaces++
	return hybridSpace, nil
}

func (k *keywordEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	k.mu.Lock()
	if len(texts) == 1 {
		k.queries++
	}
	block, ignore, fail, truncate := k.block, k.ignoreContext, k.fail, k.truncate
	k.mu.Unlock()
	if block {
		if ignore {
			time.Sleep(2 * time.Second)
		} else {
			<-ctx.Done()
			return nil, &ports.EmbedderError{Kind: ports.EmbedderUnavailable, Message: "timeout", Err: ctx.Err()}
		}
	}
	if fail {
		return nil, &ports.EmbedderError{Kind: ports.EmbedderUnavailable, Message: "provider down"}
	}
	out := make([][]float32, len(texts))
	for index, text := range texts {
		out[index] = keywordVector(text)
		if truncate > 0 {
			out[index] = out[index][:truncate]
		}
	}
	return out, nil
}

func (k *keywordEmbedder) queryCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.queries
}

func (k *keywordEmbedder) spaceCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.spaces
}

func keywordVector(text string) []float32 {
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "deploy"), strings.Contains(lower, "launch"), strings.Contains(lower, "rollout"):
		return []float32{1, 0, 0, 0}
	case strings.Contains(lower, "weak"):
		return []float32{0.3, 0, float32(math.Sqrt(1 - 0.09)), 0}
	default:
		return []float32{0, 0, 0, 1}
	}
}

// closedIndex is a sidecar whose reads fail the way a store closed by a
// running embedding pass does.
type closedIndex struct{ ports.VectorIndex }

func (closedIndex) Nearest(context.Context, domain.VectorSpace, []float32, int, ports.VectorFilter) ([]ports.VectorHit, error) {
	return nil, errors.New("sql: database is closed")
}

type hybridFixture struct {
	dataDir  string
	store    *fsstore.Store
	index    *sqliteindex.Index
	vectors  ports.VectorIndex
	embedder *keywordEmbedder
	cfg      config.BrainConfig
	now      time.Time
	ids      map[string]string
}

// newHybridFixture writes the corpus of the hybrid tests into a temporary
// brain, indexes it and embeds it unless embed is false.
func newHybridFixture(t *testing.T, embed bool) *hybridFixture {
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
	cfg.Embeddings = config.EmbeddingsConfig{Enabled: true, BaseURL: "http://127.0.0.1:1/v1", Model: hybridSpace.Model, Dim: hybridSpace.Dim}
	f := &hybridFixture{dataDir: dataDir, store: store, index: index, vectors: vectors, embedder: &keywordEmbedder{},
		cfg: cfg, now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC), ids: map[string]string{}}
	ctx := context.Background()
	application := f.app()
	for _, project := range []string{"demo", "other"} {
		if _, err := application.SaveProject(ctx, app.ProjectInput{ID: project}); err != nil && !errors.Is(err, domain.ErrConflict) {
			t.Fatal(err)
		}
	}
	note := func(name, project, title, body string) {
		result, err := application.Note(ctx, app.NoteInput{ProjectID: project, Title: title, Body: body, AllowDuplicate: true})
		if err != nil {
			t.Fatalf("note %s: %v", name, err)
		}
		f.ids[name] = result.Note.ID
	}
	note("lexical", "demo", "deploy pipeline checklist", "the steps we run before shipping builds")
	note("semantic", "demo", "release rollout steps", "canary first, then everyone")
	note("weak", "demo", "weak neighbour", "an unrelated gardening remark")
	note("other", "other", "rollout in another project", "same theme, wrong project")
	note("stub", "demo", "rollout placeholder", "nothing new")
	oldDecision, err := application.Decision(ctx, app.DecisionInput{ProjectID: "demo", Title: "rollout guard", Context: "old rule for canaries"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := application.Decision(ctx, app.DecisionInput{ProjectID: "demo", Title: "canary guard", Context: "current rule",
		Supersedes: oldDecision.Decision.ID}); err != nil {
		t.Fatal(err)
	}
	f.ids["superseded"] = oldDecision.Decision.ID
	// The replacement ends the old decision one tick after the fixed clock;
	// searches run an hour later, when it is no longer current.
	f.now = f.now.Add(time.Hour)
	if _, err := application.Reindex(ctx, app.IndexOptions{}); err != nil {
		t.Fatal(err)
	}
	if embed {
		result, err := application.IndexVectors(ctx, app.IndexVectorsOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if result.Embedded == 0 {
			t.Fatalf("nothing embedded: %+v", result)
		}
	}
	return f
}

func (f *hybridFixture) app() *app.App {
	return f.appWith(f.cfg)
}

func (f *hybridFixture) appWith(cfg config.BrainConfig) *app.App {
	deps := app.Dependencies{
		Store: f.store, Index: f.index, Now: func() time.Time { return f.now },
	}
	if cfg.Embeddings.Enabled {
		deps.Vectors = app.VectorDependencies{
			Store:    f.vectors,
			Embedder: func(context.Context) (ports.Embedder, error) { return f.embedder, nil },
		}
	}
	return app.New(cfg, deps)
}

func hitIDs(hits []ports.Hit) []string {
	ids := make([]string, 0, len(hits))
	for _, hit := range hits {
		ids = append(ids, hit.ID)
	}
	return ids
}

func findHit(hits []ports.Hit, id string) (ports.Hit, bool) {
	for _, hit := range hits {
		if hit.ID == id {
			return hit, true
		}
	}
	return ports.Hit{}, false
}

func TestHybridSearchAddsVectorOnlyHitAsRelated(t *testing.T) {
	// Arrange
	f := newHybridFixture(t, true)

	// Act
	report, err := f.app().SearchWithReport(context.Background(), app.SearchOptions{
		Text: "deploy pipeline", ProjectID: "demo", Hybrid: app.SearchHybridOn, Explain: true,
	})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !report.Hybrid.Requested || !report.Hybrid.Used || report.Hybrid.Fallback != "" || report.Notice != "" {
		t.Fatalf("hybrid report = %+v, notice %q", report.Hybrid, report.Notice)
	}
	if len(report.Hits) == 0 || report.Hits[0].ID != f.ids["lexical"] {
		t.Fatalf("hits = %v, want the lexical match first", hitIDs(report.Hits))
	}
	if report.Hits[0].Tier != app.SupportSupported || report.Support.Tier != app.SupportSupported {
		t.Fatalf("lexical tier = %q, page tier %q", report.Hits[0].Tier, report.Support.Tier)
	}
	semantic, ok := findHit(report.Hits, f.ids["semantic"])
	if !ok {
		t.Fatalf("hits = %v, want the vector-only neighbour", hitIDs(report.Hits))
	}
	if semantic.Tier != app.SupportRelated || !slices.Contains(semantic.MatchReasons, app.MatchReasonVector) {
		t.Fatalf("vector-only hit tier %q reasons %v", semantic.Tier, semantic.MatchReasons)
	}
	for _, name := range []string{"weak", "stub", "superseded"} {
		if _, ok := findHit(report.Hits, f.ids[name]); ok {
			t.Fatalf("%s record entered through the vector side: %v", name, hitIDs(report.Hits))
		}
	}
	for _, hit := range report.Hits {
		if hit.ProjectID != "demo" {
			t.Fatalf("hit of project %q in a demo search", hit.ProjectID)
		}
	}
}

func TestHybridExplainSumsToScore(t *testing.T) {
	// Arrange
	f := newHybridFixture(t, true)

	// Act
	report, err := f.app().SearchWithReport(context.Background(), app.SearchOptions{
		Text: "deploy pipeline", ProjectID: "demo", Hybrid: app.SearchHybridOn, Explain: true,
	})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range report.Hits {
		explain := hit.Explain
		if explain == nil || explain.Hybrid == nil {
			t.Fatalf("hit %s has no hybrid explain", hit.ID)
		}
		if explain.BM25 != 0 {
			t.Fatalf("hit %s bm25 = %v, want 0 in a hybrid result", hit.ID, explain.BM25)
		}
		sum := explain.Hybrid.Fusion + explain.Recency + explain.Importance + explain.Pin + explain.Link
		if math.Abs(sum-hit.Score) > 1e-9 {
			t.Fatalf("hit %s contributions %v != score %v", hit.ID, sum, hit.Score)
		}
	}
	first := report.Hits[0].Explain.Hybrid
	if first.LexicalRank != 1 || first.VectorRank == 0 || first.Cosine < 0.95 {
		t.Fatalf("first hit explain = %+v", first)
	}
	semantic, _ := findHit(report.Hits, f.ids["semantic"])
	if semantic.Explain.Hybrid.LexicalRank != 0 || semantic.Explain.Hybrid.VectorRank == 0 {
		t.Fatalf("vector-only explain = %+v", semantic.Explain.Hybrid)
	}
}

func TestHybridWithoutExplainOmitsExplain(t *testing.T) {
	f := newHybridFixture(t, true)
	report, err := f.app().SearchWithReport(context.Background(), app.SearchOptions{
		Text: "deploy pipeline", ProjectID: "demo", Hybrid: app.SearchHybridOn,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range report.Hits {
		if hit.Explain != nil {
			t.Fatalf("hit %s carries explain without --explain", hit.ID)
		}
	}
}

func TestHybridVectorOnlyPageIsRelatedWhenLexicalIsNone(t *testing.T) {
	// Arrange: no record contains "launch", the release axis does.
	f := newHybridFixture(t, true)

	// Act
	report, err := f.app().SearchWithReport(context.Background(), app.SearchOptions{
		Text: "launch", ProjectID: "demo", Hybrid: app.SearchHybridOn,
	})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if report.Support.Tier != app.SupportRelated || report.Support.Reason != app.SupportReasonVector {
		t.Fatalf("support = %+v, want related/vector", report.Support)
	}
	if len(report.Hits) == 0 {
		t.Fatal("no vector hits")
	}
	for _, hit := range report.Hits {
		if hit.Tier != app.SupportRelated || !slices.Contains(hit.MatchReasons, app.MatchReasonVector) {
			t.Fatalf("hit %s tier %q reasons %v", hit.ID, hit.Tier, hit.MatchReasons)
		}
	}
}

func TestHybridFloorDropsWeakNeighbour(t *testing.T) {
	// Arrange: a floor below 0.3 lets the weak neighbour in; the default does not.
	f := newHybridFixture(t, true)
	low := 0.2
	cfg := f.cfg
	cfg.Search.MinSimilarity = &low

	// Act
	lowReport, err := f.appWith(cfg).SearchWithReport(context.Background(), app.SearchOptions{
		Text: "launch", ProjectID: "demo", Hybrid: app.SearchHybridOn,
	})
	if err != nil {
		t.Fatal(err)
	}
	defaultReport, err := f.app().SearchWithReport(context.Background(), app.SearchOptions{
		Text: "launch", ProjectID: "demo", Hybrid: app.SearchHybridOn,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Assert
	if _, ok := findHit(lowReport.Hits, f.ids["weak"]); !ok {
		t.Fatalf("floor 0.2: hits %v, want the weak neighbour", hitIDs(lowReport.Hits))
	}
	if _, ok := findHit(defaultReport.Hits, f.ids["weak"]); ok {
		t.Fatalf("default floor: hits %v, weak neighbour kept", hitIDs(defaultReport.Hits))
	}
}

func TestHybridHonoursKindAndProjectFilters(t *testing.T) {
	f := newHybridFixture(t, true)
	application := f.app()
	ctx := context.Background()

	excluded, err := application.SearchWithReport(ctx, app.SearchOptions{
		Text: "launch", ProjectID: "demo", Hybrid: app.SearchHybridOn, ExcludeKinds: []string{ports.RecordNote},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range excluded.Hits {
		if hit.Kind == ports.RecordNote {
			t.Fatalf("excluded kind returned: %+v", hit)
		}
	}
	other, err := application.SearchWithReport(ctx, app.SearchOptions{
		Text: "launch", ProjectID: "other", Hybrid: app.SearchHybridOn,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ids := hitIDs(other.Hits); len(ids) != 1 || ids[0] != f.ids["other"] {
		t.Fatalf("other project hits = %v, want only %s", ids, f.ids["other"])
	}
}

func TestHybridMinScoreAppliesToFusedScore(t *testing.T) {
	f := newHybridFixture(t, true)
	report, err := f.app().SearchWithReport(context.Background(), app.SearchOptions{
		Text: "deploy pipeline", ProjectID: "demo", Hybrid: app.SearchHybridOn, MinScore: 0.99,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range report.Hits {
		if hit.Score < 0.99 {
			t.Fatalf("hit %s score %v below the floor", hit.ID, hit.Score)
		}
	}
}

func TestHybridFallbackReasons(t *testing.T) {
	cases := []struct {
		name    string
		embed   bool
		prepare func(f *hybridFixture) *app.App
		reason  string
	}{
		{name: "disabled", embed: true, reason: app.HybridFallbackDisabled, prepare: func(f *hybridFixture) *app.App {
			cfg := f.cfg
			cfg.Embeddings.Enabled = false
			return f.appWith(cfg)
		}},
		{name: "empty sidecar", embed: false, reason: app.HybridFallbackNoVectors, prepare: func(f *hybridFixture) *app.App {
			return f.app()
		}},
		{name: "embedder error", embed: true, reason: app.HybridFallbackEmbedderError, prepare: func(f *hybridFixture) *app.App {
			f.embedder.fail = true
			return f.app()
		}},
		{name: "embedder timeout", embed: true, reason: app.HybridFallbackEmbedderTimeout, prepare: func(f *hybridFixture) *app.App {
			f.embedder.block = true
			return f.app()
		}},
		{name: "embedder ignores its context", embed: true, reason: app.HybridFallbackEmbedderTimeout, prepare: func(f *hybridFixture) *app.App {
			f.embedder.block, f.embedder.ignoreContext = true, true
			return f.app()
		}},
		{name: "closed sidecar", embed: true, reason: app.HybridFallbackIndexUnreadable, prepare: func(f *hybridFixture) *app.App {
			f.vectors = closedIndex{f.vectors}
			return f.app()
		}},
		{name: "damaged sidecar", embed: true, reason: app.HybridFallbackIndexUnreadable, prepare: func(f *hybridFixture) *app.App {
			_ = f.vectors.Close()
			if err := os.WriteFile(filepath.Join(f.dataDir, "index", "vectors.db"), []byte(strings.Repeat("not a database ", 512)), 0o644); err != nil {
				t.Fatal(err)
			}
			return f.app()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newHybridFixture(t, tc.embed)
			lexical, err := f.app().SearchWithReport(context.Background(), app.SearchOptions{
				Text: "deploy pipeline", ProjectID: "demo", Hybrid: app.SearchHybridOff,
			})
			if err != nil {
				t.Fatal(err)
			}
			application := tc.prepare(f)

			// Act
			started := time.Now()
			report, err := application.SearchWithReport(context.Background(), app.SearchOptions{
				Text: "deploy pipeline", ProjectID: "demo", Hybrid: app.SearchHybridOn,
			})
			elapsed := time.Since(started)

			// Assert
			if err != nil {
				t.Fatalf("a fallback must not be an error: %v", err)
			}
			want := app.HybridReport{Requested: true, Fallback: tc.reason}
			if report.Hybrid != want {
				t.Fatalf("hybrid = %+v, want %+v", report.Hybrid, want)
			}
			if report.Notice != app.HybridFallbackNotice(tc.reason) {
				t.Fatalf("notice = %q", report.Notice)
			}
			if !reflect.DeepEqual(report.Hits, lexical.Hits) || !reflect.DeepEqual(report.Support, lexical.Support) {
				t.Fatalf("fallback page differs from the lexical page:\n%v\n%v", hitIDs(report.Hits), hitIDs(lexical.Hits))
			}
			if tc.reason == app.HybridFallbackEmbedderTimeout && elapsed > app.HybridEmbedTimeout+time.Second {
				t.Fatalf("timeout fallback took %v, bound is %v", elapsed, app.HybridEmbedTimeout)
			}
		})
	}
}

func TestLexicalSearchUnchangedWithHybridOff(t *testing.T) {
	// Arrange: the same corpus with and without vector wiring.
	f := newHybridFixture(t, true)
	plain := f.cfg
	plain.Embeddings = config.EmbeddingsConfig{}
	on := f.cfg
	on.Search.Hybrid = config.SearchHybridOn
	ctx := context.Background()
	options := app.SearchOptions{Text: "deploy pipeline", ProjectID: "demo", Explain: true}

	// Act
	baseline, err := f.appWith(plain).SearchWithReport(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	configOff, err := f.app().SearchWithReport(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	forced := options
	forced.Hybrid = app.SearchHybridOff
	flagOff, err := f.appWith(on).SearchWithReport(ctx, forced)
	if err != nil {
		t.Fatal(err)
	}

	// Assert
	for name, report := range map[string]app.SearchReport{"config off": configOff, "--lexical": flagOff} {
		if !reflect.DeepEqual(report, baseline) {
			t.Fatalf("%s report differs from a brain without vectors:\n%+v\n%+v", name, report, baseline)
		}
	}
	if f.embedder.queryCount() != 0 {
		t.Fatalf("lexical search asked the embedder %d times", f.embedder.queryCount())
	}
}

func TestHybridConfigOnAppliesToConfigModeOnly(t *testing.T) {
	// Arrange
	f := newHybridFixture(t, true)
	cfg := f.cfg
	cfg.Search.Hybrid = config.SearchHybridOn
	application := f.appWith(cfg)
	ctx := context.Background()

	// Act
	entry, err := application.SearchWithReport(ctx, app.SearchOptions{Text: "deploy pipeline", ProjectID: "demo", Hybrid: app.SearchHybridConfig})
	if err != nil {
		t.Fatal(err)
	}
	before := f.embedder.queryCount()
	internal, err := application.SearchWithReport(ctx, app.SearchOptions{Text: "deploy pipeline", ProjectID: "demo"})
	if err != nil {
		t.Fatal(err)
	}

	// Assert: an entry point follows the setting; an internal search (zero
	// mode) stays lexical and never asks the embedder.
	if !entry.Hybrid.Used || !application.HybridRequested(app.SearchHybridConfig) {
		t.Fatalf("search.hybrid: on did not run hybrid: %+v", entry.Hybrid)
	}
	if internal.Hybrid.Requested || application.HybridRequested(app.SearchHybridOff) || f.embedder.queryCount() != before {
		t.Fatalf("internal search went hybrid: %+v, embedder calls %d", internal.Hybrid, f.embedder.queryCount()-before)
	}
}

func TestContextStaysLexicalWithHybridOn(t *testing.T) {
	// Arrange
	f := newHybridFixture(t, true)
	cfg := f.cfg
	cfg.Search.Hybrid = config.SearchHybridOn
	before := f.embedder.queryCount()

	// Act
	if _, err := f.appWith(cfg).Context(context.Background(), app.ContextOptions{ProjectID: "demo", Query: "deploy pipeline"}); err != nil {
		t.Fatal(err)
	}

	// Assert
	if got := f.embedder.queryCount() - before; got != 0 {
		t.Fatalf("context asked the embedder %d times; it must stay lexical", got)
	}
}

func TestServerModeRefusesHybridAndIgnoresSetting(t *testing.T) {
	fake := &fakeSearcher{hits: []ports.Hit{{ID: "n1", ProjectID: "demo", Kind: "note", Title: "T"}}}
	cfg := config.Default()
	cfg.Mode = config.ModeServer
	cfg.ServerURL = "https://brain.example.test"
	cfg.Search.Hybrid = config.SearchHybridOn
	uc := app.New(cfg, app.Dependencies{Searcher: fake})

	_, err := uc.SearchWithReport(context.Background(), app.SearchOptions{Text: "release", Hybrid: app.SearchHybridOn})
	if !errors.Is(err, domain.ErrUnsupported) || !strings.Contains(err.Error(), "hybrid search") {
		t.Fatalf("--hybrid in server mode: err = %v, want unsupported", err)
	}
	report, err := uc.SearchWithReport(context.Background(), app.SearchOptions{Text: "release", Hybrid: app.SearchHybridConfig})
	if uc.HybridRequested(app.SearchHybridConfig) {
		t.Fatal("server mode must not resolve search.hybrid as requested")
	}
	if err != nil {
		t.Fatalf("setting must be ignored in server mode: %v", err)
	}
	if fake.calls != 1 || report.Hybrid.Requested || len(report.Hits) != 1 {
		t.Fatalf("server search calls %d report %+v", fake.calls, report)
	}
}

func TestHybridActiveSpaceComesFromSidecar(t *testing.T) {
	cases := []struct {
		name    string
		embed   bool
		prepare func(t *testing.T, f *hybridFixture) config.BrainConfig
		reason  string
		calls   int
	}{
		{name: "one space, dim unset", embed: true, reason: "", calls: 1, prepare: func(t *testing.T, f *hybridFixture) config.BrainConfig {
			cfg := f.cfg
			cfg.Embeddings.Dim = 0
			return cfg
		}},
		{name: "empty sidecar", embed: false, reason: app.HybridFallbackNoVectors, prepare: func(t *testing.T, f *hybridFixture) config.BrainConfig {
			return f.cfg
		}},
		{name: "no space of the configured model", embed: true, reason: app.HybridFallbackNoVectors, prepare: func(t *testing.T, f *hybridFixture) config.BrainConfig {
			cfg := f.cfg
			cfg.Embeddings.Model, cfg.Embeddings.Dim = "another-model", 0
			return cfg
		}},
		{name: "configured dim not in sidecar", embed: true, reason: app.HybridFallbackNoVectors, prepare: func(t *testing.T, f *hybridFixture) config.BrainConfig {
			cfg := f.cfg
			cfg.Embeddings.Dim = 8
			return cfg
		}},
		{name: "two spaces of the model", embed: true, reason: app.HybridFallbackNoVectors, prepare: func(t *testing.T, f *hybridFixture) config.BrainConfig {
			second := hybridSpace
			second.Dim = 3
			row := ports.VectorRow{VectorKey: ports.VectorKey{DocKey: "demo/x", ContentHash: "h"}, ProjectID: "demo", Kind: ports.RecordNote,
				Values: []float32{1, 0, 0}, Origin: ports.VectorOriginEmbedded}
			if err := f.vectors.Upsert(context.Background(), second, []ports.VectorRow{row}); err != nil {
				t.Fatal(err)
			}
			cfg := f.cfg
			cfg.Embeddings.Dim = 0
			return cfg
		}},
		{name: "vector length differs from the space", embed: true, reason: app.HybridFallbackEmbedderError, calls: 1, prepare: func(t *testing.T, f *hybridFixture) config.BrainConfig {
			f.embedder.truncate = 3
			return f.cfg
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newHybridFixture(t, tc.embed)
			cfg := tc.prepare(t, f)
			queries, spaces := f.embedder.queryCount(), f.embedder.spaceCount()

			// Act
			report, err := f.appWith(cfg).SearchWithReport(context.Background(), app.SearchOptions{
				Text: "deploy pipeline", ProjectID: "demo", Hybrid: app.SearchHybridOn,
			})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if report.Hybrid.Fallback != tc.reason || report.Hybrid.Used != (tc.reason == "") {
				t.Fatalf("hybrid = %+v, want fallback %q", report.Hybrid, tc.reason)
			}
			if got := f.embedder.queryCount() - queries; got != tc.calls {
				t.Fatalf("embedder calls = %d, want %d (the query text must stay local without a space)", got, tc.calls)
			}
			if got := f.embedder.spaceCount() - spaces; got != 0 {
				t.Fatalf("search probed the embedder space %d times; the sidecar names it", got)
			}
		})
	}
}

func TestHybridQueryEmbeddingIsMemoisedAcrossProjects(t *testing.T) {
	for _, hung := range []bool{false, true} {
		name := map[bool]string{false: "answering embedder", true: "hung embedder"}[hung]
		t.Run(name, func(t *testing.T) {
			// Arrange: one App serves the per-project searches of one request.
			f := newHybridFixture(t, true)
			f.embedder.block = hung
			application := f.app()
			before := f.embedder.queryCount()

			// Act
			started := time.Now()
			for _, project := range []string{"demo", "other", "third"} {
				report, err := application.SearchWithReport(context.Background(), app.SearchOptions{
					Text: "deploy pipeline", ProjectID: project, Hybrid: app.SearchHybridOn,
				})
				if err != nil {
					t.Fatal(err)
				}
				if hung && report.Hybrid.Fallback != app.HybridFallbackEmbedderTimeout {
					t.Fatalf("%s: hybrid = %+v, want timeout fallback", project, report.Hybrid)
				}
			}
			elapsed := time.Since(started)

			// Assert
			if got := f.embedder.queryCount() - before; got != 1 {
				t.Fatalf("embedder calls = %d, want 1", got)
			}
			if hung && elapsed > 2*app.HybridEmbedTimeout+time.Second {
				t.Fatalf("three searches took %v; the timeout must be paid once", elapsed)
			}
		})
	}
}
