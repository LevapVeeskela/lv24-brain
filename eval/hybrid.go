package eval

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/vectorindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// GateP95BoundMS is the hybrid search p95 bound of the gate (spec S3 §6.5),
// embedding time excluded.
const GateP95BoundMS = 100.0

// NotGateMeasurement labels a hybrid column produced by hash-v1.
const NotGateMeasurement = "not a gate measurement: hash-v1 is a deterministic hashing embedder, not a language model"

// HybridColumn is the hybrid run over the same corpus and tasks as the
// lexical column, and the gate verdict comparing the two.
type HybridColumn struct {
	// Embedder is the model of the active space; Dim its dimension.
	Embedder string `json:"embedder"`
	Dim      int    `json:"dim"`
	// GateMeasurement is false for hash-v1; Label then says so.
	GateMeasurement bool   `json:"gate_measurement"`
	Label           string `json:"label,omitempty"`
	// Embedded is the number of records embedded into the temporary sidecar.
	Embedded int `json:"embedded"`
	// Held counts quarantined records a corpus run left without a vector,
	// as the product does; they can only rank lexically.
	Held    int     `json:"held,omitempty"`
	Metrics Metrics `json:"metrics"`
	// EmbedP50MS and EmbedP95MS measure the query-vector request alone;
	// SearchP95MS is the hybrid search latency without it.
	EmbedP50MS  float64 `json:"embed_p50_latency_ms"`
	EmbedP95MS  float64 `json:"embed_p95_latency_ms"`
	SearchP95MS float64 `json:"search_p95_latency_ms"`
	// FallbackTasks counts tasks that ran lexical because hybrid could not.
	FallbackTasks int           `json:"fallback_tasks"`
	Categories    []CategoryRow `json:"categories"`
	Tasks         []TaskResult  `json:"tasks"`
	Gate          Gate          `json:"gate"`
}

// Gate is the verdict of spec S3 §6.5 on this corpus.
type Gate struct {
	// OK is true when every check holds. It selects hybrid only when
	// Measurement is also true.
	OK          bool        `json:"ok"`
	Measurement bool        `json:"measurement"`
	Checks      []GateCheck `json:"checks"`
	// NotExercised counts the checks no task of this run could fail; they
	// do not decide OK.
	NotExercised int `json:"not_exercised"`
	// Note names what this run cannot measure.
	Note string `json:"note"`
}

// Verdict is the gate verdict in words: PASS or FAIL, plus how many checks
// were not exercised.
func (g Gate) Verdict() string {
	verdict := "PASS"
	if !g.OK {
		verdict = "FAIL"
	}
	switch g.NotExercised {
	case 0:
		return verdict
	case 1:
		return verdict + " (1 check not exercised)"
	default:
		return fmt.Sprintf("%s (%d checks not exercised)", verdict, g.NotExercised)
	}
}

// GateCheck is one condition of the gate.
type GateCheck struct {
	Name    string  `json:"name"`
	Lexical float64 `json:"lexical"`
	Hybrid  float64 `json:"hybrid"`
	// Rule says what must hold, for example "hybrid >= lexical".
	Rule string `json:"rule"`
	OK   bool   `json:"ok"`
	// Status is ok, FAIL, or "not exercised (0 tasks)" for a check no task
	// of this run covers.
	Status string `json:"status"`
}

// Check statuses.
const (
	GateStatusOK           = "ok"
	GateStatusFail         = "FAIL"
	GateStatusNotExercised = "not exercised (0 tasks)"
)

// gateNote is the scope statement printed with every fixture verdict.
const gateNote = "fixture corpus only; p95 at 10,000 records is the BRAIN_HYBRID_BENCH test, " +
	"the real-query set needs the owner's corpus"

// corpusGateNote is the scope statement of a corpus run.
const corpusGateNote = "curated records of the given data directory and this question set only; " +
	"p95 at 10,000 records is the BRAIN_HYBRID_BENCH test"

// timedEmbedder measures the query-vector requests of one task.
type timedEmbedder struct {
	inner ports.Embedder

	mu      sync.Mutex
	elapsed time.Duration
}

