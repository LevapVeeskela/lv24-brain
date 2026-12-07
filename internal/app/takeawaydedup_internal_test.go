package app

import (
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// takeawayLabelledPair is one hand-labelled pair of the threshold table.
type takeawayLabelledPair struct {
	name       string
	a, b       [2]string // trigger, recommendation
	want       takeawayRelation
	exact      bool // the pair is decided by exact normalised equality
	gatedShort bool // a short or unsegmented text: Jaccard is never consulted
	// knownMiss marks a pair a person would call a repeat that the matcher
	// misses by design; it is kept out of the measured band.
	knownMiss bool
}

const (
	pgTrigger = "Running the Postgres integration packages in parallel"
	pgAdvice  = "Run them with -p 1 because the packages share one database"
	ruTrigger = "Запуск интеграционных тестов Postgres параллельно"
	ruAdvice  = "Запускать их с флагом -p 1, потому что пакеты делят одну базу"
)

func takeawayLabelledPairs() []takeawayLabelledPair {
	return []takeawayLabelledPair{
		{name: "en one word replaced", a: [2]string{pgTrigger, pgAdvice},
			b: [2]string{pgTrigger, "Run them with -p 1 since the packages share one database"}, want: takeawayRepeat},
		{name: "en word added and dropped",
			a:    [2]string{"Editing the generated SVG diagrams by hand", "Regenerate them from the mmd sources with the diagram tool"},
			b:    [2]string{"Editing generated SVG diagrams by hand", "Always regenerate them from the mmd sources with the diagram tool"},
			want: takeawayRepeat},
		{name: "en case and punctuation only",
			a:    [2]string{"Before tagging a release", "Bump the Python package version first!"},
			b:    [2]string{"before tagging a release", "bump the python package version first"},
			want: takeawayRepeat, exact: true},
		{name: "en different topic", a: [2]string{pgTrigger, pgAdvice},
			b:    [2]string{"Building the Windows launcher binary", "Use the windowsgui linker flag so no console window flashes"},
			want: takeawayUnrelated},
		{name: "en same trigger different advice", a: [2]string{pgTrigger, pgAdvice},
			b:    [2]string{"Running the Postgres integration packages on CI", "Start a fresh container per job and pass the DSN through the environment"},
			want: takeawayUnrelated},
		{name: "en paraphrase below threshold (known miss)", a: [2]string{pgTrigger, pgAdvice},
			b:    [2]string{"When the Postgres integration packages run in parallel", "Use -p 1; all packages share a single database"},
			want: takeawayUnrelated, knownMiss: true},
		{name: "en can versus cannot",
			a:    [2]string{"Deploying the engine to the staging server on Fridays", "You can roll back the release with the previous container image"},
			b:    [2]string{"Deploying the engine to the staging server on Fridays", "You cannot roll back the release with the previous container image"},
			want: takeawayNegated},
		{name: "en can versus can't",
			a:    [2]string{"Deploying the engine to the staging server on Fridays", "You can roll back the release with the previous container image"},
			b:    [2]string{"Deploying the engine to the staging server on Fridays", "You can't roll back the release with the previous container image"},
			want: takeawayNegated},
		{name: "en does versus doesn't",
			a:    [2]string{"Running go vet on the generated mock packages", "The check does report the unused results in the mocks"},
			b:    [2]string{"Running go vet on the generated mock packages", "The check doesn't report the unused results in the mocks"},
			want: takeawayNegated},
		{name: "en don't versus do not",
			a:    [2]string{"Pushing after a rebase conflict in the data repository", "Don't force push the branch to overwrite the remote history"},
			b:    [2]string{"Pushing after a rebase conflict in the data repository", "Do not force push the branch to overwrite the remote history"},
			want: takeawayRepeat},
		{name: "en never versus do not",
			a:    [2]string{"Pushing after a rebase conflict in the data repository", "Never force push the branch to overwrite the remote history"},
			b:    [2]string{"Pushing after a rebase conflict in the data repository", "Do not force push the branch to overwrite the remote history"},
			want: takeawayRepeat},
		{name: "en neither versus none",
			a:    [2]string{"Choosing a merge strategy for the takeaway files", "Neither side wins the status when both sides changed it"},
			b:    [2]string{"Choosing a merge strategy for the takeaway files", "None of the sides wins the status when both sides changed it"},
			want: takeawayRepeat},
		{name: "en negation do not",
			a:    [2]string{"Staging files on Windows after a case-only rename", "Use git add with core.ignorecase false so the new path is recorded"},
			b:    [2]string{"Staging files on Windows after a case-only rename", "Do not use git add with core.ignorecase false so the new path is recorded"},
			want: takeawayNegated},
		{name: "en negation never",
			a:    [2]string{"Pushing after a rebase conflict in the data repository", "Force push the branch to overwrite the remote history"},
			b:    [2]string{"Pushing after a rebase conflict in the data repository", "Never force push the branch to overwrite the remote history"},
			want: takeawayNegated},
		{name: "en negation don't",
			a:    [2]string{"Pushing after a rebase conflict in the data repository", "Retry the fetch and rebase before you push the branch again"},
			b:    [2]string{"Pushing after a rebase conflict in the data repository", "Don't retry the fetch and rebase before you push the branch again"},
			want: takeawayNegated},
		{name: "en short texts differ", a: [2]string{"Flaky tests", "Rerun them once"},
			b: [2]string{"Flaky tests", "Rerun them twice"}, want: takeawayUnrelated, gatedShort: true},
		{name: "en short texts equal", a: [2]string{"Flaky tests", "Rerun them once"},
			b: [2]string{"flaky tests.", "Rerun them, once"}, want: takeawayRepeat, exact: true},
		{name: "ru two words replaced", a: [2]string{ruTrigger, ruAdvice},
			b: [2]string{ruTrigger, "Запускать их с флагом -p 1, так как пакеты делят одну базу"}, want: takeawayRepeat},
		{name: "ru negation не", a: [2]string{ruTrigger, ruAdvice},
			b: [2]string{ruTrigger, "Не запускать их с флагом -p 1, потому что пакеты делят одну базу"}, want: takeawayNegated},
		{name: "ru negation нельзя", a: [2]string{ruTrigger, ruAdvice},
			b: [2]string{ruTrigger, "Нельзя запускать их с флагом -p 1, потому что пакеты делят одну базу"}, want: takeawayNegated},
		{name: "ru different topic", a: [2]string{ruTrigger, ruAdvice},
			b:    [2]string{"Ручное редактирование сгенерированных диаграмм", "Перегенерировать их из исходников mmd инструментом для диаграмм"},
			want: takeawayUnrelated},
		{name: "ru yo folded", a: [2]string{"Ещё раз проверить сборку перед релизом", "Запустить полный набор тестов пакета app"},
			b:    [2]string{"Еще раз проверить сборку перед релизом", "Запустить полный набор тестов пакета app"},
			want: takeawayRepeat, exact: true},
		{name: "cjk near but not equal", a: [2]string{"并行运行集成测试的时候", "使用单个进程运行所有的测试包"},
			b: [2]string{"并行运行集成测试的时候", "使用单个进程运行全部的测试包"}, want: takeawayUnrelated, gatedShort: true},
		{name: "cjk exact", a: [2]string{"并行运行集成测试的时候", "使用单个进程运行所有的测试包"},
			b: [2]string{"并行运行集成测试的时候。", "使用单个进程运行所有的测试包"}, want: takeawayRepeat, exact: true},
	}
}

func TestTakeawayMatcherLabelledPairs(t *testing.T) {
	// Arrange
	pairs := takeawayLabelledPairs()
	minPositive, maxNegative := 1.0, 0.0
	for _, pair := range pairs {
		t.Run(pair.name, func(t *testing.T) {
			a, b := newTakeawayText(pair.a[0], pair.a[1]), newTakeawayText(pair.b[0], pair.b[1])
			// Act
			got, _ := relateTakeawayTexts(a, b)
			reverse, _ := relateTakeawayTexts(b, a)
			// Assert
			score := jaccard(a.words, b.words)
			t.Logf("jaccard=%.2f distance=%d relation=%d", score, domain.HammingDistance(a.sketch, b.sketch), got)
			if got != pair.want || reverse != got {
				t.Fatalf("relation = %d (reverse %d), want %d", got, reverse, pair.want)
			}
			if pair.exact || pair.gatedShort || pair.knownMiss {
				return
			}
			if pair.want == takeawayUnrelated {
				maxNegative = max(maxNegative, score)
			} else {
				minPositive = min(minPositive, score)
			}
		})
	}
	// The threshold sits strictly between the labelled classes.
	if !(maxNegative < takeawayJaccardThreshold && takeawayJaccardThreshold <= minPositive) {
		t.Errorf("threshold %.2f outside the measured band (max negative %.2f, min positive %.2f)",
			takeawayJaccardThreshold, maxNegative, minPositive)
	}
	t.Logf("measured band: max negative %.2f, min positive %.2f", maxNegative, minPositive)
}

func TestTakeawayNegationList(t *testing.T) {
	for _, word := range []string{"not", "no", "never", "nor", "neither", "none", "cannot", "don't", "don’t", "doesn't",
		"isn't", "can't", "won't", "shouldn't", "didn't", "without", "не", "нет", "никогда", "без", "нельзя"} {
		if !newTakeawayText(word, "").negated {
			t.Errorf("%q is not recognised as a negation after normalisation", word)
		}
	}
	if isTakeawayNegation("now") || isTakeawayNegation("can") || isTakeawayNegation("нужно") {
		t.Error("a non-negation word was taken for a negation")
	}
}

func matcherTakeaway(id, projectID string, polarity domain.TakeawayPolarity, status domain.TakeawayStatus,
	trigger, recommendation string, created time.Time) domain.Takeaway {
	scope := domain.TakeawayScopeProject
	if projectID == "" {
		scope = domain.TakeawayScopeGlobal
	}
	return domain.Takeaway{ID: id, ProjectID: projectID, Scope: scope, Polarity: polarity, Status: status,
		Trigger: trigger, Recommendation: recommendation, CreatedAt: created, UpdatedAt: created}
}

func TestTakeawayContradictionPairs(t *testing.T) {
	// Arrange
	day := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	const (
		negated = "Do not use git add with core.ignorecase false so the new path is recorded"
		advice  = "Use git add with core.ignorecase false so the new path is recorded"
		trigger = "Staging files on Windows after a case-only rename"
	)
	takeaways := []domain.Takeaway{
		// a and c: opposite polarity, same recommendation: they agree.
		matcherTakeaway("tk-c", "demo", domain.TakeawayNegative, domain.TakeawayProposed, pgTrigger, pgAdvice, day.Add(2*time.Hour)),
		matcherTakeaway("tk-a", "demo", domain.TakeawayPositive, domain.TakeawayAccepted, pgTrigger, pgAdvice, day),
		// b (global) and d: same polarity, one side negated: a contradiction.
		matcherTakeaway("tk-b", "", domain.TakeawayPositive, domain.TakeawayProposed, trigger, advice, day.Add(time.Hour)),
		matcherTakeaway("tk-d", "demo", domain.TakeawayPositive, domain.TakeawayAccepted, trigger, negated, day.Add(3*time.Hour)),
		// e: another project; relatable only with the global b, and agrees with it.
		matcherTakeaway("tk-e", "other", domain.TakeawayNegative, domain.TakeawayAccepted, trigger, advice, day.Add(4*time.Hour)),
		// Retired and rejected never take part.
		matcherTakeaway("tk-f", "demo", domain.TakeawayNegative, domain.TakeawayRetired, trigger, negated, day.Add(5*time.Hour)),
		matcherTakeaway("tk-g", "demo", domain.TakeawayNegative, domain.TakeawayRejected, trigger, negated, day.Add(6*time.Hour)),
		// h repeats a: a duplicate, not a contradiction.
		matcherTakeaway("tk-h", "demo", domain.TakeawayPositive, domain.TakeawayProposed, pgTrigger, pgAdvice, day.Add(7*time.Hour)),
		// i: opposite polarity and one side negated against b: a contradiction;
		// against d (both negated): no.
		matcherTakeaway("tk-i", "demo", domain.TakeawayNegative, domain.TakeawayProposed, trigger, negated, day.Add(8*time.Hour)),
	}
	// Act
	pairs := takeawayContradictionPairs(takeaways)
	// Assert
	var got [][2]string
	for _, pair := range pairs {
		got = append(got, [2]string{pair[0].ID, pair[1].ID})
	}
	want := [][2]string{{"tk-b", "tk-d"}, {"tk-b", "tk-i"}}
	if len(got) != len(want) {
		t.Fatalf("pairs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("pairs = %v, want %v", got, want)
		}
	}
}

func TestFindTakeawayRepeatPrefersRejectedAndSkipsRetired(t *testing.T) {
	day := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	draft := matcherTakeaway("tk-new", "demo", domain.TakeawayNegative, domain.TakeawayProposed, pgTrigger, pgAdvice, day)
	retired := matcherTakeaway("tk-r", "demo", domain.TakeawayNegative, domain.TakeawayRetired, pgTrigger, pgAdvice, day)
	if match := findTakeawayRepeat(draft, []domain.Takeaway{retired}); match.found {
		t.Fatalf("retired takeaway matched: %+v", match)
	}
	live := matcherTakeaway("tk-l", "demo", domain.TakeawayNegative, domain.TakeawayAccepted, pgTrigger, pgAdvice, day)
	rejected := matcherTakeaway("tk-x", "demo", domain.TakeawayNegative, domain.TakeawayRejected, pgTrigger, pgAdvice, day)
	if match := findTakeawayRepeat(draft, []domain.Takeaway{live, rejected}); !match.rejected || match.takeaway.ID != "tk-x" {
		t.Fatalf("match = %+v, want the rejected one", match)
	}
	otherPolarity := matcherTakeaway("tk-p", "demo", domain.TakeawayPositive, domain.TakeawayAccepted, pgTrigger, pgAdvice, day)
	global := matcherTakeaway("tk-g", "", domain.TakeawayNegative, domain.TakeawayAccepted, pgTrigger, pgAdvice, day)
	if match := findTakeawayRepeat(draft, []domain.Takeaway{otherPolarity, global}); match.found {
		t.Fatalf("match across polarity or scope = %+v", match)
	}
}
