package app

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// SearchHybridMode selects the ranking of one search (spec S3 §6.4).
type SearchHybridMode int

const (
	// SearchHybridOff keeps the lexical ranking. It is the zero value: every
	// internal search (write hints, context, digests) stays lexical and never
	// sends text to the embedder unless its caller opts in.
	SearchHybridOff SearchHybridMode = iota
	// SearchHybridConfig follows search.hybrid in brain.yaml. Only the user
	// search entry points set it: brain search, MCP brain_search and the
	// local API GET /v1/search.
	SearchHybridConfig
	// SearchHybridOn fuses the lexical ranking with the nearest vectors.
	SearchHybridOn
)

// HybridReport says whether a search was asked to run hybrid and whether it
// did. Fallback is one of the HybridFallback* reasons when Requested is true
// and Used is false.
type HybridReport struct {
	Requested bool
	Used      bool
	Fallback  string
}

// Reasons a requested hybrid search ran lexical. The vocabulary is fixed: a
// caller may match on it.
const (
	// HybridFallbackDisabled: embeddings are disabled (or the sidecar is not
	// wired in this mode).
	HybridFallbackDisabled = "disabled"
	// HybridFallbackNoVectors: the sidecar has no vector of the active space
	// for the searched project and kinds.
	HybridFallbackNoVectors = "no-vectors"
	// HybridFallbackEmbedderTimeout: the query vector did not arrive within
	// HybridEmbedTimeout.
	HybridFallbackEmbedderTimeout = "embedder-timeout"
	// HybridFallbackEmbedderError: the embedder failed or answered unusably.
	HybridFallbackEmbedderError = "embedder-error"
	// HybridFallbackIndexUnreadable: the sidecar could not be read, for
	// example because it is damaged or a running embedding pass closed it.
	HybridFallbackIndexUnreadable = "index-unreadable"
)

// HybridFallbackNotice is the notice of a search that fell back to lexical.
func HybridFallbackNotice(reason string) string {
	return "hybrid search fell back to lexical: " + reason
}

const (
	// HybridEmbedTimeout bounds the query-vector request.
	HybridEmbedTimeout = 300 * time.Millisecond
	// hybridCandidates is the size of each candidate list: the lexical list
	// (at least) and the nearest-vector list.
	hybridCandidates = 50
	// hybridMaxCandidates is the lexical index maximum page
	// (sqliteindex.MaxLimit); a test keeps the two equal.
	hybridMaxCandidates = 200
	// hybridLexicalShare is the lexical share a of the relevance mix
	// a*bm25_norm + (1-a)*cosine_norm (chosen by the WP6 gate measurement,
	// spec S3 §11.7).
	hybridLexicalShare = 0.7
	// hybridRelevanceWeight is the share the fused relevance takes in the
	// score: the share of the lexical relevance it replaces
	// (sqliteindex.WeightBM25); a test keeps the two equal.
	hybridRelevanceWeight = 0.55
	// MatchReasonVector marks a hit that only the vector side found.
	MatchReasonVector = "vector"
	// SupportReasonVector is the support reason of a page whose only
	// evidence is vector similarity.
	SupportReasonVector = "vector"
)

// hybridPlan is what the vector side contributes to one search: the nearest
// vectors of the active space, best first, and the similarity floor of a
// vector-only candidate.
type hybridPlan struct {
	neighbours    []ports.VectorHit
	minSimilarity float64
}

// hybridCandidateLimit is the lexical candidate count of a hybrid search.
func hybridCandidateLimit(limit int) int {
	return min(max(limit, hybridCandidates), hybridMaxCandidates)
}

// hybridDocKey is the index document key of a hit, the key the sidecar stores
// vectors under (indexKey).
func hybridDocKey(hit ports.Hit) string {
	return indexKey(hit.ProjectID, hit.ID)
}

// HybridRequested resolves a mode against search.hybrid the way a search
// does: whether a search with this mode asks for fusion. Server mode never
// follows the setting (a forced SearchHybridOn is refused by the search).
func (a *App) HybridRequested(mode SearchHybridMode) bool {
	if a.cfg.Mode == config.ModeServer {
		return mode == SearchHybridOn
	}
	return a.hybridRequested(SearchOptions{Hybrid: mode})
}

