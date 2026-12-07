package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"reflect"
	"testing"
)

func hybridCorpus() Corpus {
	return memoryCorpus(
		[]Record{
			{ID: "decision-alpha", Kind: KindDecision, Title: "Alpha deploy pipeline", CreatedAt: "2026-01-01T00:00:00Z", Context: "alpha deploy pipeline retry"},
			{ID: "decision-beta", Kind: KindDecision, Title: "Beta sqlite index tuning", CreatedAt: "2026-01-02T00:00:00Z", Context: "beta sqlite index tuning"},
			{ID: "note-gamma", Kind: KindNote, Title: "Gamma desktop theme", CreatedAt: "2026-01-03T00:00:00Z", Body: "gamma desktop theme colors"},
		},
		[]Task{
			{ID: "t-alpha", Query: "alpha deploy pipeline", Expected: []string{"decision-alpha"}},
			{ID: "t-beta", Query: "sqlite index tuning", Expected: []string{"decision-beta"}},
			{ID: "t-theme", Query: "theme colors", Expected: []string{"note-gamma"}},
		},
	)
}

func TestHashEmbedderIsDeterministicAndUnitLength(t *testing.T) {
	embedder := NewHashEmbedder(0)
	space, err := embedder.Space(context.Background())
	if err != nil || space.Model != HashEmbedderModel || space.Dim != HashEmbedderDim || !space.Normalised {
		t.Fatalf("space = %+v, err %v", space, err)
	}
	first, err := embedder.Embed(context.Background(), []string{"Deploy pipeline", "", "deploy PIPELINE"})
	if err != nil {
		t.Fatal(err)
	}
	second, _ := embedder.Embed(context.Background(), []string{"Deploy pipeline"})
	if !reflect.DeepEqual(first[0], second[0]) || !reflect.DeepEqual(first[0], first[2]) {
		t.Fatal("hash-v1 is not deterministic or not case-insensitive")
	}
	for index, vector := range first {
		norm := 0.0
		for _, value := range vector {
			norm += float64(value) * float64(value)
		}
		if len(vector) != HashEmbedderDim || math.Abs(norm-1) > 1e-5 {
			t.Fatalf("vector %d: dim %d norm %v", index, len(vector), norm)
		}
	}
}

