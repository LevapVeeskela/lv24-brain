package recipes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Synthetic fixtures only: example.com addresses, invented names.
var baseTime = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

// fakeSource is an in-memory brain with the optional takeaway and session
// capabilities.
type fakeSource struct {
	projects  []domain.Project
	notes     []domain.Note
	decisions []domain.Decision
	attempts  []domain.Attempt
	handoffs  []domain.Handoff
	takeaways []domain.Takeaway
	sessions  []domain.Session
}

func (s *fakeSource) ListProjects(context.Context) ([]domain.Project, error) {
	return slices.Clone(s.projects), nil
}

func ofProject[T any](values []T, project string, pid func(T) string) []T {
	var out []T
	for _, v := range values {
		if pid(v) == project {
			out = append(out, v)
		}
	}
	return out
}

func (s *fakeSource) ListNotes(_ context.Context, p string) ([]domain.Note, error) {
	return ofProject(s.notes, p, func(n domain.Note) string { return n.ProjectID }), nil
}

func (s *fakeSource) ListDecisions(_ context.Context, p string) ([]domain.Decision, error) {
	return ofProject(s.decisions, p, func(d domain.Decision) string { return d.ProjectID }), nil
}

func (s *fakeSource) ListAttempts(_ context.Context, p string) ([]domain.Attempt, error) {
	return ofProject(s.attempts, p, func(a domain.Attempt) string { return a.ProjectID }), nil
}

func (s *fakeSource) ListHandoffs(_ context.Context, p string) ([]domain.Handoff, error) {
	return ofProject(s.handoffs, p, func(h domain.Handoff) string { return h.ProjectID }), nil
}

func (s *fakeSource) ListTakeaways(context.Context, ports.TakeawayFilter) ([]domain.Takeaway, []ports.RecordProblem, error) {
	return slices.Clone(s.takeaways), nil, nil
}

func (s *fakeSource) ListSessions(context.Context, ports.SessionFilter) ([]domain.Session, []ports.RecordProblem, error) {
	return slices.Clone(s.sessions), nil, nil
}

// reversed returns a copy of the source with every list in reverse order.
func (s *fakeSource) reversed() *fakeSource {
	out := &fakeSource{projects: slices.Clone(s.projects), notes: slices.Clone(s.notes), decisions: slices.Clone(s.decisions),
		attempts: slices.Clone(s.attempts), handoffs: slices.Clone(s.handoffs), takeaways: slices.Clone(s.takeaways),
		sessions: slices.Clone(s.sessions)}
	slices.Reverse(out.projects)
	slices.Reverse(out.notes)
	slices.Reverse(out.decisions)
	slices.Reverse(out.attempts)
	slices.Reverse(out.handoffs)
	slices.Reverse(out.takeaways)
	slices.Reverse(out.sessions)
	return out
}

// fakeEvents is an in-memory session event log keyed by session id.
type fakeEvents map[string][]domain.SessionEvent

func (f fakeEvents) ReadSessionEvents(_ context.Context, id string, _ int) ([]domain.SessionEvent, error) {
	events, ok := f[id]
	if !ok {
		return nil, fmt.Errorf("session %s: %w", id, domain.ErrNotFound)
	}
	return slices.Clone(events), nil
}

func newSource(projects ...string) *fakeSource {
	src := &fakeSource{}
	for _, id := range projects {
		src.projects = append(src.projects, domain.Project{ID: id, Name: id, CreatedAt: baseTime, UpdatedAt: baseTime})
	}
	return src
}

func acceptedDecision(project, id, title, ctxText string) domain.Decision {
	return domain.Decision{ID: id, ProjectID: project, Title: title, Status: domain.DecisionAccepted, Context: ctxText,
		CreatedAt: baseTime, UpdatedAt: baseTime}
}

func supersededDecision(project, id, title, ctxText, by string) domain.Decision {
	d := acceptedDecision(project, id, title, ctxText)
	d.Status = domain.DecisionSuperseded
	d.SupersededBy = by
	return d
}

func attempt(project, id, title, hypothesis, result, reason string) domain.Attempt {
	return domain.Attempt{ID: id, ProjectID: project, Title: title, Hypothesis: hypothesis, Result: result, Reason: reason,
		CreatedAt: baseTime, UpdatedAt: baseTime}
}

func note(project, id, title, body string) domain.Note {
	return domain.Note{ID: id, ProjectID: project, Title: title, Body: body, CreatedAt: baseTime, UpdatedAt: baseTime}
}

func positiveTakeaway(project, id, trigger, recommendation string, evidence ...string) domain.Takeaway {
	t := domain.Takeaway{ID: id, ProjectID: project, Polarity: domain.TakeawayPositive, Status: domain.TakeawayAccepted,
		Trigger: trigger, Recommendation: recommendation, Reviewed: true, CreatedAt: baseTime, UpdatedAt: baseTime}
	for _, ev := range evidence {
		t.Evidence = append(t.Evidence, domain.TakeawayEvidence{Kind: "attempt", ID: ev})
	}
	return t
}

