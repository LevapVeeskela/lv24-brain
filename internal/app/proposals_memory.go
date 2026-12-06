package app

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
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
// memory digest: exact fingerprints and simhash sketches.
type memoryDedupIndex struct {
	exact map[string]string
	near  []memoryNearCandidate
}

type memoryNearCandidate struct {
	id          string
	fingerprint string
	simhash     uint64
}

// newMemoryDedupIndex prepares the current notes, decisions, attempts and
// handoffs, filtered exactly like the write-time duplicate check.
func newMemoryDedupIndex(in reviewInputs) memoryDedupIndex {
	index := memoryDedupIndex{exact: map[string]string{}}
	var candidates []duplicateCandidate
	candidates = append(candidates, noteDuplicateCandidates(in.notes)...)
	candidates = append(candidates, decisionDuplicateCandidates(in.decisions)...)
	candidates = append(candidates, attemptDuplicateCandidates(in.attempts)...)
	candidates = append(candidates, handoffDuplicateCandidates(in.handoffs)...)
	for _, candidate := range candidates {
		if domain.NormalizeDedupText(candidate.text) == "" {
			continue
		}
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
// first memory item.
type memoryDedup struct {
	app       *App
	projectID string
	index     *memoryDedupIndex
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
// exact duplicate and must not be proposed; a near duplicate is returned with
// its marker set (the marker is not part of the payload hash).
func (d *memoryDedup) apply(ctx context.Context, proposal domain.Proposal, counts *ProposalDigestCounts) (domain.Proposal, bool, error) {
	index, err := d.load(ctx)
	if err != nil {
		return proposal, false, err
	}
	text := memoryDedupText(proposal)
	if _, exact := index.exactDuplicate(text); exact {
		counts.Duplicates++
		return proposal, false, nil
	}
	if id := index.nearDuplicate(text); id != "" {
		marked := proposal
		marked.NearDuplicateOf = id
		// A record id that cannot be stored as a marker (hand-edited file)
		// leaves the proposal unmarked rather than failing the digest.
		if marked.Validate() == nil {
			counts.NearDuplicates++
			return marked, true, nil
		}
	}
	return proposal, true, nil
}
