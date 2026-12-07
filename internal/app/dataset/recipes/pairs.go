package recipes

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// preference-pairs (spec S6 §4): a prompt with a chosen and a rejected
// answer. The pairs come from cases; this file holds the recipe, the case
// hook and cases a and b. A later file adds a case with
//
//	func init() { registerPairCase(myCase{}) }
//
// and bumps preferencePairsVersion by hand (one line here).

const (
	preferencePairsName = "preference-pairs"
	// preferencePairsVersion is bumped by hand whenever a case is added or a
	// case's pairs change. The case versions are listed in Info. Version 2:
	// cases c and d, and a rejected text that is also text of the chosen
	// record no longer counts as a leak (a pair of cases a and b that used to
	// be skipped as rejected_text_overlap can now emit).
	preferencePairsVersion = 2

	pairDecisionInstruction = "Decide how to handle this situation in the project."
	pairTakeawayInstruction = "Recommend how to handle this situation in the project."
	labelSituation          = "Situation:"
	labelDo                 = "Do:"

	// leakMinRunes mirrors the core's rejected-text check: texts shorter than
	// this are not looked for. The recipe skips a pair the core would refuse.
	leakMinRunes = 12
)

// Meta keys of preference-pairs. The dpo line has no meta field, so these
// stay in memory (and in a future meta-carrying format) only.
const (
	metaPairCase = "pair_case"
	metaPairLink = "pair_link"
)

// Link kinds of a pair.
const (
	linkSupersede = "supersede"
	linkRelation  = "relation"
	linkEvidence  = "evidence"
	linkTopic     = "topic"
)

// Skip reasons of preference-pairs.
const (
	SkipNoReplacement          = "no_replacement"
	SkipReplacementNotAccepted = "replacement_not_accepted"
	SkipAmbiguousReplacement   = "ambiguous_replacement"
	SkipNoCounterpart          = "no_counterpart"
	SkipAmbiguousLink          = "ambiguous_link"
	SkipAmbiguousTopic         = "ambiguous_topic"
	SkipNoApproach             = "no_approach"
	SkipRejectedTextOverlap    = "rejected_text_overlap"
	SkipSameText               = "same_text"
	SkipDuplicatePair          = "duplicate_pair"
)

// answeringRelations are the relation kinds that say a decision answers what
// an attempt tried: it replaced it (supersedes), stands against it
// (contradicts, conflicts_with) or the attempt is evidence for it
// (evidences). relates_to is left out on purpose: it is the untyped link
// candidate detection writes for any two similar records, so it says nothing
// about which record answers the other. The other kinds (compatible, scoped,
// depends_on, implements, blocks, not_conflict) describe coexistence or
// order, not an answer. Either direction counts.
var answeringRelations = []domain.RelationKind{domain.RelationSupersedes, domain.RelationContradicts,
	domain.RelationConflictsWith, domain.RelationEvidences}

// pairCase builds one kind of preference pair. Name is a short lowercase
// identifier ("a", "b") written to meta.pair_case and the example variant;
// Version starts at one and grows when the case's pairs change.
type pairCase interface {
	Name() string
	Version() int
	Info() string
	Build(ctx context.Context, snap *dataset.Snapshot, out *pairEmitter) error
}

