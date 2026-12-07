package recipes

import (
	"fmt"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func rejectedDecision(project, id, title, ctxText, native, topic string) domain.Decision {
	d := decisionInSession(project, id, title, ctxText, native, topic)
	d.Status = domain.DecisionRejected
	return d
}

func decisionInSession(project, id, title, ctxText, native, topic string) domain.Decision {
	d := acceptedDecision(project, id, title, ctxText)
	d.Session = native
	d.TopicKey = topic
	return d
}

func rejectedTakeaway(t domain.Takeaway) domain.Takeaway {
	t.Status = domain.TakeawayRejected
	return t
}

func attRef(project, id string, role domain.DatasetSourceRole) domain.DatasetSourceRef {
	return domain.DatasetSourceRef{Kind: domain.DatasetKindAttempt, ProjectID: project, ID: id, Role: role}
}

// casesOf keeps the examples of one pair case.
func casesOf(examples []domain.DatasetExample, name string) []domain.DatasetExample {
	var out []domain.DatasetExample
	for _, ex := range examples {
		if ex.Meta[metaPairCase] == name {
			out = append(out, ex)
		}
	}
	return out
}

func TestPreferencePairsCaseCDecisionHappyPath(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	chosen := decisionInSession("alpha", "dec-ok", "Store the queue in SQLite", "The queue must survive a restart of the worker.", "native-1", "queue/storage")
	chosen.Consequences = []string{"one more file in the data directory"}
	src.decisions = []domain.Decision{
		rejectedDecision("alpha", "dec-no", "Keep the queue in memory", "Memory is fast.", "native-1", "Queue/Storage"),
		chosen,
	}

	// Act
	examples, skips := collect(t, preferencePairs{}, src, nil)

	// Assert
	if len(examples) != 1 {
		t.Fatalf("examples = %d, want 1: %+v", len(examples), examples)
	}
	want := domain.DatasetExample{
		Sources:  []domain.DatasetSourceRef{decRef("alpha", "dec-ok", ""), decRef("alpha", "dec-no", domain.DatasetSourceRejected)},
		Variant:  "case-c",
		Prompt:   pairDecisionInstruction + "\n\nContext:\nThe queue must survive a restart of the worker.",
		Chosen:   "Decision: Store the queue in SQLite\n\nConsequences:\n- one more file in the data directory",
		Rejected: "Decision: Keep the queue in memory",
		Meta:     map[string]string{metaPairCase: "c", metaPairLink: linkSession, metaProject: "alpha"},
	}
	if fmt.Sprint(examples[0]) != fmt.Sprint(want) {
		t.Errorf("example =\n%#v\nwant\n%#v", examples[0], want)
	}
	assertSkips(t, skips, map[string]int{})
}

func TestPreferencePairsCaseCTakeawayHappyPath(t *testing.T) {
	// Arrange: the triggers differ only in case, so they answer the same
	// question and the rejected trigger does not repeat in the prompt.
	src := newSource("alpha")
	src.takeaways = []domain.Takeaway{
		withSession(positiveTakeaway("alpha", "tk-ok", "Choosing the test database", "Use a fresh schema per package"), "native-2"),
		rejectedTakeaway(withSession(positiveTakeaway("alpha", "tk-no", "choosing the TEST  database", "Reuse the developer database"), "native-2")),
	}

	// Act
	examples, skips := collect(t, preferencePairs{}, src, nil)

	// Assert
	if len(examples) != 1 {
		t.Fatalf("examples = %d, want 1: %+v", len(examples), examples)
	}
	want := domain.DatasetExample{
		Sources:  []domain.DatasetSourceRef{tkRef("alpha", "tk-ok", ""), tkRef("alpha", "tk-no", domain.DatasetSourceRejected)},
		Variant:  "case-c",
		Prompt:   pairTakeawayInstruction + "\n\nSituation: Choosing the test database",
		Chosen:   "Do: Use a fresh schema per package",
		Rejected: "Do: Reuse the developer database",
		Meta:     map[string]string{metaPairCase: "c", metaPairLink: linkSession, metaProject: "alpha"},
	}
	if fmt.Sprint(examples[0]) != fmt.Sprint(want) {
		t.Errorf("example =\n%#v\nwant\n%#v", examples[0], want)
	}
	assertSkips(t, skips, map[string]int{})
}

// TestPreferencePairsCaseCUnrelatedSingleCounterpart: the only accepted
// record of the session answers another question; no pair is made.
func TestPreferencePairsCaseCUnrelatedSingleCounterpart(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	src.decisions = []domain.Decision{
		rejectedDecision("alpha", "dec-no", "Use basic auth for the API", "Simple.", "native-1", "auth"),
		decisionInSession("alpha", "dec-ok", "Log requests as JSON", "Logs must be machine readable.", "native-1", "logging"),
		rejectedDecision("alpha", "dec-no-topic", "Skip the cache", "Simple.", "native-2", ""),
		decisionInSession("alpha", "dec-ok-topic", "Cache tokens for an hour", "Token fetches are slow.", "native-2", "cache"),
	}
	src.takeaways = []domain.Takeaway{
		withSession(positiveTakeaway("alpha", "tk-ok", "Choosing the test database", "Use a fresh schema per package"), "native-3"),
		rejectedTakeaway(withSession(positiveTakeaway("alpha", "tk-no", "Formatting the code", "Format only on release"), "native-3")),
	}

	// Act
	examples, skips := collect(t, preferencePairs{}, src, nil)

	// Assert
	if c := casesOf(examples, "c"); len(c) != 0 {
		t.Fatalf("unrelated records were paired: %+v", c)
	}
	assertSkips(t, skips, map[string]int{SkipNoSharedTopic: 3})
}

func TestPreferencePairsCaseCSkipRules(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	src.decisions = []domain.Decision{
		rejectedDecision("alpha", "dec-rej-nosession", "Unattributed rejected choice", "Context.", "", "x"),
		rejectedDecision("alpha", "dec-rej-alone", "Lonely rejected choice", "Context.", "native-alone", "x"),
		rejectedDecision("alpha", "dec-rej-amb", "Ambiguous rejected choice", "Context.", "native-amb", "Cache"),
		decisionInSession("alpha", "dec-amb-a", "Cache tokens for an hour", "Token fetches are slow.", "native-amb", "cache"),
		decisionInSession("alpha", "dec-amb-b", "Cache tokens per request", "Requests repeat tokens.", "native-amb", "cache"),
		rejectedDecision("alpha", "dec-rej-noctx", "Rejected choice before a bare one", "Context.", "native-noctx", "y"),
		decisionInSession("alpha", "dec-bare", "Accepted choice without context", "", "native-noctx", "y"),
	}
	src.takeaways = []domain.Takeaway{
		withSession(positiveTakeaway("alpha", "tk-twin-a", "Running the slow suite", "Run it nightly"), "native-twin"),
		withSession(positiveTakeaway("alpha", "tk-twin-b", "running the slow suite", "Split it by package"), "native-twin"),
		rejectedTakeaway(withSession(positiveTakeaway("alpha", "tk-twin-no", "Running the SLOW suite", "Run it on every commit"), "native-twin")),
	}

	// Act
	examples, skips := collect(t, preferencePairs{}, src, nil)

	// Assert
	if c := casesOf(examples, "c"); len(c) != 0 {
		t.Fatalf("case c examples = %+v", c)
	}
	assertSkips(t, skips, map[string]int{SkipNoSession: 1, SkipNoSessionCounterpart: 1, SkipAmbiguousSession: 2,
		SkipNoContext: 1})
}

// TestPreferencePairsCaseCTriggerMatching: takeaways of one session pair when
// their triggers are equal after folding, or similar word sets of at least
// three words each.
func TestPreferencePairsCaseCTriggerMatching(t *testing.T) {
	cases := []struct {
		name, chosen, rejected string
		wantPair               bool
	}{
		{"identical", "Sharing one database in tests", "Sharing one database in tests", true},
		{"similar", "Running the database integration tests", "Running the integration tests on the database", true},
		{"unrelated", "Writing the release notes", "Running the database tests", false},
		{"two words equal after folding", "Flaky tests", "flaky  TESTS", true},
		{"two words need equality", "Flaky tests", "Flaky tests,", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Arrange
			src := newSource("alpha")
			src.takeaways = []domain.Takeaway{
				withSession(positiveTakeaway("alpha", "tk-ok", c.chosen, "Give each package its own schema"), "native-1"),
				rejectedTakeaway(withSession(positiveTakeaway("alpha", "tk-no", c.rejected, "Reuse the developer database"), "native-1")),
			}

			// Act
			out, res := fullBuild(t, src, preferencePairs{}, dataset.BuildOptions{KeepRejected: true})

			// Assert: the core accepts the pair (no contract error) or the
			// recipe skips it as unrelated.
			if c.wantPair {
				if res.Manifest.Counts.Examples != 1 || !strings.Contains(out.data(), "Reuse the developer database") {
					t.Fatalf("counts = %+v, skipped %v", res.Manifest.Counts, res.Manifest.Counts.Skipped)
				}
				return
			}
			if res.Manifest.Counts.Examples != 0 || res.Manifest.Counts.Skipped[SkipNoSharedTopic] != 1 {
				t.Fatalf("counts = %+v", res.Manifest.Counts)
			}
		})
	}
}

