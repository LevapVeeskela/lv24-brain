package recipes

import (
	"context"
	"strings"
	"unicode"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Cases c and d of preference-pairs (spec S6 §4).

// Link kinds of cases c and d.
const (
	linkSession = "session"
	linkTrigger = "trigger"
)

// Skip reasons of cases c and d.
const (
	SkipNoSession                = "no_session"
	SkipNoSessionCounterpart     = "no_session_counterpart"
	SkipNoSharedTopic            = "no_shared_topic"
	SkipAmbiguousSession         = "ambiguous_session"
	SkipNoFailedApproach         = "no_failed_approach"
	SkipAmbiguousFailedApproach  = "ambiguous_failed_approach"
	SkipNoTriggerCounterpart     = "no_trigger_counterpart"
	SkipAmbiguousTriggerMatching = "ambiguous_trigger"
)

func init() {
	registerPairCase(sameSessionCase{})
	registerPairCase(sameTriggerCase{})
}

// normalizeTrigger folds case and runs of white space, as the snapshot's
// trigger group key does.
func normalizeTrigger(trigger string) string {
	return strings.Join(strings.Fields(strings.ToLower(trigger)), " ")
}

// Similar triggers: both have at least triggerMinWords distinct content
// words (stop words removed) and their word sets overlap with a Jaccard index
// of at least triggerMinJaccard.
const (
	triggerMinWords   = 3
	triggerMinJaccard = 0.6
)

// triggerStopWords are left out of the trigger word sets: English and
// Russian articles, prepositions, conjunctions and question words.
var triggerStopWords = map[string]bool{
	"a": true, "an": true, "the": true, "to": true, "on": true, "in": true, "at": true, "of": true, "for": true,
	"from": true, "with": true, "by": true, "into": true, "onto": true, "and": true, "or": true, "when": true,
	"while": true, "if": true, "is": true, "are": true, "be": true, "it": true, "its": true, "this": true, "that": true,
	"при": true, "когда": true, "на": true, "в": true, "во": true, "с": true, "со": true, "и": true, "или": true,
	"к": true, "ко": true, "по": true, "для": true, "из": true, "о": true, "об": true, "от": true, "до": true,
	"за": true, "если": true, "это": true,
}

// similarTriggers reports whether two triggers ask the same question: equal
// after normalizeTrigger, or similar content-word sets when both are long
// enough.
func similarTriggers(a, b string) bool {
	na, nb := normalizeTrigger(a), normalizeTrigger(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	wa, wb := triggerWords(na), triggerWords(nb)
	if len(wa) < triggerMinWords || len(wb) < triggerMinWords {
		return false
	}
	shared := 0
	for w := range wa {
		if wb[w] {
			shared++
		}
	}
	union := len(wa) + len(wb) - shared
	return float64(shared) >= triggerMinJaccard*float64(union)
}

// triggerWords splits a normalised trigger on white space and punctuation
// into its distinct content words.
func triggerWords(trigger string) map[string]bool {
	words := map[string]bool{}
	for _, w := range strings.FieldsFunc(trigger, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if !triggerStopWords[w] {
			words[w] = true
		}
	}
	return words
}

// ---------------------------------------------------------------- case c

// sameSessionCase pairs a rejected decision or takeaway (rejected) with the
// accepted record of the same kind written in the same session (chosen).
type sameSessionCase struct{}

func (sameSessionCase) Name() string { return "c" }
func (sameSessionCase) Version() int { return 1 }
func (sameSessionCase) Info() string {
	return "a rejected decision or a rejected takeaway is rejected; the chosen side is the accepted record of the same kind from the same session that answers the same question. " +
		"Same session means the same project and the same harness session id (the session field of a decision, the first producer's session of a takeaway). " +
		"Same question means, for decisions, the same topic key (compared without case) and, for takeaways, the same trigger (compared without case and with white space folded) or similar triggers: " +
		"both of at least 3 distinct content words (split on white space and punctuation, case folded, English and Russian stop words removed) whose word sets overlap with a Jaccard index of 0.6 or more; shorter triggers need equality; " +
		"a side without a topic key, or no counterpart sharing it, is skipped (no_shared_topic), and several are ambiguous (ambiguous_session). " +
		"Decisions answer as \"Decision: <title>\" plus consequences under the chosen decision's context; takeaways answer \"Do: <recommendation>\" under the chosen trigger. " +
		"Rejected connector proposals are not in the snapshot and are not used; retired takeaways (once accepted) are not used. " +
		"Skipped also: no_session, no_session_counterpart, no_context."
}

func (sameSessionCase) Build(ctx context.Context, snap *dataset.Snapshot, out *pairEmitter) error {
	decisions, takeaways := sessionIndex(snap)
	for _, d := range snap.Decisions {
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.Status != domain.DecisionRejected {
			continue
		}
		chosen, reason := sessionDecision(d, decisions)
		if reason != "" {
			snap.Skip(reason)
			continue
		}
		if err := out.Emit(pair{
			Prompt: pairDecisionPrompt(chosen), Chosen: decisionAnswer(chosen), Rejected: decisionAnswer(d),
			ChosenRef: dataset.RefDecision(chosen), RejectedRef: dataset.RefDecision(d), Link: linkSession,
		}); err != nil {
			return err
		}
	}
	for _, t := range snap.Takeaways {
		if err := ctx.Err(); err != nil {
			return err
		}
		if t.Status != domain.TakeawayRejected {
			continue
		}
		chosen, reason := sessionTakeaway(t, takeaways)
		if reason != "" {
			snap.Skip(reason)
			continue
		}
		if err := out.Emit(pair{
			Prompt: pairTakeawayPrompt(chosen), Chosen: doAnswer(chosen.Recommendation), Rejected: doAnswer(t.Recommendation),
			ChosenRef: dataset.RefTakeaway(chosen), RejectedRef: dataset.RefTakeaway(t), Link: linkSession,
		}); err != nil {
			return err
		}
	}
	return nil
}

// sessionIndex maps project + session id to the usable accepted decisions
// and takeaways written in that session, in snapshot order.
func sessionIndex(snap *dataset.Snapshot) (map[string][]domain.Decision, map[string][]domain.Takeaway) {
	decisions := map[string][]domain.Decision{}
	for _, d := range snap.Decisions {
		if key := sessionGroupKey(d.ProjectID, d.Session); key != "" && usableDecision(snap, d) {
			decisions[key] = append(decisions[key], d)
		}
	}
	takeaways := map[string][]domain.Takeaway{}
	for _, t := range snap.Takeaways {
		if key := sessionGroupKey(t.ProjectID, t.Session); key != "" && usableTakeaway(snap, t) {
			takeaways[key] = append(takeaways[key], t)
		}
	}
	return decisions, takeaways
}

// usableTakeaway reports whether a takeaway may be the chosen side: accepted
// and a primary source of the snapshot.
func usableTakeaway(snap *dataset.Snapshot, t domain.Takeaway) bool {
	return t.Status == domain.TakeawayAccepted && !snap.PairOnly(dataset.RefTakeaway(t))
}

func sessionDecision(rejected domain.Decision, index map[string][]domain.Decision) (domain.Decision, string) {
	key := sessionGroupKey(rejected.ProjectID, rejected.Session)
	if key == "" {
		return domain.Decision{}, SkipNoSession
	}
	pool := index[key]
	if len(pool) == 0 {
		return domain.Decision{}, SkipNoSessionCounterpart
	}
	topic := normalizeTopic(rejected.TopicKey)
	var candidates []domain.Decision
	for _, d := range pool {
		if topic != "" && normalizeTopic(d.TopicKey) == topic {
			candidates = append(candidates, d)
		}
	}
	switch {
	case len(candidates) == 0:
		return domain.Decision{}, SkipNoSharedTopic
	case len(candidates) > 1:
		return domain.Decision{}, SkipAmbiguousSession
	case strings.TrimSpace(candidates[0].Context) == "":
		return domain.Decision{}, SkipNoContext
	default:
		return candidates[0], ""
	}
}

func sessionTakeaway(rejected domain.Takeaway, index map[string][]domain.Takeaway) (domain.Takeaway, string) {
	key := sessionGroupKey(rejected.ProjectID, rejected.Session)
	if key == "" {
		return domain.Takeaway{}, SkipNoSession
	}
	pool := index[key]
	if len(pool) == 0 {
		return domain.Takeaway{}, SkipNoSessionCounterpart
	}
	var candidates []domain.Takeaway
	for _, t := range pool {
		if similarTriggers(rejected.Trigger, t.Trigger) {
			candidates = append(candidates, t)
		}
	}
	switch {
	case len(candidates) == 0:
		return domain.Takeaway{}, SkipNoSharedTopic
	case len(candidates) > 1:
		return domain.Takeaway{}, SkipAmbiguousSession
	case strings.TrimSpace(candidates[0].Recommendation) == "" || strings.TrimSpace(rejected.Recommendation) == "":
		return domain.Takeaway{}, SkipNoContext
	default:
		return candidates[0], ""
	}
}

// ---------------------------------------------------------------- case d

// sameTriggerCase pairs the failed approach of an accepted negative takeaway
// (rejected) with the accepted positive takeaway of the same trigger
// (chosen).
type sameTriggerCase struct{}

func (sameTriggerCase) Name() string { return "d" }
func (sameTriggerCase) Version() int { return 1 }
func (sameTriggerCase) Info() string {
	return "an accepted negative takeaway and the accepted positive takeaway with the same trigger (same project; triggers compared after folding case and white space) are set against each other. " +
		"A negative's recommendation says what to do instead (spec S2 §4), so it agrees with the positive and cannot be the rejected answer; " +
		"the rejected side is the failed approach the negative records: the one attempt of the snapshot it lists as evidence. " +
		"Both answers are \"Do: <text>\" under the positive's trigger: the positive recommendation against the attempt's hypothesis (its title when the hypothesis is empty). " +
		"Skipped: no_failed_approach (no attempt evidence in the snapshot), ambiguous_failed_approach (several), " +
		"no_trigger_counterpart, ambiguous_trigger (several positives), no_approach (an attempt without hypothesis and title)."
}

func (sameTriggerCase) Build(ctx context.Context, snap *dataset.Snapshot, out *pairEmitter) error {
	positives := map[string][]domain.Takeaway{}
	for _, t := range snap.Takeaways {
		if t.Polarity != domain.TakeawayPositive || !usableTakeaway(snap, t) {
			continue
		}
		if trigger := normalizeTrigger(t.Trigger); trigger != "" && strings.TrimSpace(t.Recommendation) != "" {
			positives[t.ProjectID+"\x00"+trigger] = append(positives[t.ProjectID+"\x00"+trigger], t)
		}
	}
	for _, neg := range snap.Takeaways {
		if err := ctx.Err(); err != nil {
			return err
		}
		if neg.Polarity != domain.TakeawayNegative || !usableTakeaway(snap, neg) {
			continue
		}
		p, reason := triggerPair(snap, neg, positives)
		if reason != "" {
			snap.Skip(reason)
			continue
		}
		if err := out.Emit(p); err != nil {
			return err
		}
	}
	return nil
}

func triggerPair(snap *dataset.Snapshot, neg domain.Takeaway, positives map[string][]domain.Takeaway) (pair, string) {
	failed, reason := failedApproach(snap, neg)
	if reason != "" {
		return pair{}, reason
	}
	var matches []domain.Takeaway
	if trigger := normalizeTrigger(neg.Trigger); trigger != "" {
		matches = positives[neg.ProjectID+"\x00"+trigger]
	}
	switch len(matches) {
	case 0:
		return pair{}, SkipNoTriggerCounterpart
	case 1:
	default:
		return pair{}, SkipAmbiguousTriggerMatching
	}
	pos := matches[0]
	return pair{
		Prompt: pairTakeawayPrompt(pos), Chosen: doAnswer(pos.Recommendation), Rejected: doAnswer(failedApproachText(failed)),
		ChosenRef: dataset.RefTakeaway(pos), RejectedRef: dataset.RefAttempt(failed), Link: linkTrigger,
	}, ""
}

// failedApproach returns the one attempt of the snapshot a negative takeaway
// lists as evidence.
func failedApproach(snap *dataset.Snapshot, neg domain.Takeaway) (domain.Attempt, string) {
	var found []domain.Attempt
	seen := map[string]bool{}
	for _, ev := range neg.Evidence {
		id := strings.TrimSpace(ev.ID)
		if ev.Kind != domain.TakeawayEvidenceAttempt || seen[id] {
			continue
		}
		seen[id] = true
		if a, ok := snap.Attempt(neg.ProjectID, id); ok {
			found = append(found, a)
		}
	}
	switch {
	case len(found) == 0:
		return domain.Attempt{}, SkipNoFailedApproach
	case len(found) > 1:
		return domain.Attempt{}, SkipAmbiguousFailedApproach
	case strings.TrimSpace(failedApproachText(found[0])) == "":
		return domain.Attempt{}, SkipNoApproach
	default:
		return found[0], ""
	}
}

// failedApproachText is what an attempt tried: its hypothesis, or its title
// when the hypothesis is empty.
func failedApproachText(a domain.Attempt) string {
	if h := strings.TrimSpace(a.Hypothesis); h != "" {
		return h
	}
	return a.Title
}
