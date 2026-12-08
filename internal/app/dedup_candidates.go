package app

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// writeCandidateIndex caches, per record kind in one project, the live exact
// duplicate fingerprints, candidate-relation sketches, and recent writes for
// retry detection. A bulk promotion run keeps one index for the run and
// updates it after each write, so N writes list each kind at most once instead
// of O(N) times while returning the exact same candidates, duplicates, and ids
// as the per-record path.
type writeCandidateIndex struct {
	projectID string
	notes     *candidateIndex
	decisions *candidateIndex
	attempts  *candidateIndex
	handoffs  *candidateIndex
}

func newWriteCandidateIndex(projectID string) *writeCandidateIndex {
	return &writeCandidateIndex{projectID: projectID}
}

func (x *writeCandidateIndex) resetIfProjectChanged(projectID string) {
	if x.projectID != projectID {
		*x = *newWriteCandidateIndex(projectID)
	}
}

func (x *writeCandidateIndex) loadNotes(ctx context.Context, a *App, projectID string) (*candidateIndex, error) {
	if x != nil {
		x.resetIfProjectChanged(projectID)
		if x.notes != nil {
			return x.notes, nil
		}
	}
	notes, err := a.listNotes(ctx, projectID)
	if err != nil {
		return nil, err
	}
	idx := newCandidateIndex(len(notes))
	for _, note := range notes {
		idx.indexNote(a, note, false)
	}
	if x != nil {
		x.notes = idx
	}
	return idx, nil
}

func (x *writeCandidateIndex) rememberNote(projectID string, note domain.Note, a *App) {
	if x == nil {
		return
	}
	x.resetIfProjectChanged(projectID)
	if x.notes == nil {
		return
	}
	x.notes.indexNote(a, note, true)
}

func (x *writeCandidateIndex) loadDecisions(ctx context.Context, a *App, projectID string) (*candidateIndex, error) {
	if x != nil {
		x.resetIfProjectChanged(projectID)
		if x.decisions != nil {
			return x.decisions, nil
		}
	}
	decisions, err := a.listDecisions(ctx, projectID)
	if err != nil {
		return nil, err
	}
	idx := newCandidateIndex(len(decisions))
	for _, decision := range decisions {
		idx.indexDecision(a, decision, false)
	}
	if x != nil {
		x.decisions = idx
	}
	return idx, nil
}

func (x *writeCandidateIndex) rememberDecision(projectID string, decision domain.Decision, a *App) {
	if x == nil {
		return
	}
	x.resetIfProjectChanged(projectID)
	if x.decisions == nil {
		return
	}
	x.decisions.indexDecision(a, decision, true)
}

func (x *writeCandidateIndex) loadAttempts(ctx context.Context, a *App, projectID string) (*candidateIndex, error) {
	if x != nil {
		x.resetIfProjectChanged(projectID)
		if x.attempts != nil {
			return x.attempts, nil
		}
	}
	attempts, err := a.listAttempts(ctx, projectID)
	if err != nil {
		return nil, err
	}
	idx := newCandidateIndex(len(attempts))
	for _, attempt := range attempts {
		idx.indexAttempt(a, attempt, false)
	}
	if x != nil {
		x.attempts = idx
	}
	return idx, nil
}

func (x *writeCandidateIndex) rememberAttempt(projectID string, attempt domain.Attempt, a *App) {
	if x == nil {
		return
	}
	x.resetIfProjectChanged(projectID)
	if x.attempts == nil {
		return
	}
	x.attempts.indexAttempt(a, attempt, true)
}

func (x *writeCandidateIndex) loadHandoffs(ctx context.Context, a *App, projectID string) (*candidateIndex, error) {
	if x != nil {
		x.resetIfProjectChanged(projectID)
		if x.handoffs != nil {
			return x.handoffs, nil
		}
	}
	handoffs, err := a.listHandoffs(ctx, projectID)
	if err != nil {
		return nil, err
	}
	idx := newCandidateIndex(len(handoffs))
	for _, handoff := range handoffs {
		idx.indexHandoff(a, handoff, false)
	}
	if x != nil {
		x.handoffs = idx
	}
	return idx, nil
}

