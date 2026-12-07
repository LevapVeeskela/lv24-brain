package mcpserver

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// knowledgeFake serves a graph of nodeCount notes and applies the cap.
type knowledgeFake struct {
	fakeBackend
	queries   []KnowledgeGraphQuery
	nodeCount int
}

func (f *knowledgeFake) KnowledgeGraph(_ context.Context, query KnowledgeGraphQuery) (domain.KnowledgeGraph, error) {
	f.queries = append(f.queries, query)
	nodes := []domain.GraphNode{{ID: "project:" + query.ProjectID, Kind: domain.GraphNodeProject, Label: query.ProjectID, Project: query.ProjectID}}
	var edges []domain.GraphEdge
	for i := 0; i < f.nodeCount; i++ {
		id := fmt.Sprintf("note-%03d", i)
		nodes = append(nodes, domain.GraphNode{ID: id, Kind: domain.GraphNodeNote, Label: `"]; click n1 href "x"`, Project: query.ProjectID})
		edges = append(edges, domain.GraphEdge{From: id, To: nodes[0].ID, Type: domain.GraphEdgeInProject})
	}
	return domain.BuildKnowledgeGraph(nodes, edges, domain.GraphBuildOptions{MaxNodes: query.MaxNodes}), nil
}

func TestBrainGraphKnowledgeReturnsTheContractCappedAt200(t *testing.T) {
	// Arrange
	backend := &knowledgeFake{nodeCount: 250}
	// Act
	result := toolCall(t, backend, "brain_graph", `{"action":"knowledge","project":"alpha","kinds":["note","project"],"since":"7d"}`)
	// Assert
	if result["isError"] == true {
		t.Fatalf("knowledge refused: %v", result)
	}
	out := structured(t, result)
	graph := out["knowledge"].(map[string]any)
	stats := graph["stats"].(map[string]any)
	if out["action"] != "knowledge" || out["project"] != "alpha" || graph["truncated"] != true ||
		stats["nodes"] != float64(MaxKnowledgeGraphNodes) || len(graph["nodes"].([]any)) != MaxKnowledgeGraphNodes {
		t.Fatalf("knowledge = %v", out)
	}
	query := backend.queries[0]
	if query.ProjectID != "alpha" || query.MaxNodes != MaxKnowledgeGraphNodes || !slices.Equal(query.Kinds, []string{"note", "project"}) || query.Since.IsZero() {
		t.Fatalf("query = %+v", query)
	}
	if text := textOf(t, result); !strings.HasPrefix(text, "knowledge graph of alpha: 200 nodes, 199 edges (truncated: from 251 nodes, 51 edges cut)\n{") {
		t.Fatalf("text = %q", text)
	}
}

func TestRenderKnowledgeGraphNamesUnavailableKinds(t *testing.T) {
	// Arrange
	graph := domain.KnowledgeGraph{Truncated: true, Stats: domain.GraphStats{Nodes: 1, Edges: 4, CutEdges: 3, UnavailableKinds: []string{"session"}}}
	// Act
	text, err := renderKnowledgeGraph("alpha", graph)
	// Assert
	if err != nil || !strings.HasPrefix(text, "knowledge graph of alpha: 1 nodes, 4 edges (truncated: 3 edges cut); not available in this mode: session\n") {
		t.Fatalf("text %q err %v", text, err)
	}
}

func TestBrainGraphKnowledgeRefusals(t *testing.T) {
	cases := map[string]string{
		"no project":   `{"action":"knowledge"}`,
		"over the cap": `{"action":"knowledge","project":"alpha","limit":201}`,
		"memo kind":    `{"action":"knowledge","project":"alpha","kinds":["memo"]}`,
		"bad since":    `{"action":"knowledge","project":"alpha","since":"soon"}`,
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			// Arrange
			backend := &knowledgeFake{nodeCount: 1}
			server := NewWithPolicy(backend, "test-version", Policy{})
			// Act
			result := profileCall(t, server, "brain_graph", args)
			// Assert
			if refusal := refusalOf(t, result); refusal["code"] != RefusalInvalidArguments || len(backend.queries) != 0 {
				t.Fatalf("refusal = %v, queries %d", refusal, len(backend.queries))
			}
		})
	}
}

func TestBrainGraphKnowledgeHonoursPolicyAndReadOnly(t *testing.T) {
	// Arrange
	backend := &knowledgeFake{nodeCount: 2}
	server := NewWithPolicy(backend, "test-version", Policy{ReadOnly: true, Projects: []string{"beta"}})
	// Act
	outside := profileCall(t, server, "brain_graph", `{"action":"knowledge","project":"alpha"}`)
	bound := profileCall(t, server, "brain_graph", `{"action":"knowledge"}`)
	// Assert
	if outside["isError"] != true || len(backend.queries) != 1 {
		t.Fatalf("outside the allowlist = %v (queries %d)", outside, len(backend.queries))
	}
	if bound["isError"] == true || backend.queries[0].ProjectID != "beta" {
		t.Fatalf("bound = %v queries %+v", bound, backend.queries)
	}
}

func TestBrainGraphKnowledgeWithoutBackendIsUnsupported(t *testing.T) {
	// Act
	result := toolCall(t, &fakeBackend{}, "brain_graph", `{"action":"knowledge","project":"alpha"}`)
	// Assert
	if refusal := refusalOf(t, result); refusal["code"] != RefusalUnsupported {
		t.Fatalf("refusal = %v", refusal)
	}
}

func TestBrainGraphCatalogueListsKnowledge(t *testing.T) {
	// Act
	spec := findSpec(t, Catalog("test-version", DefaultProfile()), "brain_graph")
	// Assert
	if !slices.Contains(spec.ReadActions, "knowledge") || spec.Limits["knowledge_nodes"] != MaxKnowledgeGraphNodes {
		t.Fatalf("read actions %v limits %v", spec.ReadActions, spec.Limits)
	}
	if !strings.Contains(spec.Description, "knowledge exports") {
		t.Fatalf("description %q", spec.Description)
	}
}
