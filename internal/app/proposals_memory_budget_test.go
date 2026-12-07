package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// countingNearest is a sidecar whose Nearest returns fixed hits and counts
// the calls; every other method is unused here.
type countingNearest struct {
	ports.VectorIndex
	hits  []ports.VectorHit
	calls int
}

func (c *countingNearest) Nearest(ctx context.Context, _ domain.VectorSpace, _ []float32, limit int, _ ports.VectorFilter) ([]ports.VectorHit, error) {
	c.calls++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit != vectorNearestHits {
		return nil, errors.New("unexpected limit")
	}
	return c.hits, nil
}

var budgetTestSpace = domain.VectorSpace{Model: "fake-embed", Dim: 2, Metric: domain.VectorMetricCosine, Normalised: true}

func newBudgetSignal(maxLookups int, budget time.Duration, now func() time.Time) *memoryVectorSignal {
	return &memoryVectorSignal{
		state: MemoryVectorSignal{On: true}, active: budgetTestSpace,
		page:       map[string][]float32{"item": {1, 0}},
		maxLookups: maxLookups, budget: budget, now: now, started: now(),
	}
}

func budgetApp(store ports.VectorIndex) *App {
	return New(config.Default(), Dependencies{Vectors: VectorDependencies{Store: store}})
}

func TestVectorSignalLookupBudget(t *testing.T) {
	store := &countingNearest{hits: []ports.VectorHit{{DocKey: "demo/note-1", Score: 0.99}}}
	clock := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	signal := newBudgetSignal(2, time.Hour, func() time.Time { return clock })
	current := map[string]bool{"note-1": true}

	var got []string
	for range 4 {
		id, err := signal.nearest(context.Background(), budgetApp(store), "demo", "item", current)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, id)
	}

	if store.calls != 2 || got[0] != "note-1" || got[1] != "note-1" || got[2] != "" || got[3] != "" {
		t.Fatalf("calls %d, ids %v", store.calls, got)
	}
	if signal.state.On || signal.state.Reason != VectorSignalBudgetExceeded {
		t.Fatalf("state = %+v", signal.state)
	}
}

func TestVectorSignalTimeBudget(t *testing.T) {
	store := &countingNearest{hits: []ports.VectorHit{{DocKey: "demo/note-1", Score: 0.99}}}
	clock := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	signal := newBudgetSignal(VectorSignalMaxLookups, 20*time.Second, func() time.Time { return clock })
	current := map[string]bool{"note-1": true}

	if id, err := signal.nearest(context.Background(), budgetApp(store), "demo", "item", current); err != nil || id != "note-1" {
		t.Fatalf("first lookup = %q, %v", id, err)
	}
	clock = clock.Add(21 * time.Second)
	id, err := signal.nearest(context.Background(), budgetApp(store), "demo", "item", current)

	if err != nil || id != "" || store.calls != 1 || signal.state.Reason != VectorSignalBudgetExceeded {
		t.Fatalf("after budget: id %q, err %v, calls %d, state %+v", id, err, store.calls, signal.state)
	}
}

func TestVectorSignalCancelledContextStopsDigest(t *testing.T) {
	store := &countingNearest{}
	signal := newBudgetSignal(VectorSignalMaxLookups, time.Hour, time.Now)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := signal.nearest(ctx, budgetApp(store), "demo", "item", map[string]bool{})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// Only a current record (one the exact and simhash checks see) is named;
// stale vectors of superseded or deleted records and hits below the
// threshold are passed over.
func TestVectorSignalNamesFirstCurrentRecord(t *testing.T) {
	store := &countingNearest{hits: []ports.VectorHit{
		{DocKey: "demo/note-deleted", Score: 1},
		{DocKey: "demo/decision-superseded", Score: 0.99},
		{DocKey: "other/note-current", Score: 0.98},
		{DocKey: "demo/note-current", Score: 0.95},
		{DocKey: "demo/note-later", Score: 0.94},
	}}
	signal := newBudgetSignal(VectorSignalMaxLookups, time.Hour, time.Now)
	current := map[string]bool{"note-current": true, "note-later": true}

	id, err := signal.nearest(context.Background(), budgetApp(store), "demo", "item", current)

	if err != nil || id != "note-current" {
		t.Fatalf("id = %q, %v", id, err)
	}
	store.hits = []ports.VectorHit{{DocKey: "demo/note-current", Score: VectorNearDuplicateThreshold - 0.01}}
	if id, _ := signal.nearest(context.Background(), budgetApp(store), "demo", "item", current); id != "" {
		t.Fatalf("below threshold named %q", id)
	}
}
