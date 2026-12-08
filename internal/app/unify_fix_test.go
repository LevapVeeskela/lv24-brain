package app_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/connectorbuild"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// promotedVectorFixture imports m-000 with the foreign vector [1,1,0,0],
// promotes it and takes the vector into the sidecar. It returns the memory
// fixture, the vector fixture, the connection store and the promoted note id.
func promotedVectorFixture(t *testing.T) (*memoryFixture, *vectorFixture, ports.ConnectionStore, string) {
	t.Helper()
	memory := newMemoryFixture(t)
	ctx := context.Background()
	writeMemoryVectors(t, memory, memoryVectorLine("m-000", 0, "[1,1,0,0]"))
	connections, err := fsstore.NewConnectionStore(memory.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	setModel(t, connections, "fake-embed", "true")
	memory.run(t)
	var noteID string
	for _, entry := range memory.digest(t, true).Entries {
		result, err := memory.app.Promote(ctx, app.PromoteOptions{ProposalID: entry.Proposal.ID, ProjectID: "demo", Yes: true})
		if err != nil {
			t.Fatalf("promote: %v", err)
		}
		noteID = result.Record.ID
	}
	f := newVectorFixture(t, memory.dataDir, memory.store, connections)
	if result := f.run(t, app.IndexVectorsOptions{}); result.Foreign != 1 {
		t.Fatalf("intake = %+v", result)
	}
	return memory, f, connections, noteID
}

func memoryVectorLine(id string, seed int, vector string) string {
	return fmt.Sprintf("{\"id\":%q,\"text\":%q,\"vector\":%s}", id, distinctMemory(seed), vector)
}

func writeMemoryVectors(t *testing.T, memory *memoryFixture, lines ...string) {
	t.Helper()
	if err := os.WriteFile(memory.file, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Review finding 1: a superseded decision and a deleted record whose vectors
// are still in the sidecar (and closer than the current record) are never
// named; the next current record above the threshold is.
func TestMemoryDigestVectorSignalSkipsStaleRecords(t *testing.T) {
	memory, f, _, noteID := promotedVectorFixture(t)
	ctx := context.Background()
	if _, err := memory.store.AppendDecision(ctx, domain.Decision{
		ID: "decision-2026-12-01-superseded", ProjectID: "demo", Title: "Superseded choice", Context: "an older choice",
		Status: domain.DecisionSuperseded, CreatedAt: memory.clock,
	}); err != nil {
		t.Fatalf("AppendDecision: %v", err)
	}
	// The item's vector [10,10,1,0] matches the stale rows exactly (cosine
	// 1) and the promoted note at about 0.997.
	stale := []float32{10, 10, 1, 0}
	space := fakeSpace
	if err := f.vectors.Upsert(ctx, space, []ports.VectorRow{
		{VectorKey: ports.VectorKey{DocKey: "demo/decision-2026-12-01-superseded", ContentHash: "h1"}, ProjectID: "demo",
			Kind: "decision", Values: stale, Origin: ports.VectorOriginEmbedded},
		{VectorKey: ports.VectorKey{DocKey: "demo/note-2026-12-01-deleted", ContentHash: "h2"}, ProjectID: "demo",
			Kind: "note", Values: stale, Origin: ports.VectorOriginEmbedded},
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	writeMemoryVectors(t, memory, memoryVectorLine("m-000", 0, "[1,1,0,0]"), memoryVectorLine("m-001", 1, "[10,10,1,0]"))
	memory.run(t)

	digest, err := unifyApp(t, memory, f).ProposalDigest(ctx, app.ProposalDigestOptions{ConnectionID: "mem", ProjectID: "demo", All: true})

	if err != nil {
		t.Fatalf("ProposalDigest: %v", err)
	}
	if digest.Counts.VectorNearDuplicates != 1 || len(digest.Entries) != 1 || digest.Entries[0].Proposal.NearDuplicateOf != noteID {
		t.Fatalf("counts %+v, entries %+v, want near duplicate of %s", digest.Counts, digest.Entries, noteID)
	}
}

// spaceCountingLookup counts how often a source is asked for its space.
type spaceCountingLookup struct {
	inner      *countingLookup
	spaceCalls int
}

type spaceCountingSource struct {
	ports.VectorSource
	calls *int
}

func (s spaceCountingSource) VectorSpace(ctx context.Context) (domain.VectorSpace, error) {
	*s.calls++
	return s.VectorSource.VectorSpace(ctx)
}

func (l *spaceCountingLookup) VectorSource(ctx context.Context, id string) (ports.VectorSource, bool, error) {
	source, ok, err := l.inner.VectorSource(ctx, id)
	if !ok || err != nil {
		return source, ok, err
	}
	return spaceCountingSource{VectorSource: source, calls: &l.spaceCalls}, true, nil
}

// Review findings 4 and 7: the report reconciles (read = duplicates + too
// short + skipped + would propose) and asks the source for its space once.
func TestUnifyReportReconcilesAndReadsSpaceOnce(t *testing.T) {
	memory, f, _, _ := promotedVectorFixture(t)
	writeMemoryVectors(t, memory, memoryVectorLine("m-000", 0, "[1,1,0,0]"), memoryVectorLine("m-001", 1, "[10,10,1,0]"),
		memoryVectorLine("m-002", 2, "[0,0,1,0]"), `{"id":"m-003","text":"too short"}`)
	memory.run(t)
	counting := &spaceCountingLookup{inner: f.lookup}
	withLookup := app.New(f.cfg, app.Dependencies{
		Store: memory.store, Connections: f.connection, Items: memory.store.Items(), Proposals: memory.store, Takeaways: memory.store,
		Index: memory.index, Now: func() time.Time { return memory.clock },
		Vectors: app.VectorDependencies{Store: f.vectors, Sources: counting},
	})

	report := unifyReport(t, withLookup, app.UnifyReportOptions{})

	d := report.Connections[0].Digest
	if report.Connections[0].Items.Live != 4 || d.Skipped != 1 || d.TooShort != 1 || d.WouldPropose != 2 || d.Duplicates != 0 ||
		d.VectorNearDuplicates != 1 || d.Truncated {
		t.Fatalf("digest = %+v", d)
	}
	if read := report.Connections[0].Items.Live; read != d.Duplicates+d.TooShort+d.Skipped+d.WouldPropose {
		t.Fatalf("read %d != %+v", read, d)
	}
	if report.Totals.Digest.Skipped != 1 {
		t.Fatalf("totals = %+v", report.Totals.Digest)
	}
	if counting.spaceCalls != 1 || d.VectorSignal == nil || !d.VectorSignal.On {
		t.Fatalf("space read %d times, signal %+v", counting.spaceCalls, d.VectorSignal)
	}
}

// Review finding 9: an unknown --project is a validation error, without
// --source too; an alias resolves to the project id.
func TestUnifyReportUnknownProject(t *testing.T) {
	memory := newMemoryFixture(t)
	application := unifyApp(t, memory, nil)
	_, err := application.UnifyReport(context.Background(), app.UnifyReportOptions{
		ProjectID: "demo-typo", MemoryProviders: connectorbuild.Builtin().ProvidersEmitting(domain.ItemMemory),
	})
	if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "demo-typo") {
		t.Fatalf("err = %v", err)
	}
	report := unifyReport(t, application, app.UnifyReportOptions{ProjectID: "demo"})
	if report.Connections[0].Problem != "" || report.Connections[0].ProjectID != "demo" {
		t.Fatalf("entry = %+v", report.Connections[0])
	}
}
