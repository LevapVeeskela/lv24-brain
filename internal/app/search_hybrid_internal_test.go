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
		bm25, cosine, want float64
	}{
		{1, 1, 1},
		{1, 0, 1},     // a vector signal never subtracts
		{0.5, 0, 0.5}, // no vector signal: the lexical relevance
		{0, 1, 0.3},   // vector only: the cosine share
		{0, 0, 0},
		{0.4, 1, 0.58},  // 0.7*0.4 + 0.3
		{0.9, 0.5, 0.9}, // mix 0.78 is below the lexical relevance
	}
	for _, tc := range cases {
		if got := hybridRelevance(tc.bm25, tc.cosine); math.Abs(got-tc.want) > 1e-12 {
			t.Errorf("hybridRelevance(%v, %v) = %v, want %v", tc.bm25, tc.cosine, got, tc.want)
		}
	}
}

func TestCosineScaleNormalisesOverTheFloor(t *testing.T) {
	neighbours := []ports.VectorHit{{DocKey: "p/a", Score: 0.9}, {DocKey: "p/b", Score: 0.7}, {DocKey: "p/c", Score: 0.4}}
	scale := newCosineScale(neighbours, 0.5)
	cases := []struct {
		candidate hybridCandidate
		want      float64
	}{
		{hybridCandidate{vectorRank: 1, cosine: 0.9}, 1},
		{hybridCandidate{vectorRank: 2, cosine: 0.7}, 0},
		{hybridCandidate{vectorRank: 3, cosine: 0.4}, 0}, // under the floor
		{hybridCandidate{}, 0},                           // no vector hit
	}
	for _, tc := range cases {
		if got := scale.normalised(tc.candidate); math.Abs(got-tc.want) > 1e-12 {
			t.Errorf("normalised(%+v) = %v, want %v", tc.candidate, got, tc.want)
		}
	}
	single := newCosineScale(neighbours[:1], 0.5)
	if got := single.normalised(hybridCandidate{vectorRank: 1, cosine: 0.9}); got != 1 {
		t.Errorf("a single vector hit normalises to %v, want 1", got)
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
	candidate := hybridCandidate{hit: hit, lexicalRank: 2, vectorRank: 1, cosine: 0.8}
	scale := newCosineScale([]ports.VectorHit{{Score: 0.8}, {Score: 0.6}}, 0.5)

	// Act
	scored := scoreHybrid(candidate, scale, true)
	plain := scoreHybrid(candidate, scale, false)

	// Assert: bm25_norm 1 and cosine_norm 1 give relevance 1.
	fusion := 0.55 * 1.0
	if want := 0.2 + 0.05 + 0.1 + fusion; math.Abs(scored.Score-want) > 1e-12 {
		t.Fatalf("score = %v, want %v", scored.Score, want)
	}
	want := &ports.Explain{Recency: 0.2, Importance: 0.05, Pin: 0.1,
		Hybrid: &ports.HybridExplain{Fusion: fusion, LexicalRank: 2, VectorRank: 1, Cosine: 0.8}}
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

func TestSortHybridKeepsStrictHitsFirst(t *testing.T) {
	// A relaxed or vector-only candidate never outranks a strict-pass hit,
	// whatever its fused score, as on a lexical page.
	candidates := []hybridCandidate{
		{hit: ports.Hit{ID: "vector", Score: 0.99}},
		{hit: ports.Hit{ID: "relaxed", Score: 0.9}, lexicalRank: 3},
		{hit: ports.Hit{ID: "strict-low", Score: 0.2}, lexicalRank: 2, strict: true},
		{hit: ports.Hit{ID: "strict-high", Score: 0.3}, lexicalRank: 1, strict: true},
	}
	sortHybrid(candidates)
	got := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		got = append(got, candidate.hit.ID)
	}
	if want := []string{"strict-high", "strict-low", "vector", "relaxed"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestHybridPageKeepsLexicalSupportedHits(t *testing.T) {
	fused := []ports.Hit{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "kept-1"}, {ID: "d"}, {ID: "kept-2"}}
	keep := map[string]bool{hitKey(ports.Hit{ID: "kept-1"}): true, hitKey(ports.Hit{ID: "kept-2"}): true}
	page := hybridPage(fused, keep, 3)
	got := make([]string, 0, len(page))
	for _, hit := range page {
		got = append(got, hit.ID)
	}
	// The two kept hits replace the lowest-ranked others (c, then b); the
	// page stays in fused order.
	if want := []string{"a", "kept-1", "kept-2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("page = %v, want %v", got, want)
	}
	if page := hybridPage(fused, nil, 10); len(page) != len(fused) {
		t.Fatalf("a short list is returned whole: %d", len(page))
	}
}
