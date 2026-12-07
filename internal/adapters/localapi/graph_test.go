package localapi

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// fakeGraph serves a three-node graph and applies the node cap, so the cap
// and truncated flag can be checked end to end.
type fakeGraph struct {
	calls int
	last  app.KnowledgeGraphOptions
	err   error
}

func newFakeGraph() *fakeGraph { return &fakeGraph{} }

func (f *fakeGraph) KnowledgeGraph(_ context.Context, opts app.KnowledgeGraphOptions) (domain.KnowledgeGraph, error) {
	f.calls++
	f.last = opts
	if f.err != nil {
		return domain.KnowledgeGraph{}, f.err
	}
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	nodes := []domain.GraphNode{
		{ID: "project:brain", Kind: domain.GraphNodeProject, Label: "Brain", Project: "brain", TS: at},
		{ID: "note-1", Kind: domain.GraphNodeNote, Label: "One", Project: "brain", TS: at},
		{ID: "note-2", Kind: domain.GraphNodeNote, Label: "Two", Project: "brain", TS: at.Add(time.Hour)},
	}
	edges := []domain.GraphEdge{
		{From: "note-1", To: "project:brain", Type: domain.GraphEdgeInProject},
		{From: "note-2", To: "project:brain", Type: domain.GraphEdgeInProject},
		{From: "note-2", To: "note-1", Type: "depends_on", Status: domain.GraphStatusPending},
	}
	return domain.BuildKnowledgeGraph(nodes, edges, domain.GraphBuildOptions{MaxNodes: opts.MaxNodes}), nil
}

func graphFixture(t *testing.T) (*testFixture, *fakeGraph) {
	t.Helper()
	fixture := newFixture(t)
	fake := newFakeGraph()
	fixture.handler.opts.Graph = fake
	return fixture, fake
}

func TestGraphRouteReturnsTheContract(t *testing.T) {
	// Arrange
	fixture, fake := graphFixture(t)
	// Act
	got := request(fixture, http.MethodGet, "/v1/graph?project=brain&kinds=note,project&kinds=note&since=7d", "", nil)
	// Assert
	if got.Code != http.StatusOK {
		t.Fatalf("status %d: %s", got.Code, got.Body.String())
	}
	var graph domain.KnowledgeGraph
	decoder := json.NewDecoder(got.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&graph); err != nil {
		t.Fatal(err)
	}
	if graph.Stats.Nodes != 3 || graph.Stats.Edges != 3 || graph.Truncated || graph.Edges[1].Status != domain.GraphStatusPending {
		t.Fatalf("graph %+v", graph)
	}
	if fake.last.ProjectID != "brain" || fake.last.MaxNodes != graphDefaultLimit ||
		!slices.Equal(fake.last.Kinds, []string{"note", "project"}) || fake.last.Since.IsZero() {
		t.Fatalf("options %+v", fake.last)
	}
}

func TestGraphRouteCapsNodes(t *testing.T) {
	// Arrange
	fixture, fake := graphFixture(t)
	// Act
	got := request(fixture, http.MethodGet, "/v1/graph?limit=2", "", nil)
	// Assert
	body := decodeMap(t, got.Body.String())
	if got.Code != http.StatusOK || body["truncated"] != true || fake.last.MaxNodes != 2 {
		t.Fatalf("status %d body %v options %+v", got.Code, body, fake.last)
	}
	stats := body["stats"].(map[string]any)
	if stats["nodes"] != float64(2) || stats["total_nodes"] != float64(3) {
		t.Fatalf("stats %v", stats)
	}
}

func TestGraphRouteRefusesBadRequests(t *testing.T) {
	cases := map[string]struct {
		method, path string
		want         int
	}{
		"post":          {http.MethodPost, "/v1/graph", http.StatusMethodNotAllowed},
		"limit zero":    {http.MethodGet, "/v1/graph?limit=0", http.StatusBadRequest},
		"limit too big": {http.MethodGet, "/v1/graph?limit=5001", http.StatusBadRequest},
		"unknown kind":  {http.MethodGet, "/v1/graph?kinds=memo", http.StatusBadRequest},
		"bad since":     {http.MethodGet, "/v1/graph?since=yesterday-ish", http.StatusBadRequest},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Arrange
			fixture, fake := graphFixture(t)
			// Act
			got := request(fixture, tc.method, tc.path, "", nil)
			// Assert
			if got.Code != tc.want || fake.calls != 0 {
				t.Fatalf("status %d (want %d), calls %d: %s", got.Code, tc.want, fake.calls, got.Body.String())
			}
		})
	}
}

func TestGraphRouteHonoursTheAllowlist(t *testing.T) {
	// Arrange
	fixture, fake := graphFixture(t)
	fixture.handler.opts.ProjectAllowlist = []string{"brain"}
	// Act + Assert: an omitted project binds to the only allowed project.
	if got := request(fixture, http.MethodGet, "/v1/graph", "", nil); got.Code != http.StatusOK || fake.last.ProjectID != "brain" {
		t.Fatalf("bound = %d %+v", got.Code, fake.last)
	}
	calls := fake.calls
	if got := request(fixture, http.MethodGet, "/v1/graph?project=other", "", nil); got.Code != http.StatusBadRequest || fake.calls != calls {
		t.Fatalf("outside = %d calls %d", got.Code, fake.calls)
	}
	fixture.handler.opts.ProjectAllowlist = []string{"brain", "other"}
	got := request(fixture, http.MethodGet, "/v1/graph", "", nil)
	if got.Code != http.StatusOK || fake.last.ProjectID != "" || !slices.Equal(fake.last.AllowedProjects, []string{"brain", "other"}) {
		t.Fatalf("wide allowlist = %d %+v", got.Code, fake.last)
	}
	fixture.handler.opts.ProjectAllowlist = nil
	if got := request(fixture, http.MethodGet, "/v1/graph", "", nil); got.Code != http.StatusOK || fake.last.ProjectID != "" || fake.last.AllowedProjects != nil {
		t.Fatalf("no allowlist = %d %+v", got.Code, fake.last)
	}
}

func TestGraphRouteMapsErrorsAndMissingService(t *testing.T) {
	// Arrange
	fixture, fake := graphFixture(t)
	fake.err = domain.ErrNotFound
	// Act
	notFound := request(fixture, http.MethodGet, "/v1/graph?project=brain", "", nil)
	fixture.handler.opts.Graph = nil
	missing := request(fixture, http.MethodGet, "/v1/graph", "", nil)
	// Assert
	if notFound.Code != http.StatusNotFound || missing.Code != http.StatusInternalServerError {
		t.Fatalf("not found %d, missing %d", notFound.Code, missing.Code)
	}
}
