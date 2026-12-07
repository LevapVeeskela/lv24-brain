package domain_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestGraphLabelIsOneSafeLineOfBoundedLength(t *testing.T) {
	cases := map[string]struct{ in, want string }{
		"first non-blank line":      {"\n  \nTitle here\nsecond line", "Title here"},
		"controls become one space": {"a\tb\x00c\u202ed\u2028e", "a b c d e"},
		"trimmed":                   {"   padded   ", "padded"},
		"empty":                     {"", ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			got := domain.GraphLabel(tc.in)
			// Assert
			if got != tc.want {
				t.Fatalf("GraphLabel(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
	long := domain.GraphLabel(strings.Repeat("ж", 200))
	if utf8.RuneCountInString(long) != domain.GraphLabelMaxRunes || !strings.HasSuffix(long, "…") || !utf8.ValidString(long) {
		t.Fatalf("long label %q (%d runes)", long, utf8.RuneCountInString(long))
	}
}

func TestParseGraphKinds(t *testing.T) {
	// Act
	kinds, err := domain.ParseGraphKinds([]string{" Decision ", "note", "decision", ""})
	_, memoErr := domain.ParseGraphKinds([]string{"memo"})
	// Assert
	if err != nil || strings.Join(kinds, ",") != "decision,note" {
		t.Fatalf("kinds %v err %v", kinds, err)
	}
	if !errors.Is(memoErr, domain.ErrValidation) {
		t.Fatalf("memo must be refused, got %v", memoErr)
	}
}

func node(id, kind string, ts time.Time) domain.GraphNode {
	return domain.GraphNode{ID: id, Kind: kind, Label: id, Project: "demo", TS: ts}
}

func TestBuildKnowledgeGraphFiltersDedupsAndSorts(t *testing.T) {
	// Arrange
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	nodes := []domain.GraphNode{
		node("note-b", domain.GraphNodeNote, at),
		node("project:demo", domain.GraphNodeProject, at),
		node("decision-a", domain.GraphNodeDecision, at),
		node("note-b", domain.GraphNodeNote, at.Add(time.Hour)), // duplicate id: first wins
		node("tag:lonely", domain.GraphNodeTag, time.Time{}),
	}
	edges := []domain.GraphEdge{
		{From: "note-b", To: "decision-a", Type: "depends_on", Status: domain.GraphStatusPending},
		{From: "note-b", To: "decision-a", Type: "depends_on", Status: domain.GraphStatusAccepted},
		{From: "note-b", To: "project:demo", Type: domain.GraphEdgeInProject},
		{From: "decision-a", To: "project:demo", Type: domain.GraphEdgeInProject},
		{From: "note-b", To: "note-gone", Type: domain.GraphEdgeLinks},
		{From: "note-b", To: "note-b", Type: domain.GraphEdgeLinks},
	}
	// Act
	graph := domain.BuildKnowledgeGraph(nodes, edges, domain.GraphBuildOptions{DropIsolatedKinds: []string{domain.GraphNodeTag}})
	// Assert
	var ids []string
	for _, n := range graph.Nodes {
		ids = append(ids, n.ID)
	}
	if strings.Join(ids, ",") != "project:demo,note-b,decision-a" {
		t.Fatalf("nodes %v", ids)
	}
	if !graph.Nodes[1].TS.Equal(at) || graph.Nodes[1].Weight != 2 || graph.Nodes[0].Weight != 2 {
		t.Fatalf("nodes %+v", graph.Nodes)
	}
	if len(graph.Edges) != 3 || graph.Edges[0].From != "decision-a" || graph.Edges[1].Status != domain.GraphStatusAccepted {
		t.Fatalf("edges %+v", graph.Edges)
	}
	if graph.Stats.Nodes != 3 || graph.Stats.Edges != 3 || graph.Stats.DanglingEdges != 1 || graph.Truncated {
		t.Fatalf("stats %+v truncated %v", graph.Stats, graph.Truncated)
	}
}

func TestBuildKnowledgeGraphCapRanksByDegreeThenRecencyThenID(t *testing.T) {
	// Arrange: hub has degree 3; old and new have degree 1 with different
	// times; twin-a and twin-b tie on degree and time.
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	nodes := []domain.GraphNode{
		node("hub", domain.GraphNodeNote, at), node("old", domain.GraphNodeNote, at.Add(-time.Hour)),
		node("new", domain.GraphNodeNote, at.Add(time.Hour)), node("twin-b", domain.GraphNodeNote, at),
		node("twin-a", domain.GraphNodeNote, at), node("solo", domain.GraphNodeNote, at.Add(48*time.Hour)),
	}
	edges := []domain.GraphEdge{
		{From: "old", To: "hub", Type: "links"}, {From: "new", To: "hub", Type: "links"},
		{From: "twin-a", To: "twin-b", Type: "links"}, {From: "twin-a", To: "hub", Type: "links"},
	}
	cases := map[int]string{1: "hub", 2: "hub,twin-a", 3: "hub,new,twin-a", 4: "hub,new,twin-a,twin-b"}
	for limit, want := range cases {
		// Act
		graph := domain.BuildKnowledgeGraph(nodes, edges, domain.GraphBuildOptions{MaxNodes: limit})
		// Assert
		var ids []string
		for _, n := range graph.Nodes {
			ids = append(ids, n.ID)
		}
		if strings.Join(ids, ",") != want || !graph.Truncated || graph.Stats.TotalNodes != 6 {
			t.Fatalf("limit %d: nodes %v truncated %v stats %+v", limit, ids, graph.Truncated, graph.Stats)
		}
		for _, edge := range graph.Edges {
			if !strings.Contains(","+want+",", ","+edge.From+",") || !strings.Contains(","+want+",", ","+edge.To+",") {
				t.Fatalf("limit %d keeps edge %+v to a cut node", limit, edge)
			}
		}
	}
}

// largeGraph is 10,000 records with three edges each plus one project.
func largeGraph() ([]domain.GraphNode, []domain.GraphEdge) {
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	const records = 10000
	nodes := make([]domain.GraphNode, 0, records+1)
	edges := make([]domain.GraphEdge, 0, 3*records)
	nodes = append(nodes, node("project:demo", domain.GraphNodeProject, at))
	for i := 0; i < records; i++ {
		id := "note-" + strconv.Itoa(i)
		nodes = append(nodes, node(id, domain.GraphNodeNote, at.Add(time.Duration(i)*time.Second)))
		edges = append(edges,
			domain.GraphEdge{From: id, To: "project:demo", Type: domain.GraphEdgeInProject},
			domain.GraphEdge{From: id, To: "note-" + strconv.Itoa((i*7+1)%records), Type: domain.GraphEdgeLinks},
			domain.GraphEdge{From: id, To: "note-missing-" + strconv.Itoa(i), Type: domain.GraphEdgeLinks})
	}
	return nodes, edges
}

func TestBuildKnowledgeGraphHandlesTenThousandRecords(t *testing.T) {
	// Arrange
	nodes, edges := largeGraph()
	// Act
	started := time.Now()
	graph := domain.BuildKnowledgeGraph(nodes, edges, domain.GraphBuildOptions{MaxNodes: 2000})
	elapsed := time.Since(started)
	// Assert: linear-time work finishes far below a quadratic budget (10^8
	// pair comparisons would take seconds).
	if !graph.Truncated || graph.Stats.Nodes != 2000 || graph.Stats.TotalNodes != 10001 || graph.Stats.DanglingEdges != 10000 {
		t.Fatalf("stats %+v", graph.Stats)
	}
	if graph.Nodes[0].ID != "project:demo" || graph.Nodes[0].Weight != 1999 {
		t.Fatalf("first node %+v", graph.Nodes[0])
	}
	if elapsed > 5*time.Second {
		t.Fatalf("building a 10,000-record graph took %s", elapsed)
	}
}

func BenchmarkBuildKnowledgeGraph10k(b *testing.B) {
	nodes, edges := largeGraph()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		domain.BuildKnowledgeGraph(nodes, edges, domain.GraphBuildOptions{MaxNodes: 2000})
	}
}

// denseGraph is a complete directed graph of n notes: n*(n-1) edges.
func denseGraph(n int) ([]domain.GraphNode, []domain.GraphEdge) {
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	nodes := make([]domain.GraphNode, 0, n)
	var edges []domain.GraphEdge
	for i := range n {
		nodes = append(nodes, domain.GraphNode{ID: "n" + strconv.Itoa(i), Kind: domain.GraphNodeNote, Label: "x", TS: at})
	}
	for i := range n {
		for j := range n {
			if i != j {
				edges = append(edges, domain.GraphEdge{From: nodes[i].ID, To: nodes[j].ID, Type: domain.GraphEdgeLinks})
			}
		}
	}
	return nodes, edges
}

func TestBuildKnowledgeGraphCapsEdgesOnADenseGraph(t *testing.T) {
	// Arrange: 30 nodes, 870 edges; a node limit of 10 keeps 90 edges and
	// the edge cap of 40 cuts 50 more.
	nodes, edges := denseGraph(30)
	opts := domain.GraphBuildOptions{MaxNodes: 10, MaxEdges: domain.GraphEdgeCap(10)}
	// Act
	graph := domain.BuildKnowledgeGraph(nodes, edges, opts)
	again := domain.BuildKnowledgeGraph(nodes, edges, opts)
	// Assert
	if !graph.Truncated || graph.Stats.Nodes != 10 || graph.Stats.Edges != 40 || graph.Stats.TotalNodes != 30 ||
		graph.Stats.CutEdges != 870-40 || graph.Stats.DanglingEdges != 0 {
		t.Fatalf("stats %+v truncated %v", graph.Stats, graph.Truncated)
	}
	sum := 0
	for _, node := range graph.Nodes {
		sum += node.Weight
	}
	if sum != 2*graph.Stats.Edges {
		t.Fatalf("weights sum %d, want %d (weight is the final degree)", sum, 2*graph.Stats.Edges)
	}
	for i := range graph.Edges {
		if graph.Edges[i] != again.Edges[i] {
			t.Fatalf("edge %d differs between runs: %+v vs %+v", i, graph.Edges[i], again.Edges[i])
		}
	}
	if domain.GraphEdgeCap(0) != 0 {
		t.Fatal("no node limit must mean no edge cap")
	}
}

func TestBuildKnowledgeGraphEdgeCapAloneTruncates(t *testing.T) {
	// Arrange
	nodes, edges := denseGraph(5)
	// Act
	graph := domain.BuildKnowledgeGraph(nodes, edges, domain.GraphBuildOptions{MaxEdges: 8})
	// Assert: every node stays, total_nodes is not set (the node cap never cut).
	if !graph.Truncated || graph.Stats.Nodes != 5 || graph.Stats.Edges != 8 || graph.Stats.CutEdges != 12 || graph.Stats.TotalNodes != 0 {
		t.Fatalf("stats %+v truncated %v", graph.Stats, graph.Truncated)
	}
}

func TestBuildKnowledgeGraphCountsEdgesCutByTheNodeCap(t *testing.T) {
	// Arrange: a hub with three spokes and one broken link.
	nodes := []domain.GraphNode{{ID: "hub", Kind: domain.GraphNodeNote}, {ID: "a", Kind: domain.GraphNodeNote},
		{ID: "b", Kind: domain.GraphNodeNote}, {ID: "c", Kind: domain.GraphNodeNote}}
	edges := []domain.GraphEdge{{From: "a", To: "hub", Type: "links"}, {From: "b", To: "hub", Type: "links"},
		{From: "c", To: "hub", Type: "links"}, {From: "a", To: "missing", Type: "links"}}
	// Act
	graph := domain.BuildKnowledgeGraph(nodes, edges, domain.GraphBuildOptions{MaxNodes: 2})
	// Assert
	if graph.Stats.CutEdges != 2 || graph.Stats.DanglingEdges != 1 || graph.Stats.Edges != 1 {
		t.Fatalf("stats %+v", graph.Stats)
	}
}

func TestBuildKnowledgeGraphTruncatesTimesToSeconds(t *testing.T) {
	// Arrange
	at := time.Date(2026, 12, 6, 9, 0, 1, 987654321, time.FixedZone("x", 3*3600))
	// Act
	graph := domain.BuildKnowledgeGraph([]domain.GraphNode{{ID: "a", Kind: domain.GraphNodeNote, Label: "a", TS: at}}, nil, domain.GraphBuildOptions{})
	// Assert
	want := time.Date(2026, 12, 6, 6, 0, 1, 0, time.UTC)
	if got := graph.Nodes[0].TS; !got.Equal(want) || got.Location() != time.UTC || got.Nanosecond() != 0 {
		t.Fatalf("ts %v, want %v", got, want)
	}
}

func TestGraphTagKeyNormalisesIdentity(t *testing.T) {
	cases := map[string]string{
		"Go":              "go",
		"  go  ":          "go",
		"Data   Store":    "data store",
		"g\u0000o":        "go",
		"g\u200bo":        "go",
		"line\nbreak":     "line break",
		"\u0007\u200b \t": "",
	}
	for in, want := range cases {
		// Act + Assert
		if got := domain.GraphTagKey(in); got != want {
			t.Errorf("GraphTagKey(%q) = %q, want %q", in, got, want)
		}
	}
}
