package dataset_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

func buildErr(t *testing.T, s dataset.RecordSource, recipe dataset.Recipe, opts dataset.BuildOptions) error {
	t.Helper()
	opts.Recipe = recipe.Name()
	if opts.Consent.Allow == nil {
		opts.Consent = allowAll()
	}
	_, err := dataset.Build(context.Background(), s, registry(t, recipe), newMemDir(), opts)
	return err
}

// Item 1: a pair-only record must not leak through the rejected role.
func TestRejectedRoleCannotLeakPairOnlyText(t *testing.T) {
	s := qualitySource()
	s.decisions[4].Context = "the superseded context that must stay rejected"
	rejected := domain.DatasetSourceRef{Kind: domain.DatasetKindDecision, ProjectID: "alpha", ID: "d0", Role: domain.DatasetSourceRejected}
	tests := []struct {
		name    string
		shape   domain.DatasetShape
		example domain.DatasetExample
	}{
		{"instruction with a rejected source", domain.DatasetShapeInstruction, domain.DatasetExample{
			Sources: []domain.DatasetSourceRef{src("d1")[0], rejected}, Instruction: "Context?", Output: s.decisions[4].Context}},
		{"rejected text in the prompt", domain.DatasetShapePreference, domain.DatasetExample{
			Sources: []domain.DatasetSourceRef{src("d1")[0], rejected},
			Prompt:  "Given " + s.decisions[4].Context + ", which?", Chosen: "the new one", Rejected: "the old one"}},
		{"rejected text in meta", domain.DatasetShapePreference, domain.DatasetExample{
			Sources: []domain.DatasetSourceRef{src("d1")[0], rejected},
			Prompt:  "Which?", Chosen: "the new one", Rejected: "the old one", Meta: map[string]string{"note": s.decisions[4].Context}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := buildErr(t, s, listRecipe(tt.shape, tt.example), dataset.BuildOptions{})
			if !errors.Is(err, dataset.ErrRecipeContract) {
				t.Fatalf("err = %v, want a recipe error", err)
			}
		})
	}
	// The legitimate pair still builds.
	ok := domain.DatasetExample{Sources: []domain.DatasetSourceRef{src("d1")[0], rejected},
		Prompt: "Which context applies?", Chosen: "the new one", Rejected: s.decisions[4].Context}
	if err := buildErr(t, s, listRecipe(domain.DatasetShapePreference, ok), dataset.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
}

// A rejected text that is also text of a primary source of the same example
// reveals nothing new; a rejected text only partly covered by it still fails.
func TestRejectedTextContainedInAPrimarySource(t *testing.T) {
	s := qualitySource()
	s.decisions[0].Context = "run the integration packages one at a time on the build agent"
	s.decisions[4].Context = "run the integration packages one at a time"
	rejected := domain.DatasetSourceRef{Kind: domain.DatasetKindDecision, ProjectID: "alpha", ID: "d0", Role: domain.DatasetSourceRejected}
	pairFor := func(primary, prompt string) domain.DatasetExample {
		return domain.DatasetExample{Sources: []domain.DatasetSourceRef{src(primary)[0], rejected},
			Prompt: prompt, Chosen: "the new one", Rejected: "the old one"}
	}
	tests := []struct {
		name    string
		example domain.DatasetExample
		wantErr bool
	}{
		{"equal to a primary text in the prompt", pairFor("d1", "Given "+s.decisions[0].Context+", which?"), false},
		{"in no primary source", pairFor("d2", "Given "+s.decisions[4].Context+", which?"), true},
		{"partly overlapping a primary text", func() domain.DatasetExample {
			s.decisions[2].Context = "run the integration packages in parallel"
			return pairFor("d3", "Given "+s.decisions[4].Context+", which?")
		}(), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			err := buildErr(t, s, listRecipe(domain.DatasetShapePreference, tt.example), dataset.BuildOptions{})

			// Assert
			if tt.wantErr != errors.Is(err, dataset.ErrRecipeContract) || (!tt.wantErr && err != nil) {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if tt.wantErr && !strings.Contains(err.Error(), "appears outside the rejected field") {
				t.Fatalf("err = %v, want the rejected-text error", err)
			}
		})
	}
}

// Item 2: meta keys are static identifiers and never reserved.
func TestMetaKeysAreChecked(t *testing.T) {
	for _, key := range []string{"alice@example.com", `C:\Users\alice-dev`, "Upper", "id", "group", "tokens", strings.Repeat("k", 33)} {
		ex := instr("d1", "Explain the cache.", "an answer here")
		ex.Meta = map[string]string{key: "v"}
		err := buildErr(t, qualitySource(), listRecipe(domain.DatasetShapeInstruction, ex), dataset.BuildOptions{})
		if !errors.Is(err, dataset.ErrRecipeContract) {
			t.Fatalf("key %q: err = %v", key, err)
		}
		if strings.Contains(err.Error(), key) && len(key) > 6 {
			t.Fatalf("the error repeats the key %q", key)
		}
	}
}

// failingDir fails while writing one file and records aborts.
type failingDir struct {
	*memDir
	failOn    string
	aborted   []string
	committed bool
	dirAbort  bool
}

type failingFile struct {
	dir  *failingDir
	name string
	n    int
}

func (f *failingFile) Write(p []byte) (int, error) {
	f.n += len(p)
	if f.name == f.dir.failOn && f.n > 10 {
		return 0, errors.New("disk full")
	}
	return len(p), nil
}

func (f *failingFile) Close() error {
	f.dir.files[f.name] = []byte("published")
	return nil
}

func (f *failingFile) Abort() error {
	f.dir.aborted = append(f.dir.aborted, f.name)
	return nil
}

func (d *failingDir) Create(name string) (io.WriteCloser, error) {
	return &failingFile{dir: d, name: name}, nil
}

func (d *failingDir) Commit() error { d.committed = true; return nil }
func (d *failingDir) Abort() error  { d.dirAbort = true; return nil }

// Item 3: a failed write aborts the file and the whole dataset.
func TestFailedWriteAbortsEverything(t *testing.T) {
	// Arrange
	out := &failingDir{memDir: newMemDir(), failOn: dataset.PathValidation}

	// Act
	_, err := dataset.Build(context.Background(), corpus(), registry(t, rationale), out,
		dataset.BuildOptions{Recipe: rationale.Name(), Consent: allowAll(), ValidationPercent: 50})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err = %v", err)
	}
	if !slices.Equal(out.aborted, []string{dataset.PathValidation}) || !out.dirAbort || out.committed {
		t.Fatalf("aborted %v, dir abort %v, committed %v", out.aborted, out.dirAbort, out.committed)
	}
	if _, published := out.files[dataset.PathValidation]; published {
		t.Fatal("the half-written file was published")
	}
}

