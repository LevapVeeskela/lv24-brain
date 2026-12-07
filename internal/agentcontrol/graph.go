package agentcontrol

import (
	"context"

	"github.com/levapveeskela/lv24-brain/internal/adapters/localapi"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// GraphApp is the knowledge graph export of *app.App the local API serves.
type GraphApp interface {
	KnowledgeGraph(context.Context, app.KnowledgeGraphOptions) (domain.KnowledgeGraph, error)
}

var _ GraphApp = (*app.App)(nil)

// newGraphService returns the knowledge graph export of application, or nil
// when the app does not serve it (GET /v1/graph then reports unavailable).
func newGraphService(application MemoryApp) localapi.GraphService {
	graph, ok := application.(GraphApp)
	if !ok {
		return nil
	}
	return graph
}
