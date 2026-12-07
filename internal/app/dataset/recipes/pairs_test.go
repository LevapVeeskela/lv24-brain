package recipes

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func decRef(project, id string, role domain.DatasetSourceRole) domain.DatasetSourceRef {
	return domain.DatasetSourceRef{Kind: domain.DatasetKindDecision, ProjectID: project, ID: id, Role: role}
}

func TestPreferencePairsCaseAHappyPath(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	newer := acceptedDecision("alpha", "dec-new", "Store sessions in SQLite", "Session files grow without bound and scans are slow.")
	newer.Consequences = []string{"one migration on start"}
	src.decisions = []domain.Decision{
		supersededDecision("alpha", "dec-old", "Store sessions as flat files", "We needed a quick start without a dependency.", "dec-new"),
		newer,
	}

	// Act
	examples, skips := collect(t, preferencePairs{}, src, nil)

	// Assert
	if len(examples) != 1 {
		t.Fatalf("examples = %d, want 1", len(examples))
	}
	want := domain.DatasetExample{
		Sources:  []domain.DatasetSourceRef{decRef("alpha", "dec-new", ""), decRef("alpha", "dec-old", domain.DatasetSourceRejected)},
		Variant:  "case-a",
		Prompt:   pairDecisionInstruction + "\n\nContext:\nSession files grow without bound and scans are slow.",
		Chosen:   "Decision: Store sessions in SQLite\n\nConsequences:\n- one migration on start",
		Rejected: "Decision: Store sessions as flat files",
		Meta:     map[string]string{metaPairCase: "a", metaPairLink: linkSupersede, metaProject: "alpha"},
	}
	if fmt.Sprint(examples[0]) != fmt.Sprint(want) {
		t.Errorf("example =\n%#v\nwant\n%#v", examples[0], want)
	}
	assertSkips(t, skips, map[string]int{})
}

func TestPreferencePairsCaseAFindsReverseLinks(t *testing.T) {
	// Arrange: the replacement names the old decision; nothing on the old side.
	src := newSource("alpha")
	old := supersededDecision("alpha", "dec-old", "Poll the remote every minute", "Simple loop context.", "")
	byField := acceptedDecision("alpha", "dec-field", "Push changes over a socket", "Polling wastes the quota of every remote.")
	byField.Supersedes = "dec-old"
	old2 := supersededDecision("alpha", "dec-old2", "Hash files with MD5", "Fast hashing context.", "")
	byRelation := acceptedDecision("alpha", "dec-rel", "Hash files with SHA-256", "Collisions matter for content addressing.")
	byRelation.Relations = domain.RelationList{{Target: "dec-old2", Relation: domain.RelationSupersedes}}
	src.decisions = []domain.Decision{old, byField, old2, byRelation}

	// Act
	examples, skips := collect(t, preferencePairs{}, src, nil)

	// Assert
	if len(examples) != 2 {
		t.Fatalf("examples = %d, want 2", len(examples))
	}
	if examples[0].Sources[0].ID != "dec-field" || examples[1].Sources[0].ID != "dec-rel" {
		t.Errorf("chosen = %s, %s", examples[0].Sources[0].ID, examples[1].Sources[0].ID)
	}
	assertSkips(t, skips, map[string]int{})
}

