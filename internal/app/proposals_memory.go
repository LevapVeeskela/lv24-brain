package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Memory digest rule (spec S3 §4.3, decisions of 2026-12-06). An item of kind
// memory becomes a note candidate, or a decision candidate when its text both
// states a choice and gives a reason. Texts shorter than minMemoryRunes are not
// proposed. Before proposing, the would-be record is compared with the curated
// records of the project: an exact match is not proposed, a near duplicate is
// proposed with Proposal.NearDuplicateOf.
const (
	// minMemoryRunes is the shortest memory text that is proposed.
	minMemoryRunes = 40
	// maxMemoryExcerptRunes bounds the memory text a proposal carries. It is
	// larger than the excerpt of other rules because the text is the record
	// itself, not a pointer to an external item; 16000 runes stay far below
	// the 256 KiB proposal body limit.
	maxMemoryExcerptRunes = 16000
	// memoryNoteConfidence and memoryDecisionConfidence are the heuristic
	// confidences; they never auto-accept anything.
	memoryNoteConfidence     = 0.5
	memoryDecisionConfidence = 0.6
)

// memoryChoiceMarkers state that a choice was made; memoryReasonMarkers give
// a reason. Both are matched as whole normalized words (domain.NormalizeDedupText:
// lower case, ё folded to е, punctuation dropped), English and Russian.
var (
	memoryChoiceMarkers = []string{
		"we decided", "decided to", "decided that", "we chose", "chose to", "we picked",
		"we went with", "going with", "opted for", "settled on", "we will use", "we ll use",
		"решили", "решил", "решила", "решено", "приняли решение", "выбрали", "выбрал", "выбрала",
		"остановились на", "будем использовать",
	}
	memoryReasonMarkers = []string{
		"because", "since", "so that", "due to", "in order to", "the reason",
		"потому что", "так как", "поскольку", "чтобы", "из за", "по причине",
	}
)

// matchMemoryRule classifies a memory item. A text too short to propose
// matches nothing; the digest counts it as too short before matching.
func matchMemoryRule(item domain.Item, filter map[string]struct{}) (proposalMatch, bool) {
	if !proposalRuleEnabled(filter, ProposalRuleMemory) || memoryTooShort(item) {
		return proposalMatch{}, false
	}
	if memoryStatesDecision(item.Body) {
		return proposalMatch{rule: ProposalRuleMemory, kind: domain.ProposalDecision, confidence: memoryDecisionConfidence}, true
	}
	return proposalMatch{rule: ProposalRuleMemory, kind: domain.ProposalNote, confidence: memoryNoteConfidence}, true
}

// memoryTooShort reports a memory text below minMemoryRunes after trimming.
func memoryTooShort(item domain.Item) bool {
	return utf8.RuneCountInString(strings.TrimSpace(item.Body)) < minMemoryRunes
}

// memoryStatesDecision is the conservative decision heuristic: a choice
// marker and a reason marker must both occur. When unsure, it is a note.
func memoryStatesDecision(text string) bool {
	normalized := " " + domain.NormalizeDedupText(text) + " "
	return containsMarker(normalized, memoryChoiceMarkers) && containsMarker(normalized, memoryReasonMarkers)
}

func containsMarker(normalized string, markers []string) bool {
	for _, marker := range markers {
		if strings.Contains(normalized, " "+marker+" ") {
			return true
		}
	}
	return false
}

// memoryProposalBody is the memory text for a note and the standard preamble
// for a decision, whose text goes to the Context section.
func memoryProposalBody(connection domain.Connection, item domain.Item, match proposalMatch) string {
	if match.kind == domain.ProposalNote {
		if excerpt := proposalExcerpt(item.Body, maxMemoryExcerptRunes); excerpt != "" {
			return excerpt
		}
	}
	return proposalPreamble(connection, item, match.kind)
}

// memoryProposalSections are empty for a note, so the promoted note body is
// exactly the memory text; provenance travels in the record's source
// reference. A decision keeps the text as Context and the source as Evidence.
func memoryProposalSections(connection domain.Connection, item domain.Item, match proposalMatch) []domain.ProposalSection {
	if match.kind != domain.ProposalDecision {
		return nil
	}
	labels := normalizedProposalLabels(item.Labels)
	return []domain.ProposalSection{
		{Heading: "Context", Body: proposalExcerpt(item.Body, maxMemoryExcerptRunes)},
		{Heading: "Evidence", Body: proposalExcerpt(proposalEvidence(connection, item, labels, false), maxProposalExcerptRunes)},
	}
}

// memoryDedupText is the text the promoted record would be compared on by
// the write-time duplicate check: its title and its body (note) or context
// (decision).
func memoryDedupText(proposal domain.Proposal) string {
	text := proposal.Body
	if proposal.Kind == domain.ProposalDecision {
		text = proposalSection(proposal, "Context")
	}
	return recordDedupText(proposal.Title, text)
}