func TestSimilarTriggers(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"", "", false},
		{"Run the tests", "", false},
		{"Run the tests", "run  THE tests", true},
		{"Run the tests now", "Run the tests later", false},          // 2 of 4 content words
		{"Run the slow tests now", "Run the slow tests later", true}, // 3 of 5
		{"deploying to prod", "deploying to staging", false},
		{"Running the tests on Windows", "Running the tests on Linux", false},
		{"Запуск тестов на Windows", "Запуск тестов на Linux", false},
		{"при запуске медленных тестов", "когда запуск медленных тестов", false}, // 3 content words, 2 shared
		{"Run the tests now", "Run tests on CI later", false},                    // 2 of 7
		{"Deploy, then verify", "deploy then verify!", true},                     // same words
	}
	for _, c := range cases {
		if got := similarTriggers(c.a, c.b); got != c.want {
			t.Errorf("similarTriggers(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestPreferencePairsCaseDHappyPath(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	src.attempts = []domain.Attempt{attempt("alpha", "att-par", "Run the database packages in parallel",
		"Parallel runs are faster.", "Tests collided.", "They share one schema.")}
	src.takeaways = []domain.Takeaway{
		negativeTakeaway("alpha", "tk-neg", "Running the  DATABASE integration tests", "Run them one package at a time", "att-par"),
		positiveTakeaway("alpha", "tk-pos", "running the database integration tests", "Give each package its own schema"),
	}

	// Act
	examples, skips := collect(t, preferencePairs{}, src, nil)

	// Assert
	d := casesOf(examples, "d")
	if len(d) != 1 {
		t.Fatalf("case d examples = %+v (skips %v)", d, skips)
	}
	want := domain.DatasetExample{
		Sources:  []domain.DatasetSourceRef{tkRef("alpha", "tk-pos", ""), attRef("alpha", "att-par", domain.DatasetSourceRejected)},
		Variant:  "case-d",
		Prompt:   pairTakeawayInstruction + "\n\nSituation: running the database integration tests",
		Chosen:   "Do: Give each package its own schema",
		Rejected: "Do: Parallel runs are faster.",
		Meta:     map[string]string{metaPairCase: "d", metaPairLink: linkTrigger, metaProject: "alpha"},
	}
	if fmt.Sprint(d[0]) != fmt.Sprint(want) {
		t.Errorf("example =\n%#v\nwant\n%#v", d[0], want)
	}
	// Case b links the attempt only to positives that list it as evidence:
	// here none does, so it counts the attempt once.
	assertSkips(t, skips, map[string]int{SkipNoCounterpart: 1})
}