func bigGroupSource(n int) *fakeSource {
	s := &fakeSource{projects: []domain.Project{project("alpha")}}
	for i := range n {
		d := decision("alpha", fmt.Sprintf("dec-%04d", i), phrase(uint64(i)*5+1, 6), phrase(uint64(i)*5+2, 14), domain.DecisionAccepted)
		d.Provenance.Session = "one-long-session"
		s.decisions = append(s.decisions, d)
	}
	return s
}

// Item 5: one giant group is reported, and fails the build on request.
func TestSplitImbalance(t *testing.T) {
	// Act
	out, res := build(t, bigGroupSource(120), rationale, dataset.BuildOptions{ValidationPercent: 10})
	err := buildErr(t, bigGroupSource(120), rationale, dataset.BuildOptions{ValidationPercent: 10, Split: dataset.SplitPolicy{Fail: true}})

	// Assert
	st := res.Manifest.Split
	if st.Groups != 1 || st.LargestGroup != 120 || st.LargestGroupPercent != 100 {
		t.Fatalf("split stats = %+v", st)
	}
	if len(res.Manifest.Warnings) != 2 || !strings.Contains(string(out.files[dataset.PathCard]), "Warning: the largest group") {
		t.Fatalf("warnings = %v", res.Manifest.Warnings)
	}
	if !errors.Is(err, dataset.ErrSplitImbalance) {
		t.Fatalf("err = %v", err)
	}
	_, healthy := build(t, corpus(), rationale, dataset.BuildOptions{ValidationPercent: 10})
	if len(healthy.Manifest.Warnings) != 0 {
		t.Fatalf("a small dataset was checked: %v", healthy.Manifest.Warnings)
	}
}