func TestPreferencePairsCaseASkipRules(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	twoA := acceptedDecision("alpha", "dec-two-a", "Option one for logging", "Logging context one.")
	twoA.Supersedes = "dec-amb"
	twoB := acceptedDecision("alpha", "dec-two-b", "Option two for logging", "Logging context two.")
	twoB.Supersedes = "dec-amb"
	middle := supersededDecision("alpha", "dec-mid", "Middle approach to caching", "Middle context.", "dec-last")
	noCtx := acceptedDecision("alpha", "dec-noctx", "Replacement without context", "")
	src.decisions = []domain.Decision{
		supersededDecision("alpha", "dec-orphan", "Orphan approach to sync", "Orphan context.", "dec-missing"),
		supersededDecision("alpha", "dec-amb", "Ambiguous logging approach", "Ambiguous context.", ""),
		twoA, twoB,
		supersededDecision("alpha", "dec-first", "First approach to caching", "First context.", "dec-mid"),
		middle,
		acceptedDecision("alpha", "dec-last", "Last approach to caching", "Caching needs a bounded memory budget."),
		supersededDecision("alpha", "dec-old-noctx", "Old approach without replacement context", "Some context.", "dec-noctx"),
		noCtx,
		supersededDecision("alpha", "dec-leak", "Write the journal by hand", "Leak context.", "dec-leaky"),
		acceptedDecision("alpha", "dec-leaky", "Generate the journal", "We used to Write the journal by hand and it drifted."),
	}

	// Act
	examples, skips := collect(t, preferencePairs{}, src, nil)

	// Assert: dec-mid -> dec-last survives, and so does dec-leak -> dec-leaky
	// (version 2): the rejected title in the prompt is text of the chosen
	// record, so it reveals nothing new.
	if len(examples) != 2 || examples[0].Sources[1].ID != "dec-leak" || examples[1].Sources[1].ID != "dec-mid" {
		t.Fatalf("examples = %+v", examples)
	}
	assertSkips(t, skips, map[string]int{SkipNoReplacement: 1, SkipAmbiguousReplacement: 1,
		SkipReplacementNotAccepted: 1, SkipNoContext: 1})
	if _, res := fullBuild(t, src, preferencePairs{}, dataset.BuildOptions{}); res.Manifest.Counts.Examples != 2 {
		t.Errorf("the core refused a pair: %+v", res.Manifest.Counts)
	}
}

func TestPreferencePairsCaseBLinks(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	byRelation := attempt("alpha", "att-rel", "Shard the index by month", "Smaller shards search faster.", "Merges got slow.", "Too many shards.")
	decRel := acceptedDecision("alpha", "dec-rel", "Keep one index with FTS5", "Search latency is fine at our size.")
	decRel.Relations = domain.RelationList{{Target: "att-rel", Relation: domain.RelationContradicts}}
	byEvidence := attempt("alpha", "att-ev", "Ask the model for a summary", "It writes good handoffs.", "Summaries drifted.", "No grounding.")
	byTopic := attempt("alpha", "att-topic", "Retry pushes without a cap", "Push conflicts clear on retry.", "Loops forever.", "No backoff.")
	byTopic.TopicKey = "Sync/Retry"
	decTopic := acceptedDecision("alpha", "dec-topic", "Cap push retries at three", "A rebase loop can spin on a busy remote.")
	decTopic.TopicKey = "sync/retry"
	src.attempts = []domain.Attempt{byRelation, byEvidence, byTopic}
	src.decisions = []domain.Decision{decRel, decTopic}
	src.takeaways = []domain.Takeaway{positiveTakeaway("alpha", "tk-1", "writing a handoff", "quote the commits, not a model summary", "att-ev")}

	// Act
	examples, skips := collect(t, preferencePairs{}, src, nil)

	// Assert
	got := map[string]domain.DatasetExample{}
	for _, ex := range examples {
		got[ex.Sources[1].ID] = ex
	}
	if len(examples) != 3 {
		t.Fatalf("examples = %d, want 3: %+v", len(examples), examples)
	}
	checks := []struct{ attempt, chosen, link string }{
		{"att-rel", "dec-rel", linkRelation}, {"att-ev", "tk-1", linkEvidence}, {"att-topic", "dec-topic", linkTopic},
	}
	for _, c := range checks {
		ex := got[c.attempt]
		if ex.Sources[0].ID != c.chosen || ex.Meta[metaPairLink] != c.link || ex.Meta[metaPairCase] != "b" {
			t.Errorf("%s: chosen %s link %s case %s", c.attempt, ex.Sources[0].ID, ex.Meta[metaPairLink], ex.Meta[metaPairCase])
		}
		if ex.Sources[1].Role != domain.DatasetSourceRejected || ex.Variant != "case-b" {
			t.Errorf("%s: rejected source role %q variant %q", c.attempt, ex.Sources[1].Role, ex.Variant)
		}
	}
	ev := got["att-ev"]
	if ev.Prompt != pairTakeawayInstruction+"\n\nSituation: writing a handoff" || ev.Chosen != "Do: quote the commits, not a model summary" ||
		ev.Rejected != "Do: Ask the model for a summary" {
		t.Errorf("takeaway pair = %#v", ev)
	}
	rel := got["att-rel"]
	if rel.Prompt != pairDecisionInstruction+"\n\nContext:\nSearch latency is fine at our size." ||
		rel.Chosen != "Decision: Keep one index with FTS5" || rel.Rejected != "Decision: Shard the index by month" {
		t.Errorf("decision pair = %#v", rel)
	}
	assertSkips(t, skips, map[string]int{})
}

