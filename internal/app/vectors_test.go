package app_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/adapters/vectorindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/connectorbuild"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

var fakeSpace = domain.VectorSpace{Model: "fake-embed", Dim: 4, Metric: domain.VectorMetricCosine, Normalised: true}

// fakeEmbedder returns a deterministic unit vector per text. failAt makes
// the call with that 1-based number fail with failKind; a text containing
// poison is refused.
type fakeEmbedder struct {
	mu       sync.Mutex
	calls    int
	texts    int
	failAt   int
	failKind ports.EmbedderErrorKind
	poison   string
}

func (f *fakeEmbedder) Space(context.Context) (domain.VectorSpace, error) { return fakeSpace, nil }

func (f *fakeEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.failAt != 0 && f.calls == f.failAt {
		return nil, &ports.EmbedderError{Kind: f.failKind, Message: "fake failure"}
	}
	out := make([][]float32, len(texts))
	for i, text := range texts {
		if f.poison != "" && strings.Contains(text, f.poison) {
			return nil, &ports.EmbedderError{Kind: ports.EmbedderRefused, Message: "fake refusal"}
		}
		out[i] = fakeVector(text)
	}
	f.texts += len(texts)
	return out, nil
}

func fakeVector(text string) []float32 {
	sum := sha256.Sum256([]byte(text))
	v := []float32{float32(sum[0]) + 1, float32(sum[1]) + 1, float32(sum[2]) + 1, float32(sum[3]) + 1}
	var norm float32
	for _, x := range v {
		norm += x * x
	}
	for i := range v {
		v[i] /= sqrt32(norm)
	}
	return v
}

func sqrt32(x float32) float32 {
	r := x
	for range 30 {
		r = (r + x/r) / 2
	}
	return r
}

// countingLookup records every lookup and delegates to the built-in
// registry over the connection store (the bootstrap wiring in small).
type countingLookup struct {
	connections ports.ConnectionStore
	calls       int
}

func (c *countingLookup) VectorSource(ctx context.Context, id string) (ports.VectorSource, bool, error) {
	c.calls++
	if c.connections == nil {
		return nil, false, nil
	}
	connection, err := c.connections.Get(ctx, id)
	if err != nil {
		return nil, false, err
	}
	source, err := connectorbuild.Builtin().Build(connection, connectorbuild.Deps{})
	if err != nil {
		return nil, false, err
	}
	vectorSource, ok := source.(ports.VectorSource)
	return vectorSource, ok, nil
}

type vectorFixture struct {
	dataDir    string
	store      *fsstore.Store
	vectors    *vectorindex.Store
	embedder   *fakeEmbedder
	lookup     *countingLookup
	cfg        config.BrainConfig
	connection ports.ConnectionStore
	now        time.Time
}