func (x *writeCandidateIndex) rememberHandoff(projectID string, handoff domain.Handoff, a *App) {
	if x == nil {
		return
	}
	x.resetIfProjectChanged(projectID)
	if x.handoffs == nil {
		return
	}
	x.handoffs.indexHandoff(a, handoff, true)
}

type exactCandidate struct {
	id        string
	createdAt time.Time
}

type retryRecord struct {
	id        string
	createdAt time.Time
	source    *domain.SourceRef
	value     any
}

// candidateIndex indexes live records of one kind in a project for write-time
// candidate relation matching, retry detection, and exact-duplicate refusal.
type candidateIndex struct {
	dups          []dupRecord
	byFingerprint map[string][]int
	byTitle       map[string][]int
	byShingle     map[string][]int
	bySimhash     map[uint64][]int
	seenGen       []int
	gen           int
	exactByHash   map[string]exactCandidate
	retryByKey    map[string][]retryRecord
}

func newCandidateIndex(capHint int) *candidateIndex {
	return &candidateIndex{
		dups:          make([]dupRecord, 0, capHint),
		byFingerprint: make(map[string][]int, capHint),
		byTitle:       make(map[string][]int, capHint),
		byShingle:     make(map[string][]int),
		bySimhash:     make(map[uint64][]int),
		seenGen:       make([]int, 0, capHint),
		exactByHash:   make(map[string]exactCandidate, capHint),
		retryByKey:    make(map[string][]retryRecord),
	}
}

func (idx *candidateIndex) indexNote(a *App, note domain.Note, written bool) {
	if a.isRetry(note.CreatedAt) {
		idx.addRetry(noteRetryKey(note.Title, note.Body), retryRecord{
			id: note.ID, createdAt: note.CreatedAt, source: note.Source, value: note,
		}, written)
	}
	if !note.Validity.IsCurrent() {
		return
	}
	idx.addExact(note.ID, note.CreatedAt, recordDedupText(note.Title, note.Body))
	if dup, ok := relationDupRecord(Record{Note: &note}); ok {
		idx.addDup(dup)
	}
}

func (idx *candidateIndex) indexDecision(a *App, decision domain.Decision, written bool) {
	if a.isRetry(decision.CreatedAt) {
		idx.addRetry(decisionRetryKey(decision.Title, decision.Context), retryRecord{
			id: decision.ID, createdAt: decision.CreatedAt, source: decision.Source, value: decision,
		}, written)
	}
	if decision.Status == domain.DecisionRejected || decision.Status == domain.DecisionSuperseded || !decision.Validity.IsCurrent() {
		return
	}
	idx.addExact(decision.ID, decision.CreatedAt, decisionDedupText(decision))
	if dup, ok := relationDupRecord(Record{Decision: &decision}); ok {
		idx.addDup(dup)
	}
}

func (idx *candidateIndex) indexAttempt(a *App, attempt domain.Attempt, written bool) {
	if a.isRetry(attempt.CreatedAt) {
		idx.addRetry(attemptRetryKey(attempt.Title, attempt.Hypothesis, attempt.Result, attempt.Reason), retryRecord{
			id: attempt.ID, createdAt: attempt.CreatedAt, source: attempt.Source, value: attempt,
		}, written)
	}
	if !attempt.Validity.IsCurrent() {
		return
	}
	idx.addExact(attempt.ID, attempt.CreatedAt, attemptDedupText(attempt))
	if dup, ok := relationDupRecord(Record{Attempt: &attempt}); ok {
		idx.addDup(dup)
	}
}

