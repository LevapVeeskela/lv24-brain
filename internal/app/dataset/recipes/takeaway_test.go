package recipes

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

func tkRef(project, id string, role domain.DatasetSourceRole) domain.DatasetSourceRef {
	return domain.DatasetSourceRef{Kind: domain.DatasetKindTakeaway, ProjectID: project, ID: id, Role: role}
}

func TestTakeawaysSFTHappyPath(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	src.projects[0].Name = "Alpha Service"
	pos := positiveTakeaway("alpha", "tk-pos", "Running the integration packages", "Run them with -p 1")
	pos.Category = domain.TakeawayTooling
	pos.Seen, pos.Helpful = 3, domain.TakeawayHelpful{Up: 2, Down: 1}
	neg := withSession(negativeTakeaway("alpha", "tk-neg", "Editing generated files by hand", "Change the template and regenerate"), "native-1")
	src.takeaways = []domain.Takeaway{pos, neg}

	// Act
	examples, skips := collect(t, takeawaysSFT{}, src, nil)

	// Assert
	if len(examples) != 2 {
		t.Fatalf("examples = %d, want 2", len(examples))
	}
	wantNeg := domain.DatasetExample{
		Sources:     []domain.DatasetSourceRef{tkRef("alpha", "tk-neg", "")},
		GroupKeys:   []string{"session:alpha\x00native-1"},
		Weight:      1,
		System:      takeawaySystem,
		Instruction: takeawayInstruction,
		Input:       "Project: Alpha Service\nSituation: Editing generated files by hand",
		Output:      "When: Editing generated files by hand\nDo instead: Change the template and regenerate",
		Meta:        map[string]string{metaProject: "alpha", metaPolarity: "negative", metaCategory: ""},
	}
	wantPos := domain.DatasetExample{
		Sources:     []domain.DatasetSourceRef{tkRef("alpha", "tk-pos", "")},
		Weight:      1.75,
		System:      takeawaySystem,
		Instruction: takeawayInstruction,
		Input:       "Project: Alpha Service; area: tooling\nSituation: Running the integration packages",
		Output:      "Do: Run them with -p 1",
		Meta:        map[string]string{metaProject: "alpha", metaPolarity: "positive", metaCategory: "tooling"},
	}
	if fmt.Sprint(examples[0]) != fmt.Sprint(wantNeg) {
		t.Errorf("negative =\n%#v\nwant\n%#v", examples[0], wantNeg)
	}
	if fmt.Sprint(examples[1]) != fmt.Sprint(wantPos) {
		t.Errorf("positive =\n%#v\nwant\n%#v", examples[1], wantPos)
	}
	assertSkips(t, skips, map[string]int{})
}

func TestTakeawaysSFTSkipRulesAreCounted(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	rejected := positiveTakeaway("alpha", "tk-rej", "Rejected trigger text", "Rejected recommendation text")
	rejected.Status = domain.TakeawayRejected
	retired := positiveTakeaway("alpha", "tk-ret", "Retired trigger text", "Retired recommendation text")
	retired.Status = domain.TakeawayRetired
	proposed := positiveTakeaway("alpha", "tk-prop", "Proposed trigger text", "Proposed recommendation text")
	proposed.Status = domain.TakeawayProposed
	downVoted := positiveTakeaway("alpha", "tk-down", "Down-voted trigger text", "Down-voted recommendation text")
	downVoted.Helpful = domain.TakeawayHelpful{Up: 1, Down: 3}
	barely := positiveTakeaway("alpha", "tk-barely", "Barely voted trigger text", "Barely voted recommendation text")
	barely.Helpful = domain.TakeawayHelpful{Up: 1, Down: 2}
	src.takeaways = []domain.Takeaway{
		positiveTakeaway("alpha", "tk-ok", "Writing the changelog", "Group entries by package"),
		positiveTakeaway("alpha", "tk-notrig", "  ", "A recommendation without trigger"),
		negativeTakeaway("alpha", "tk-norec", "A trigger without recommendation", ""),
		rejected, retired, proposed, downVoted, barely,
	}

	// Act
	out, res := fullBuild(t, src, takeawaysSFT{}, dataset.BuildOptions{Filter: domain.DatasetFilter{IncludeProposed: true}})

	// Assert: tk-ok and tk-barely (net -1) stay.
	if n := len(jsonLines(t, out.data())); n != 2 {
		t.Fatalf("lines = %d, want 2: %s", n, out.data())
	}
	assertSkips(t, res.Manifest.Counts.Skipped, map[string]int{SkipPairOnly: 2, SkipNotAccepted: 1, SkipNoTrigger: 1,
		SkipNoRecommendation: 1, SkipDownVoted: 1})
}