func TestPreferencePairsCaseDUsesTheTitleWithoutHypothesis(t *testing.T) {
	src := newSource("alpha")
	src.attempts = []domain.Attempt{attempt("alpha", "att-1", "Poll the queue every second", "", "CPU burned.", "Busy loop.")}
	src.takeaways = []domain.Takeaway{
		negativeTakeaway("alpha", "tk-neg", "Waiting for queue work", "Use notifications", "att-1"),
		positiveTakeaway("alpha", "tk-pos", "Waiting for queue work", "Subscribe to queue notifications"),
	}
	examples, _ := collect(t, preferencePairs{}, src, nil)
	if d := casesOf(examples, "d"); len(d) != 1 || d[0].Rejected != "Do: Poll the queue every second" {
		t.Fatalf("case d examples = %+v", d)
	}
}

func TestPreferencePairsCaseDSkipRules(t *testing.T) {
	// Arrange
	src := newSource("alpha", "beta")
	src.attempts = []domain.Attempt{
		attempt("alpha", "att-1", "Poll the queue every second", "Simple.", "CPU burned.", "Busy loop."),
		attempt("alpha", "att-2", "Sleep between polls", "Less CPU.", "Latency grew.", "Fixed sleep."),
		attempt("alpha", "att-notitle", "", "", "Result.", "Reason."),
		attempt("beta", "att-beta", "Retry uploads forever", "Uploads recover.", "Stuck.", "No cap."),
	}
	src.takeaways = []domain.Takeaway{
		negativeTakeaway("alpha", "tk-noev", "Trigger without evidence", "Recommendation one"),
		negativeTakeaway("alpha", "tk-twoev", "Trigger with two attempts", "Recommendation two", "att-1", "att-2"),
		negativeTakeaway("alpha", "tk-notitle", "Trigger with untitled attempt", "Recommendation three", "att-notitle"),
		negativeTakeaway("alpha", "tk-nopos", "Trigger without positive", "Recommendation four", "att-1"),
		negativeTakeaway("alpha", "tk-ambpos", "Trigger with two positives", "Recommendation five", "att-2"),
		positiveTakeaway("alpha", "tk-pos-a", "Trigger with two positives", "Positive answer one"),
		positiveTakeaway("alpha", "tk-pos-b", "trigger WITH two positives", "Positive answer two"),
		// A positive of another project with the same trigger never matches.
		negativeTakeaway("beta", "tk-beta", "Trigger without positive", "Recommendation six", "att-beta"),
		positiveTakeaway("alpha", "tk-cross", "Retry uploads with a cap", "Cap retries at five"),
	}

	// Act
	examples, skips := collect(t, preferencePairs{}, src, nil)

	// Assert
	if d := casesOf(examples, "d"); len(d) != 0 {
		t.Fatalf("case d examples = %+v", d)
	}
	assertSkips(t, skips, map[string]int{SkipNoFailedApproach: 1, SkipAmbiguousFailedApproach: 1, SkipNoApproach: 1,
		SkipNoTriggerCounterpart: 2, SkipAmbiguousTriggerMatching: 1, SkipNoCounterpart: 4})
}