func newVectorFixture(t *testing.T, dataDir string, store *fsstore.Store, connections ports.ConnectionStore) *vectorFixture {
	t.Helper()
	if dataDir == "" {
		dataDir = t.TempDir()
		var err error
		if store, err = fsstore.New(dataDir); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.DataDir = dataDir
	cfg.User = "alice"
	cfg.Embeddings = config.EmbeddingsConfig{Enabled: true, BaseURL: "http://127.0.0.1:1/v1", Model: "fake-embed"}
	vectors := vectorindex.New(filepath.Join(dataDir, "index", "vectors.db"))
	t.Cleanup(func() { _ = vectors.Close() })
	return &vectorFixture{dataDir: dataDir, store: store, vectors: vectors, embedder: &fakeEmbedder{},
		lookup: &countingLookup{connections: connections}, cfg: cfg, connection: connections,
		now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
}

func (f *vectorFixture) app() *app.App {
	return app.New(f.cfg, app.Dependencies{
		Store: f.store, Connections: f.connection, Takeaways: f.store,
		Now: func() time.Time { return f.now },
		Vectors: app.VectorDependencies{
			Store:    f.vectors,
			Embedder: func(context.Context) (ports.Embedder, error) { return f.embedder, nil },
			Sources:  f.lookup,
		},
	})
}

func (f *vectorFixture) sidecar() string { return filepath.Join(f.dataDir, "index", "vectors.db") }

func (f *vectorFixture) notes(t *testing.T, texts ...string) {
	t.Helper()
	application := f.app()
	ctx := context.Background()
	if _, err := application.SaveProject(ctx, app.ProjectInput{ID: "demo"}); err != nil && !errors.Is(err, domain.ErrConflict) {
		t.Fatal(err)
	}
	for _, text := range texts {
		if _, err := application.Note(ctx, app.NoteInput{ProjectID: "demo", Title: text, Body: text + " body"}); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *vectorFixture) run(t *testing.T, opts app.IndexVectorsOptions) app.IndexVectorsResult {
	t.Helper()
	result, err := f.app().IndexVectors(context.Background(), opts)
	if err != nil {
		t.Fatalf("IndexVectors: %v (result %+v)", err, result)
	}
	return result
}

func TestIndexVectorsDisabledCreatesNothing(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t, "first note text")
	f.cfg.Embeddings.Enabled = false

	_, err := f.app().IndexVectors(context.Background(), app.IndexVectorsOptions{})

	if !errors.Is(err, app.ErrVectorsDisabled) || !errors.Is(err, domain.ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(f.sidecar()); !os.IsNotExist(statErr) {
		t.Fatalf("sidecar exists: %v", statErr)
	}
	if f.lookup.calls != 0 || f.embedder.calls != 0 {
		t.Fatalf("lookup calls %d, embed calls %d", f.lookup.calls, f.embedder.calls)
	}
	// Enabled in config but not wired (no store) is disabled too.
	f.cfg.Embeddings.Enabled = true
	unwired := app.New(f.cfg, app.Dependencies{Store: f.store})
	if _, err := unwired.IndexVectors(context.Background(), app.IndexVectorsOptions{}); !errors.Is(err, app.ErrVectorsDisabled) {
		t.Fatalf("unwired err = %v", err)
	}
}

func TestIndexVectorsServerModeRefused(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.cfg.Mode = config.ModeServer
	_, err := f.app().IndexVectors(context.Background(), app.IndexVectorsOptions{})
	if !errors.Is(err, domain.ErrUnsupported) || !strings.Contains(err.Error(), "server mode") {
		t.Fatalf("err = %v", err)
	}
}

func TestIndexVectorsEmbedsOnceAndReembedsEditedRecord(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t, "alpha note text", "beta note text", "gamma note text")

	first := f.run(t, app.IndexVectorsOptions{})
	second := f.run(t, app.IndexVectorsOptions{})

	if first.Scanned != 3 || first.Embedded != 3 || remaining(first) != 0 || first.Space != fakeSpace {
		t.Fatalf("first = %+v", first)
	}
	if second.Already != 3 || second.Embedded != 0 || f.embedder.texts != 3 {
		t.Fatalf("second = %+v, texts %d", second, f.embedder.texts)
	}
	notes, err := f.store.ListNotes(context.Background(), "demo")
	if err != nil || len(notes) != 3 {
		t.Fatalf("notes = %d, %v", len(notes), err)
	}
	edited := notes[0]
	edited.Body = "a completely different body"
	if _, err := f.store.ReplaceNote(context.Background(), edited); err != nil {
		t.Fatal(err)
	}
	third := f.run(t, app.IndexVectorsOptions{})
	if third.Already != 2 || third.Embedded != 1 {
		t.Fatalf("after edit = %+v", third)
	}
}

func TestIndexVectorsDryRunTouchesNothing(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t, "alpha note text", "beta note text")
	result := f.run(t, app.IndexVectorsOptions{DryRun: true})
	if !result.DryRun || result.Scanned != 2 || remaining(result) != 2 || f.embedder.calls != 0 || f.lookup.calls != 0 {
		t.Fatalf("dry run = %+v, calls %d", result, f.embedder.calls)
	}
	if _, err := os.Stat(f.sidecar()); !os.IsNotExist(err) {
		t.Fatalf("dry run created the sidecar: %v", err)
	}
	f.run(t, app.IndexVectorsOptions{Limit: 1})
	f.cfg.Embeddings.Dim = 4
	result = f.run(t, app.IndexVectorsOptions{DryRun: true})
	if result.Already != 1 || remaining(result) != 1 {
		t.Fatalf("dry run with dim = %+v", result)
	}
}

func TestIndexVectorsResumesAfterProviderFailure(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t, "n1 text here", "n2 text here", "n3 text here", "n4 text here", "n5 text here")
	batch := 2
	f.cfg.Embeddings.Batch = &batch
	f.embedder.failAt = 2
	f.embedder.failKind = ports.EmbedderUnavailable

	stopped, err := f.app().IndexVectors(context.Background(), app.IndexVectorsOptions{})

	if ports.EmbedderErrorKindOf(err) != ports.EmbedderUnavailable || stopped.Stopped != "unavailable" ||
		stopped.Embedded != 2 || remaining(stopped) != 3 {
		t.Fatalf("stopped = %+v, err %v", stopped, err)
	}
	f.embedder.failAt = 0
	resumed := f.run(t, app.IndexVectorsOptions{})
	if resumed.Already != 2 || resumed.Embedded != 3 || remaining(resumed) != 0 {
		t.Fatalf("resumed = %+v", resumed)
	}
}