func (idx *candidateIndex) indexHandoff(a *App, handoff domain.Handoff, written bool) {
	if a.isRetry(handoff.CreatedAt) {
		idx.addRetry(handoffRetryKey(handoff.Summary, handoff.NextAction), retryRecord{
			id: handoff.ID, createdAt: handoff.CreatedAt, value: handoff,
		}, written)
	}
	if !handoff.Validity.IsCurrent() {
		return
	}
	idx.addExact(handoff.ID, handoff.CreatedAt, handoffDedupText(handoff))
	if dup, ok := relationDupRecord(Record{Handoff: &handoff}); ok {
		idx.addDup(dup)
	}
}

func noteRetryKey(title, body string) string {
	return title + "\x00" + body
}

func decisionRetryKey(title, contextText string) string {
	return title + "\x00" + contextText
}

func attemptRetryKey(title, hypothesis, result, reason string) string {
	return title + "\x00" + hypothesis + "\x00" + result + "\x00" + reason
}

func handoffRetryKey(summary, nextAction string) string {
	return summary + "\x00" + nextAction
}

func (idx *candidateIndex) addRetry(key string, entry retryRecord, written bool) {
	if !written {
		idx.retryByKey[key] = append(idx.retryByKey[key], entry)
		return
	}
	// Newly written records may tie on CreatedAt with existing records when a
	// test clock is frozen; keep the same CreatedAt DESC, ID ASC listing order.
	list := idx.retryByKey[key]
	pos := len(list)
	for i, existing := range list {
		if entry.createdAt.After(existing.createdAt) || (entry.createdAt.Equal(existing.createdAt) && entry.id < existing.id) {
			pos = i
			break
		}
	}
	list = append(list, retryRecord{})
	copy(list[pos+1:], list[pos:])
	list[pos] = entry
	idx.retryByKey[key] = list
}

func (idx *candidateIndex) findRetry(a *App, key string, source *domain.SourceRef, checkSource bool) (any, bool) {
	if idx == nil {
		return nil, false
	}
	for _, entry := range idx.retryByKey[key] {
		if checkSource && !sameRecordSource(entry.source, source) {
			continue
		}
		if a.isRetry(entry.createdAt) {
			return entry.value, true
		}
	}
	return nil, false
}

func (idx *candidateIndex) addExact(id string, createdAt time.Time, text string) {
	hash := domain.BodyFingerprint(text)
	if cur, exists := idx.exactByHash[hash]; exists {
		if !createdAt.After(cur.createdAt) && (!createdAt.Equal(cur.createdAt) || id >= cur.id) {
			return
		}
	}
	idx.exactByHash[hash] = exactCandidate{id: id, createdAt: createdAt}
}

func (idx *candidateIndex) findExact(text string) (string, bool) {
	if idx == nil {
		return "", false
	}
	c, ok := idx.exactByHash[domain.BodyFingerprint(text)]
	return c.id, ok
}

func (idx *candidateIndex) addDup(rec dupRecord) {
	if rec.text == "" {
		return
	}
	pos := len(idx.dups)
	idx.dups = append(idx.dups, rec)
	idx.seenGen = append(idx.seenGen, 0)
	idx.byFingerprint[rec.fingerprint] = append(idx.byFingerprint[rec.fingerprint], pos)
	if rec.title != "" {
		idx.byTitle[rec.title] = append(idx.byTitle[rec.title], pos)
	}
	if len(rec.shingles) >= duplicateMinShingles {
		for shingle := range rec.shingles {
			idx.byShingle[shingle] = append(idx.byShingle[shingle], pos)
		}
	}
	if rec.words >= domain.SimhashMinWords {
		for band := 0; band < simhashBands; band++ {
			key := simhashBandKey(band, rec.simhash)
			idx.bySimhash[key] = append(idx.bySimhash[key], pos)
		}
	}
}

func simhashBandKey(band int, simhash uint64) uint64 {
	const width = 64 / simhashBands
	const mask = uint64(1)<<uint(width) - 1
	return ((simhash >> uint(band*width)) & mask) | (uint64(band) << uint(64-width))
}

