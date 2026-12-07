package dataset_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Synthetic values only.
var baseTime = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

// fakeSource is an in-memory brain. It counts calls so a test can assert that
// only read methods exist on it at all.
type fakeSource struct {
	projects  []domain.Project
	notes     []domain.Note
	decisions []domain.Decision
	attempts  []domain.Attempt
	handoffs  []domain.Handoff
	takeaways []domain.Takeaway
	sessions  []domain.Session
	revision  string
}

func (s *fakeSource) ListProjects(context.Context) ([]domain.Project, error) {
	return append([]domain.Project(nil), s.projects...), nil
}

func byProject[T any](values []T, project string, pid func(T) string) []T {
	var out []T
	for _, v := range values {
		if pid(v) == project {
			out = append(out, v)
		}
	}
	return out
}

func (s *fakeSource) ListNotes(_ context.Context, p string) ([]domain.Note, error) {
	return byProject(s.notes, p, func(n domain.Note) string { return n.ProjectID }), nil
}

func (s *fakeSource) ListDecisions(_ context.Context, p string) ([]domain.Decision, error) {
	return byProject(s.decisions, p, func(d domain.Decision) string { return d.ProjectID }), nil
}

func (s *fakeSource) ListAttempts(_ context.Context, p string) ([]domain.Attempt, error) {
	return byProject(s.attempts, p, func(a domain.Attempt) string { return a.ProjectID }), nil
}

func (s *fakeSource) ListHandoffs(_ context.Context, p string) ([]domain.Handoff, error) {
	return byProject(s.handoffs, p, func(h domain.Handoff) string { return h.ProjectID }), nil
}

func (s *fakeSource) ListTakeaways(context.Context, ports.TakeawayFilter) ([]domain.Takeaway, []ports.RecordProblem, error) {
	return append([]domain.Takeaway(nil), s.takeaways...), nil, nil
}

func (s *fakeSource) ListSessions(context.Context, ports.SessionFilter) ([]domain.Session, []ports.RecordProblem, error) {
	return append([]domain.Session(nil), s.sessions...), nil, nil
}

func (s *fakeSource) CurrentRevision(context.Context) (domain.SyncRevision, error) {
	return domain.SyncRevision{Kind: "fs", Value: s.revision}, nil
}

func project(id string) domain.Project {
	return domain.Project{ID: id, Name: id, CreatedAt: baseTime, UpdatedAt: baseTime}
}

func decision(projectID, id, title, ctxText string, status domain.DecisionStatus) domain.Decision {
	return domain.Decision{ID: id, ProjectID: projectID, Title: title, Status: status, Context: ctxText,
		Alternatives: []string{"keep the current approach", "write a new one"},
		CreatedAt:    baseTime, UpdatedAt: baseTime}
}

func allowAll() dataset.Consent {
	return dataset.Consent{Basis: "test", Allow: func(string) bool { return true }}
}

// memDir is an in-memory dataset.Writer and dataset.Reader.
type memDir struct {
	files map[string][]byte
	order []string
}

func newMemDir() *memDir { return &memDir{files: map[string][]byte{}} }

type memFile struct {
	dir  *memDir
	name string
	buf  bytes.Buffer
}

func (f *memFile) Write(p []byte) (int, error) { return f.buf.Write(p) }

func (f *memFile) Close() error {
	f.dir.files[f.name] = append([]byte(nil), f.buf.Bytes()...)
	f.dir.order = append(f.dir.order, f.name)
	return nil
}

func (d *memDir) Create(name string) (io.WriteCloser, error) {
	return &memFile{dir: d, name: name}, nil
}