func TestPreferencePairsCaseBSkipRules(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	lonely := attempt("alpha", "att-lonely", "Compress the journal", "Disk is scarce.", "CPU spiked.", "Small files.")
	ambLink := attempt("alpha", "att-amblink", "Parse with regexes", "Faster to write.", "Broke on nesting.", "Grammar is recursive.")
	ambTopic := attempt("alpha", "att-ambtopic", "Store blobs in git", "Git is everywhere.", "Repo ballooned.", "No dedupe.")
	ambTopic.TopicKey = "storage"
	d1 := acceptedDecision("alpha", "dec-1", "Use a real parser", "Nested grammar needs a parser.")
	d1.Relations = domain.RelationList{{Target: "att-amblink", Relation: domain.RelationConflictsWith}}
	d2 := acceptedDecision("alpha", "dec-2", "Use a parser generator", "Generated parsers are easier to change.")
	d2.Relations = domain.RelationList{{Target: "att-amblink", Relation: domain.RelationEvidences}}
	s1 := acceptedDecision("alpha", "dec-s1", "Use object storage for blobs", "Blobs do not belong in history.")
	s1.TopicKey = "storage"
	s2 := acceptedDecision("alpha", "dec-s2", "Keep blobs on local disk", "A single machine is enough.")
	s2.TopicKey = "storage"
	pendingRel := acceptedDecision("alpha", "dec-pending", "Pending relation decision", "Pending relation context.")
	pendingRel.Relations = domain.RelationList{{Target: "att-lonely", Relation: domain.RelationRelatesTo, Status: domain.RelationPending}}
	src.attempts = []domain.Attempt{lonely, ambLink, ambTopic}
	src.decisions = []domain.Decision{d1, d2, s1, s2, pendingRel}

	// Act
	examples, skips := collect(t, preferencePairs{}, src, nil)

	// Assert
	if len(examples) != 0 {
		t.Fatalf("examples = %+v, want none", examples)
	}
	assertSkips(t, skips, map[string]int{SkipNoCounterpart: 1, SkipAmbiguousLink: 1, SkipAmbiguousTopic: 1})
}

// TestPreferencePairsKeepPairOnlyTextInRejected runs full builds: the core
// refuses any rejected text outside Rejected, and the superseded decision
// never becomes a decision-rationale example.
func TestPreferencePairsKeepPairOnlyTextInRejected(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	oldTitle := "Mirror the data repository over rsync"
	src.decisions = []domain.Decision{
		supersededDecision("alpha", "dec-old", oldTitle, "Rsync was already installed everywhere.", "dec-new"),
		acceptedDecision("alpha", "dec-new", "Sync the data repository with git", "Rsync cannot merge concurrent edits."),
	}
	src.attempts = []domain.Attempt{attempt("alpha", "att-1", "Lock the repository during rsync", "A lock stops concurrent edits.", "Locks went stale.", "Crashed holders.")}
	src.attempts[0].Relations = domain.RelationList{{Target: "dec-new", Relation: domain.RelationContradicts}}

	// Act
	pairs, res := fullBuild(t, src, preferencePairs{}, dataset.BuildOptions{})
	rationale, _ := fullBuild(t, src, decisionRationale{}, dataset.BuildOptions{})

	// Assert
	lines := jsonLines(t, pairs.data())
	if len(lines) != 2 || res.Manifest.Counts.Examples != 2 {
		t.Fatalf("pairs = %d: %s", len(lines), pairs.data())
	}
	for _, l := range lines {
		for _, field := range []string{"prompt", "chosen"} {
			if strings.Contains(l[field].(string), oldTitle) || strings.Contains(l[field].(string), "Lock the repository") {
				t.Errorf("rejected text in %s: %v", field, l)
			}
		}
	}
	if !strings.Contains(pairs.data(), oldTitle) {
		t.Error("the superseded decision is not on the rejected side")
	}
	if strings.Contains(rationale.data(), oldTitle) {
		t.Error("the superseded decision appears in decision-rationale")
	}
}

