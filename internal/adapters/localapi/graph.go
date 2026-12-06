package localapi

import (
	"context"
	"net/http"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Node caps of GET /v1/graph (spec S3 §7).
const (
	graphDefaultLimit = 2000
	graphMaxLimit     = 5000
)

// GraphService is the knowledge graph export the local API serves.
type GraphService interface {
	KnowledgeGraph(context.Context, app.KnowledgeGraphOptions) (domain.KnowledgeGraph, error)
}

// graph serves GET /v1/graph: the knowledge graph JSON contract
// (docs/schemas/knowledge-graph.schema.json).
func (h *Handler) graph(w http.ResponseWriter, r *http.Request) {
	if h.opts.Graph == nil {
		unavailable(w)
		return
	}
	if !method(w, r, http.MethodGet) {
		return
	}
	limit, ok := h.queryLimit(w, r, graphDefaultLimit, graphMaxLimit)
	if !ok {
		return
	}
	since, ok := h.querySince(w, r, "since")
	if !ok {
		return
	}
	kinds, err := domain.ParseGraphKinds(queryKindsNamed(r, "kinds"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "validation", "kinds must be among: "+strings.Join(domain.KnowledgeGraphNodeKinds(), ", "))
		return
	}
	opts, ok := h.graphScope(w, r)
	if !ok {
		return
	}
	opts.Kinds, opts.Since, opts.MaxNodes = kinds, since, limit
	graph, err := h.opts.Graph.KnowledgeGraph(r.Context(), opts)
	if err != nil {
		h.writeMemoryError(w, err)
		return
	}
	if graph.Nodes == nil {
		graph.Nodes = []domain.GraphNode{}
	}
	if graph.Edges == nil {
		graph.Edges = []domain.GraphEdge{}
	}
	writeJSON(w, http.StatusOK, graph)
}

// graphScope applies the project allowlist. An explicit project must be
// allowed (resolved like the memory routes when they are wired); without one
// a one-project allowlist binds to that project, a wider one exports exactly
// the allowed projects, and no allowlist exports every project.
func (h *Handler) graphScope(w http.ResponseWriter, r *http.Request) (app.KnowledgeGraphOptions, bool) {
	selector := queryText(r, "project")
	if selector != "" {
		project, ok := h.takeawayProject(w, r, selector, false)
		return app.KnowledgeGraphOptions{ProjectID: project}, ok
	}
	switch len(h.opts.ProjectAllowlist) {
	case 0:
		return app.KnowledgeGraphOptions{}, true
	case 1:
		return app.KnowledgeGraphOptions{ProjectID: h.opts.ProjectAllowlist[0]}, true
	default:
		return app.KnowledgeGraphOptions{AllowedProjects: append([]string(nil), h.opts.ProjectAllowlist...)}, true
	}
}