// memoryDedupIndex holds the curated records of one project prepared for the
// memory digest: exact fingerprints, simhash sketches and the ids of the
// records the checks compare with (current is also the allow-list of the
// cosine check, so it never names a record the other checks skip).
type memoryDedupIndex struct {
	exact   map[string]string
	near    []memoryNearCandidate
	current map[string]bool
}

type memoryNearCandidate struct {
	id          string
	fingerprint string
	simhash     uint64
}

// newMemoryDedupIndex prepares the current notes, decisions, attempts and
// handoffs, filtered exactly like the write-time duplicate check.
func newMemoryDedupIndex(in reviewInputs) memoryDedupIndex {
	index := memoryDedupIndex{exact: map[string]string{}, current: map[string]bool{}}
	var candidates []duplicateCandidate
	candidates = append(candidates, noteDuplicateCandidates(in.notes)...)
	candidates = append(candidates, decisionDuplicateCandidates(in.decisions)...)
	candidates = append(candidates, attemptDuplicateCandidates(in.attempts)...)
	candidates = append(candidates, handoffDuplicateCandidates(in.handoffs)...)
	for _, candidate := range candidates {
		if domain.NormalizeDedupText(candidate.text) == "" {
			continue
		}
		index.current[candidate.id] = true
		if _, seen := index.exact[candidate.hash]; !seen {
			index.exact[candidate.hash] = candidate.id
		}
		if domain.WordCount(candidate.text) >= domain.SimhashMinWords {
			index.near = append(index.near, memoryNearCandidate{
				id: candidate.id, fingerprint: candidate.hash, simhash: domain.Simhash64(candidate.text),
			})
		}
	}
	return index
}

// exactDuplicate returns the record whose normalized text equals text.
func (i memoryDedupIndex) exactDuplicate(text string) (string, bool) {
	id, ok := i.exact[domain.BodyFingerprint(text)]
	return id, ok
}

// nearDuplicate returns the closest record within the documented simhash
// distance (domain.NearDuplicateHammingDistance, both texts at least
// domain.SimhashMinWords words); the first record wins a tie.
func (i memoryDedupIndex) nearDuplicate(text string) string {
	if domain.WordCount(text) < domain.SimhashMinWords {
		return ""
	}
	fingerprint, sketch := domain.BodyFingerprint(text), domain.Simhash64(text)
	best, bestDistance := "", domain.NearDuplicateHammingDistance+1
	for _, candidate := range i.near {
		if candidate.fingerprint == fingerprint {
			continue
		}
		if distance := domain.HammingDistance(sketch, candidate.simhash); distance < bestDistance {
			best, bestDistance = candidate.id, distance
		}
	}
	return best
}

// memoryDedup loads the project's dedup index once per digest run, on the
// first memory item. The checks run in this order and the first one wins:
// exact text, already imported (identity map), simhash, cosine.
type memoryDedup struct {
	app        *App
	projectID  string
	connection string
	index      *memoryDedupIndex
	vectors    *memoryVectorSignal
	knownSpace *SourceSpaceReading
	// identity answers the already-imported check across every project and
	// the trash; nil builds one on first use.
	identity *identityResolver
	// proposeRemoved proposes an item whose id only a trashed record carries
	// (ProposalDigestOptions.ProposeRemoved).
	proposeRemoved bool
}

func (d *memoryDedup) load(ctx context.Context) (memoryDedupIndex, error) {
	if d.index == nil {
		in, err := d.app.duplicateInputs(ctx, d.projectID)
		if err != nil {
			return memoryDedupIndex{}, fmt.Errorf("load curated records for dedup: %w", err)
		}
		index := newMemoryDedupIndex(in)
		d.index = &index
	}
	return *d.index, nil
}