func allowAll() dataset.Consent {
	return dataset.Consent{Basis: "test", Allow: func(string) bool { return true }}
}

// collect runs a recipe directly over a snapshot and returns its examples
// and skip counts.
func collect(t *testing.T, recipe dataset.Recipe, src dataset.RecordSource, events dataset.EventReader) ([]domain.DatasetExample, map[string]int) {
	t.Helper()
	snap, err := dataset.ReadSnapshot(context.Background(), src, dataset.SnapshotOptions{Consent: allowAll(), Events: events})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	var out []domain.DatasetExample
	err = recipe.Build(context.Background(), snap, func(ex domain.DatasetExample) error {
		out = append(out, ex)
		return nil
	})
	if err != nil {
		t.Fatalf("recipe: %v", err)
	}
	return out, snap.Skipped()
}

// memDir is an in-memory dataset.Writer.
type memDir struct{ files map[string][]byte }

type memFile struct {
	dir  *memDir
	name string
	buf  bytes.Buffer
}

func (f *memFile) Write(p []byte) (int, error) { return f.buf.Write(p) }

func (f *memFile) Close() error {
	f.dir.files[f.name] = append([]byte(nil), f.buf.Bytes()...)
	return nil
}

func (d *memDir) Create(name string) (io.WriteCloser, error) {
	return &memFile{dir: d, name: name}, nil
}

// all returns every file, sorted by name, as one string.
func (d *memDir) all() string {
	names := make([]string, 0, len(d.files))
	for name := range d.files {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		b.WriteString(name + "\n" + string(d.files[name]) + "\n")
	}
	return b.String()
}

// data returns the train and validation files joined.
func (d *memDir) data() string {
	return string(d.files[dataset.PathTrain]) + string(d.files[dataset.PathValidation])
}

// fullBuild runs dataset.Build with one recipe; the core checks every
// emitted example against the recipe contract.
func fullBuild(t *testing.T, src dataset.RecordSource, recipe dataset.Recipe, opts dataset.BuildOptions) (*memDir, dataset.Result) {
	t.Helper()
	reg, err := dataset.NewRegistry(recipe)
	if err != nil {
		t.Fatal(err)
	}
	opts.Recipe = recipe.Name()
	if opts.Consent.Allow == nil {
		opts.Consent = allowAll()
	}
	out := &memDir{files: map[string][]byte{}}
	res, err := dataset.Build(context.Background(), src, reg, out, opts)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	return out, res
}

func jsonLines(t *testing.T, data string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(data, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var v map[string]any
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatalf("line is not JSON: %v: %q", err, line)
		}
		out = append(out, v)
	}
	return out
}

func assertSkips(t *testing.T, got map[string]int, want map[string]int) {
	t.Helper()
	for reason, n := range want {
		if got[reason] != n {
			t.Errorf("skipped[%s] = %d, want %d (all: %v)", reason, got[reason], n, got)
		}
	}
	for reason, n := range got {
		if _, ok := want[reason]; !ok {
			t.Errorf("unexpected skip %s = %d", reason, n)
		}
	}
}

// assertDeterministic builds twice over the source and once over its
// reversed copy and requires byte-identical files.
func assertDeterministic(t *testing.T, src *fakeSource, recipe dataset.Recipe, opts dataset.BuildOptions) {
	t.Helper()
	opts.Seed, opts.ValidationPercent = 11, 30
	first, _ := fullBuild(t, src, recipe, opts)
	second, _ := fullBuild(t, src, recipe, opts)
	shuffled, _ := fullBuild(t, src.reversed(), recipe, opts)
	if first.all() != second.all() {
		t.Error("two builds differ")
	}
	if first.all() != shuffled.all() {
		t.Error("a build over the reversed input differs")
	}
	if strings.TrimSpace(first.data()) == "" {
		t.Error("the determinism build wrote no example")
	}
}

// Planted personal data for the scrub tests.
const (
	plantedEmail = "dana.rowe@example.com"
	plantedHome  = `C:\Users\danarowe\work\repo`
)

func assertScrubbed(t *testing.T, out *memDir) {
	t.Helper()
	data := out.data()
	if strings.Contains(data, plantedEmail) || strings.Contains(strings.ToLower(data), "danarowe") {
		t.Errorf("planted personal data survived: %s", data)
	}
	if !strings.Contains(data, "<EMAIL_") {
		t.Errorf("no email placeholder in %s", data)
	}
}

var vocabulary = strings.Fields(`cache index queue worker retry backoff schema migration token
lease shard replica snapshot journal digest window budget ranking vector embed merge
conflict rebase hook session capture outcome review trust filter export import bundle
manifest split seed group topic chain supersede attempt reason result hypothesis note
handoff state goal blocker question idea memo search query hybrid lexical rerank model`)