// candidateRelations proposes pending relates_to links for record against the
// indexed live records of the same kind, skipping targets already in existing.
func (idx *candidateIndex) candidateRelations(record Record, existing domain.RelationList) domain.RelationList {
	if idx == nil {
		return nil
	}
	current, found := relationDupRecord(record)
	if !found || current.text == "" {
		return nil
	}
	matches := idx.matchBuckets(current)
	if len(matches) == 0 {
		return nil
	}
	var candidates []relationCandidate
	for _, pos := range matches {
		score, ok := relationSimilarity(current, idx.dups[pos])
		if !ok {
			continue
		}
		candidates = append(candidates, relationCandidate{
			id:     idx.dups[pos].id,
			score:  roundRelationScore(score),
			reason: relationCandidateReason(score),
		})
	}
	if len(candidates) == 0 {
		return nil
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		return candidates[i].id < candidates[j].id
	})
	if len(candidates) > relationCandidateLimit {
		candidates = candidates[:relationCandidateLimit]
	}
	var out domain.RelationList
	for _, candidate := range candidates {
		if len(existing.ForTarget(candidate.id)) > 0 {
			continue
		}
		out = append(out, domain.Relation{
			Target:     candidate.id,
			Relation:   domain.RelationRelatesTo,
			Reason:     candidate.reason,
			Confidence: candidate.score,
			Status:     domain.RelationPending,
		})
	}
	return out
}

// matchBuckets collects the deduplicated indices of every record in idx that
// shares a fingerprint, normalized title, simhash band, or prefix-filtered
// shingle with current. Every pair with relationSimilarity >= threshold falls
// into at least one of these buckets.
func (idx *candidateIndex) matchBuckets(current dupRecord) []int {
	idx.gen++
	gen := idx.gen
	var out []int
	add := func(list []int) {
		for _, pos := range list {
			if idx.seenGen[pos] == gen {
				continue
			}
			idx.seenGen[pos] = gen
			out = append(out, pos)
		}
	}
	add(idx.byFingerprint[current.fingerprint])
	if current.title != "" {
		add(idx.byTitle[current.title])
	}
	if len(current.shingles) >= duplicateMinShingles {
		for _, shingle := range relationPrefixShingles(current.shingles, idx.byShingle) {
			add(idx.byShingle[shingle])
		}
	}
	if current.words >= domain.SimhashMinWords {
		for band := 0; band < simhashBands; band++ {
			add(idx.bySimhash[simhashBandKey(band, current.simhash)])
		}
	}
	return out
}

func relationPrefixShingles(shingles map[string]struct{}, byShingle map[string][]int) []string {
	ordered := make([]string, 0, len(shingles))
	for shingle := range shingles {
		ordered = append(ordered, shingle)
	}
	sort.Slice(ordered, func(i, j int) bool {
		li, lj := len(byShingle[ordered[i]]), len(byShingle[ordered[j]])
		if li != lj {
			return li < lj
		}
		return ordered[i] < ordered[j]
	})
	need := int(math.Floor(relationCandidateThreshold * float64(len(ordered))))
	prefixLen := len(ordered) - need + 1
	if prefixLen > len(ordered) {
		prefixLen = len(ordered)
	}
	if prefixLen < 1 {
		prefixLen = 1
	}
	return ordered[:prefixLen]
}

// refuseDuplicateFromIndex checks the exact-duplicate index and returns
// domain.DuplicateError matching refuseDuplicate.
func refuseDuplicateFromIndex(allowDuplicate bool, validity domain.Validity, kind, projectID string, idx *candidateIndex, text string) error {
	if allowDuplicate || validity.Supersedes != "" || validity.SupersededBy != "" {
		return nil
	}
	if existingID, ok := idx.findExact(text); ok {
		return &domain.DuplicateError{Kind: kind, ID: existingID, ProjectID: projectID}
	}
	return nil
}