func TestRunHybridAddsColumnAndGate(t *testing.T) {
	// Arrange
	corpus := hybridCorpus()

	// Act
	lexicalOnly, err := Run(context.Background(), corpus, RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	report, err := Run(context.Background(), corpus, RunOptions{Hybrid: true})
	if err != nil {
		t.Fatal(err)
	}

	// Assert
	if lexicalOnly.Hybrid != nil {
		t.Fatal("a lexical run carries a hybrid column")
	}
	hybrid := report.Hybrid
	if hybrid == nil || hybrid.Embedder != HashEmbedderModel || hybrid.GateMeasurement || hybrid.Label != NotGateMeasurement {
		t.Fatalf("hybrid column = %+v", hybrid)
	}
	if hybrid.Embedded != 3 || len(hybrid.Tasks) != 3 || hybrid.FallbackTasks != 0 {
		t.Fatalf("embedded %d tasks %d fallbacks %d", hybrid.Embedded, len(hybrid.Tasks), hybrid.FallbackTasks)
	}
	names := make([]string, 0, len(hybrid.Gate.Checks))
	for _, check := range hybrid.Gate.Checks {
		names = append(names, check.Name)
	}
	want := []string{"recall_at_5", "mrr", "superseded_leak_tasks", "none_without_expected", "fallback_tasks", "search_p95_ms"}
	if !reflect.DeepEqual(names, want) || hybrid.Gate.Measurement {
		t.Fatalf("gate = %+v", hybrid.Gate)
	}
	// The lexical column of a hybrid run is the lexical run.
	withoutHybrid := report
	withoutHybrid.Hybrid = nil
	if !bytes.Equal(reportWithoutLatency(t, withoutHybrid), reportWithoutLatency(t, lexicalOnly)) {
		t.Fatal("the lexical column changed when the hybrid column was added")
	}
}

func TestRunHybridIsDeterministicWithHashEmbedder(t *testing.T) {
	corpus := hybridCorpus()
	first, err := Run(context.Background(), corpus, RunOptions{Hybrid: true})
	if err != nil {
		t.Fatal(err)
	}
	second, err := Run(context.Background(), corpus, RunOptions{Hybrid: true})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(hybridWithoutLatency(t, first), hybridWithoutLatency(t, second)) {
		t.Fatal("two hybrid runs with hash-v1 differ in ranking-derived values")
	}
}

func TestEvaluateGate(t *testing.T) {
	lexical := Report{Metrics: Metrics{RecallAt5: 0.9, MRR: 0.8}, Tasks: []TaskResult{{Support: "none"}}}
	pass := HybridColumn{Metrics: Metrics{RecallAt5: 0.9, MRR: 0.85}, Tasks: []TaskResult{{Support: "none"}}, SearchP95MS: 10, GateMeasurement: true}
	if gate := evaluateGate(lexical, pass, gateNote); !gate.OK || !gate.Measurement {
		t.Fatalf("gate = %+v, want pass", gate)
	}
	failures := map[string]HybridColumn{
		"recall":   {Metrics: Metrics{RecallAt5: 0.8, MRR: 0.9}, Tasks: []TaskResult{{Support: "none"}}},
		"mrr":      {Metrics: Metrics{RecallAt5: 0.9, MRR: 0.7}, Tasks: []TaskResult{{Support: "none"}}},
		"leak":     {Metrics: Metrics{RecallAt5: 0.9, MRR: 0.8, LeakedTasks: 1}, Tasks: []TaskResult{{Support: "none"}}},
		"refusal":  {Metrics: Metrics{RecallAt5: 0.9, MRR: 0.8}, Tasks: []TaskResult{{Support: "related"}}},
		"fallback": {Metrics: Metrics{RecallAt5: 0.9, MRR: 0.8}, Tasks: []TaskResult{{Support: "none"}}, FallbackTasks: 1},
		"latency":  {Metrics: Metrics{RecallAt5: 0.9, MRR: 0.8}, Tasks: []TaskResult{{Support: "none"}}, SearchP95MS: GateP95BoundMS},
	}
	for name, column := range failures {
		if gate := evaluateGate(lexical, column, gateNote); gate.OK {
			t.Errorf("%s: gate passed, want fail", name)
		}
	}
}

func TestEvaluateGateReportsUnexercisedCheck(t *testing.T) {
	// Arrange: every task expects an answer, so none_without_expected has
	// nothing to judge, even when the hybrid column would "lose" on it.
	expecting := []TaskResult{{Expected: []string{"a"}, Support: "related"}}
	lexical := Report{Metrics: Metrics{RecallAt5: 0.9, MRR: 0.8}, Tasks: expecting}
	column := HybridColumn{Metrics: Metrics{RecallAt5: 0.9, MRR: 0.8}, Tasks: expecting, SearchP95MS: 10}

	// Act
	gate := evaluateGate(lexical, column, gateNote)

	// Assert
	if !gate.OK || gate.NotExercised != 1 || gate.Verdict() != "PASS (1 check not exercised)" {
		t.Fatalf("gate = %+v, verdict %q", gate, gate.Verdict())
	}
	for _, check := range gate.Checks {
		want := GateStatusOK
		if check.Name == "none_without_expected" {
			want = GateStatusNotExercised
		}
		if check.Status != want {
			t.Fatalf("%s status = %q, want %q", check.Name, check.Status, want)
		}
	}
	failing := column
	failing.FallbackTasks = 1
	if verdict := evaluateGate(lexical, failing, gateNote).Verdict(); verdict != "FAIL (1 check not exercised)" {
		t.Fatalf("verdict = %q", verdict)
	}
}

func hybridWithoutLatency(t *testing.T, report Report) []byte {
	t.Helper()
	column := *report.Hybrid
	column.Metrics.P50LatencyMS, column.Metrics.P95LatencyMS = 0, 0
	column.EmbedP50MS, column.EmbedP95MS, column.SearchP95MS = 0, 0, 0
	column.Tasks = append([]TaskResult(nil), column.Tasks...)
	for index := range column.Tasks {
		column.Tasks[index].LatencyMS, column.Tasks[index].EmbedMS = 0, 0
	}
	column.Categories = append([]CategoryRow(nil), column.Categories...)
	for index := range column.Categories {
		column.Categories[index].Metrics.P50LatencyMS, column.Categories[index].Metrics.P95LatencyMS = 0, 0
	}
	column.Gate.Checks = append([]GateCheck(nil), column.Gate.Checks...)
	for index := range column.Gate.Checks {
		if column.Gate.Checks[index].Name == "search_p95_ms" {
			column.Gate.Checks[index].Lexical, column.Gate.Checks[index].Hybrid = 0, 0
		}
	}
	raw, err := json.Marshal(column)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