func TestIndexVectorsBadRecordDoesNotBlock(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t, "good one text", "POISON text", "good two text")
	f.embedder.poison = "POISON"

	result := f.run(t, app.IndexVectorsOptions{})

	if result.Embedded != 2 || result.Failed != 1 || remaining(result) != 1 {
		t.Fatalf("result = %+v", result)
	}
	calls := f.embedder.calls
	// The next pass skips the record while it backs off: no request.
	again := f.run(t, app.IndexVectorsOptions{})
	if again.BackingOff != 1 || again.Failed != 0 || f.embedder.calls != calls || remaining(again) != 1 {
		t.Fatalf("again = %+v, calls %d -> %d", again, calls, f.embedder.calls)
	}
	failures, err := f.vectors.Failures(context.Background(), fakeSpace)
	if err != nil || len(failures) != 1 || failures[0].Count != 1 {
		t.Fatalf("failures = %+v, %v", failures, err)
	}
	// --retry-failed sends it again and counts the second failure.
	retried := f.run(t, app.IndexVectorsOptions{RetryFailed: true})
	if retried.Failed != 1 || retried.BackingOff != 0 || f.embedder.calls != calls+1 {
		t.Fatalf("retried = %+v", retried)
	}
	if failures, _ = f.vectors.Failures(context.Background(), fakeSpace); failures[0].Count != 2 {
		t.Fatalf("count = %+v", failures)
	}
	// Once the provider accepts it, the failure row is cleared.
	f.embedder.poison = ""
	fixed := f.run(t, app.IndexVectorsOptions{RetryFailed: true})
	if fixed.Embedded != 1 || remaining(fixed) != 0 {
		t.Fatalf("fixed = %+v", fixed)
	}
	if failures, _ = f.vectors.Failures(context.Background(), fakeSpace); len(failures) != 0 {
		t.Fatalf("failure kept = %+v", failures)
	}
}