// ownedSource reports the owner and visibility of some records.
type ownedSource struct {
	*fakeSource
	owners map[string]dataset.Ownership
}

func (s *ownedSource) ListOwnership(_ context.Context, projectID string) (map[string]dataset.Ownership, error) {
	out := map[string]dataset.Ownership{}
	for key, o := range s.owners {
		if strings.HasPrefix(key, projectID+"\x00") {
			out[key] = o
		}
	}
	return out, nil
}

func owned() *ownedSource {
	s := qualitySource()
	s.decisions[0].Context = "use " + fakeToken + " for the mine record"
	s.decisions[1].Context = "use " + fakeToken + " for the org record"
	key := func(id string) string { return src(id)[0].Key() }
	return &ownedSource{fakeSource: s, owners: map[string]dataset.Ownership{
		key("d1"): {Owner: "u1", Visibility: "private"},
		key("d2"): {Owner: "u2", Visibility: "private"},
		key("d3"): {Owner: "u3", Visibility: "private"},
		// d4 and d0: unknown ownership
	}}
}

// Item 6: per-record consent and strict subjects.
func TestRecordConsent(t *testing.T) {
	// Arrange
	consent := dataset.Consent{Basis: "server-user-consent", Allow: func(string) bool { return true },
		AllowRecord:    func(_ domain.DatasetSourceRef, owner, _ string) bool { return owner == "u1" || owner == "u2" },
		StrictSubjects: []string{"u2"}, Subjects: []string{"u1", "u2"}}

	// Act
	snap, err := dataset.ReadSnapshot(context.Background(), owned(), dataset.SnapshotOptions{Consent: consent})
	if err != nil {
		t.Fatal(err)
	}
	out, res := build(t, owned(), rationale, dataset.BuildOptions{Consent: consent, KeepRejected: true})

	// Assert
	var got []string
	for _, d := range snap.Decisions {
		got = append(got, d.ID)
	}
	if !slices.Equal(got, []string{"d1", "d2"}) {
		t.Fatalf("decisions = %v", got)
	}
	if snap.Stats.Excluded[dataset.ExcludedConsent] != 1 || snap.Stats.Excluded[dataset.ExcludedOwnership] != 2 {
		t.Fatalf("excluded = %v", snap.Stats.Excluded)
	}
	if o := snap.Ownership(src("d2")[0]); o.Owner != "u2" || o.Visibility != "private" {
		t.Fatalf("ownership = %+v", o)
	}
	c := res.Manifest.Counts
	if c.Examples != 1 || c.RejectedByRule[dataset.RuleScrubRefused] != 1 || c.StrictExamples != 1 {
		t.Fatalf("counts = %+v", c)
	}
	if !strings.Contains(string(out.files[dataset.PathTrain]), "<SECRET_1>") || !res.Manifest.Consent.RecordPolicy {
		t.Fatal("the u1 example was not kept in replace mode")
	}
	if res.ScrubReport.Strict || res.ScrubReport.Dropped != 1 {
		t.Fatalf("merged report = %+v", res.ScrubReport)
	}
}

func TestRecordConsentFailsClosedWithoutOwnership(t *testing.T) {
	consent := dataset.Consent{Allow: func(string) bool { return true },
		AllowRecord: func(domain.DatasetSourceRef, string, string) bool { return true }}
	snap, err := dataset.ReadSnapshot(context.Background(), qualitySource(), dataset.SnapshotOptions{Consent: consent})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Decisions) != 0 || snap.Stats.Excluded[dataset.ExcludedOwnership] != 5 {
		t.Fatalf("decisions %d, excluded %v", len(snap.Decisions), snap.Stats.Excluded)
	}
}

// negativesRecipe: example A answers d1 with negative d2; example B answers d2.
var negativesRecipe = funcRecipe{name: "test-negatives", shape: domain.DatasetShapeTriplet,
	build: func(_ context.Context, _ *dataset.Snapshot, emit dataset.Emit) error {
		a := domain.DatasetExample{Sources: append(src("d1"), negativeOf("d2")), Query: "query for record one",
			Positive: "positive text one", Negatives: []string{"negative text two"}}
		b := domain.DatasetExample{Sources: src("d2"), Query: "query for record two", Positive: "positive text two"}
		if err := emit(a); err != nil {
			return err
		}
		return emit(b)
	}}