func TestPreferencePairsIsDeterministic(t *testing.T) {
	src := newSource("alpha", "beta")
	for i := range 20 {
		p := []string{"alpha", "beta"}[i%2]
		newID, oldID := fmt.Sprintf("dec-new-%02d", i), fmt.Sprintf("dec-old-%02d", i)
		src.decisions = append(src.decisions,
			acceptedDecision(p, newID, phrase(uint64(i)*11+1, 5), phrase(uint64(i)*11+2, 14)),
			supersededDecision(p, oldID, phrase(uint64(i)*11+3, 5), phrase(uint64(i)*11+4, 14), newID))
		a := attempt(p, fmt.Sprintf("att-%02d", i), phrase(uint64(i)*11+5, 5), phrase(uint64(i)*11+6, 9), "failed", "no reason")
		a.Relations = domain.RelationList{{Target: newID, Relation: domain.RelationEvidences}}
		src.attempts = append(src.attempts, a)
	}
	assertDeterministic(t, src, preferencePairs{}, dataset.BuildOptions{})
}

func TestPreferencePairsScrubAndConsent(t *testing.T) {
	// Arrange
	src := newSource("alpha", "corp")
	src.decisions = []domain.Decision{
		supersededDecision("alpha", "dec-old", "Mail reports to "+plantedEmail, "Old context.", "dec-new"),
		acceptedDecision("alpha", "dec-new", "Publish reports from "+plantedHome, "Mail to "+plantedEmail+" bounced."),
		supersededDecision("corp", "dec-cold", "Vendor approach old", "Corporate context old.", "dec-cnew"),
		acceptedDecision("corp", "dec-cnew", "Vendor approach new", "Corporate context new."),
	}

	// Act
	out, res := fullBuild(t, src, preferencePairs{}, dataset.BuildOptions{Consent: dataset.AllowProjects("test", "alpha")})

	// Assert
	assertScrubbed(t, out)
	if strings.Contains(out.data(), "Vendor") || res.Manifest.Counts.Examples != 1 {
		t.Errorf("an unconsented project leaked: %s", out.data())
	}
}

func TestPreferencePairsScalesLinearly(t *testing.T) {
	assertNearLinear(t, func(n int) {
		src := newSource("alpha", "beta")
		for i := range n / 2 {
			p := src.projects[i%2].ID
			newID := fmt.Sprintf("dec-new-%05d", i)
			src.decisions = append(src.decisions,
				acceptedDecision(p, newID, phrase(uint64(i)*13+1, 6), phrase(uint64(i)*13+2, 20)),
				supersededDecision(p, fmt.Sprintf("dec-old-%05d", i), phrase(uint64(i)*13+3, 6), phrase(uint64(i)*13+4, 20), newID))
			a := attempt(p, fmt.Sprintf("att-%05d", i), phrase(uint64(i)*13+5, 6), phrase(uint64(i)*13+6, 12), "failed", "reason")
			a.TopicKey = fmt.Sprintf("topic-%05d", i)
			src.attempts = append(src.attempts, a)
		}
		_, res := fullBuild(t, src, preferencePairs{}, dataset.BuildOptions{ValidationPercent: 10})
		if res.Manifest.Counts.Candidates < n*4/10 {
			t.Errorf("candidates = %d, want about %d", res.Manifest.Counts.Candidates, n/2)
		}
	})
}

// testCase is a case registered by a test to check the hook.
type testCase struct{}

func (testCase) Name() string { return "z" }
func (testCase) Version() int { return 1 }
func (testCase) Info() string { return "test case" }
func (testCase) Build(_ context.Context, _ *dataset.Snapshot, _ *pairEmitter) error {
	return nil
}

func TestPairCaseHookListsTheCase(t *testing.T) {
	// Arrange
	before := preferencePairs{}.Version()
	names := func() []string {
		var out []string
		for _, c := range sortedPairCases() {
			out = append(out, c.Name())
		}
		return out
	}
	saved := sortedPairCases()
	t.Cleanup(func() {
		pairMu.Lock()
		pairCases = saved
		pairMu.Unlock()
	})

	// Act
	registerPairCase(testCase{})

	// Assert
	if before != preferencePairsVersion {
		t.Errorf("version = %d, want the constant %d", before, preferencePairsVersion)
	}
	if got := (preferencePairs{}).Version(); got != before {
		t.Errorf("version changed by itself to %d: it is bumped by hand", got)
	}
	if got := strings.Join(names(), ","); !strings.HasPrefix(got, "a,b") || !strings.HasSuffix(got, "z") {
		t.Errorf("cases = %s", got)
	}
	if !strings.Contains(strings.Join((preferencePairs{}).Info().Limits, "\n"), "Case z") {
		t.Error("the info does not list the new case")
	}
	defer func() {
		if recover() == nil {
			t.Error("a repeated case name did not panic")
		}
	}()
	registerPairCase(testCase{})
}

