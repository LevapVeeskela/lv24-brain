package app

import (
	"sort"
	"strings"
	"unicode"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Takeaway matching (spec S2 §5, decision and WP3 guidance of 2026-12-06,
// negation parity and contradiction rule of the WP3a review).
//
// Each text (normalised trigger + recommendation) is split into its negation
// flag (does it contain a negation word?) and its token set without negation
// words. Two texts are a near match when the stripped fingerprints are within
// domain.TakeawayReinforceDistance or the stripped token sets have a Jaccard
// similarity of at least takeawayJaccardThreshold. Then:
//
//   - a near match where exactly one side is negated is "negated": the texts
//     say opposite things (a contradiction, whatever the polarities);
//   - a near match where both or neither side is negated is a repeat
//     ("Don't use X" and "Do not use X", "Never X" and "Do not X");
//   - texts under domain.SimhashMinWords words in total, and texts without
//     word separators (CJK and similar scripts), match only on exact
//     normalised equality.
//
// Known false positive: a hyphenated "no-op" normalises to "no op" and reads
// as a negation. Every function here is pure; the use cases supply the
// takeaways.

// takeawayJaccardThreshold is the token-set Jaccard similarity at which two
// takeaway texts are a near match. It is measured against the labelled pairs
// of takeawaydedup_internal_test.go.
const takeawayJaccardThreshold = 0.6

// takeawayRelation is how the matcher sees two takeaway texts.
type takeawayRelation int

const (
	// takeawayUnrelated texts say different things.
	takeawayUnrelated takeawayRelation = iota
	// takeawayRepeat texts say the same thing.
	takeawayRepeat
	// takeawayNegated texts are a near match of which exactly one is
	// negated: one says the opposite of the other.
	takeawayNegated
)

// isTakeawayNegation reports whether a normalised word is a negation. This
// switch is the one list of negation words: not, no, never, nor, neither,
// none, cannot, without, don't (and every other n't contraction), не, нет,
// никогда, без, нельзя. NormalizeDedupText splits "don't", "doesn't",
// "can't", "won't" … into a stem and a lone "t", so the lone "t" stands for
// every contraction and "don" for the stem of the most common one.
func isTakeawayNegation(word string) bool {
	switch word {
	case "not", "no", "never", "nor", "neither", "none", "cannot", "without", "don", "t",
		"не", "нет", "никогда", "без", "нельзя":
		return true
	default:
		return false
	}
}

// takeawayText is the matcher's view of one trigger + recommendation.
type takeawayText struct {
	norm        string
	count       int
	unsegmented bool
	// negated reports a negation word anywhere in the text.
	negated bool
	// words and sketch are taken over the text without negation words.
	words  map[string]struct{}
	sketch uint64
}

func newTakeawayText(trigger, recommendation string) takeawayText {
	norm := domain.TakeawayFingerprintText(trigger, recommendation)
	fields := strings.Fields(norm)
	stripped := make([]string, 0, len(fields))
	negated := false
	for _, word := range fields {
		if isTakeawayNegation(word) {
			negated = true
			continue
		}
		stripped = append(stripped, word)
	}
	rest := strings.Join(stripped, " ")
	return takeawayText{
		norm:        norm,
		count:       len(fields),
		unsegmented: hasUnsegmentedScript(norm),
		negated:     negated,
		words:       dupWordSet(rest),
		sketch:      domain.Simhash64(rest),
	}
}

func takeawayTextOf(t domain.Takeaway) takeawayText {
	return newTakeawayText(t.Trigger, t.Recommendation)
}

// hasUnsegmentedScript reports a rune of a script written without spaces
// between words, where a "word" of NormalizeDedupText is a whole phrase.
func hasUnsegmentedScript(text string) bool {
	return strings.IndexFunc(text, func(r rune) bool {
		return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai,
			unicode.Lao, unicode.Khmer, unicode.Myanmar, unicode.Tibetan)
	}) >= 0
}

// relateTakeawayTexts classifies a pair and returns its similarity score
// (1 for exact equality; otherwise the larger of the stripped Jaccard
// similarity and, within the fingerprint distance, 1 - distance/64).
func relateTakeawayTexts(a, b takeawayText) (takeawayRelation, float64) {
	if a.norm == "" || b.norm == "" {
		return takeawayUnrelated, 0
	}
	if a.norm == b.norm {
		return takeawayRepeat, 1
	}
	if a.unsegmented || b.unsegmented || a.count < domain.SimhashMinWords || b.count < domain.SimhashMinWords {
		return takeawayUnrelated, 0
	}
	score, near := takeawayNearScore(a, b)
	if !near {
		return takeawayUnrelated, 0
	}
	if a.negated != b.negated {
		return takeawayNegated, score
	}
	return takeawayRepeat, score
}

// takeawayNearScore applies the prefilter on the negation-stripped texts:
// fingerprint distance or Jaccard.
func takeawayNearScore(a, b takeawayText) (float64, bool) {
	if len(a.words) == 0 || len(b.words) == 0 {
		return 0, false
	}
	score := jaccard(a.words, b.words)
	near := score >= takeawayJaccardThreshold
	if distance := domain.HammingDistance(a.sketch, b.sketch); distance <= domain.TakeawayReinforceDistance {
		near = true
		score = max(score, 1-float64(distance)/64)
	}
	return score, near
}

// isLiveTakeaway reports a takeaway that still takes part in matching and
// contradiction detection: proposed or accepted.
func isLiveTakeaway(t domain.Takeaway) bool {
	return t.Status == domain.TakeawayProposed || t.Status == domain.TakeawayAccepted
}

// sameTakeawayDedupKey reports two takeaways that may reinforce each other:
// the same project, scope and polarity, and for scope harness the same
// harness.
func sameTakeawayDedupKey(a, b domain.Takeaway) bool {
	if a.ProjectID != b.ProjectID || a.Scope != b.Scope || a.Polarity != b.Polarity {
		return false
	}
	return a.Scope != domain.TakeawayScopeHarness || a.Harness == b.Harness
}

// takeawayRelatable reports two takeaways that a contradiction may join: the
// same project, or one of them global.
func takeawayRelatable(a, b domain.Takeaway) bool {
	return a.ProjectID == b.ProjectID || a.ProjectID == "" || b.ProjectID == ""
}

// isTakeawayContradiction reports a near match of which exactly one side is
// negated, whatever the polarities: a positive and a negative takeaway with
// the same recommendation agree (spec S2 §4: a negative's recommendation is
// what to do instead), so polarity alone never makes a contradiction.
func isTakeawayContradiction(relation takeawayRelation) bool {
	return relation == takeawayNegated
}

// takeawayCandidate is one scored match.
type takeawayCandidate struct {
	takeaway domain.Takeaway
	score    float64
}

// betterTakeawayCandidate orders candidates: higher score, then accepted
// before proposed, then the older takeaway, then the smaller id.
func betterTakeawayCandidate(a, b takeawayCandidate) bool {
	if a.score != b.score {
		return a.score > b.score
	}
	aAccepted, bAccepted := a.takeaway.Status == domain.TakeawayAccepted, b.takeaway.Status == domain.TakeawayAccepted
	if aAccepted != bAccepted {
		return aAccepted
	}
	if !a.takeaway.CreatedAt.Equal(b.takeaway.CreatedAt) {
		return a.takeaway.CreatedAt.Before(b.takeaway.CreatedAt)
	}
	return a.takeaway.ID < b.takeaway.ID
}

// takeawayRepeatMatch is the outcome of findTakeawayRepeat.
type takeawayRepeatMatch struct {
	takeaway domain.Takeaway
	// rejected is set when the match is a rejected takeaway: the submit item
	// is refused with matches_rejected.
	rejected bool
	found    bool
}

// findTakeawayRepeat finds the takeaway that draft repeats among candidates of
// the same dedup key. Retired takeaways are not candidates. A rejected match
// wins over a live one: a person refused that lesson, so it is not created or
// reinforced again. Among live matches the best candidate wins.
func findTakeawayRepeat(draft domain.Takeaway, candidates []domain.Takeaway) takeawayRepeatMatch {
	text := takeawayTextOf(draft)
	var best *takeawayCandidate
	for _, candidate := range candidates {
		if candidate.ID == draft.ID || candidate.Status == domain.TakeawayRetired ||
			!sameTakeawayDedupKey(draft, candidate) {
			continue
		}
		relation, score := relateTakeawayTexts(text, takeawayTextOf(candidate))
		if relation != takeawayRepeat {
			continue
		}
		if candidate.Status == domain.TakeawayRejected {
			return takeawayRepeatMatch{takeaway: candidate, rejected: true, found: true}
		}
		current := takeawayCandidate{takeaway: candidate, score: score}
		if best == nil || betterTakeawayCandidate(current, *best) {
			best = &current
		}
	}
	if best == nil {
		return takeawayRepeatMatch{}
	}
	return takeawayRepeatMatch{takeaway: best.takeaway, found: true}
}

// findTakeawayContradiction returns the live takeaway that draft contradicts
// best, if any.
func findTakeawayContradiction(draft domain.Takeaway, candidates []domain.Takeaway) (domain.Takeaway, bool) {
	text := takeawayTextOf(draft)
	var best *takeawayCandidate
	for _, candidate := range candidates {
		if candidate.ID == draft.ID || !isLiveTakeaway(candidate) || !takeawayRelatable(draft, candidate) {
			continue
		}
		relation, score := relateTakeawayTexts(text, takeawayTextOf(candidate))
		if !isTakeawayContradiction(relation) {
			continue
		}
		current := takeawayCandidate{takeaway: candidate, score: score}
		if best == nil || betterTakeawayCandidate(current, *best) {
			best = &current
		}
	}
	if best == nil {
		return domain.Takeaway{}, false
	}
	return best.takeaway, true
}

// takeawayContradictionPairs returns the pairs of takeaways (status proposed or
// accepted, same project or one of them global) that the matcher sees as
// contradicting each other: near matches of which exactly one side is
// negated, whatever the polarities. Each pair is ordered (older id
// first) and the slice is ordered deterministically.
func takeawayContradictionPairs(takeaways []domain.Takeaway) [][2]domain.Takeaway {
	live := make([]domain.Takeaway, 0, len(takeaways))
	for _, takeaway := range takeaways {
		if isLiveTakeaway(takeaway) {
			live = append(live, takeaway)
		}
	}
	sort.Slice(live, func(i, j int) bool { return olderTakeaway(live[i], live[j]) })
	texts := make([]takeawayText, len(live))
	for i, takeaway := range live {
		texts[i] = takeawayTextOf(takeaway)
	}
	var pairs [][2]domain.Takeaway
	for i := range live {
		for j := i + 1; j < len(live); j++ {
			if live[i].ID == live[j].ID || !takeawayRelatable(live[i], live[j]) {
				continue
			}
			relation, _ := relateTakeawayTexts(texts[i], texts[j])
			if isTakeawayContradiction(relation) {
				pairs = append(pairs, [2]domain.Takeaway{live[i], live[j]})
			}
		}
	}
	return pairs
}

// olderTakeaway orders takeaways by creation time, then id.
func olderTakeaway(a, b domain.Takeaway) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
}