func TestIndexVectorsBackOffExpiresAndLimitAppliesAfterSkip(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t, "POISON one text", "POISON two text")
	f.embedder.poison = "POISON"
	first := f.run(t, app.IndexVectorsOptions{})
	if first.Failed != 2 || first.Embedded != 0 {
		t.Fatalf("first = %+v", first)
	}
	// Two bad records back off; a limit of 1 still reaches the new good one.
	f.notes(t, "good text here")
	second := f.run(t, app.IndexVectorsOptions{Limit: 1})
	if second.BackingOff != 2 || second.Embedded != 1 {
		t.Fatalf("second = %+v", second)
	}
	// After the one-hour back-off the records are tried again.
	f.now = f.now.Add(61 * time.Minute)
	third := f.run(t, app.IndexVectorsOptions{})
	if third.BackingOff != 0 || third.Failed != 2 {
		t.Fatalf("third = %+v", third)
	}
	// The second failure doubles the delay: 61 minutes later they still wait.
	f.now = f.now.Add(61 * time.Minute)
	if fourth := f.run(t, app.IndexVectorsOptions{}); fourth.BackingOff != 2 {
		t.Fatalf("fourth = %+v", fourth)
	}
}

func TestVectorRetryDelay(t *testing.T) {
	for count, want := range map[int]time.Duration{1: time.Hour, 2: 2 * time.Hour, 5: 16 * time.Hour, 6: 24 * time.Hour, 40: 24 * time.Hour} {
		if got := app.VectorRetryDelay(count); got != want {
			t.Errorf("delay(%d) = %s, want %s", count, got, want)
		}
	}
}

func TestIndexVectorsUnavailableIsNotRecordedAsFailure(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t, "n1 text here")
	f.embedder.failAt = 1
	f.embedder.failKind = ports.EmbedderUnavailable
	if _, err := f.app().IndexVectors(context.Background(), app.IndexVectorsOptions{}); err == nil {
		t.Fatal("no error")
	}
	if failures, err := f.vectors.Failures(context.Background(), fakeSpace); err != nil || len(failures) != 0 {
		t.Fatalf("failures = %+v, %v", failures, err)
	}
}

// The embedder factory fails before the space is known: remaining is
// unknown, not zero.
func TestIndexVectorsRemainingUnknownWhenStartFails(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t, "n1 text here")
	application := app.New(f.cfg, app.Dependencies{Store: f.store, Vectors: app.VectorDependencies{
		Store: f.vectors,
		Embedder: func(context.Context) (ports.Embedder, error) {
			return nil, &ports.EmbedderError{Kind: ports.EmbedderUnauthorized, Message: "no key"}
		},
	}})
	result, err := application.IndexVectors(context.Background(), app.IndexVectorsOptions{})
	if err == nil || result.Stopped != "unauthorized" || result.Remaining != nil {
		t.Fatalf("result = %+v, err %v", result, err)
	}
}

func remaining(result app.IndexVectorsResult) int {
	if result.Remaining == nil {
		return -1
	}
	return *result.Remaining
}

func TestIndexVectorsLimitAndProgress(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t, "n1 text here", "n2 text here", "n3 text here")
	var seen []app.VectorProgress
	result := f.run(t, app.IndexVectorsOptions{Limit: 2, Progress: func(p app.VectorProgress) { seen = append(seen, p) }})
	if result.Embedded != 2 || remaining(result) != 1 || len(seen) == 0 || seen[len(seen)-1] != (app.VectorProgress{Done: 2, Total: 2}) {
		t.Fatalf("result = %+v, progress %v", result, seen)
	}
}

func TestIndexVectorsLockBusy(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	_, err := f.app().IndexVectors(context.Background(), app.IndexVectorsOptions{
		Lock: func() (func() error, error) { return nil, app.ErrVectorRunBusy },
	})
	if !errors.Is(err, app.ErrVectorRunBusy) {
		t.Fatalf("err = %v", err)
	}
}

func TestIndexVectorsPrunesRecordsOutOfScope(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t, "n1 text here", "n2 text here")
	f.run(t, app.IndexVectorsOptions{})
	f.cfg.Embeddings.Kinds = []string{"decision"}
	result := f.run(t, app.IndexVectorsOptions{})
	if result.Pruned != 2 || result.Scanned != 0 {
		t.Fatalf("result = %+v", result)
	}
}