func TestTakeawayWeightIsBoundedAndMonotonic(t *testing.T) {
	weight := func(seen, up, down int) float64 {
		return takeawayWeight(domain.Takeaway{Seen: seen, Helpful: domain.TakeawayHelpful{Up: up, Down: down}})
	}
	prev := 0.0
	for seen := -3; seen <= 40; seen++ {
		w := weight(seen, 0, 0)
		if w < prev {
			t.Errorf("weight fell from %v to %v at seen %d", prev, w, seen)
		}
		prev = w
	}
	prev = 0
	for net := -40; net <= 40; net++ {
		w := weight(1, max(net, 0), max(-net, 0))
		if w < prev {
			t.Errorf("weight fell from %v to %v at net %d", prev, w, net)
		}
		prev = w
	}
	for _, c := range [][3]int{{0, 0, 0}, {1 << 30, 1 << 30, 0}, {0, 0, 1 << 30}, {-1 << 30, -5, 9}} {
		w := weight(c[0], c[1], c[2])
		if math.IsNaN(w) || math.IsInf(w, 0) || w < takeawayMinWeight || w > takeawayMaxWeight {
			t.Errorf("weight(%v) = %v out of [%v, %v]", c, w, takeawayMinWeight, takeawayMaxWeight)
		}
	}
	if weight(1, 0, 0) != takeawayBaseWeight {
		t.Errorf("a takeaway seen once without votes weighs %v, want %v", weight(1, 0, 0), takeawayBaseWeight)
	}
}

func TestTakeawaysSFTIsDeterministic(t *testing.T) {
	src := newSource("alpha", "beta")
	for i := range 30 {
		p := []string{"alpha", "beta"}[i%2]
		tk := positiveTakeaway(p, fmt.Sprintf("tk-%02d", i), phrase(uint64(i)*3+1, 6), phrase(uint64(i)*3+2, 8))
		if i%3 == 0 {
			tk.Polarity = domain.TakeawayNegative
		}
		tk.Seen = i % 5
		src.takeaways = append(src.takeaways, withSession(tk, fmt.Sprintf("native-%d", i%4)))
	}
	assertDeterministic(t, src, takeawaysSFT{}, dataset.BuildOptions{})
}

func TestTakeawaysSFTScrubsAndHonoursConsent(t *testing.T) {
	// Arrange
	src := newSource("alpha", "corp")
	src.takeaways = []domain.Takeaway{
		positiveTakeaway("alpha", "tk-1", "Mailing reports to "+plantedEmail+" from "+plantedHome, "Send them through the relay queue"),
		positiveTakeaway("alpha", "tk-2", "Calling the hosting API with "+plantedToken, "Load the token from the credential store"),
		positiveTakeaway("corp", "tk-3", "Vendor gateway retries", "Corporate gateway advice"),
	}
	consent := dataset.AllowProjects("test", "alpha")

	// Act
	out, res := fullBuild(t, src, takeawaysSFT{}, dataset.BuildOptions{Consent: consent})
	strictOut, strictRes := fullBuild(t, src, takeawaysSFT{}, dataset.BuildOptions{Consent: consent, Scrub: scrub.Options{Strict: true}})

	// Assert
	assertScrubbed(t, out)
	if strings.Contains(out.data(), plantedToken) || !strings.Contains(out.data(), "<SECRET_") {
		t.Errorf("the token survived: %s", out.data())
	}
	if strings.Contains(out.data(), "Vendor") || res.Manifest.Counts.Examples != 2 {
		t.Errorf("an unconsented project leaked: %s", out.data())
	}
	if strictRes.Manifest.Counts.Examples != 1 || strictRes.Manifest.Counts.RejectedByRule[dataset.RuleScrubRefused] != 1 ||
		strings.Contains(strictOut.data(), "hosting API") {
		t.Errorf("strict mode kept the token example: %+v %s", strictRes.Manifest.Counts, strictOut.data())
	}
}

func TestTakeawaysSFTScalesLinearly(t *testing.T) {
	assertNearLinear(t, func(n int) {
		src := newSource("alpha", "beta")
		for i := range n {
			p := src.projects[i%2].ID
			src.takeaways = append(src.takeaways, positiveTakeaway(p, fmt.Sprintf("tk-%05d", i), phrase(uint64(i)*7+1, 7), phrase(uint64(i)*7+2, 9)))
		}
		_, res := fullBuild(t, src, takeawaysSFT{}, dataset.BuildOptions{ValidationPercent: 10})
		if res.Manifest.Counts.Candidates != n {
			t.Errorf("candidates = %d, want %d", res.Manifest.Counts.Candidates, n)
		}
	})
}

func TestRegistryHoldsAllSevenRecipesOnce(t *testing.T) {
	// Arrange
	want := []string{decisionRationaleName, attemptDiagnosisName, preferencePairsName, retrievalTripletsName,
		takeawaysSFTName, handoffSummarisationName, sessionTrajectoriesName}

	// Act
	names := Registry().Names()
	mu.Lock()
	counts := map[string]int{}
	for _, r := range all {
		counts[r.Name()]++
	}
	mu.Unlock()
	var cases []string
	for _, c := range sortedPairCases() {
		cases = append(cases, c.Name())
	}

	// Assert
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("names = %v, want %v", names, want)
	}
	for _, name := range want {
		if counts[name] != 1 {
			t.Errorf("recipe %s registered %d times", name, counts[name])
		}
	}
	if strings.Join(cases, ",") != "a,b,c,d" {
		t.Errorf("preference-pairs cases = %v, want a,b,c,d", cases)
	}
	if preferencePairsVersion != 2 {
		t.Errorf("preference-pairs version = %d, want 2 after cases c and d", preferencePairsVersion)
	}
}