func (t *timedEmbedder) Space(ctx context.Context) (domain.VectorSpace, error) {
	started := time.Now()
	space, err := t.inner.Space(ctx)
	t.add(time.Since(started))
	return space, err
}

func (t *timedEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	started := time.Now()
	vectors, err := t.inner.Embed(ctx, texts)
	t.add(time.Since(started))
	return vectors, err
}

func (t *timedEmbedder) add(elapsed time.Duration) {
	t.mu.Lock()
	t.elapsed += elapsed
	t.mu.Unlock()
}

func (t *timedEmbedder) reset() {
	t.mu.Lock()
	t.elapsed = 0
	t.mu.Unlock()
}

func (t *timedEmbedder) elapsedMS() float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return float64(t.elapsed) / float64(time.Millisecond)
}

// wireHybrid enables embeddings in the temporary brain with a sidecar in its
// index directory and embedder (hash-v1 when nil).
func wireHybrid(ctx context.Context, cfg *config.BrainConfig, deps *app.Dependencies, dataDir string, embedder ports.Embedder) (*timedEmbedder, error) {
	if embedder == nil {
		embedder = NewHashEmbedder(HashEmbedderDim)
	}
	timed := &timedEmbedder{inner: embedder}
	space, err := timed.Space(ctx)
	if err != nil {
		return nil, fmt.Errorf("eval: embedder: %w", err)
	}
	cfg.Embeddings = config.EmbeddingsConfig{Enabled: true, Model: space.Model, Dim: space.Dim}
	deps.Vectors = app.VectorDependencies{
		Store:    vectorindex.New(filepath.Join(dataDir, "index", "vectors.db")),
		Embedder: func(context.Context) (ports.Embedder, error) { return timed, nil },
	}
	return timed, nil
}

// embedCorpus embeds every record; a record left without a vector would turn
// the hybrid column into a partial measurement, so it is an error. With
// allowHeld a quarantined (unreviewed) record may stay without a vector, as
// it does in the product; it is counted in held, not failed.
func embedCorpus(ctx context.Context, useCase *app.App, allowHeld bool) (embedded, held int, err error) {
	result, err := useCase.IndexVectors(ctx, app.IndexVectorsOptions{})
	if err != nil {
		return 0, 0, fmt.Errorf("eval: embed corpus: %w", err)
	}
	unexpected := result.Held
	if allowHeld {
		unexpected = 0
	}
	if result.Failed > 0 || unexpected > 0 || result.Stopped != "" || result.Remaining == nil || *result.Remaining > result.Held-unexpected {
		return 0, 0, fmt.Errorf("eval: embed corpus: %d embedded, %d failed, %d held, stopped %q",
			result.Embedded, result.Failed, result.Held, result.Stopped)
	}
	return result.Embedded + result.Already, result.Held, nil
}

// runHybridColumn runs every selected task with hybrid search.
func runHybridColumn(ctx context.Context, useCase *app.App, selected []taskChoice, embedder *timedEmbedder, embedded int, builtin bool) (HybridColumn, error) {
	space, err := embedder.inner.Space(ctx)
	if err != nil {
		return HybridColumn{}, fmt.Errorf("eval: embedder: %w", err)
	}
	column := HybridColumn{
		Embedder: space.Model, Dim: space.Dim, GateMeasurement: !builtin, Embedded: embedded,
		Tasks: make([]TaskResult, 0, len(selected)),
	}
	if builtin {
		column.Label = NotGateMeasurement
	}
	if len(selected) > 0 {
		_, _ = useCase.SearchWithReport(ctx, app.SearchOptions{
			Text: selected[0].Task.Query, ProjectID: selected[0].Project, Limit: K, Hybrid: app.SearchHybridOn,
		})
	}
	embeds := make([]float64, 0, len(selected))
	searches := make([]float64, 0, len(selected))
	for _, choice := range selected {
		result, err := runTask(ctx, useCase, choice, app.SearchHybridOn, embedder)
		if err != nil {
			return HybridColumn{}, err
		}
		if result.Fallback != "" {
			column.FallbackTasks++
		}
		embeds = append(embeds, result.EmbedMS)
		searches = append(searches, max(0, result.LatencyMS-result.EmbedMS))
		column.Tasks = append(column.Tasks, result)
	}
	column.Metrics = summarize(column.Tasks)
	column.Categories = categorize(column.Tasks)
	sort.Float64s(embeds)
	sort.Float64s(searches)
	column.EmbedP50MS = percentile(embeds, 50)
	column.EmbedP95MS = percentile(embeds, 95)
	column.SearchP95MS = percentile(searches, 95)
	return column, nil
}

