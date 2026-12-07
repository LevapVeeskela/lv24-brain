package recipes

import (
	"fmt"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestAttemptDiagnosisHappyPath(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	src.attempts = []domain.Attempt{attempt("alpha", "att-1", "Cache the index in memory",
		"Reads dominate, so a cache halves latency.", "Latency did not change.", "The index was already in the page cache.")}

	// Act
	examples, skips := collect(t, attemptDiagnosis{}, src, nil)

	// Assert
	if len(examples) != 1 {
		t.Fatalf("examples = %d, want 1", len(examples))
	}
	want := domain.DatasetExample{
		Sources:     []domain.DatasetSourceRef{{Kind: domain.DatasetKindAttempt, ProjectID: "alpha", ID: "att-1"}},
		System:      attemptSystem,
		Instruction: attemptInstruction,
		Input:       "Tried: Cache the index in memory\nHypothesis: Reads dominate, so a cache halves latency.",
		Output:      "Result: Latency did not change.\nReason: The index was already in the page cache.",
		Meta:        map[string]string{metaProject: "alpha"},
	}
	if fmt.Sprint(examples[0]) != fmt.Sprint(want) {
		t.Errorf("example =\n%#v\nwant\n%#v", examples[0], want)
	}
	assertSkips(t, skips, map[string]int{})
}

func TestAttemptDiagnosisSkipRulesAreCounted(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	old := attempt("alpha", "att-old", "Retry forever on conflict", "Conflicts are transient.", "Loops.", "")
	old.SupersededBy = "att-ok"
	src.attempts = []domain.Attempt{
		attempt("alpha", "att-ok", "Retry three times on conflict", "Most conflicts clear quickly.", "", "A rebase loop needs a cap."),
		attempt("alpha", "att-nohyp", "Skip the lock", "", "Data raced.", "Two writers."),
		attempt("alpha", "att-noout", "Batch the writes", "Fewer commits are faster.", " ", ""),
		old,
	}

	// Act
	out, res := fullBuild(t, src, attemptDiagnosis{}, dataset.BuildOptions{})

	// Assert
	if n := len(jsonLines(t, out.data())); n != 1 {
		t.Fatalf("lines = %d, want 1", n)
	}
	assertSkips(t, res.Manifest.Counts.Skipped, map[string]int{SkipNoHypothesis: 1, SkipNoOutcome: 1, SkipPairOnly: 1})
	if !strings.Contains(out.data(), "Reason: A rebase loop needs a cap.") || strings.Contains(out.data(), "Result:") {
		t.Errorf("output must hold only the reason: %s", out.data())
	}
}

func TestAttemptDiagnosisIsDeterministic(t *testing.T) {
	src := newSource("alpha", "beta")
	for i := range 30 {
		p := []string{"alpha", "beta"}[i%2]
		src.attempts = append(src.attempts, attempt(p, fmt.Sprintf("att-%02d", i), phrase(uint64(i)*5+1, 4),
			phrase(uint64(i)*5+2, 12), phrase(uint64(i)*5+3, 8), phrase(uint64(i)*5+4, 8)))
	}
	assertDeterministic(t, src, attemptDiagnosis{}, dataset.BuildOptions{})
}

func TestAttemptDiagnosisScrubsAndHonoursConsent(t *testing.T) {
	// Arrange
	src := newSource("alpha", "corp")
	src.attempts = []domain.Attempt{
		attempt("alpha", "att-1", "Send alerts to "+plantedEmail, "The hook in "+plantedHome+" can mail.", "Mail bounced for "+plantedEmail+".", "Relay blocked."),
		attempt("corp", "att-2", "Vendor gateway retry", "Corporate gateway hypothesis.", "Failed.", "Quota."),
	}

	// Act
	out, res := fullBuild(t, src, attemptDiagnosis{}, dataset.BuildOptions{Consent: dataset.AllowProjects("test", "alpha")})

	// Assert
	assertScrubbed(t, out)
	if strings.Contains(out.data(), "Vendor") || res.Manifest.Counts.Examples != 1 {
		t.Errorf("an unconsented project leaked: %s", out.data())
	}
}

func TestAttemptDiagnosisScalesLinearly(t *testing.T) {
	assertNearLinear(t, func(n int) {
		src := newSource("alpha", "beta")
		for i := range n {
			p := src.projects[i%2].ID
			src.attempts = append(src.attempts, attempt(p, fmt.Sprintf("att-%05d", i), phrase(uint64(i)*9+1, 5),
				phrase(uint64(i)*9+2, 14), phrase(uint64(i)*9+3, 10), phrase(uint64(i)*9+4, 10)))
		}
		_, res := fullBuild(t, src, attemptDiagnosis{}, dataset.BuildOptions{ValidationPercent: 10})
		if res.Manifest.Counts.Candidates != n {
			t.Errorf("candidates = %d, want %d", res.Manifest.Counts.Candidates, n)
		}
	})
}