// hybridRequested resolves the per-call mode against search.hybrid.
func (a *App) hybridRequested(opts SearchOptions) bool {
	switch opts.Hybrid {
	case SearchHybridOn:
		return true
	case SearchHybridConfig:
		return a.cfg.Search.HybridEnabled()
	default:
		return false
	}
}

// searchLocal runs a local or git search, hybrid when requested and possible.
// A hybrid search that cannot run is the lexical search plus a notice; it is
// never an error.
func (a *App) searchLocal(ctx context.Context, opts SearchOptions) (SearchReport, error) {
	rawKinds := []string{KindDump, KindItem}
	if !a.hybridRequested(opts) || strings.TrimSpace(opts.Text) == "" {
		return a.search(ctx, opts, rawKinds, a.deps.Index.Search, true)
	}
	plan, fallback := a.planHybrid(ctx, opts)
	report, err := a.searchWithPlan(ctx, opts, rawKinds, a.deps.Index.Search, true, plan)
	if err != nil {
		return report, err
	}
	report.Hybrid = HybridReport{Requested: true, Used: plan != nil, Fallback: fallback}
	if plan == nil {
		report.Notice = joinNotice(report.Notice, HybridFallbackNotice(fallback))
	}
	return report, nil
}

// planHybrid obtains the query vector and the nearest vectors, or the reason
// the search must stay lexical. The active space comes from the sidecar, not
// from an embedder probe: without exactly one space of the configured model
// there is nothing to compare with, so the embedder is not called and the
// query text stays local.
func (a *App) planHybrid(ctx context.Context, opts SearchOptions) (*hybridPlan, string) {
	if a.vectorsEnabled() != nil || a.deps.Vectors.Embedder == nil {
		return nil, HybridFallbackDisabled
	}
	filter, ok := a.hybridVectorFilter(opts)
	if !ok {
		return nil, HybridFallbackNoVectors
	}
	space, reason := a.hybridActiveSpace(ctx)
	if reason != "" {
		return nil, reason
	}
	vector, reason := a.embedQuery(ctx, opts.Text, space)
	if reason != "" {
		return nil, reason
	}
	// Any read error is a fallback: a damaged file, a busy one, or a handle a
	// concurrent embedding pass closed ("database is closed").
	neighbours, err := a.deps.Vectors.Store.Nearest(ctx, space, vector, hybridCandidates, filter)
	if err != nil {
		return nil, HybridFallbackIndexUnreadable
	}
	if len(neighbours) == 0 {
		return nil, HybridFallbackNoVectors
	}
	return &hybridPlan{neighbours: neighbours, minSimilarity: a.cfg.Search.EffectiveMinSimilarity()}, ""
}

// hybridVectorFilter narrows the nearest-vector query to the searched project
// and to the kinds the lexical query keeps that can have a vector. ok is false
// when no such kind is left.
func (a *App) hybridVectorFilter(opts SearchOptions) (ports.VectorFilter, bool) {
	filter := ports.VectorFilter{}
	if project := strings.TrimSpace(opts.ProjectID); project != "" {
		filter.ProjectIDs = []string{project}
	}
	excluded := trimmedValues(opts.ExcludeKinds)
	kinds := trimmedValues(opts.Kinds)
	if len(kinds) == 0 {
		// The same default exclusions as the lexical query: takeaways and
		// personal kinds need an explicit kind filter.
		excluded = append(excluded, defaultSearchExcludedKinds()...)
		kinds = a.cfg.Embeddings.EffectiveKinds()
	}
	for _, kind := range kinds {
		if !slices.Contains(excluded, kind) && !slices.Contains(filter.Kinds, kind) {
			filter.Kinds = append(filter.Kinds, kind)
		}
	}
	return filter, len(filter.Kinds) > 0
}

// trimmedValues returns the non-empty trimmed values.
func trimmedValues(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
		}
	}
	return out
}

