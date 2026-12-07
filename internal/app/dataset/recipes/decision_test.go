package recipes

import (
	"fmt"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestDecisionRationaleHappyPath(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	d := acceptedDecision("alpha", "dec-1", "Use a write-ahead journal", "Crashes lose queued writes during sync.")
	d.Alternatives = []string{"keep the in-memory queue", " ", "write directly to git"}
	d.Consequences = []string{"one extra fsync per write", "replay on start"}
	src.decisions = []domain.Decision{d}

	// Act
	examples, skips := collect(t, decisionRationale{}, src, nil)

	// Assert
	if len(examples) != 1 {
		t.Fatalf("examples = %d, want 1", len(examples))
	}
	got := examples[0]
	want := domain.DatasetExample{
		Sources:     []domain.DatasetSourceRef{{Kind: domain.DatasetKindDecision, ProjectID: "alpha", ID: "dec-1"}},
		System:      decisionSystem,
		Instruction: decisionInstruction,
		Input:       "Context:\nCrashes lose queued writes during sync.\n\nAlternatives:\n- keep the in-memory queue\n- write directly to git",
		Output:      "Decision: Use a write-ahead journal\n\nConsequences:\n- one extra fsync per write\n- replay on start",
		Meta:        map[string]string{metaProject: "alpha"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("example =\n%#v\nwant\n%#v", got, want)
	}
	assertSkips(t, skips, map[string]int{})
}

func TestDecisionRationaleSkipRulesAreCounted(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	src.decisions = []domain.Decision{
		acceptedDecision("alpha", "dec-ok", "Keep the journal format", "The format is stable and tooling depends on it."),
		acceptedDecision("alpha", "dec-noctx", "Adopt the new parser", "  "),
		acceptedDecision("alpha", "dec-nochoice", "Parser", "Context about the parser choice and its costs."),
		supersededDecision("alpha", "dec-old", "Write a custom parser", "Old context about the parser approach.", "dec-ok"),
	}

	// Act
	out, res := fullBuild(t, src, decisionRationale{}, dataset.BuildOptions{})

	// Assert
	lines := jsonLines(t, out.data())
	if len(lines) != 1 {
		t.Fatalf("lines = %d, want 1: %s", len(lines), out.data())
	}
	assertSkips(t, res.Manifest.Counts.Skipped, map[string]int{SkipNoContext: 1, SkipNoChoice: 1, SkipPairOnly: 1})
	if strings.Contains(out.data(), "custom parser") {
		t.Error("a superseded decision became an example")
	}
	if !strings.Contains(string(out.files[dataset.PathManifest]), `"skipped"`) {
		t.Error("manifest has no skipped counts")
	}
}

func TestDecisionRationaleIsDeterministic(t *testing.T) {
	src := newSource("alpha", "beta")
	for i := range 30 {
		p := []string{"alpha", "beta"}[i%2]
		src.decisions = append(src.decisions, acceptedDecision(p, fmt.Sprintf("dec-%02d", i), phrase(uint64(i)*3+1, 5), phrase(uint64(i)*3+2, 16)))
	}
	assertDeterministic(t, src, decisionRationale{}, dataset.BuildOptions{})
}

func TestDecisionRationaleScrubsEveryField(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	d := acceptedDecision("alpha", "dec-1", "Mail the report to "+plantedEmail, "The script lives in "+plantedHome+" and mails "+plantedEmail+".")
	d.Alternatives = []string{"store it under " + plantedHome}
	d.Consequences = []string{"replies go to " + plantedEmail}
	src.decisions = []domain.Decision{d}

	// Act
	out, _ := fullBuild(t, src, decisionRationale{}, dataset.BuildOptions{})

	// Assert
	assertScrubbed(t, out)
}

func TestDecisionRationaleHonoursConsent(t *testing.T) {
	// Arrange
	src := newSource("alpha", "corp")
	src.decisions = []domain.Decision{
		acceptedDecision("alpha", "dec-a", "Use the open journal", "Personal project context for the journal."),
		acceptedDecision("corp", "dec-c", "Use the vendor queue", "Corporate secret roadmap context."),
	}

	// Act
	out, res := fullBuild(t, src, decisionRationale{}, dataset.BuildOptions{Consent: dataset.AllowProjects("test", "alpha")})

	// Assert
	if strings.Contains(out.data(), "vendor queue") || strings.Contains(out.data(), "Corporate") {
		t.Errorf("an unconsented project leaked: %s", out.data())
	}
	if res.Manifest.Counts.Examples != 1 {
		t.Errorf("examples = %d, want 1", res.Manifest.Counts.Examples)
	}
}

func TestDecisionRationaleScalesLinearly(t *testing.T) {
	assertNearLinear(t, func(n int) {
		src := newSource("alpha", "beta", "gamma")
		for i := range n {
			p := src.projects[i%3].ID
			src.decisions = append(src.decisions, acceptedDecision(p, fmt.Sprintf("dec-%05d", i), phrase(uint64(i)*7+1, 6), phrase(uint64(i)*7+3, 24)))
		}
		_, res := fullBuild(t, src, decisionRationale{}, dataset.BuildOptions{ValidationPercent: 10})
		if res.Manifest.Counts.Candidates != n {
			t.Errorf("candidates = %d, want %d", res.Manifest.Counts.Candidates, n)
		}
	})
}

func TestRecognisableChoice(t *testing.T) {
	cases := map[string]bool{"Use Postgres": true, "Parser": false, "PostgreSQL": true, "-- --": false, "": false,
		"Ship v2 now": true, "使用数据库": true, "数据": false, "ใช้ฐานข้อมูล": true}
	for title, want := range cases {
		if got := recognisableChoice(title); got != want {
			t.Errorf("recognisableChoice(%q) = %v, want %v", title, got, want)
		}
	}
}
