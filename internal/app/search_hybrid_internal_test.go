package app

import (
	"math"
	"reflect"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func TestHybridConstantsMatchTheIndex(t *testing.T) {
	if hybridRelevanceWeight != sqliteindex.WeightBM25 {
		t.Fatalf("hybrid relevance weight %v != index bm25 weight %v", hybridRelevanceWeight, sqliteindex.WeightBM25)
	}
	if hybridMaxCandidates != sqliteindex.MaxLimit {
		t.Fatalf("hybrid candidate cap %d != index maximum %d", hybridMaxCandidates, sqliteindex.MaxLimit)
	}
}

func TestHybridRelevance(t *testing.T) {
	cases := []struct {
		lexical, vector int
		want            float64
	}{
		{1, 1, 1},
		{1, 0, 0.5},
		{0, 1, 0.5},
		{0, 0, 0},
		{2, 3, (1.0/62 + 1.0/63) / (2.0 / 61)},
		{50, 0, (1.0 / 110) / (2.0 / 61)},
	}
	for _, tc := range cases {
		if got := hybridRelevance(tc.lexical, tc.vector); math.Abs(got-tc.want) > 1e-15 {
			t.Errorf("hybridRelevance(%d, %d) = %v, want %v", tc.lexical, tc.vector, got, tc.want)
		}
	}
}

func TestHybridCandidateLimit(t *testing.T) {
	for limit, want := range map[int]int{1: 50, 20: 50, 50: 50, 80: 80, 200: 200, 500: 200} {
		if got := hybridCandidateLimit(limit); got != want {
			t.Errorf("hybridCandidateLimit(%d) = %d, want %d", limit, got, want)
		}
	}
}

func TestScoreHybridReplacesTheLexicalTerm(t *testing.T) {
	// Arrange: a lexical hit whose score is its five contributions.
	hit := ports.Hit{ID: "a", Score: 0.55 + 0.2 + 0.05 + 0.1, MatchReasons: []string{"bm25"},
		Explain: &ports.Explain{BM25: 0.55, Recency: 0.2, Importance: 0.05, Pin: 0.1}}
	candidate := hybridCandidate{hit: hit, lexicalRank: 2, vectorRank: 0, cosine: 0}

	// Act
	scored := scoreHybrid(candidate, true)
	plain := scoreHybrid(candidate, false)

	// Assert
	fusion := 0.55 * (1.0 / 62) / (2.0 / 61)
	if want := 0.2 + 0.05 + 0.1 + fusion; math.Abs(scored.Score-want) > 1e-12 {
		t.Fatalf("score = %v, want %v", scored.Score, want)
	}
	want := &ports.Explain{Recency: 0.2, Importance: 0.05, Pin: 0.1,
		Hybrid: &ports.HybridExplain{Fusion: fusion, LexicalRank: 2}}
	if !reflect.DeepEqual(scored.Explain, want) {
		t.Fatalf("explain = %+v / %+v, want %+v / %+v", scored.Explain, scored.Explain.Hybrid, want, want.Hybrid)
	}
	if plain.Explain != nil || plain.Score != scored.Score {
		t.Fatalf("without explain: %+v", plain)
	}
	if hit.Explain.BM25 != 0.55 {
		t.Fatal("scoreHybrid changed the input explain")
	}
}

func TestSortHybridTies(t *testing.T) {
	// Equal scores: lexical rank first, a vector-only candidate after every
	// lexical one, then the id.
	candidates := []hybridCandidate{
		{hit: ports.Hit{ID: "v2", Score: 0.5}},
		{hit: ports.Hit{ID: "l3", Score: 0.5}, lexicalRank: 3},
		{hit: ports.Hit{ID: "v1", Score: 0.5}},
		{hit: ports.Hit{ID: "top", Score: 0.9}, lexicalRank: 9},
		{hit: ports.Hit{ID: "l1", Score: 0.5}, lexicalRank: 1},
	}
	sortHybrid(candidates)
	got := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		got = append(got, candidate.hit.ID)
	}
	if want := []string{"top", "l1", "l3", "v1", "v2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}