// noneWithoutExpected counts tasks with no expected record that the search
// answered none: a correct refusal hybrid must not lose.
// withoutExpected counts the tasks that expect no answer.
func withoutExpected(tasks []TaskResult) int {
	count := 0
	for _, task := range tasks {
		if len(task.Expected) == 0 {
			count++
		}
	}
	return count
}

func noneWithoutExpected(tasks []TaskResult) int {
	count := 0
	for _, task := range tasks {
		if len(task.Expected) == 0 && task.Support == app.SupportNone {
			count++
		}
	}
	return count
}

// exercisedCheck reports whether a check had tasks to judge; a check absent
// from exercised always has.
func exercisedCheck(exercised map[string]bool, name string) bool {
	value, listed := exercised[name]
	return !listed || value
}

// evaluateGate checks the gate conditions on the two columns. A check no task
// can fail (none_without_expected on a corpus where every task expects an
// answer) is reported as not exercised and does not decide the verdict.
func evaluateGate(lexical Report, hybrid HybridColumn, note string) Gate {
	const epsilon = 1e-12
	checks := []GateCheck{
		{Name: "recall_at_5", Lexical: lexical.Metrics.RecallAt5, Hybrid: hybrid.Metrics.RecallAt5,
			Rule: "hybrid >= lexical", OK: hybrid.Metrics.RecallAt5+epsilon >= lexical.Metrics.RecallAt5},
		{Name: "mrr", Lexical: lexical.Metrics.MRR, Hybrid: hybrid.Metrics.MRR,
			Rule: "hybrid >= lexical", OK: hybrid.Metrics.MRR+epsilon >= lexical.Metrics.MRR},
		{Name: "superseded_leak_tasks", Lexical: float64(lexical.Metrics.LeakedTasks), Hybrid: float64(hybrid.Metrics.LeakedTasks),
			Rule: "hybrid = 0", OK: hybrid.Metrics.LeakedTasks == 0},
	}
	lexicalNone, hybridNone := noneWithoutExpected(lexical.Tasks), noneWithoutExpected(hybrid.Tasks)
	checks = append(checks,
		GateCheck{Name: "none_without_expected", Lexical: float64(lexicalNone), Hybrid: float64(hybridNone),
			Rule: "hybrid >= lexical", OK: hybridNone >= lexicalNone},
		GateCheck{Name: "fallback_tasks", Hybrid: float64(hybrid.FallbackTasks),
			Rule: "hybrid = 0", OK: hybrid.FallbackTasks == 0},
		GateCheck{Name: "search_p95_ms", Lexical: lexical.Metrics.P95LatencyMS, Hybrid: hybrid.SearchP95MS,
			Rule: fmt.Sprintf("hybrid < %.0f (embedding excluded)", GateP95BoundMS), OK: hybrid.SearchP95MS < GateP95BoundMS},
	)
	exercised := map[string]bool{"none_without_expected": withoutExpected(lexical.Tasks) > 0}
	gate := Gate{OK: true, Measurement: hybrid.GateMeasurement, Note: note}
	for _, check := range checks {
		switch {
		case !exercisedCheck(exercised, check.Name):
			check.Status = GateStatusNotExercised
			gate.NotExercised++
		case check.OK:
			check.Status = GateStatusOK
		default:
			check.Status = GateStatusFail
			gate.OK = false
		}
		gate.Checks = append(gate.Checks, check)
	}
	return gate
}