// Item 7: negatives do not merge groups and never cross the split.
func TestNegativesStayOnTheirSide(t *testing.T) {
	sawCross, sawSame := false, false
	for seed := int64(0); seed < 40; seed++ {
		// Act
		out, res := build(t, qualitySource(), negativesRecipe, dataset.BuildOptions{Seed: seed, ValidationPercent: 50})

		// Assert
		where := map[string]string{}
		negatives := -1
		for _, path := range []string{dataset.PathTrain, dataset.PathValidation} {
			for _, l := range lines(t, out.files[path]) {
				where[l["query"].(string)] = path
				if l["query"] == "query for record one" {
					negatives = len(l["negatives"].([]any))
				}
			}
		}
		cross := where["query for record one"] != where["query for record two"]
		if cross {
			sawCross = true
			if negatives != 0 || res.Manifest.Counts.DroppedNegatives != 1 {
				t.Fatalf("seed %d: a negative crossed the split (%d kept)", seed, negatives)
			}
		} else {
			sawSame = true
			if negatives != 1 || res.Manifest.Counts.DroppedNegatives != 0 {
				t.Fatalf("seed %d: a same-split negative was dropped", seed)
			}
		}
	}
	if !sawCross || !sawSame {
		t.Fatalf("negatives merged the groups (cross %v, same %v)", sawCross, sawSame)
	}
}