func TestPreferencePairsCaseBRelationKinds(t *testing.T) {
	kinds := map[domain.RelationKind]bool{
		domain.RelationSupersedes: true, domain.RelationContradicts: true, domain.RelationConflictsWith: true, domain.RelationEvidences: true,
		domain.RelationRelatesTo: false, domain.RelationCompatible: false, domain.RelationScoped: false, domain.RelationDependsOn: false,
		domain.RelationImplements: false, domain.RelationBlocks: false, domain.RelationNotConflict: false,
	}
	for kind, links := range kinds {
		for _, fromAttempt := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/from-attempt=%v", kind, fromAttempt), func(t *testing.T) {
				// Arrange
				src := newSource("alpha")
				a := attempt("alpha", "att-1", "Poll the queue every second", "Polling is simple.", "CPU burned.", "Busy loop.")
				d := acceptedDecision("alpha", "dec-1", "Use queue notifications", "Idle workers must not burn CPU.")
				if fromAttempt {
					a.Relations = domain.RelationList{{Target: "dec-1", Relation: kind}}
				} else {
					d.Relations = domain.RelationList{{Target: "att-1", Relation: kind}}
				}
				src.attempts, src.decisions = []domain.Attempt{a}, []domain.Decision{d}

				// Act
				examples, skips := collect(t, preferencePairs{}, src, nil)

				// Assert
				if links && (len(examples) != 1 || examples[0].Meta[metaPairLink] != linkRelation) {
					t.Fatalf("kind %s must link: %+v %v", kind, examples, skips)
				}
				if !links && (len(examples) != 0 || skips[SkipNoCounterpart] != 1) {
					t.Fatalf("kind %s must not link: %+v %v", kind, examples, skips)
				}
			})
		}
	}
}

func TestPreferencePairsCaseBExcludedKindFallsBackToTopic(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	a := attempt("alpha", "att-1", "Poll the queue every second", "Polling is simple.", "CPU burned.", "Busy loop.")
	a.TopicKey = "queue"
	a.Relations = domain.RelationList{{Target: "dec-other", Relation: domain.RelationRelatesTo}}
	d := acceptedDecision("alpha", "dec-1", "Use queue notifications", "Idle workers must not burn CPU.")
	d.TopicKey = "queue"
	other := acceptedDecision("alpha", "dec-other", "Unrelated logging choice", "Logging context.")
	src.attempts, src.decisions = []domain.Attempt{a}, []domain.Decision{d, other}

	// Act
	examples, _ := collect(t, preferencePairs{}, src, nil)

	// Assert
	if len(examples) != 1 || examples[0].Sources[0].ID != "dec-1" || examples[0].Meta[metaPairLink] != linkTopic {
		t.Fatalf("examples = %+v", examples)
	}
}

// TestPreferencePairsSameTextAfterScrubbing: two decisions that differ only
// in a URL query become equal after scrubbing; the core rejects the pair.
func TestPreferencePairsSameTextAfterScrubbing(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	src.decisions = []domain.Decision{
		supersededDecision("alpha", "dec-old", "Fetch https://example.com/feed?token=alpha", "Old feed context.", "dec-new"),
		acceptedDecision("alpha", "dec-new", "Fetch https://example.com/feed?token=bravo", "The feed moved to a new token."),
	}

	// Act
	out, res := fullBuild(t, src, preferencePairs{}, dataset.BuildOptions{KeepRejected: true})

	// Assert
	if res.Manifest.Counts.Examples != 0 || res.Manifest.Counts.RejectedByRule[dataset.RuleSameTextScrubbed] != 1 {
		t.Fatalf("counts = %+v", res.Manifest.Counts)
	}
	if !strings.Contains(string(out.files[dataset.PathCard]), dataset.RuleSameTextScrubbed+" 1") {
		t.Error("the card does not list the rule")
	}
}