// Acceptance 6: deleting index/vectors.db leaves lexical search working and
// the next run rebuilds the sidecar.
func TestIndexVectorsSidecarDeletedSearchStillWorks(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t, "searchable kestrel note")
	f.run(t, app.IndexVectorsOptions{})
	if err := f.vectors.Close(); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(f.sidecar() + suffix)
	}
	index, err := sqliteindex.Open(filepath.Join(f.dataDir, "index", "brain.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer index.Close()
	lexical := app.New(f.cfg, app.Dependencies{Store: f.store, Index: index})
	if _, err := lexical.Reindex(context.Background(), app.IndexOptions{}); err != nil {
		t.Fatal(err)
	}
	hits, err := lexical.Search(context.Background(), "kestrel", "demo", 5)
	if err != nil || len(hits) == 0 {
		t.Fatalf("search = %v, %v", hits, err)
	}
	rebuilt := f.run(t, app.IndexVectorsOptions{})
	if rebuilt.Embedded != 1 {
		t.Fatalf("rebuilt = %+v", rebuilt)
	}
	if _, err := os.Stat(f.sidecar()); err != nil {
		t.Fatalf("sidecar not rebuilt: %v", err)
	}
}

// Acceptance 5 through the real memory-jsonl source, digest and promotion:
// a matching space stores foreign vectors, a different one re-embeds.
func TestIndexVectorsForeignIntakeAcceptance(t *testing.T) {
	memory := newMemoryFixture(t)
	ctx := context.Background()
	var lines strings.Builder
	for i := range 3 {
		fmt.Fprintf(&lines, "{\"id\":\"m-%03d\",\"text\":%q,\"vector\":[%d,1,0,0]}\n", i, distinctMemory(i), i+1)
	}
	if err := os.WriteFile(memory.file, []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	connections, err := fsstore.NewConnectionStore(memory.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	setModel(t, connections, "fake-embed", "true")
	memory.run(t)
	digest := memory.digest(t, true)
	for _, entry := range digest.Entries {
		if _, err := memory.app.Promote(ctx, app.PromoteOptions{ProposalID: entry.Proposal.ID, ProjectID: "demo", Yes: true}); err != nil {
			t.Fatalf("promote: %v", err)
		}
	}
	f := newVectorFixture(t, memory.dataDir, memory.store, connections)

	matched := f.run(t, app.IndexVectorsOptions{})

	if matched.Scanned != 3 || matched.Foreign != 3 || matched.Embedded != 0 || f.embedder.calls != 0 {
		t.Fatalf("matched = %+v, embed calls %d", matched, f.embedder.calls)
	}
	if len(matched.Sources) != 1 || matched.Sources[0].Status != app.SourceSpaceEqual || matched.Sources[0].ConnectionID != "mem" {
		t.Fatalf("sources = %+v", matched.Sources)
	}
	stats, err := f.vectors.Stats(ctx)
	if err != nil || len(stats) != 1 || stats[0].ByOrigin["foreign:mem"] != 3 {
		t.Fatalf("stats = %+v, %v", stats, err)
	}

	// A source whose space differs only by normalised false is accepted.
	resetSidecar(t, f)
	setModel(t, connections, "fake-embed", "false")
	normalised := f.run(t, app.IndexVectorsOptions{})
	if normalised.Foreign != 3 || normalised.Sources[0].Status != app.SourceSpaceNormalised {
		t.Fatalf("normalised = %+v", normalised)
	}

	resetSidecar(t, f)
	setModel(t, connections, "other-model", "true")
	// The promoted imports are quarantined: with no usable foreign vector
	// their text is held, never sent.
	held := f.run(t, app.IndexVectorsOptions{})
	if held.Held != 3 || held.ReEmbedded != 0 || f.embedder.calls != 0 || held.Sources[0].Status != app.SourceSpaceDifferent {
		t.Fatalf("held = %+v, embed calls %d", held, f.embedder.calls)
	}
	reviewAll(t, f)
	different := f.run(t, app.IndexVectorsOptions{})
	if different.Foreign != 0 || different.ReEmbedded != 3 || different.Held != 0 || different.Sources[0].Status != app.SourceSpaceDifferent {
		t.Fatalf("different = %+v", different)
	}
	stats, _ = f.vectors.Stats(ctx)
	if stats[0].ByOrigin["embedded"] != 3 {
		t.Fatalf("stats = %+v", stats)
	}
}

func reviewAll(t *testing.T, f *vectorFixture) {
	t.Helper()
	if _, err := f.app().ReviewRecords(context.Background(), app.ReviewRecordOptions{ProjectID: "demo", All: true}); err != nil {
		t.Fatal(err)
	}
}

// recordingEmbedder captures every text sent.
type recordingEmbedder struct {
	fakeEmbedder
	sent []string
}

func (r *recordingEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	r.sent = append(r.sent, texts...)
	return r.fakeEmbedder.Embed(ctx, texts)
}

// A quarantined record without a vector source is held: its text is never
// sent, it does not use a limit slot, and it is embedded after review.
func TestIndexVectorsHoldsQuarantinedText(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t, "trusted note text")
	ctx := context.Background()
	if _, err := f.app().Note(ctx, app.NoteInput{ProjectID: "demo", Title: "imported secret text",
		Body: "imported secret body", Provenance: domain.Provenance{Origin: domain.OriginImport, Trust: domain.TrustStated}}); err != nil {
		t.Fatal(err)
	}
	recorder := &recordingEmbedder{}
	application := app.New(f.cfg, app.Dependencies{Store: f.store, Now: func() time.Time { return f.now },
		Vectors: app.VectorDependencies{Store: f.vectors, Sources: f.lookup,
			Embedder: func(context.Context) (ports.Embedder, error) { return recorder, nil }}})

	result, err := application.IndexVectors(ctx, app.IndexVectorsOptions{Limit: 1})

	if err != nil || result.Held != 1 || result.Embedded != 1 || remaining(result) != 1 {
		t.Fatalf("result = %+v, err %v", result, err)
	}
	for _, text := range recorder.sent {
		if strings.Contains(text, "imported secret") {
			t.Fatalf("quarantined text sent: %q", text)
		}
	}
	reviewAll(t, f)
	after, err := application.IndexVectors(ctx, app.IndexVectorsOptions{})
	if err != nil || after.Held != 0 || after.Embedded != 1 || remaining(after) != 0 {
		t.Fatalf("after review = %+v, err %v", after, err)
	}
}

// Only accepted takeaways are embedded; proposed, rejected and retired ones
// never leave the machine.
func TestIndexVectorsEmbedsAcceptedTakeawaysOnly(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t, "a note so the project exists")
	f.cfg.Embeddings.Kinds = []string{domain.TakeawayKind}
	ctx := context.Background()
	transitions := map[string][]domain.TakeawayStatus{
		"proposed": nil,
		"accepted": {domain.TakeawayAccepted},
		"rejected": {domain.TakeawayRejected},
		"retired":  {domain.TakeawayAccepted, domain.TakeawayRetired},
	}
	for name, steps := range transitions {
		takeaway, err := domain.NewTakeaway(domain.TakeawayDraft{
			ProjectID: "demo", Polarity: domain.TakeawayPositive, Category: domain.TakeawayTooling,
			Scope: domain.TakeawayScopeProject, Trigger: "Running the " + name + " packages",
			Recommendation: "Recommendation of the " + name + " takeaway", Confidence: 0.8,
			Origin: domain.TakeawayOriginAgent, Session: "native-" + name, Harness: "claude",
			Evidence: []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceSession,
				ID: "ses-2026-12-06-claude-3fa900000000000" + strconv.Itoa(len(name))}},
		}, f.now)
		if err != nil {
			t.Fatalf("NewTakeaway %s: %v", name, err)
		}
		created, err := f.store.CreateTakeaway(ctx, takeaway)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		for _, status := range steps {
			if _, err := f.app().SetTakeawayStatus(ctx, app.TakeawayStatusOptions{ProjectID: "demo", ID: created.ID,
				Status: status, Reviewer: domain.TakeawayReviewerHuman}); err != nil {
				t.Fatalf("%s -> %s: %v", name, status, err)
			}
		}
	}
	recorder := &recordingEmbedder{}
	application := app.New(f.cfg, app.Dependencies{Store: f.store, Takeaways: f.store, Now: func() time.Time { return f.now },
		Vectors: app.VectorDependencies{Store: f.vectors,
			Embedder: func(context.Context) (ports.Embedder, error) { return recorder, nil }}})

	result, err := application.IndexVectors(ctx, app.IndexVectorsOptions{})

	if err != nil || result.Scanned != 1 || result.Embedded != 1 || len(recorder.sent) != 1 ||
		!strings.Contains(recorder.sent[0], "accepted") {
		t.Fatalf("result = %+v, sent %q, err %v", result, recorder.sent, err)
	}
}