var (
	pairCaseNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,15}$`)
	pairCases           []pairCase
	// pairMu guards pairCases. It is not mu: Registry holds mu while the
	// core calls Info, which reads the cases.
	pairMu sync.Mutex
)

// registerPairCase adds a case of preference-pairs. It is called from init
// functions only; a malformed or repeated name panics at registration.
func registerPairCase(c pairCase) {
	pairMu.Lock()
	defer pairMu.Unlock()
	name := c.Name()
	if !pairCaseNamePattern.MatchString(name) || c.Version() < 1 {
		panic(fmt.Sprintf("dataset recipes: malformed preference-pairs case %q", name))
	}
	for _, other := range pairCases {
		if other.Name() == name {
			panic(fmt.Sprintf("dataset recipes: preference-pairs case %q registered twice", name))
		}
	}
	pairCases = append(pairCases, c)
}

// sortedPairCases returns the cases sorted by name.
func sortedPairCases() []pairCase {
	pairMu.Lock()
	defer pairMu.Unlock()
	out := append([]pairCase(nil), pairCases...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

type preferencePairs struct{}

func init() {
	register(preferencePairs{})
	registerPairCase(supersededDecisionCase{})
	registerPairCase(failedAttemptCase{})
}

func (preferencePairs) Name() string               { return preferencePairsName }
func (preferencePairs) Shape() domain.DatasetShape { return domain.DatasetShapePreference }
func (preferencePairs) Version() int               { return preferencePairsVersion }

func (preferencePairs) Info() dataset.RecipeInfo {
	limits := []string{
		"The rejected side is never shown elsewhere: a pair whose prompt or chosen answer repeats a rejected text of 12 or more characters is skipped (rejected_text_overlap).",
		"Both answers of a pair use the same form, so the prefix does not reveal the side.",
		"Skipped and counted per case: see the case lines; also same_text and duplicate_pair. Pairs whose answers become equal after scrubbing are rejected by the build (same_text_scrubbed).",
		"The dpo format writes prompt, chosen and rejected only: the case and link of a pair are not in the data files.",
	}
	for _, c := range sortedPairCases() {
		limits = append(limits, fmt.Sprintf("Case %s (case version %d): %s", c.Name(), c.Version(), c.Info()))
	}
	limits = append(limits, fmt.Sprintf("Recipe version %d.", preferencePairsVersion))
	return dataset.RecipeInfo{
		Summary: "A prompt with a chosen and a rejected answer, built from records the brain judged against each other.",
		Labels: []string{
			"prompt: the situation, taken from the chosen record only",
			"chosen: the accepted decision or positive takeaway",
			"rejected: the superseded decision or the failed attempt, in the same answer form",
		},
		Limits: limits,
	}
}

func (preferencePairs) Build(ctx context.Context, snap *dataset.Snapshot, emit dataset.Emit) error {
	out := &pairEmitter{snap: snap, emit: emit, seen: map[string]bool{}}
	for _, c := range sortedPairCases() {
		out.caseName = c.Name()
		if err := c.Build(ctx, snap, out); err != nil {
			return err
		}
	}
	return nil
}

// pair is one candidate preference pair.
type pair struct {
	Prompt, Chosen, Rejected string
	ChosenRef, RejectedRef   domain.DatasetSourceRef
	Link                     string
}

// pairEmitter turns pairs into examples. It skips (and counts) a pair whose
// rejected text leaks into the prompt or the chosen answer, a pair whose two
// answers are equal and a pair emitted twice.
type pairEmitter struct {
	snap     *dataset.Snapshot
	emit     dataset.Emit
	caseName string
	seen     map[string]bool
}

func (p *pairEmitter) Emit(pr pair) error {
	if strings.TrimSpace(normalizeNewlines(pr.Chosen)) == strings.TrimSpace(normalizeNewlines(pr.Rejected)) {
		p.snap.Skip(SkipSameText)
		return nil
	}
	meta := map[string]string{metaPairCase: p.caseName, metaPairLink: pr.Link, metaProject: pr.ChosenRef.ProjectID}
	if leaks(recordTexts(p.snap, pr.RejectedRef), recordTexts(p.snap, pr.ChosenRef), pr.Prompt, pr.Chosen, meta[metaProject]) {
		p.snap.Skip(SkipRejectedTextOverlap)
		return nil
	}
	rejectedRef := pr.RejectedRef
	rejectedRef.Role = domain.DatasetSourceRejected
	chosenRef := pr.ChosenRef
	chosenRef.Role = domain.DatasetSourcePrimary
	key := p.caseName + "\x00" + chosenRef.Key() + "\x00" + rejectedRef.Key()
	if p.seen[key] {
		p.snap.Skip(SkipDuplicatePair)
		return nil
	}
	p.seen[key] = true
	return p.emit(domain.DatasetExample{
		Sources:  []domain.DatasetSourceRef{chosenRef, rejectedRef},
		Variant:  "case-" + p.caseName,
		Prompt:   pr.Prompt,
		Chosen:   pr.Chosen,
		Rejected: pr.Rejected,
		Meta:     meta,
	})
}

// leaks reports whether a rejected text of leakMinRunes or more runes
// appears in one of the visible fields. A rejected text contained in a
// primary text is not a leak: the primary record may appear anywhere, the
// same exemption the core applies.
func leaks(texts, primary []string, visible ...string) bool {
	for i := range visible {
		visible[i] = normalizeNewlines(visible[i])
	}
	for i := range primary {
		primary[i] = normalizeNewlines(primary[i])
	}
	for _, text := range texts {
		text = strings.TrimSpace(normalizeNewlines(text))
		if utf8.RuneCountInString(text) < leakMinRunes || containedInAny(text, primary) {
			continue
		}
		for _, field := range visible {
			if strings.Contains(field, text) {
				return true
			}
		}
	}
	return false
}

func containedInAny(text string, texts []string) bool {
	for _, t := range texts {
		if strings.Contains(t, text) {
			return true
		}
	}
	return false
}

// recordTexts returns the free texts of a record, the same fields the core
// checks for a rejected source.
func recordTexts(snap *dataset.Snapshot, ref domain.DatasetSourceRef) []string {
	switch ref.Kind {
	case domain.DatasetKindNote:
		if n, ok := snap.Note(ref.ProjectID, ref.ID); ok {
			return []string{n.Title, n.Body}
		}
	case domain.DatasetKindDecision:
		if d, ok := snap.Decision(ref.ProjectID, ref.ID); ok {
			return append(append([]string{d.Title, d.Context}, d.Alternatives...), d.Consequences...)
		}
	case domain.DatasetKindAttempt:
		if a, ok := snap.Attempt(ref.ProjectID, ref.ID); ok {
			return []string{a.Title, a.Hypothesis, a.Result, a.Reason}
		}
	case domain.DatasetKindHandoff:
		if h, ok := snap.Handoff(ref.ProjectID, ref.ID); ok {
			return []string{h.Summary, h.NextAction}
		}
	case domain.DatasetKindTakeaway:
		if t, ok := snap.Takeaway(ref.ProjectID, ref.ID); ok {
			return []string{t.Trigger, t.Recommendation, t.Body}
		}
	case domain.DatasetKindSession:
		if s, ok := snap.Session(ref.ProjectID, ref.ID); ok {
			return []string{s.Summary, s.OutcomeNote}
		}
	}
	return nil
}

var newlineReplacer = strings.NewReplacer("\r\n", "\n", "\r", "\n")

func normalizeNewlines(s string) string { return newlineReplacer.Replace(s) }

// pairDecisionPrompt is the prompt of a pair whose chosen side is a
// decision: its context only (the alternatives often name the rejected side).
func pairDecisionPrompt(d domain.Decision) string {
	return pairDecisionInstruction + "\n\n" + labelContext + "\n" + strings.TrimSpace(d.Context)
}

func pairTakeawayPrompt(t domain.Takeaway) string {
	return pairTakeawayInstruction + "\n\n" + labelSituation + " " + strings.TrimSpace(t.Trigger)
}

// doAnswer is the answer form of a takeaway side: "Do: <text>".
func doAnswer(text string) string { return labelDo + " " + strings.TrimSpace(text) }

// choiceAnswer is the answer form of a decision side without consequences:
// "Decision: <text>".
func choiceAnswer(text string) string { return labelDecision + " " + strings.TrimSpace(text) }

// usableDecision reports whether a decision may be the chosen side: in the
// snapshot as a primary source and accepted.
func usableDecision(snap *dataset.Snapshot, d domain.Decision) bool {
	return d.Status == domain.DecisionAccepted && !snap.PairOnly(dataset.RefDecision(d))
}

// ---------------------------------------------------------------- case a

// supersededDecisionCase pairs a superseded decision (rejected) with the
// decision that replaced it (chosen).
type supersededDecisionCase struct{}

func (supersededDecisionCase) Name() string { return "a" }
func (supersededDecisionCase) Version() int { return 1 }
func (supersededDecisionCase) Info() string {
	return "a superseded decision is rejected, its replacement chosen; both answers are \"Decision: <title>\" plus their consequences. " +
		"The replacement is the decision the superseded one names in superseded_by; " +
		"without it, the one decision of the project that names it in supersedes or by an accepted supersedes relation. " +
		"Skipped: no_replacement, replacement_not_accepted (itself superseded, rejected or proposed), ambiguous_replacement (several), no_context."
}

func (supersededDecisionCase) Build(ctx context.Context, snap *dataset.Snapshot, out *pairEmitter) error {
	replacedBy := replacementIndex(snap)
	for _, old := range snap.Decisions {
		if err := ctx.Err(); err != nil {
			return err
		}
		if old.Status != domain.DecisionSuperseded && strings.TrimSpace(old.SupersededBy) == "" {
			continue
		}
		repl, reason := replacementOf(snap, old, replacedBy)
		if reason == "" && strings.TrimSpace(repl.Context) == "" {
			reason = SkipNoContext
		}
		if reason != "" {
			snap.Skip(reason)
			continue
		}
		err := out.Emit(pair{
			Prompt:      pairDecisionPrompt(repl),
			Chosen:      decisionAnswer(repl),
			Rejected:    decisionAnswer(old),
			ChosenRef:   dataset.RefDecision(repl),
			RejectedRef: dataset.RefDecision(old),
			Link:        linkSupersede,
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// replacementIndex maps project + superseded id to the ids of the decisions
// that say they replace it (supersedes field or accepted supersedes
// relation), sorted and unique.
func replacementIndex(snap *dataset.Snapshot) map[string][]string {
	idx := map[string][]string{}
	add := func(project, oldID, newID string) {
		if oldID = strings.TrimSpace(oldID); oldID != "" && oldID != newID {
			idx[project+"\x00"+oldID] = append(idx[project+"\x00"+oldID], newID)
		}
	}
	for _, d := range snap.Decisions {
		add(d.ProjectID, d.Supersedes, d.ID)
		for _, rel := range d.Relations.Accepted() {
			if rel.Relation == domain.RelationSupersedes {
				add(d.ProjectID, rel.Target, d.ID)
			}
		}
	}
	for key, ids := range idx {
		idx[key] = sortedUniqueStrings(ids)
	}
	return idx
}

func replacementOf(snap *dataset.Snapshot, old domain.Decision, replacedBy map[string][]string) (domain.Decision, string) {
	var ids []string
	if id := strings.TrimSpace(old.SupersededBy); id != "" {
		ids = []string{id}
	} else {
		ids = replacedBy[old.ProjectID+"\x00"+old.ID]
	}
	switch len(ids) {
	case 0:
		return domain.Decision{}, SkipNoReplacement
	case 1:
	default:
		return domain.Decision{}, SkipAmbiguousReplacement
	}
	repl, ok := snap.Decision(old.ProjectID, ids[0])
	if !ok {
		return domain.Decision{}, SkipNoReplacement
	}
	if !usableDecision(snap, repl) {
		return domain.Decision{}, SkipReplacementNotAccepted
	}
	return repl, ""
}

// ---------------------------------------------------------------- case b

// failedAttemptCase pairs a failed attempt (rejected) with the accepted
// decision or positive takeaway on the same topic (chosen).
type failedAttemptCase struct{}

func (failedAttemptCase) Name() string { return "b" }
func (failedAttemptCase) Version() int { return 1 }
func (failedAttemptCase) Info() string {
	return "a failed attempt is rejected; the chosen side is the accepted decision or accepted positive takeaway on the same topic. " +
		"Same topic means, in order: (1) an explicit link - an accepted relation of kind supersedes, contradicts, conflicts_with or evidences " +
		"between the attempt and an accepted decision (either direction; relates_to and the other kinds do not link), " +
		"or a positive takeaway that lists the attempt as evidence; (2) otherwise an accepted decision with the same topic key. " +
		"The first tier with candidates decides; several candidates in it are ambiguous and skipped (ambiguous_link, ambiguous_topic). " +
		"Both answers take the chosen side's form with the title only: \"Decision: <title>\" against \"Decision: <attempt title>\", or " +
		"\"Do: <recommendation>\" against \"Do: <attempt title>\"; the hypothesis is not used. " +
		"Skipped also: no_counterpart, no_context, no_approach."
}

func (failedAttemptCase) Build(ctx context.Context, snap *dataset.Snapshot, out *pairEmitter) error {
	links := newTopicLinks(snap)
	for _, a := range snap.Attempts {
		if err := ctx.Err(); err != nil {
			return err
		}
		chosen, link, reason := links.counterpart(a)
		if reason == "" && strings.TrimSpace(a.Title) == "" {
			reason = SkipNoApproach
		}
		var p pair
		if reason == "" {
			p, reason = attemptPair(snap, chosen, a)
		}
		if reason != "" {
			snap.Skip(reason)
			continue
		}
		p.Link = link
		if err := out.Emit(p); err != nil {
			return err
		}
	}
	return nil
}

// attemptPair renders a case b pair: the prompt from the chosen record, both
// answers in the chosen record's form with one slot each.
func attemptPair(snap *dataset.Snapshot, ref domain.DatasetSourceRef, a domain.Attempt) (pair, string) {
	p := pair{ChosenRef: ref, RejectedRef: dataset.RefAttempt(a)}
	switch ref.Kind {
	case domain.DatasetKindDecision:
		d, _ := snap.Decision(ref.ProjectID, ref.ID)
		if strings.TrimSpace(d.Context) == "" {
			return pair{}, SkipNoContext
		}
		p.Prompt, p.Chosen, p.Rejected = pairDecisionPrompt(d), choiceAnswer(d.Title), choiceAnswer(a.Title)
	default:
		t, _ := snap.Takeaway(ref.ProjectID, ref.ID)
		if strings.TrimSpace(t.Trigger) == "" || strings.TrimSpace(t.Recommendation) == "" {
			return pair{}, SkipNoContext
		}
		p.Prompt, p.Chosen, p.Rejected = pairTakeawayPrompt(t), doAnswer(t.Recommendation), doAnswer(a.Title)
	}
	return p, ""
}

// topicLinks indexes the counterparts of attempts. Keys are project + id
// (or project + normalized topic key); values are sorted source refs.
type topicLinks struct {
	linked map[string]map[string]domain.DatasetSourceRef
	topics map[string][]domain.DatasetSourceRef
}

func newTopicLinks(snap *dataset.Snapshot) *topicLinks {
	l := &topicLinks{linked: map[string]map[string]domain.DatasetSourceRef{}, topics: map[string][]domain.DatasetSourceRef{}}
	link := func(project, attemptID string, ref domain.DatasetSourceRef) {
		key := project + "\x00" + strings.TrimSpace(attemptID)
		if l.linked[key] == nil {
			l.linked[key] = map[string]domain.DatasetSourceRef{}
		}
		l.linked[key][ref.Key()] = ref
	}
	for _, d := range snap.Decisions {
		if !usableDecision(snap, d) {
			continue
		}
		ref := dataset.RefDecision(d)
		for _, rel := range d.Relations.Accepted() {
			if _, ok := snap.Attempt(d.ProjectID, rel.Target); ok && answers(rel) {
				link(d.ProjectID, rel.Target, ref)
			}
		}
		if topic := normalizeTopic(d.TopicKey); topic != "" {
			key := d.ProjectID + "\x00" + topic
			l.topics[key] = append(l.topics[key], ref)
		}
	}
	for _, a := range snap.Attempts {
		for _, rel := range a.Relations.Accepted() {
			if d, ok := snap.Decision(a.ProjectID, rel.Target); ok && usableDecision(snap, d) && answers(rel) {
				link(a.ProjectID, a.ID, dataset.RefDecision(d))
			}
		}
	}
	for _, t := range snap.Takeaways {
		if t.Polarity != domain.TakeawayPositive || t.Status != domain.TakeawayAccepted || snap.PairOnly(dataset.RefTakeaway(t)) {
			continue
		}
		for _, ev := range t.Evidence {
			if _, ok := snap.Attempt(t.ProjectID, ev.ID); ok {
				link(t.ProjectID, ev.ID, dataset.RefTakeaway(t))
			}
		}
	}
	return l
}

func answers(rel domain.Relation) bool {
	return slices.Contains(answeringRelations, rel.Normalize().Relation)
}

func (l *topicLinks) counterpart(a domain.Attempt) (domain.DatasetSourceRef, string, string) {
	if linked := l.linked[a.ProjectID+"\x00"+a.ID]; len(linked) > 0 {
		if len(linked) > 1 {
			return domain.DatasetSourceRef{}, "", SkipAmbiguousLink
		}
		for _, ref := range linked {
			link := linkRelation
			if ref.Kind == domain.DatasetKindTakeaway {
				link = linkEvidence
			}
			return ref, link, ""
		}
	}
	topic := normalizeTopic(a.TopicKey)
	if topic == "" {
		return domain.DatasetSourceRef{}, "", SkipNoCounterpart
	}
	switch refs := l.topics[a.ProjectID+"\x00"+topic]; len(refs) {
	case 0:
		return domain.DatasetSourceRef{}, "", SkipNoCounterpart
	case 1:
		return refs[0], linkTopic, ""
	default:
		return domain.DatasetSourceRef{}, "", SkipAmbiguousTopic
	}
}

func normalizeTopic(key string) string { return strings.ToLower(strings.TrimSpace(key)) }

func sortedUniqueStrings(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return slices.Compact(out)
}
