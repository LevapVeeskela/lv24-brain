package app_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

// unifyApp builds the report application over a memory fixture; f adds
// the sidecar, the embedder and the vector source lookup.
func unifyApp(t *testing.T, m *memoryFixture, f *vectorFixture) *app.App {
	t.Helper()
	connections, err := fsstore.NewConnectionStore(m.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.DataDir = m.dataDir
	cfg.User = "alice"
	deps := app.Dependencies{
		Store: m.store, Connections: connections, Items: m.store.Items(), Proposals: m.store, Takeaways: m.store,
		Index: m.index, Now: func() time.Time { return m.clock },
	}
	if f != nil {
		cfg = f.cfg
		deps.Vectors = app.VectorDependencies{
			Store:    f.vectors,
			Embedder: func(context.Context) (ports.Embedder, error) { return f.embedder, nil },
			Sources:  f.lookup,
		}
	}
	return app.New(cfg, deps)
}

func unifyReport(t *testing.T, a *app.App, opts app.UnifyReportOptions) app.UnifyReport {
	t.Helper()
	opts.MemoryProviders = connectorbuild.Builtin().ProvidersEmitting(domain.ItemMemory)
	report, err := a.UnifyReport(context.Background(), opts)
	if err != nil {
		t.Fatalf("UnifyReport: %v", err)
	}
	return report
}

// Acceptance §10.1 and §10.4 of spec S3: 100 lines, 10 exact duplicates of
// curated records; the report shows 100 read, 10 duplicates, 90 proposed. A
// second run reads nothing new and the report is unchanged. With embeddings
// off the vector columns are off and no sidecar is created.
func TestUnifyReportAcceptanceEndToEnd(t *testing.T) {
	fixture := newMemoryFixture(t)
	texts := make([]string, 100)
	for index := range texts {
		texts[index] = distinctMemory(index)
	}
	for index := 0; index < 100; index += 10 {
		fixture.note(t, texts[index])
	}
	fixture.write(t, texts...)
	fixture.run(t)
	fixture.digest(t, true)
	// The sidecar is wired but embeddings are off: nothing may open it.
	sidecar := filepath.Join(fixture.dataDir, "index", "vectors.db")
	vectors := vectorindex.New(sidecar)
	t.Cleanup(func() { _ = vectors.Close() })
	connections, err := fsstore.NewConnectionStore(fixture.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.DataDir = fixture.dataDir
	cfg.User = "alice"
	application := app.New(cfg, app.Dependencies{
		Store: fixture.store, Connections: connections, Items: fixture.store.Items(), Proposals: fixture.store,
		Index: fixture.index, Now: func() time.Time { return fixture.clock },
		Vectors: app.VectorDependencies{Store: vectors, Sources: &countingLookup{connections: connections}},
	})

	first := unifyReport(t, application, app.UnifyReportOptions{Runs: fixture.store})

	if len(first.Connections) != 1 {
		t.Fatalf("connections = %+v", first.Connections)
	}
	entry := first.Connections[0]
	if entry.ConnectionID != "mem" || entry.Provider != "memory-jsonl" || entry.ProjectID != "demo" || entry.Problem != "" {
		t.Fatalf("entry = %+v", entry)
	}
	if entry.Items != (app.UnifyItems{Live: 100}) {
		t.Fatalf("items = %+v", entry.Items)
	}
	if entry.LastRun == nil || entry.LastRun.Seen != 100 || entry.LastRun.Upserted != 100 || entry.LastRun.Status == "" {
		t.Fatalf("last run = %+v", entry.LastRun)
	}
	digest := entry.Digest
	if digest.Scanned != 100 || digest.Duplicates != 10 || digest.WouldPropose != 90 ||
		digest.NearDuplicates != 0 || digest.VectorNearDuplicates != 0 || digest.TooShort != 0 {
		t.Fatalf("digest = %+v", digest)
	}
	if digest.VectorSignal == nil || digest.VectorSignal.On || digest.VectorSignal.Reason == "" {
		t.Fatalf("vector signal = %+v", digest.VectorSignal)
	}
	if entry.Proposals != (app.UnifyProposals{Pending: 90}) {
		t.Fatalf("proposals = %+v", entry.Proposals)
	}
	if first.Vectors.Status != app.UnifyVectorsOff || first.Vectors.Reason == "" || entry.Vectors != nil || first.Totals.Vectors != nil {
		t.Fatalf("vectors = %+v / %+v / %+v", first.Vectors, entry.Vectors, first.Totals.Vectors)
	}
	if first.Totals.Items.Live != 100 || first.Totals.Digest.Duplicates != 10 || first.Totals.Proposals.Pending != 90 {
		t.Fatalf("totals = %+v", first.Totals)
	}

	fixture.host.Now = func() time.Time { return fixture.clock.Add(time.Hour) }
	if stats := fixture.run(t); stats.Seen != 0 {
		t.Fatalf("second run stats = %+v", stats)
	}
	second := unifyReport(t, application, app.UnifyReportOptions{Runs: fixture.store})

	if run := second.Connections[0].LastRun; run == nil || run.Seen != 0 || run.Upserted != 0 || !run.StartedAt.After(entry.LastRun.StartedAt) {
		t.Fatalf("second last run = %+v", run)
	}
	first.Connections[0].LastRun, second.Connections[0].LastRun = nil, nil
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("report changed:\nfirst  %+v\nsecond %+v", first, second)
	}
	if _, err := os.Stat(sidecar); !os.IsNotExist(err) {
		t.Fatalf("index/vectors.db exists or cannot be checked: %v", err)
	}
}

// Acceptance §10.5: vectors of a source in the active space are reported as
// reused; after a model change they are re-embedded.
func TestUnifyReportVectorsReusedThenReembedded(t *testing.T) {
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
	for _, entry := range memory.digest(t, true).Entries {
		if _, err := memory.app.Promote(ctx, app.PromoteOptions{ProposalID: entry.Proposal.ID, ProjectID: "demo", Yes: true}); err != nil {
			t.Fatalf("promote: %v", err)
		}
	}
	f := newVectorFixture(t, memory.dataDir, memory.store, connections)
	f.run(t, app.IndexVectorsOptions{})

	reused := unifyReport(t, unifyApp(t, memory, f), app.UnifyReportOptions{ConnectionID: "mem"})

	if reused.Vectors.Status != app.UnifyVectorsOn || reused.Vectors.ActiveSpace == nil || !reused.Vectors.ActiveSpace.Equal(fakeSpace) {
		t.Fatalf("vector state = %+v", reused.Vectors)
	}
	entry := reused.Connections[0]
	if entry.Vectors == nil || entry.Vectors.Reused != 3 || entry.Vectors.ReEmbedded != 0 || entry.Vectors.NotEmbedded != 0 ||
		entry.Vectors.SpaceStatus != app.SourceSpaceEqual {
		t.Fatalf("vectors = %+v", entry.Vectors)
	}
	if entry.Proposals.Promoted != 3 || entry.Digest.Scanned != 3 || entry.Digest.WouldPropose != 0 {
		t.Fatalf("entry = %+v", entry)
	}
	if reused.Totals.Vectors == nil || reused.Totals.Vectors.Reused != 3 {
		t.Fatalf("totals = %+v", reused.Totals.Vectors)
	}

	resetSidecar(t, f)
	setModel(t, connections, "other-model", "true")
	f.cfg.Embeddings.Dim = fakeSpace.Dim
	pending := unifyReport(t, unifyApp(t, memory, f), app.UnifyReportOptions{})
	if v := pending.Connections[0].Vectors; v == nil || v.NotEmbedded != 3 || v.Reused != 0 || v.SpaceStatus != app.SourceSpaceDifferent {
		t.Fatalf("before re-embedding = %+v", v)
	}
	reviewAll(t, f)
	f.run(t, app.IndexVectorsOptions{})

	reembedded := unifyReport(t, unifyApp(t, memory, f), app.UnifyReportOptions{})

	if v := reembedded.Connections[0].Vectors; v == nil || v.ReEmbedded != 3 || v.Reused != 0 || v.NotEmbedded != 0 ||
		v.SpaceStatus != app.SourceSpaceDifferent || v.SourceSpace.Model != "other-model" {
		t.Fatalf("re-embedded = %+v", v)
	}
}

// The cosine signal marks an item whose foreign vector is near a curated
// record's vector; a far vector is proposed plainly. The promoted item keeps
// its promoted proposal (skipped).
func TestMemoryDigestVectorNearDuplicate(t *testing.T) {
	memory := newMemoryFixture(t)
	ctx := context.Background()
	writeVectors := func(lines ...string) {
		t.Helper()
		if err := os.WriteFile(memory.file, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	line := func(id string, seed int, vector string) string {
		return fmt.Sprintf("{\"id\":%q,\"text\":%q,\"vector\":%s}", id, distinctMemory(seed), vector)
	}
	writeVectors(line("m-000", 0, "[1,1,0,0]"))
	connections, err := fsstore.NewConnectionStore(memory.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	setModel(t, connections, "fake-embed", "true")
	memory.run(t)
	for _, entry := range memory.digest(t, true).Entries {
		if _, err := memory.app.Promote(ctx, app.PromoteOptions{ProposalID: entry.Proposal.ID, ProjectID: "demo", Yes: true}); err != nil {
			t.Fatalf("promote: %v", err)
		}
	}
	f := newVectorFixture(t, memory.dataDir, memory.store, connections)
	if result := f.run(t, app.IndexVectorsOptions{}); result.Foreign != 1 {
		t.Fatalf("intake = %+v", result)
	}
	writeVectors(line("m-000", 0, "[1,1,0,0]"), line("m-001", 1, "[10,10,1,0]"), line("m-002", 2, "[0,0,1,0]"))
	memory.run(t)

	digest, err := unifyApp(t, memory, f).ProposalDigest(ctx, app.ProposalDigestOptions{ConnectionID: "mem", ProjectID: "demo", All: true})

	if err != nil {
		t.Fatalf("ProposalDigest: %v", err)
	}
	counts := digest.Counts
	if counts.Skipped != 1 || counts.VectorNearDuplicates != 1 || counts.NearDuplicates != 1 || counts.Created != 2 {
		t.Fatalf("counts = %+v", counts)
	}
	if digest.VectorSignal == nil || !digest.VectorSignal.On {
		t.Fatalf("signal = %+v", digest.VectorSignal)
	}
	if f.embedder.calls != 0 {
		t.Fatalf("embedder called %d times", f.embedder.calls)
	}

	// A source that fails turns the signal off; the digest still runs.
	f.lookup = nil
	failing := app.New(f.cfg, app.Dependencies{
		Store: memory.store, Connections: connections, Items: memory.store.Items(), Proposals: memory.store,
		Index: memory.index, Now: func() time.Time { return memory.clock },
		Vectors: app.VectorDependencies{Store: f.vectors, Sources: failingLookup{}},
	})
	off, err := failing.ProposalDigest(ctx, app.ProposalDigestOptions{ConnectionID: "mem", ProjectID: "demo", All: true})
	if err != nil || off.VectorSignal == nil || off.VectorSignal.On || off.VectorSignal.Reason == "" ||
		off.Counts.VectorNearDuplicates != 0 || off.Counts.NearDuplicates != 0 {
		t.Fatalf("failing source = %+v, %+v, %v", off.Counts, off.VectorSignal, err)
	}
}

// An item already recorded under its external id, in the current or the
// legacy engram form, is a duplicate even when its text changed.
func TestMemoryDigestAlreadyImportedThroughIdentityMap(t *testing.T) {
	memory := newMemoryFixture(t)
	ctx := context.Background()
	index, err := sqliteindex.Open(filepath.Join(memory.dataDir, "index", "brain.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = index.Close() })
	connections, err := fsstore.NewConnectionStore(memory.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.DataDir = memory.dataDir
	cfg.User = "alice"
	application := app.New(cfg, app.Dependencies{
		Store: memory.store, Index: index, Connections: connections, Items: memory.store.Items(), Proposals: memory.store,
		Now: func() time.Time { return memory.clock },
	})
	for _, source := range []domain.SourceRef{
		{ConnectionID: "mem", ExternalID: memory.id("m-001")},
		{ConnectionID: "old", ExternalID: "engram:sync-1"},
	} {
		if _, err := application.Note(ctx, app.NoteInput{ProjectID: "demo", Title: "Recorded " + source.ExternalID,
			Body: "an older wording of the memory", Source: &source}); err != nil {
			t.Fatalf("Note: %v", err)
		}
	}
	if _, err := application.Reindex(ctx, app.IndexOptions{}); err != nil {
		t.Fatalf("Reindex: %v", err)
	}
	memory.write(t, distinctMemory(1), distinctMemory(2), distinctMemory(3))
	memory.run(t)
	legacy := domain.Item{
		Ref:  domain.ItemRef{ConnectionID: "mem", ExternalID: "engram:observations:sync-1"},
		Kind: domain.ItemMemory, Title: distinctMemory(4), Body: distinctMemory(4), ProjectID: "demo",
		ObservedAt: memory.clock,
	}
	legacy.Hash = legacy.ComputeHash()
	if _, err := memory.store.Items().Upsert(ctx, legacy); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	digest, err := application.ProposalDigest(ctx, app.ProposalDigestOptions{ConnectionID: "mem", ProjectID: "demo", All: true})

	if err != nil {
		t.Fatalf("ProposalDigest: %v", err)
	}
	// m-000 and m-002 are new; m-001 and the engram item are recorded.
	if digest.Counts.Scanned != 4 || digest.Counts.Duplicates != 2 || digest.Counts.Created != 2 {
		t.Fatalf("counts = %+v", digest.Counts)
	}
}

// An unknown or non-memory --source is a validation error.
func TestUnifyReportSourceErrors(t *testing.T) {
	memory := newMemoryFixture(t)
	ctx := context.Background()
	connections, err := fsstore.NewConnectionStore(memory.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := connections.Create(ctx, domain.Connection{ID: "tracker", Provider: "github", Projects: []string{"demo"},
		Settings: map[string]string{"repo": "example/demo"}}); err != nil {
		t.Fatal(err)
	}
	application := unifyApp(t, memory, nil)
	providers := connectorbuild.Builtin().ProvidersEmitting(domain.ItemMemory)
	for source, want := range map[string]string{"missing": "unknown connection", "tracker": "does not read a memory store"} {
		_, err := application.UnifyReport(ctx, app.UnifyReportOptions{ConnectionID: source, MemoryProviders: providers})
		if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), want) {
			t.Fatalf("source %s: err = %v", source, err)
		}
	}
	report := unifyReport(t, application, app.UnifyReportOptions{})
	if len(report.Connections) != 1 || report.Connections[0].ConnectionID != "mem" {
		t.Fatalf("connections = %+v", report.Connections)
	}
}