func (d *memDir) Open(name string) (io.ReadCloser, error) {
	data, ok := d.files[name]
	if !ok {
		return nil, fmt.Errorf("%s: %w", name, domain.ErrNotFound)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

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

func lines(t *testing.T, data []byte) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(string(data), "\n") {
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

func metaOf(line map[string]any) map[string]any {
	m, _ := line["meta"].(map[string]any)
	return m
}

// funcRecipe is a test recipe whose Build is a function.
type funcRecipe struct {
	name  string
	shape domain.DatasetShape
	build func(ctx context.Context, snap *dataset.Snapshot, emit dataset.Emit) error
}

func (r funcRecipe) Name() string               { return r.name }
func (r funcRecipe) Version() int               { return 1 }
func (r funcRecipe) Shape() domain.DatasetShape { return r.shape }
func (r funcRecipe) Info() dataset.RecipeInfo {
	return dataset.RecipeInfo{Summary: "Test recipe.", Labels: []string{"output: the test answer"}}
}

func (r funcRecipe) Build(ctx context.Context, snap *dataset.Snapshot, emit dataset.Emit) error {
	return r.build(ctx, snap, emit)
}

// rationale emits one instruction example per primary decision.
var rationale = funcRecipe{name: "test-rationale", shape: domain.DatasetShapeInstruction,
	build: func(_ context.Context, snap *dataset.Snapshot, emit dataset.Emit) error {
		for _, d := range snap.Decisions {
			ref := dataset.RefDecision(d)
			if snap.PairOnly(ref) {
				continue
			}
			err := emit(domain.DatasetExample{
				Sources:     []domain.DatasetSourceRef{ref},
				System:      "You record engineering decisions.",
				Instruction: "Context: " + d.Context,
				Input:       "Alternatives: " + strings.Join(d.Alternatives, "; "),
				Output:      "Decision: " + d.Title,
				Meta:        map[string]string{"project": d.ProjectID},
			})
			if err != nil {
				return err
			}
		}
		return nil
	}}

// listRecipe emits fixed examples.
func listRecipe(shape domain.DatasetShape, examples ...domain.DatasetExample) funcRecipe {
	return funcRecipe{name: "test-list", shape: shape,
		build: func(_ context.Context, _ *dataset.Snapshot, emit dataset.Emit) error {
			for _, ex := range examples {
				if err := emit(ex); err != nil {
					return err
				}
			}
			return nil
		}}
}

func registry(t *testing.T, recipes ...dataset.Recipe) *dataset.Registry {
	t.Helper()
	reg, err := dataset.NewRegistry(recipes...)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func build(t *testing.T, src dataset.RecordSource, recipe dataset.Recipe, opts dataset.BuildOptions) (*memDir, dataset.Result) {
	t.Helper()
	out := newMemDir()
	opts.Recipe = recipe.Name()
	if opts.Consent.Allow == nil {
		opts.Consent = allowAll()
	}
	res, err := dataset.Build(context.Background(), src, registry(t, recipe), out, opts)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	return out, res
}

// corpus is a small brain with related records in two projects.
func corpus() *fakeSource {
	src := &fakeSource{revision: "sha256:test", projects: []domain.Project{project("alpha"), project("beta")}}
	for i := range 40 {
		p := "alpha"
		if i%2 == 1 {
			p = "beta"
		}
		d := decision(p, fmt.Sprintf("dec-%02d", i), phrase(uint64(i)*2+1, 6), phrase(uint64(i)*2+2, 14), domain.DecisionAccepted)
		d.Provenance.Session = fmt.Sprintf("native-%d", i/4)
		if i%5 == 0 {
			d.Taxonomy.TopicKey = fmt.Sprintf("topic-%d", i/10)
		}
		src.decisions = append(src.decisions, d)
	}
	return src
}

var vocabulary = strings.Fields(`cache index queue worker retry backoff schema migration token
lease shard replica snapshot journal digest window budget ranking vector embed merge
conflict rebase hook session capture outcome review trust filter export import bundle
manifest split seed group topic chain supersede attempt reason result hypothesis note
handoff state goal blocker question idea memo search query hybrid lexical rerank model`)

// phrase returns n words picked by a fixed generator from seed, so texts are
// varied but deterministic.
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