func setModel(t *testing.T, connections ports.ConnectionStore, model, normalised string) {
	t.Helper()
	connection, err := connections.Get(context.Background(), "mem")
	if err != nil {
		t.Fatal(err)
	}
	connection.Settings["model"] = model
	connection.Settings["normalised"] = normalised
	if err := connections.Update(context.Background(), connection); err != nil {
		t.Fatal(err)
	}
}

func resetSidecar(t *testing.T, f *vectorFixture) {
	t.Helper()
	if err := f.vectors.Close(); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(f.sidecar() + suffix)
	}
}

// failingSource is a VectorSource whose store is down.
type failingSource struct{ ports.VectorSource }

func (failingSource) VectorSpace(context.Context) (domain.VectorSpace, error) {
	return domain.VectorSpace{}, errors.New("store down")
}

type failingLookup struct{}

func (failingLookup) VectorSource(context.Context, string) (ports.VectorSource, bool, error) {
	return failingSource{}, true, nil
}

func TestIndexVectorsFailingSourceDoesNotStopRun(t *testing.T) {
	memory := newMemoryFixture(t)
	ctx := context.Background()
	memory.write(t, distinctMemory(1), distinctMemory(2))
	memory.run(t)
	for _, entry := range memory.digest(t, true).Entries {
		if _, err := memory.app.Promote(ctx, app.PromoteOptions{ProposalID: entry.Proposal.ID, ProjectID: "demo", Yes: true}); err != nil {
			t.Fatal(err)
		}
	}
	connections, err := fsstore.NewConnectionStore(memory.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	f := newVectorFixture(t, memory.dataDir, memory.store, connections)
	application := app.New(f.cfg, app.Dependencies{Store: f.store, Vectors: app.VectorDependencies{
		Store: f.vectors, Sources: failingLookup{},
		Embedder: func(context.Context) (ports.Embedder, error) { return f.embedder, nil },
	}})

	reviewAll(t, f)
	result, err := application.IndexVectors(ctx, app.IndexVectorsOptions{})

	if err != nil || result.ReEmbedded != 2 || result.Foreign != 0 || len(result.Warnings) == 0 ||
		result.Sources[0].Status != app.SourceSpaceError {
		t.Fatalf("result = %+v, err %v", result, err)
	}
	for _, warning := range result.Warnings {
		if strings.Contains(warning, "store down") {
			t.Fatalf("warning carries the source error text: %q", warning)
		}
	}
}

func embeddingsDoctor(t *testing.T, application *app.App, name string) app.DoctorCheck {
	t.Helper()
	report, err := application.Doctor(context.Background(), app.DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range report.Checks {
		if check.Name == name {
			return check
		}
	}
	t.Fatalf("no %s check", name)
	return app.DoctorCheck{}
}

type mapSecrets map[string]string

func (m mapSecrets) Get(_ context.Context, key string) (string, error) {
	if v, ok := m[key]; ok {
		return v, nil
	}
	return "", errors.New("missing")
}
func (mapSecrets) Set(context.Context, string, string) error { return nil }
func (mapSecrets) Delete(context.Context, string) error      { return nil }
func (mapSecrets) Names(context.Context) ([]string, error)   { return nil, nil }

func TestDoctorEmbeddingsCheck(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t, "n1 text here", "n2 text here")

	f.cfg.Embeddings = config.EmbeddingsConfig{}
	if check := embeddingsDoctor(t, f.app(), "embeddings"); check.Status != "ok" || !strings.HasPrefix(check.Message, "off") {
		t.Fatalf("off = %+v", check)
	}

	f.cfg.Embeddings = config.EmbeddingsConfig{Enabled: true, BaseURL: "http://127.0.0.1:11434/v1", Model: "fake-embed", Dim: 4}
	check := embeddingsDoctor(t, f.app(), "embeddings")
	if check.Status != "ok" || !strings.Contains(check.Message, "http://127.0.0.1:11434 (loopback)") ||
		strings.Contains(check.Message, "/v1") || !strings.Contains(check.Message, "not created") {
		t.Fatalf("loopback = %+v", check)
	}
	f.run(t, app.IndexVectorsOptions{Limit: 1})
	check = embeddingsDoctor(t, f.app(), "embeddings")
	if !strings.Contains(check.Message, "embedded=1") || !strings.Contains(check.Message, "1 pending") {
		t.Fatalf("sidecar = %+v", check)
	}

	const secretValue = "DOCTOR-SECRET-VALUE"
	f.cfg.Embeddings = config.EmbeddingsConfig{Enabled: true, BaseURL: "https://embed.example.com/v1", Model: "m",
		AllowRemote: true, APIKey: "$keychain"}
	application := app.New(f.cfg, app.Dependencies{Store: f.store, Secrets: mapSecrets{config.EmbeddingsAPIKeySecret: secretValue}})
	check = embeddingsDoctor(t, application, "embeddings")
	if check.Status != "warn" || !strings.Contains(check.Message, "REMOTE") || !strings.Contains(check.Message, "resolves") ||
		strings.Contains(check.Message, secretValue) {
		t.Fatalf("remote = %+v", check)
	}
	application = app.New(f.cfg, app.Dependencies{Store: f.store, Secrets: mapSecrets{}})
	if check := embeddingsDoctor(t, application, "embeddings"); check.Status != "fail" || !strings.Contains(check.Message, "missing") {
		t.Fatalf("missing credential = %+v", check)
	}
}

// Doctor and a dry run on a damaged sidecar report it and change nothing on
// disk; the next write run rebuilds it.
func TestDamagedSidecarReadPathsChangeNothing(t *testing.T) {
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t, "n1 text here")
	f.cfg.Embeddings.Dim = 4
	garbage := []byte("not a sqlite database, garbage bytes only ............")
	if err := os.MkdirAll(filepath.Dir(f.sidecar()), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.sidecar(), garbage, 0o600); err != nil {
		t.Fatal(err)
	}

	check := embeddingsDoctor(t, f.app(), "embeddings")
	dry := f.run(t, app.IndexVectorsOptions{DryRun: true})

	if !strings.Contains(check.Message, "unreadable") {
		t.Fatalf("doctor = %+v", check)
	}
	if remaining(dry) != 1 || len(dry.Warnings) == 0 {
		t.Fatalf("dry run = %+v", dry)
	}
	got, err := os.ReadFile(f.sidecar())
	if err != nil || string(got) != string(garbage) {
		t.Fatalf("sidecar changed: %v", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(f.sidecar() + suffix); !os.IsNotExist(err) {
			t.Fatalf("%s created: %v", suffix, err)
		}
	}
	if rebuilt := f.run(t, app.IndexVectorsOptions{}); rebuilt.Embedded != 1 {
		t.Fatalf("rebuilt = %+v", rebuilt)
	}
}