// phrase returns n words picked by a fixed generator from seed.
func phrase(seed uint64, n int) string {
	x := seed*0x9E3779B97F4A7C15 + 0x632BE59BD9B4E019
	words := make([]string, n)
	for i := range words {
		x ^= x >> 33
		x *= 0xff51afd7ed558ccd
		x ^= x >> 29
		words[i] = vocabulary[x%uint64(len(vocabulary))]
	}
	return strings.Join(words, " ")
}

// Sizes and bound of assertNearLinear: a linear build grows about four times
// from scaleSmall to scaleLarge records, a quadratic one about sixteen
// times. The bound sits between them with room for timer noise.
const (
	scaleSmall       = 750
	scaleLarge       = 3000
	scaleMaxGrowth   = 10.0
	scaleNoiseFloor  = 50 * time.Millisecond
	scaleRepetitions = 3
)

// assertNearLinear runs build at two sizes (best of scaleRepetitions each)
// and fails when the larger one grows quadratically. It asserts a ratio, not
// a wall-clock limit.
func assertNearLinear(t *testing.T, build func(n int)) {
	t.Helper()
	best := func(n int) time.Duration {
		var min time.Duration
		for i := range scaleRepetitions {
			start := time.Now()
			build(n)
			if d := time.Since(start); i == 0 || d < min {
				min = d
			}
		}
		return min
	}
	small, large := best(scaleSmall), best(scaleLarge)
	if float64(large) > scaleMaxGrowth*float64(small)+float64(scaleNoiseFloor) {
		t.Errorf("%d records took %s, %d took %s: growth above %.0fx", scaleSmall, small, scaleLarge, large, scaleMaxGrowth)
	}
}

// Fixtures of the WP4 recipes (takeaways, handoffs, sessions, events).

// fakeCredential joins its parts so no scanner mistakes the fixture for a
// real secret.
func fakeCredential(parts ...string) string { return strings.Join(parts, "") }

// plantedToken is a provider-token-shaped fake credential.
var plantedToken = fakeCredential("ghp_", "FAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKE0000")

func negativeTakeaway(project, id, trigger, recommendation string, evidence ...string) domain.Takeaway {
	t := positiveTakeaway(project, id, trigger, recommendation, evidence...)
	t.Polarity = domain.TakeawayNegative
	return t
}

// withSession sets the producing session of a takeaway.
func withSession(t domain.Takeaway, native string) domain.Takeaway {
	t.Session = native
	return t
}

func handoff(project, id, native, summary, next string, created time.Time) domain.Handoff {
	h := domain.Handoff{ID: id, ProjectID: project, Summary: summary, NextAction: next, CreatedAt: created, UpdatedAt: created}
	h.Session = native
	return h
}

func session(project, id, native string, capture domain.CaptureLevel, outcome domain.SessionOutcome) domain.Session {
	return domain.Session{ID: id, ProjectID: project, SchemaVersion: domain.SessionSchemaVersion, Harness: "claude",
		NativeID: native, Machine: "box-7", Status: domain.SessionClosed, StartedAt: baseTime, EndedAt: baseTime.Add(time.Hour),
		Capture: capture, Outcome: string(outcome), UpdatedAt: baseTime}
}

func promptEvent(minute int, text string) domain.SessionEvent {
	return domain.SessionEvent{At: baseTime.Add(time.Duration(minute) * time.Minute), Kind: domain.SessionEventPrompt, Text: text}
}

func toolEvent(minute int, tool, target string, ok bool, output string) domain.SessionEvent {
	e := domain.SessionEvent{At: baseTime.Add(time.Duration(minute) * time.Minute), Kind: domain.SessionEventTool,
		Tool: tool, Target: target, OK: &ok}
	if !ok {
		e.Output = output
	}
	return e
}

// splitOf returns the split file an example landed in, or "" when the build
// wrote none.
func splitOf(out *memDir) string {
	train := strings.TrimSpace(string(out.files[dataset.PathTrain]))
	validation := strings.TrimSpace(string(out.files[dataset.PathValidation]))
	switch {
	case train != "" && validation == "":
		return "train"
	case validation != "" && train == "":
		return "validation"
	default:
		return ""
	}
}

// straddle returns text whose secret starts at rune offset start (a filler
// word and a space before it, more words after it), so a budget cut near
// start falls inside the secret.
func straddle(start int, secret string) string {
	return strings.Repeat("f", start-1) + " " + secret + " and more words after it"
}

// straddleSecrets are the secrets the straddle tests plant at a cut.
// plantedPhone is a fake phone number written over several words.
const plantedPhone = "+375 29 123 45 67"

func straddleSecrets() map[string]string {
	return map[string]string{"token": plantedToken, "email": plantedEmail, "phone": plantedPhone}
}

// assertNoSecretPart fails when any part of a planted token or address
// survived in text.
func assertNoSecretPart(t *testing.T, text string) {
	t.Helper()
	for _, part := range []string{"ghp_", "FAKEFAKE", "dana.rowe", "@example", "+375", "375 29"} {
		if strings.Contains(text, part) {
			t.Errorf("a part of a planted secret (%q) survived: %s", part, text)
		}
	}
}