// hybridActiveSpace is the one space of the configured model (and dimension,
// when set) that the sidecar holds. No such space, or more than one, is
// no-vectors; an unreadable sidecar is index-unreadable.
func (a *App) hybridActiveSpace(ctx context.Context) (domain.VectorSpace, string) {
	stats, err := a.deps.Vectors.Store.Stats(ctx)
	if err != nil {
		return domain.VectorSpace{}, HybridFallbackIndexUnreadable
	}
	cfg := a.cfg.Embeddings
	var found []domain.VectorSpace
	for _, entry := range stats {
		space := entry.Space
		if space.Model != cfg.Model || space.Metric != domain.VectorMetricCosine || !space.Normalised {
			continue
		}
		if cfg.Dim > 0 && space.Dim != cfg.Dim {
			continue
		}
		found = append(found, space)
	}
	if len(found) != 1 || found[0].Dim <= 0 {
		return domain.VectorSpace{}, HybridFallbackNoVectors
	}
	return found[0], ""
}

// hybridTimer is the source of time of the query memo; a test replaces it.
var hybridTimer = time.Now

// hybridMemoTTL is how long one query embedding (or its failure) is reused:
// long enough for the per-project searches of one request, short enough that
// a recovered embedder is asked again soon.
const hybridMemoTTL = 5 * time.Second

// hybridQueryMemo remembers the last query embedding of an App: one entry,
// keyed by query text and space, failures included, so one request that
// searches several projects embeds once and times out once.
type hybridQueryMemo struct {
	mu     sync.Mutex
	text   string
	space  domain.VectorSpace
	vector []float32
	reason string
	at     time.Time
	valid  bool
}