func TestPreferencePairsCasesCDPassTheBuild(t *testing.T) {
	// Arrange
	src := cdFixture()

	// Act
	out, res := fullBuild(t, src, preferencePairs{}, dataset.BuildOptions{Seed: 3, ValidationPercent: 40})

	// Assert
	lines := jsonLines(t, out.data())
	if len(lines) != 3 || res.Manifest.Counts.Examples != 3 {
		t.Fatalf("lines = %d, counts %+v", len(lines), res.Manifest.Counts)
	}
	for _, line := range lines {
		if len(line) != 3 || line["prompt"] == "" || line["chosen"] == line["rejected"] {
			t.Errorf("not a dpo line: %v", line)
		}
	}
	if res.Manifest.Recipe.Version != 2 {
		t.Errorf("recipe version = %d, want 2", res.Manifest.Recipe.Version)
	}
}

// cdFixture holds one pair of each of the cases c (decision, takeaway) and d.
func cdFixture() *fakeSource {
	src := newSource("alpha")
	src.decisions = []domain.Decision{
		rejectedDecision("alpha", "dec-no", "Keep the queue in memory", "Memory is fast.", "native-1", "queue"),
		decisionInSession("alpha", "dec-ok", "Store the queue in SQLite", "The queue must survive a restart of the worker.", "native-1", "queue"),
	}
	src.attempts = []domain.Attempt{attempt("alpha", "att-par", "Run the database packages in parallel",
		"Parallel runs are faster.", "Tests collided.", "They share one schema.")}
	src.takeaways = []domain.Takeaway{
		withSession(positiveTakeaway("alpha", "tk-ok", "Choosing the test database", "Use a fresh schema per package"), "native-2"),
		rejectedTakeaway(withSession(positiveTakeaway("alpha", "tk-no", "choosing the test DATABASE", "Reuse the developer database"), "native-2")),
		negativeTakeaway("alpha", "tk-neg", "Running the database integration tests", "Run them one package at a time", "att-par"),
		positiveTakeaway("alpha", "tk-pos", "Running the database integration tests", "Give each package its own schema"),
	}
	return src
}

