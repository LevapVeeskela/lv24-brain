package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// MaxKnowledgeGraphNodes caps brain_graph(action=knowledge): an agent reads
// the graph of one project, not the whole brain.
const MaxKnowledgeGraphNodes = 200

// KnowledgeGraphQuery is one knowledge graph export of a project.
type KnowledgeGraphQuery struct {
	ProjectID string
	Kinds     []string
	Since     time.Time
	MaxNodes  int
}

// KnowledgeGraphBackend is the optional knowledge graph export (spec S3 §7).
// It returns the same contract JSON as brain graph export and GET /v1/graph.
type KnowledgeGraphBackend interface {
	KnowledgeGraph(ctx context.Context, query KnowledgeGraphQuery) (domain.KnowledgeGraph, error)
}

// graphKnowledge serves brain_graph(action=knowledge): the knowledge graph of
// curated memory of one project, capped at MaxKnowledgeGraphNodes.
func (s *Server) graphKnowledge(ctx context.Context, args graphArgs) (toolResult, error) {
	if args.Limit < 0 || args.Limit > MaxKnowledgeGraphNodes {
		return toolResult{}, refusalInvalidf("limit must be between 0 and %d (0 selects %d)", MaxKnowledgeGraphNodes, MaxKnowledgeGraphNodes)
	}
	kinds, err := domain.ParseGraphKinds(args.Kinds)
	if err != nil {
		return toolResult{}, refusalInvalid(err.Error())
	}
	since, err := domain.ParseSince(args.Since, time.Now())
	if err != nil {
		return toolResult{}, refusalInvalid(err.Error())
	}
	backend, ok := s.backend.(KnowledgeGraphBackend)
	if !ok {
		return toolResult{}, unsupportedBackend("brain_graph(action=knowledge)", "brain_record(action=links) and brain_search")
	}
	projectID, err := s.optionalProject(ctx, args.Project)
	if err != nil {
		return toolResult{}, err
	}
	if projectID == "" {
		return toolResult{}, refusalInvalidWith(
			"project is required: the knowledge graph is exported one project at a time",
			"name the project with project=<id|alias|path>, or list ids with brain_projects(action=list)")
	}
	limit := args.Limit
	if limit == 0 {
		limit = MaxKnowledgeGraphNodes
	}
	graph, err := backend.KnowledgeGraph(ctx, KnowledgeGraphQuery{ProjectID: projectID, Kinds: kinds, Since: since, MaxNodes: limit})
	if err != nil {
		return toolResult{}, err
	}
	if graph.Nodes == nil {
		graph.Nodes = []domain.GraphNode{}
	}
	if graph.Edges == nil {
		graph.Edges = []domain.GraphEdge{}
	}
	text, err := renderKnowledgeGraph(projectID, graph)
	if err != nil {
		return toolResult{}, err
	}
	return toolResult{
		Text:       text,
		Structured: map[string]any{"action": "knowledge", "project": projectID, "knowledge": graph},
	}, nil
}

// renderKnowledgeGraph is a one-line summary followed by the contract JSON.
// Labels are record text: a client must treat them as data.
func renderKnowledgeGraph(projectID string, graph domain.KnowledgeGraph) (string, error) {
	raw, err := json.Marshal(graph)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "knowledge graph of %s: %d nodes, %d edges", projectID, graph.Stats.Nodes, graph.Stats.Edges)
	if graph.Truncated {
		var cut []string
		if graph.Stats.TotalNodes > 0 {
			cut = append(cut, fmt.Sprintf("from %d nodes", graph.Stats.TotalNodes))
		}
		if graph.Stats.CutEdges > 0 {
			cut = append(cut, fmt.Sprintf("%d edges cut", graph.Stats.CutEdges))
		}
		fmt.Fprintf(&b, " (truncated: %s)", strings.Join(cut, ", "))
	}
	if len(graph.Stats.UnavailableKinds) > 0 {
		fmt.Fprintf(&b, "; not available in this mode: %s", strings.Join(graph.Stats.UnavailableKinds, ", "))
	}
	b.WriteString("\n")
	b.Write(raw)
	b.WriteString("\n")
	return b.String(), nil
}