// lookup returns the remembered answer for text in space.
func (m *hybridQueryMemo) lookup(text string, space domain.VectorSpace) ([]float32, string, bool) {
	if m == nil {
		return nil, "", false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.valid || m.text != text || m.space != space || hybridTimer().Sub(m.at) > hybridMemoTTL {
		return nil, "", false
	}
	return m.vector, m.reason, true
}

// store remembers one answer.
func (m *hybridQueryMemo) store(text string, space domain.VectorSpace, vector []float32, reason string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.text, m.space, m.vector, m.reason, m.at, m.valid = text, space, vector, reason, hybridTimer(), true
}

// embedQuery embeds the query text in space under HybridEmbedTimeout, reusing
// a fresh memo entry. The request runs in its own goroutine so an embedder
// that ignores its context still cannot hold the search beyond the bound.
// reason is empty on success.
func (a *App) embedQuery(ctx context.Context, text string, space domain.VectorSpace) ([]float32, string) {
	if vector, reason, ok := a.queryMemo.lookup(text, space); ok {
		return vector, reason
	}
	vector, reason := a.embedQueryOnce(ctx, text, space)
	if ctx.Err() == nil {
		// A caller that gave up is not an embedder verdict worth keeping.
		a.queryMemo.store(text, space, vector, reason)
	}
	return vector, reason
}

// embedQueryOnce is one bounded embedding request.
func (a *App) embedQueryOnce(ctx context.Context, text string, space domain.VectorSpace) ([]float32, string) {
	embedCtx, cancel := context.WithTimeout(ctx, HybridEmbedTimeout)
	defer cancel()
	answer := make(chan queryVector, 1)
	go func() {
		answer <- a.requestQueryVector(embedCtx, text, space)
	}()
	select {
	case <-embedCtx.Done():
		return nil, HybridFallbackEmbedderTimeout
	case result := <-answer:
		if result.err != nil {
			if errors.Is(embedCtx.Err(), context.DeadlineExceeded) {
				return nil, HybridFallbackEmbedderTimeout
			}
			return nil, HybridFallbackEmbedderError
		}
		return result.vector, ""
	}
}

// queryVector is the answer of one bounded embedding request.
type queryVector struct {
	vector []float32
	err    error
}

// errQueryVector is an embedder answer the search cannot use.
var errQueryVector = errors.New("embedder returned no usable query vector")

// requestQueryVector embeds text with the process embedder. A vector whose
// length is not the dimension of space cannot be compared and is an error.
func (a *App) requestQueryVector(ctx context.Context, text string, space domain.VectorSpace) queryVector {
	embedder, err := a.deps.Vectors.Embedder(ctx)
	if err != nil {
		return queryVector{err: err}
	}
	vectors, err := embedder.Embed(ctx, []string{embedText(ports.Document{Title: text})})
	if err != nil {
		return queryVector{err: err}
	}
	if len(vectors) != 1 || len(vectors[0]) != space.Dim {
		return queryVector{err: errQueryVector}
	}
	return queryVector{vector: vectors[0]}
}

// hybridCandidate is one document of the fused list.
type hybridCandidate struct {
	hit         ports.Hit
	lexicalRank int
	vectorRank  int
	cosine      float64
	// strict marks a hit of the strict (AND) pass.
	strict bool
}

// fuseHybrid merges the lexical candidates (in their order) with the nearest
// vectors and returns every fused candidate in fused order, plus the hit keys
// found by the vector side only. The page is cut by hybridSupportGate, after
// the gate. strict holds the strict-pass hits, which stay ahead of every other
// candidate as they do on a lexical page. A vector-only document is loaded
// through the index with the filters of query, so a superseded, stub,
// other-project or excluded-kind record cannot enter through the vector side;
// it must also reach the similarity floor.
func (a *App) fuseHybrid(ctx context.Context, plan *hybridPlan, query ports.Query, lexical []ports.Hit, opts SearchOptions, strict map[string]bool) ([]ports.Hit, map[string]bool, error) {
	vectorRank := make(map[string]int, len(plan.neighbours))
	cosine := make(map[string]float64, len(plan.neighbours))
	for index, neighbour := range plan.neighbours {
		if _, seen := vectorRank[neighbour.DocKey]; !seen {
			vectorRank[neighbour.DocKey] = index + 1
			cosine[neighbour.DocKey] = neighbour.Score
		}
	}
	fused := make([]hybridCandidate, 0, len(lexical)+len(plan.neighbours))
	seen := make(map[string]bool, len(lexical)+len(plan.neighbours))
	for index, hit := range lexical {
		key := hybridDocKey(hit)
		seen[key] = true
		fused = append(fused, hybridCandidate{hit: hit, lexicalRank: index + 1, vectorRank: vectorRank[key], cosine: cosine[key],
			strict: strict[hitKey(hit)]})
	}
	vectorOnly := map[string]bool{}
	loaded, err := a.loadVectorOnly(ctx, plan, query, seen)
	if err != nil {
		return nil, nil, err
	}
	for _, hit := range loaded {
		key := hybridDocKey(hit)
		if seen[key] || vectorRank[key] == 0 {
			continue
		}
		seen[key] = true
		hit.MatchReasons = append(slices.Clone(hit.MatchReasons), MatchReasonVector)
		fused = append(fused, hybridCandidate{hit: hit, vectorRank: vectorRank[key], cosine: cosine[key]})
		vectorOnly[hitKey(hit)] = true
	}
	scale := newCosineScale(plan.neighbours, plan.minSimilarity)
	hits := make([]hybridCandidate, 0, len(fused))
	for _, candidate := range fused {
		candidate.hit = scoreHybrid(candidate, scale, opts.Explain)
		if candidate.hit.Score < opts.MinScore {
			continue
		}
		hits = append(hits, candidate)
	}
	sortHybrid(hits)
	out := make([]ports.Hit, 0, len(hits))
	for _, candidate := range hits {
		out = append(out, candidate.hit)
	}
	return out, vectorOnly, nil
}

// loadVectorOnly loads the nearest documents the lexical list did not hold
// and whose cosine reaches the floor. An index that cannot load by key adds
// none.
func (a *App) loadVectorOnly(ctx context.Context, plan *hybridPlan, query ports.Query, seen map[string]bool) ([]ports.Hit, error) {
	keys := make([]string, 0, len(plan.neighbours))
	for _, neighbour := range plan.neighbours {
		if seen[neighbour.DocKey] || neighbour.Score < plan.minSimilarity || slices.Contains(keys, neighbour.DocKey) {
			continue
		}
		keys = append(keys, neighbour.DocKey)
	}
	loader, ok := a.deps.Index.(ports.KeyedHitLoader)
	if len(keys) == 0 || !ok {
		return nil, nil
	}
	query.Explain, query.MinScore = true, 0
	return loader.HitsByKeys(ctx, keys, query)
}

// cosineScale min-max normalises the cosine of the nearest vectors that pass
// the similarity floor; a document outside that set has no vector signal.
type cosineScale struct {
	floor    float64
	min, max float64
	any      bool
}

// newCosineScale builds the scale of one search from its nearest vectors.
func newCosineScale(neighbours []ports.VectorHit, floor float64) cosineScale {
	scale := cosineScale{floor: floor}
	for _, neighbour := range neighbours {
		if neighbour.Score < floor {
			continue
		}
		if !scale.any || neighbour.Score < scale.min {
			scale.min = neighbour.Score
		}
		if !scale.any || neighbour.Score > scale.max {
			scale.max = neighbour.Score
		}
		scale.any = true
	}
	return scale
}

// normalised is the min-max normalised cosine of a vector hit that passed
// the floor: the best 1, the worst 0, a single one 1. Any other document has
// no vector signal (0).
func (s cosineScale) normalised(candidate hybridCandidate) float64 {
	if candidate.vectorRank == 0 || !s.any || candidate.cosine < s.floor {
		return 0
	}
	if s.max-s.min <= 0 {
		return 1
	}
	return (candidate.cosine - s.min) / (s.max - s.min)
}

// hybridRelevance mixes the lexical relevance (bm25 normalised exactly as
// lexical mode does, 0 for a vector-only hit) with the normalised cosine, and
// keeps the lexical relevance when it is higher: the vector signal can only
// add to a document's relevance, never take from it.
func hybridRelevance(bm25Norm, cosineNorm float64) float64 {
	return max(hybridLexicalShare*bm25Norm+(1-hybridLexicalShare)*cosineNorm, bm25Norm)
}

// scoreHybrid replaces the lexical relevance contribution of a candidate by
// the fused one: score = lexical score - bm25 contribution + 0.55 x relevance,
// relevance = max(0.7 x bm25_norm + 0.3 x cosine_norm, bm25_norm). Recency,
// pin, importance and trust keep their value and weight.
func scoreHybrid(candidate hybridCandidate, scale cosineScale, explain bool) ports.Hit {
	hit := candidate.hit
	bm25 := 0.0
	var signals ports.Explain
	if hit.Explain != nil {
		signals = *hit.Explain
		bm25 = signals.BM25
	}
	fusion := hybridRelevanceWeight * hybridRelevance(bm25/hybridRelevanceWeight, scale.normalised(candidate))
	hit.Score = hit.Score - bm25 + fusion
	hit.Explain = nil
	if explain {
		signals.BM25 = 0
		signals.Hybrid = &ports.HybridExplain{
			Fusion: fusion, LexicalRank: candidate.lexicalRank,
			VectorRank: candidate.vectorRank, Cosine: candidate.cosine,
		}
		hit.Explain = &signals
	}
	return hit
}

// sortHybrid keeps the strict-pass hits first, as the lexical merge does, and
// orders each group by score, then lexical rank (a vector-only document after
// every lexical one), then id.
func sortHybrid(candidates []hybridCandidate) {
	rank := func(candidate hybridCandidate) int {
		if candidate.lexicalRank == 0 {
			return int(^uint(0) >> 1)
		}
		return candidate.lexicalRank
	}
	sort.SliceStable(candidates, func(left, right int) bool {
		a, b := candidates[left], candidates[right]
		if a.strict != b.strict {
			return a.strict
		}
		if a.hit.Score != b.hit.Score {
			return a.hit.Score > b.hit.Score
		}
		if rank(a) != rank(b) {
			return rank(a) < rank(b)
		}
		return a.hit.ID < b.hit.ID
	})
}

// hybridSupportGate gates a fused candidate list and cuts it to the page. The
// answer never ranks below the lexical page (the page lexical mode returns
// for the same query):
//
//   - every hit keeps the tier its lexical evidence gives it (the gate test of
//     a hit does not depend on the other hits); a vector-only hit is related;
//   - every supported hit of the lexical page stays on the hybrid page,
//     replacing the lowest-ranked other hit, unless more supported hits than
//     the limit exist;
//   - the page tier is the higher of the lexical page tier and the tier of the
//     hybrid page's lexical hits; when both are none, the vector-only hits that
//     passed the floor make the page related with SupportReasonVector.
func (a *App) hybridSupportGate(ctx context.Context, opts SearchOptions, fused, lexicalPage []ports.Hit, strict, vectorOnly map[string]bool, limit int) (Support, []ports.Hit, []ExcludedHit) {
	lexicalSupport, lexicalGated, _ := a.supportGate(ctx, opts, slices.Clone(lexicalPage), strict)
	keep := map[string]bool{}
	if lexicalSupport.Tier == SupportSupported {
		for _, hit := range lexicalGated {
			if hit.Tier == SupportSupported {
				keep[hitKey(hit)] = true
			}
		}
	}
	page := hybridPage(fused, keep, limit)
	lexical := make([]ports.Hit, 0, len(page))
	for _, hit := range page {
		if !vectorOnly[hitKey(hit)] {
			lexical = append(lexical, hit)
		}
	}
	support, gated, withheld := a.supportGate(ctx, opts, lexical, strict)
	if supportTierRank(lexicalSupport.Tier) > supportTierRank(support.Tier) {
		// The lexical page was related (its supported hits are all kept, so
		// it cannot have been supported) and the hybrid page's lexical hits
		// alone are not: the page stays related, as the lexical page was.
		support, withheld = lexicalSupport, nil
		gated = make([]ports.Hit, 0, len(lexical))
		for _, hit := range lexical {
			hit.Tier = SupportRelated
			gated = append(gated, hit)
		}
	}
	vectors := make([]ports.Hit, 0, len(vectorOnly))
	for _, hit := range page {
		if vectorOnly[hitKey(hit)] {
			hit.Tier = SupportRelated
			vectors = append(vectors, hit)
		}
	}
	if support.Tier == SupportNone {
		if len(vectors) == 0 {
			return support, gated, withheld
		}
		support.Tier = SupportRelated
		support.Reason = SupportReasonVector
		return support, vectors, withheld
	}
	tiers := make(map[string]string, len(gated))
	for _, hit := range gated {
		tiers[hitKey(hit)] = hit.Tier
	}
	out := make([]ports.Hit, 0, len(page))
	for _, hit := range page {
		key := hitKey(hit)
		if vectorOnly[key] {
			hit.Tier = SupportRelated
			out = append(out, hit)
			continue
		}
		if tier, ok := tiers[key]; ok {
			hit.Tier = tier
			out = append(out, hit)
		}
	}
	return support, out, withheld
}

// hybridPage is the first limit hits of the fused order, with every hit of
// keep guaranteed a slot: a kept hit below the cut replaces the lowest-ranked
// selected hit that is not kept. The page stays in fused order.
func hybridPage(fused []ports.Hit, keep map[string]bool, limit int) []ports.Hit {
	selected := make(map[string]bool, limit)
	order := make([]string, 0, limit)
	for _, hit := range fused[:min(len(fused), limit)] {
		selected[hitKey(hit)] = true
		order = append(order, hitKey(hit))
	}
	for _, hit := range fused[min(len(fused), limit):] {
		key := hitKey(hit)
		if !keep[key] {
			continue
		}
		for index := len(order) - 1; index >= 0; index-- {
			if !keep[order[index]] {
				delete(selected, order[index])
				order = slices.Delete(order, index, index+1)
				selected[key] = true
				order = append(order, key)
				break
			}
		}
	}
	page := make([]ports.Hit, 0, len(order))
	for _, hit := range fused {
		if selected[hitKey(hit)] {
			page = append(page, hit)
		}
	}
	return page
}

// supportTierRank orders support tiers; a tier that was not evaluated ranks
// lowest.
func supportTierRank(tier string) int {
	switch tier {
	case SupportSupported:
		return 3
	case SupportRelated:
		return 2
	case SupportNone:
		return 1
	default:
		return 0
	}
}