// apply checks one memory proposal. It reports false when the proposal is an
// exact duplicate or already imported and must not be proposed; a near
// duplicate is returned with its marker set (the marker is not part of the
// payload hash). open is true when a pending or stale proposal of the item is
// already stored: such an item is proposed even when only a trashed record
// carries its id, because a person reopened it (brain promote --reopen) or
// proposed it before the record was removed.
func (d *memoryDedup) apply(ctx context.Context, proposal domain.Proposal, open bool, counts *ProposalDigestCounts) (domain.Proposal, bool, error) {
	index, err := d.load(ctx)
	if err != nil {
		return proposal, false, err
	}
	text := memoryDedupText(proposal)
	if _, exact := index.exactDuplicate(text); exact {
		counts.Duplicates++
		return proposal, false, nil
	}
	if d.identity == nil {
		d.identity = newIdentityResolver(d.app, d.projectID)
	}
	identity, err := d.identity.classify(ctx, proposal.ExternalID)
	if err != nil {
		return proposal, false, err
	}
	switch {
	case identity == identityLiveInProject:
		counts.Duplicates++
		return proposal, false, nil
	case identity == identityLiveElsewhere:
		counts.ImportedElsewhere++
		return proposal, false, nil
	case identity == identityTrashOnly && !open && !d.proposeRemoved:
		counts.RemovedEarlier++
		return proposal, false, nil
	}
	if marked, ok := markNearDuplicate(proposal, index.nearDuplicate(text)); ok {
		counts.NearDuplicates++
		return marked, true, nil
	}
	id, err := d.vectors.nearest(ctx, d.app, d.projectID, proposal.ExternalID, index.current)
	if err != nil {
		return proposal, false, err
	}
	if marked, ok := markNearDuplicate(proposal, id); ok {
		counts.NearDuplicates++
		counts.VectorNearDuplicates++
		return marked, true, nil
	}
	return proposal, true, nil
}

// markNearDuplicate sets the marker. A record id that cannot be stored as a
// marker (hand-edited file) leaves the proposal unmarked rather than failing
// the digest.
func markNearDuplicate(proposal domain.Proposal, recordID string) (domain.Proposal, bool) {
	if recordID == "" {
		return proposal, false
	}
	marked := proposal
	marked.NearDuplicateOf = recordID
	if marked.Validate() != nil {
		return proposal, false
	}
	return marked, true
}

// Cosine dedup signal (spec S3 §4.3, decisions before WP8).
const (
	// VectorNearDuplicateThreshold is the cosine at or above which a memory
	// item's foreign vector marks the proposal as a near duplicate.
	VectorNearDuplicateThreshold = 0.92
	// vectorNearestHits is how many sidecar hits one lookup asks for; the
	// first current record at or above the threshold wins.
	vectorNearestHits = 5
	// VectorSignalMaxLookups and VectorSignalTimeBudget bound the cosine
	// check of one digest run: each lookup scans the project's vectors, so
	// past either budget the signal switches off for the rest of the run.
	VectorSignalMaxLookups = 2000
	VectorSignalTimeBudget = 20 * time.Second
)

// memoryDedupKinds are the record kinds the memory digest compares with.
var memoryDedupKinds = []string{"note", "decision", "attempt", "handoff"}

// MemoryVectorSignal says whether the cosine signal ran in a digest, and why
// not when it did not.
type MemoryVectorSignal struct {
	On     bool   `json:"on"`
	Reason string `json:"reason,omitempty"`
}

// memoryVectorSignal is the cosine signal of one digest run. It uses only
// vectors that already exist: the item's foreign vector from the
// connection's VectorSource (read per page, in batches of
// ports.MaxVectorBatch) and the curated record vectors of the sidecar. No
// text is sent to an embedder. Any failure turns it off for the rest of the
// run; the digest goes on without it.
type memoryVectorSignal struct {
	state       MemoryVectorSignal
	source      ports.VectorSource
	sourceSpace domain.VectorSpace
	active      domain.VectorSpace
	page        map[string][]float32
	// lookups counts sidecar lookups against maxLookups; started and
	// budget bound the wall-clock time measured with now.
	lookups    int
	maxLookups int
	started    time.Time
	budget     time.Duration
	now        func() time.Time
}

// Reasons the signal is off.
const (
	vectorSignalDisabled      = "embeddings are disabled"
	vectorSignalServer        = "server mode has no sidecar"
	vectorSignalNoLookup      = "no vector source lookup"
	vectorSignalActiveUnknown = "the active space is not known without a probe (set embeddings.dim or run brain index --vectors)"
	vectorSignalSourceFailed  = "the vector source could not be opened"
	vectorSignalNoSource      = "the source reads no vectors"
	vectorSignalReadFailed    = "reading vectors from the source failed"
	vectorSignalSidecarFailed = "the sidecar could not be read"
	// VectorSignalBudgetExceeded is the reason once the lookup or time
	// budget of a run is used up.
	VectorSignalBudgetExceeded = "budget exceeded"
)