func TestPreferencePairsCasesCDAreDeterministic(t *testing.T) {
	assertDeterministic(t, cdFixture(), preferencePairs{}, dataset.BuildOptions{})
}

func TestPreferencePairsCasesCDScrubAndConsent(t *testing.T) {
	// Arrange
	src := newSource("alpha", "corp")
	src.takeaways = []domain.Takeaway{
		withSession(positiveTakeaway("alpha", "tk-ok", "Mailing the report to "+plantedEmail, "Queue mail through the relay in "+plantedHome), "native-1"),
		rejectedTakeaway(withSession(positiveTakeaway("alpha", "tk-no", "mailing the REPORT to "+plantedEmail, "Send from the laptop of "+plantedEmail), "native-1")),
		withSession(positiveTakeaway("corp", "tk-corp-ok", "Vendor portal access", "Corporate answer kept"), "native-9"),
		rejectedTakeaway(withSession(positiveTakeaway("corp", "tk-corp-no", "vendor PORTAL access", "Corporate rejected answer"), "native-9")),
	}

	// Act
	out, res := fullBuild(t, src, preferencePairs{}, dataset.BuildOptions{Consent: dataset.AllowProjects("test", "alpha")})

	// Assert
	assertScrubbed(t, out)
	if strings.Contains(out.data(), "Corporate") || res.Manifest.Counts.Examples != 1 {
		t.Errorf("an unconsented project leaked: %s", out.data())
	}
}

func TestPreferencePairsCasesCDScaleLinearly(t *testing.T) {
	assertNearLinear(t, func(n int) {
		src := newSource("alpha")
		for i := range n / 2 {
			native := fmt.Sprintf("native-%05d", i)
			trigger := phrase(uint64(i)*5+1, 6)
			src.takeaways = append(src.takeaways,
				withSession(positiveTakeaway("alpha", fmt.Sprintf("tk-ok-%05d", i), trigger, phrase(uint64(i)*5+2, 8)), native),
				rejectedTakeaway(withSession(positiveTakeaway("alpha", fmt.Sprintf("tk-no-%05d", i), strings.ToUpper(trigger), phrase(uint64(i)*5+4, 8)), native)))
		}
		_, res := fullBuild(t, src, preferencePairs{}, dataset.BuildOptions{ValidationPercent: 10})
		if res.Manifest.Counts.Candidates == 0 {
			t.Error("no candidate")
		}
	})
}