func TestNegativeRoleRules(t *testing.T) {
	outside := domain.DatasetSourceRef{Kind: domain.DatasetKindDecision, ProjectID: "alpha", ID: "nope", Role: domain.DatasetSourceNegative}
	tests := []struct {
		name    string
		shape   domain.DatasetShape
		example domain.DatasetExample
	}{
		{"negative outside the snapshot", domain.DatasetShapeTriplet, domain.DatasetExample{
			Sources: append(src("d1"), outside), Query: "query", Positive: "positive", Negatives: []string{"negative"}}},
		{"negative role in an instruction", domain.DatasetShapeInstruction, domain.DatasetExample{
			Sources: append(src("d1"), negativeOf("d2")), Instruction: "question", Output: "answer"}},
		{"negative count mismatch", domain.DatasetShapeTriplet, domain.DatasetExample{
			Sources: src("d1"), Query: "query", Positive: "positive", Negatives: []string{"negative"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := buildErr(t, qualitySource(), listRecipe(tt.shape, tt.example), dataset.BuildOptions{})
			if !errors.Is(err, dataset.ErrRecipeContract) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// Item 8: budgets and limits.
func TestBudgetsAndLimits(t *testing.T) {
	if err := buildErr(t, corpus(), rationale, dataset.BuildOptions{MaxExamples: 5}); !errors.Is(err, dataset.ErrBudget) {
		t.Fatalf("max examples: %v", err)
	}
	if err := buildErr(t, corpus(), rationale, dataset.BuildOptions{MaxBytes: 100}); !errors.Is(err, dataset.ErrBudget) {
		t.Fatalf("max bytes: %v", err)
	}
	_, res := build(t, corpus(), rationale, dataset.BuildOptions{Quality: dataset.Quality{MaxFieldRunes: 100, MaxExampleRunes: 100}})
	if res.Manifest.Counts.RejectedByRule[dataset.RuleTooLong] != 40 {
		t.Fatalf("max example runes: %v", res.Manifest.Counts.RejectedByRule)
	}
	conv := domain.DatasetExample{Sources: src("d1"), Messages: []domain.DatasetMessage{
		{Role: "user", Content: "hello"}, {Role: "assistant", Content: "hi there"}, {Role: "user", Content: "again"}}}
	_, res = build(t, qualitySource(), listRecipe(domain.DatasetShapeConversation, conv), dataset.BuildOptions{Quality: dataset.Quality{MaxMessages: 2}})
	if res.Manifest.Counts.RejectedByRule[dataset.RuleTooLong] != 1 {
		t.Fatalf("max messages: %v", res.Manifest.Counts.RejectedByRule)
	}
}

type limitRecorder struct{ limits []int }

func (l *limitRecorder) ReadSessionEvents(_ context.Context, _ string, limit int) ([]domain.SessionEvent, error) {
	l.limits = append(l.limits, limit)
	return nil, nil
}

func TestSessionEventsLimitIsCapped(t *testing.T) {
	rec := &limitRecorder{}
	snap, err := dataset.ReadSnapshot(context.Background(), filterSource(),
		dataset.SnapshotOptions{Filter: domain.DatasetFilter{Projects: []string{"alpha"}}, Consent: allowAll(), Events: rec})
	if err != nil {
		t.Fatal(err)
	}
	sess, _ := snap.Session("alpha", "ses-1")
	for _, limit := range []int{0, -1, 1 << 30, 10} {
		if _, err := snap.SessionEvents(context.Background(), sess, limit); err != nil {
			t.Fatal(err)
		}
	}
	want := []int{domain.MaxSessionEvents, domain.MaxSessionEvents, domain.MaxSessionEvents, 10}
	if !slices.Equal(rec.limits, want) {
		t.Fatalf("limits = %v", rec.limits)
	}
}

func editManifest(t *testing.T, out *memDir, change func(m map[string]any)) {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(out.files[dataset.PathManifest], &m); err != nil {
		t.Fatal(err)
	}
	change(m)
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	out.files[dataset.PathManifest] = data
}

func findingOf(res dataset.InspectResult, problem string) bool {
	for _, f := range res.Findings {
		if f.Problem == problem {
			return true
		}
	}
	return false
}

// Item 9: Inspect requires the file set, compares rejected counts, and
// samples nothing from a file that failed its hash.
func TestInspectStrictness(t *testing.T) {
	t.Run("unlisted card", func(t *testing.T) {
		out, _ := build(t, corpus(), rationale, dataset.BuildOptions{})
		editManifest(t, out, func(m map[string]any) {
			files := m["files"].([]any)
			m["files"] = slices.DeleteFunc(files, func(f any) bool { return f.(map[string]any)["path"] == dataset.PathCard })
		})
		res, err := dataset.Inspect(context.Background(), out, dataset.InspectOptions{})
		if !errors.Is(err, dataset.ErrIntegrity) || !findingOf(res, dataset.ProblemNotListed) {
			t.Fatalf("findings = %+v", res.Findings)
		}
	})
	t.Run("rejected count", func(t *testing.T) {
		out, _ := build(t, qualitySource(), listRecipe(domain.DatasetShapeInstruction, instr("d1", "Explain.", "ok")), dataset.BuildOptions{KeepRejected: true})
		editManifest(t, out, func(m map[string]any) { m["counts"].(map[string]any)["rejected"] = 3 })
		res, _ := dataset.Inspect(context.Background(), out, dataset.InspectOptions{})
		if !findingOf(res, dataset.ProblemCount) || res.Rejected != 1 {
			t.Fatalf("findings = %+v rejected %d", res.Findings, res.Rejected)
		}
	})
	t.Run("no samples from a tampered file", func(t *testing.T) {
		out, _ := build(t, corpus(), rationale, dataset.BuildOptions{ValidationPercent: 0})
		out.files[dataset.PathTrain] = append([]byte(`{"messages":[],"meta":{"injected":"x"}}`+"\n"), out.files[dataset.PathTrain]...)
		res, _ := dataset.Inspect(context.Background(), out, dataset.InspectOptions{Samples: 5})
		if len(res.Samples) != 0 {
			t.Fatalf("samples = %d", len(res.Samples))
		}
	})
}

// Item 10: the group hash is keyed by the seed.
func TestGroupHashDependsOnSeed(t *testing.T) {
	groupsOf := func(seed int64) []string {
		out, _ := build(t, corpus(), rationale, dataset.BuildOptions{Seed: seed})
		var g []string
		for _, l := range lines(t, out.files[dataset.PathTrain]) {
			g = append(g, metaOf(l)["group"].(string))
		}
		return g
	}
	a, again, b := groupsOf(1), groupsOf(1), groupsOf(2)
	if !slices.Equal(a, again) || slices.Equal(a, b) {
		t.Fatal("group hashes must be stable for a seed and differ across seeds")
	}
}

// Item 11: errors do not name ids outside consent.
func TestErrorsNameNoIDs(t *testing.T) {
	outside := domain.DatasetExample{Sources: []domain.DatasetSourceRef{{Kind: "decision", ProjectID: "beta", ID: "secret-record"}},
		Instruction: "question", Output: "answer"}
	err := buildErr(t, qualitySource(), listRecipe(domain.DatasetShapeInstruction, outside), dataset.BuildOptions{})
	var re *dataset.RecipeError
	if !errors.As(err, &re) || re.Source == nil || re.Source.ID != "secret-record" || re.Index != 0 {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "secret-record") || strings.Contains(err.Error(), "beta") {
		t.Fatalf("message names an id: %v", err)
	}
	_, err = dataset.ReadSnapshot(context.Background(), filterSource(), dataset.SnapshotOptions{Consent: dataset.AllowProjects("registry")})
	if !errors.Is(err, dataset.ErrConsent) || strings.Contains(err.Error(), "alpha") || strings.Contains(err.Error(), "beta") {
		t.Fatalf("consent error = %v", err)
	}
}

// Item 12: weights must be finite.
func TestWeightMustBeFinite(t *testing.T) {
	for _, w := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		ex := instr("d1", "Explain the cache.", "an answer here")
		ex.Weight = w
		if err := buildErr(t, qualitySource(), listRecipe(domain.DatasetShapeInstruction, ex), dataset.BuildOptions{}); !errors.Is(err, dataset.ErrRecipeContract) {
			t.Fatalf("weight %v: err = %v", w, err)
		}
	}
}

// Item 13: field names do not count as words for the near-duplicate check.
func TestNearDuplicateCountsValueWordsOnly(t *testing.T) {
	a := domain.DatasetExample{Sources: src("d1"), System: "Be brief", Instruction: "Why?", Input: "now", Output: "Because"}
	b := domain.DatasetExample{Sources: src("d2"), System: "BE BRIEF", Instruction: "WHY?", Input: "NOW", Output: "BECAUSE"}
	_, res := build(t, qualitySource(), listRecipe(domain.DatasetShapeInstruction, a, b), dataset.BuildOptions{})
	if res.Manifest.Counts.Examples != 2 {
		t.Fatalf("counts = %+v", res.Manifest.Counts.RejectedByRule)
	}
}

// Item 16: CRLF and LF sources export the same bytes.
func TestCRLFSourceGivesIdenticalOutput(t *testing.T) {
	lf := corpus()
	crlf := corpus()
	for i := range lf.decisions {
		lf.decisions[i].Context = "first line\nsecond line " + lf.decisions[i].Context
		crlf.decisions[i].Context = "first line\r\nsecond line " + crlf.decisions[i].Context
	}
	a, _ := build(t, lf, rationale, dataset.BuildOptions{})
	b, _ := build(t, crlf, rationale, dataset.BuildOptions{})
	if a.all() != b.all() || strings.Contains(b.all(), "\r") {
		t.Fatal("CRLF changed the output")
	}
}

// Item 17: an unrelated record does not move the other examples.
func TestUnrelatedRecordKeepsTheSplit(t *testing.T) {
	before, _ := build(t, corpus(), rationale, dataset.BuildOptions{Seed: 5, ValidationPercent: 50})
	more := corpus()
	extra := decision("alpha", "dec-new", phrase(999, 6), phrase(1000, 14), domain.DecisionAccepted)
	extra.Provenance.Session = "a-session-nobody-else-has"
	more.decisions = append(more.decisions, extra)
	after, _ := build(t, more, rationale, dataset.BuildOptions{Seed: 5, ValidationPercent: 50})
	trainA, validA := splitIDs(t, before)
	trainB, validB := splitIDs(t, after)
	for _, id := range trainA {
		if !slices.Contains(trainB, id) {
			t.Fatalf("%s moved out of train", id)
		}
	}
	for _, id := range validA {
		if !slices.Contains(validB, id) {
			t.Fatalf("%s moved out of validation", id)
		}
	}
	if len(trainB)+len(validB) != len(trainA)+len(validA)+1 {
		t.Fatal("the new example is missing")
	}
}

// Item 21 and the split note in the card.
func TestCardExplainsCounts(t *testing.T) {
	out, _ := build(t, corpus(), rationale, dataset.BuildOptions{Scrub: scrub.Options{}})
	card := string(out.files[dataset.PathCard])
	for _, want := range []string{"including those a quality rule dropped", "merged group may move", "HMAC-SHA256 keyed by the seed"} {
		if !strings.Contains(card, want) {
			t.Errorf("card lacks %q", want)
		}
	}
}