// startVectorSignal decides once per run whether the signal can run. known,
// when set, is the source space the caller already read for this connection
// (brain unify report), so the source is not asked twice.
func (a *App) startVectorSignal(ctx context.Context, connectionID string, known *SourceSpaceReading) *memoryVectorSignal {
	signal := &memoryVectorSignal{}
	off := func(reason string) *memoryVectorSignal {
		signal.state = MemoryVectorSignal{Reason: reason}
		return signal
	}
	if err := a.vectorsEnabled(); err != nil {
		return off(a.vectorsOffReason(err))
	}
	lookup := a.deps.Vectors.Sources
	if lookup == nil {
		return off(vectorSignalNoLookup)
	}
	active := a.knownVectorSpace(ctx)
	if active.IsZero() {
		return off(vectorSignalActiveUnknown)
	}
	source, ok, err := lookup.VectorSource(ctx, connectionID)
	if err != nil {
		return off(vectorSignalSourceFailed)
	}
	if !ok {
		return off(vectorSignalNoSource)
	}
	var space domain.VectorSpace
	var status string
	var accepted bool
	if known != nil {
		space, status = known.Space, known.Status
		accepted = status == SourceSpaceEqual || status == SourceSpaceNormalised
	} else {
		space, status, accepted = readSourceSpace(ctx, source, active)
	}
	if !accepted {
		return off("the source space is " + status)
	}
	signal.state = MemoryVectorSignal{On: true}
	signal.source, signal.sourceSpace, signal.active = source, space, active
	signal.maxLookups, signal.budget, signal.now = VectorSignalMaxLookups, VectorSignalTimeBudget, time.Now
	signal.started = signal.now()
	return signal
}

// vectorsOffReason names why vectorsEnabled refused.
func (a *App) vectorsOffReason(err error) string {
	switch {
	case errors.Is(err, ErrVectorsDisabled):
		return vectorSignalDisabled
	case a.cfg.Mode == config.ModeServer:
		return vectorSignalServer
	default:
		return "the brain data store is not available"
	}
}

func (s *memoryVectorSignal) off(reason string) {
	s.state = MemoryVectorSignal{Reason: reason}
	s.page = nil
}

// prefetch reads the foreign vectors of one page of memory items.
func (s *memoryVectorSignal) prefetch(ctx context.Context, ids []string) error {
	s.page = map[string][]float32{}
	for start := 0; s.state.On && start < len(ids); start += ports.MaxVectorBatch {
		batch := ids[start:min(start+ports.MaxVectorBatch, len(ids))]
		vectors, err := readForeignVectors(ctx, s.source, s.sourceSpace, batch)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			s.off(vectorSignalReadFailed)
			return nil
		}
		for id, values := range vectors {
			s.page[id] = values
		}
	}
	return nil
}

// nearest returns the first record of current (the records the other checks
// compare with) among the nearest sidecar hits whose cosine with the item's
// foreign vector reaches the threshold; "" when the signal is off, the item
// has no vector or nothing current is close enough. A superseded, rejected,
// invalidated or deleted record whose vector is still in the sidecar is
// never named.
func (s *memoryVectorSignal) nearest(ctx context.Context, a *App, projectID, externalID string, current map[string]bool) (string, error) {
	if s == nil || !s.state.On {
		return "", nil
	}
	vector, ok := s.page[externalID]
	if !ok {
		return "", nil
	}
	if s.overBudget() {
		s.off(VectorSignalBudgetExceeded)
		return "", nil
	}
	s.lookups++
	hits, err := a.deps.Vectors.Store.Nearest(ctx, s.active, vector, vectorNearestHits,
		ports.VectorFilter{ProjectIDs: []string{projectID}, Kinds: memoryDedupKinds})
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if err != nil {
		s.off(vectorSignalSidecarFailed)
		return "", nil
	}
	for _, hit := range hits {
		if hit.Score < VectorNearDuplicateThreshold {
			continue
		}
		if recordID, ok := strings.CutPrefix(hit.DocKey, projectID+"/"); ok && current[recordID] {
			return recordID, nil
		}
	}
	return "", nil
}

// overBudget reports that the lookup or the time budget of the run is used.
func (s *memoryVectorSignal) overBudget() bool {
	if s.maxLookups > 0 && s.lookups >= s.maxLookups {
		return true
	}
	return s.now != nil && s.budget > 0 && s.now().Sub(s.started) >= s.budget
}

// prefetchPage starts the signal on the first page that holds memory items
// of the project and reads their foreign vectors.
func (d *memoryDedup) prefetchPage(ctx context.Context, items []domain.Item) error {
	var ids []string
	for _, item := range items {
		if item.Kind == domain.ItemMemory && !item.Deleted && item.ProjectID == d.projectID && item.Ref.ExternalID != "" {
			ids = append(ids, item.Ref.ExternalID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if d.vectors == nil {
		d.vectors = d.app.startVectorSignal(ctx, d.connection, d.knownSpace)
	}
	if !d.vectors.state.On {
		return nil
	}
	return d.vectors.prefetch(ctx, ids)
}

// signal is the state reported with the digest; nil when no memory item of
// the project was seen.
func (d *memoryDedup) signal() *MemoryVectorSignal {
	if d.vectors == nil {
		return nil
	}
	state := d.vectors.state
	return &state
}
