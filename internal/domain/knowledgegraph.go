package domain

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Node kinds of the knowledge graph export (spec S3 §7). Record kinds use the
// record kind names; memo and state are never exported (a memo is personal
// scratch text, the state is one mutable document per project, not a node).
const (
	GraphNodeProject  = "project"
	GraphNodeNote     = "note"
	GraphNodeDecision = "decision"
	GraphNodeAttempt  = "attempt"
	GraphNodeHandoff  = "handoff"
	GraphNodeIdea     = "idea"
	GraphNodeSession  = "session"
	GraphNodeTakeaway = "takeaway"
	GraphNodeTag      = "tag"
)

// Structural edge types. Typed relations keep their RelationKind name
// (supersedes, depends_on, …) as the edge type.
const (
	// GraphEdgeLinks is a [[id]] reference in record text.
	GraphEdgeLinks = "links"
	// GraphEdgeWrittenIn joins a record or takeaway to the session that
	// wrote it.
	GraphEdgeWrittenIn = "written_in"
	// GraphEdgeEvidence joins a takeaway to a record or session it cites.
	GraphEdgeEvidence = "evidence"
	// GraphEdgeInProject joins a record, session or takeaway to its project.
	GraphEdgeInProject = "in_project"
	// GraphEdgeTagged joins a note or idea to one of its tags.
	GraphEdgeTagged = "tagged"
)

// Node id prefixes of the nodes that are not records.
const (
	GraphProjectIDPrefix = "project:"
	GraphTagIDPrefix     = "tag:"
)

// GraphLabelMaxRunes bounds a node label. Longer text is cut on a rune
// boundary and ends with an ellipsis.
const GraphLabelMaxRunes = 80

// KnowledgeGraph is the exported graph of curated memory. Its JSON form is a
// contract shared with graph clients (docs/schemas/knowledge-graph.schema.json):
// nodes and edges are always arrays, sorted, so the same data gives the same
// bytes.
type KnowledgeGraph struct {
	Nodes     []GraphNode `json:"nodes"`
	Edges     []GraphEdge `json:"edges"`
	Truncated bool        `json:"truncated"`
	Stats     GraphStats  `json:"stats"`
}

// GraphNode is one node. Project and TS are optional: a tag node of an
// all-projects export has no project, and tag nodes have no time.
type GraphNode struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Label string `json:"label"`
	// Project is the project id of the node; empty for a shared tag node.
	Project string `json:"project,omitempty"`
	// TS is the creation time (records, takeaways, projects) or the start
	// time (sessions), UTC.
	TS time.Time `json:"ts,omitzero"`
	// Weight is the degree of the node in the exported graph.
	Weight int `json:"weight"`
}

// GraphEdge is one directed edge. Status is always set: a typed relation
// carries its own status (accepted or pending; rejected relations are never
// exported), every other edge is accepted.
type GraphEdge struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Type   string `json:"type"`
	Status string `json:"status"`
}

// GraphStats counts the exported graph. Nodes and Edges are the contract;
// the other keys are additive and omitted when zero or empty: TotalNodes
// (nodes before the node cap, set only when that cap cut), DanglingEdges
// (edges dropped because an end was never a candidate node), CutEdges (edges
// dropped by the node or edge cap) and UnavailableKinds (requested node kinds
// whose store this brain could not read, e.g. sessions in server mode).
type GraphStats struct {
	Nodes            int      `json:"nodes"`
	Edges            int      `json:"edges"`
	TotalNodes       int      `json:"total_nodes,omitempty"`
	DanglingEdges    int      `json:"dangling_edges,omitempty"`
	CutEdges         int      `json:"cut_edges,omitempty"`
	UnavailableKinds []string `json:"unavailable_kinds,omitempty"`
}

// GraphEdgesPerNode bounds the edge count of a capped export: with a node
// limit N in force at most GraphEdgesPerNode*N edges are exported.
const GraphEdgesPerNode = 4

// GraphEdgeCap is the edge cap that goes with a node limit; 0 (no node
// limit) means no edge cap.
func GraphEdgeCap(maxNodes int) int {
	if maxNodes <= 0 {
		return 0
	}
	return GraphEdgesPerNode * maxNodes
}

// graphNodeKinds lists every exported node kind in output order.
var graphNodeKinds = []string{
	GraphNodeProject, GraphNodeNote, GraphNodeDecision, GraphNodeAttempt, GraphNodeHandoff,
	GraphNodeIdea, GraphNodeSession, GraphNodeTakeaway, GraphNodeTag,
}

// KnowledgeGraphNodeKinds returns the node kinds in output order.
func KnowledgeGraphNodeKinds() []string {
	return slices.Clone(graphNodeKinds)
}

// ParseGraphKinds validates a node-kind filter. Values are trimmed and
// lower-cased; duplicates collapse; an empty filter returns nil (every kind).
func ParseGraphKinds(values []string) ([]string, error) {
	var out []string
	for _, value := range values {
		kind := strings.ToLower(strings.TrimSpace(value))
		if kind == "" || slices.Contains(out, kind) {
			continue
		}
		if !slices.Contains(graphNodeKinds, kind) {
			return nil, NewValidationError("kinds", fmt.Sprintf("unknown node kind %q (%s)", kind, strings.Join(graphNodeKinds, ", ")))
		}
		out = append(out, kind)
	}
	return out, nil
}

// GraphStatusAccepted and GraphStatusPending are the exported edge statuses.
const (
	GraphStatusAccepted = string(RelationAccepted)
	GraphStatusPending  = string(RelationPending)
)

// GraphLabel turns untrusted record text into a node label: the first
// non-blank line, every control, format and separator rune turned into a
// space, runs of spaces collapsed, cut to GraphLabelMaxRunes on a rune
// boundary. Writers still escape the result for their format.
func GraphLabel(text string) string {
	var b strings.Builder
	space := false
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			text = line
			break
		}
	}
	for _, r := range text {
		if r == utf8.RuneError || unicode.IsSpace(r) || IsHiddenOrBreakingRune(r) {
			space = b.Len() > 0
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	label := b.String()
	if utf8.RuneCountInString(label) <= GraphLabelMaxRunes {
		return label
	}
	runes := []rune(label)
	return strings.TrimSpace(string(runes[:GraphLabelMaxRunes-1])) + "…"
}

// GraphTagKey is the identity of a tag in the graph: control and invisible
// runes removed, inner whitespace collapsed to one space, lower case. Two tag
// node ids therefore never differ only in case, spacing or a hidden rune.
func GraphTagKey(tag string) string {
	var b strings.Builder
	for _, r := range tag {
		switch {
		case unicode.IsSpace(r):
			b.WriteByte(' ')
		case r == utf8.RuneError || unicode.IsControl(r) || IsHiddenOrBreakingRune(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.ToLower(strings.Join(strings.Fields(b.String()), " "))
}

// GraphBuildOptions shapes BuildKnowledgeGraph.
type GraphBuildOptions struct {
	// MaxNodes caps the node count; 0 keeps every node.
	MaxNodes int
	// MaxEdges caps the edge count after the node cap; 0 keeps every edge.
	// Callers pass GraphEdgeCap(MaxNodes).
	MaxEdges int
	// DropIsolatedKinds lists kinds whose nodes are removed when no edge
	// reaches them (project and tag nodes of a filtered export).
	DropIsolatedKinds []string
}

// BuildKnowledgeGraph assembles a graph from candidate nodes and edges. The
// first node of an id wins; an edge whose end is not a node is dropped and
// counted in DanglingEdges; a self edge is dropped; duplicate (from, to, type)
// edges collapse, accepted winning over pending. Times are cut to whole
// seconds, UTC. When MaxNodes cuts, nodes are ranked by degree desc, then
// time desc, then id, and the edges losing an end are counted in CutEdges.
// When MaxEdges cuts, edges are ranked by the sum of their end degrees desc,
// then from, to, type, and the rest are counted in CutEdges. Either cut sets
// Truncated. Weight is the final degree. Nodes are sorted by kind order then
// id, edges by from, to, type.
func BuildKnowledgeGraph(nodes []GraphNode, edges []GraphEdge, opts GraphBuildOptions) KnowledgeGraph {
	byID := make(map[string]GraphNode, len(nodes))
	kept := make([]GraphNode, 0, len(nodes))
	for _, node := range nodes {
		if _, ok := byID[node.ID]; ok || node.ID == "" {
			continue
		}
		if !node.TS.IsZero() {
			node.TS = node.TS.UTC().Truncate(time.Second)
		}
		byID[node.ID] = node
		kept = append(kept, node)
	}
	links, dangling := connectedEdges(edges, byID)
	kept = dropIsolated(kept, degrees(links), opts.DropIsolatedKinds)
	graph := KnowledgeGraph{Stats: GraphStats{DanglingEdges: dangling}}
	if opts.MaxNodes > 0 && len(kept) > opts.MaxNodes {
		graph.Truncated, graph.Stats.TotalNodes = true, len(kept)
		kept = topNodes(kept, degrees(links), opts.MaxNodes)
	}
	present := make(map[string]GraphNode, len(kept))
	for _, node := range kept {
		present[node.ID] = node
	}
	links, cut := connectedEdges(links, present)
	graph.Stats.CutEdges = cut
	if opts.MaxEdges > 0 && len(links) > opts.MaxEdges {
		graph.Truncated = true
		graph.Stats.CutEdges += len(links) - opts.MaxEdges
		links = topEdges(links, degrees(links), opts.MaxEdges)
	}
	degree := degrees(links)
	for i := range kept {
		kept[i].Weight = degree[kept[i].ID]
	}
	slices.SortFunc(kept, compareGraphNodes)
	slices.SortFunc(links, compareGraphEdges)
	graph.Nodes, graph.Edges = kept, links
	graph.Stats.Nodes, graph.Stats.Edges = len(kept), len(links)
	return graph
}

// connectedEdges keeps the edges whose both ends are in nodes, collapsing
// duplicates, and counts the rest.
func connectedEdges(edges []GraphEdge, nodes map[string]GraphNode) ([]GraphEdge, int) {
	out := make([]GraphEdge, 0, len(edges))
	index := make(map[[3]string]int, len(edges))
	dangling := 0
	for _, edge := range edges {
		if edge.From == edge.To {
			continue
		}
		_, fromOK := nodes[edge.From]
		_, toOK := nodes[edge.To]
		if !fromOK || !toOK {
			dangling++
			continue
		}
		if edge.Status == "" {
			edge.Status = GraphStatusAccepted
		}
		key := [3]string{edge.From, edge.To, edge.Type}
		if at, ok := index[key]; ok {
			if edge.Status == GraphStatusAccepted {
				out[at].Status = GraphStatusAccepted
			}
			continue
		}
		index[key] = len(out)
		out = append(out, edge)
	}
	return out, dangling
}

func degrees(edges []GraphEdge) map[string]int {
	out := make(map[string]int, len(edges))
	for _, edge := range edges {
		out[edge.From]++
		out[edge.To]++
	}
	return out
}

func dropIsolated(nodes []GraphNode, degree map[string]int, kinds []string) []GraphNode {
	if len(kinds) == 0 {
		return nodes
	}
	return slices.DeleteFunc(nodes, func(node GraphNode) bool {
		return degree[node.ID] == 0 && slices.Contains(kinds, node.Kind)
	})
}

// topNodes keeps the limit best-ranked nodes: degree desc, time desc, id.
func topNodes(nodes []GraphNode, degree map[string]int, limit int) []GraphNode {
	ranked := slices.Clone(nodes)
	slices.SortFunc(ranked, func(x, y GraphNode) int {
		return cmp.Or(cmp.Compare(degree[y.ID], degree[x.ID]), y.TS.Compare(x.TS), cmp.Compare(x.ID, y.ID))
	})
	return ranked[:limit]
}

// topEdges keeps the limit best-ranked edges: sum of end degrees desc, then
// from, to, type.
func topEdges(edges []GraphEdge, degree map[string]int, limit int) []GraphEdge {
	ranked := slices.Clone(edges)
	slices.SortFunc(ranked, func(x, y GraphEdge) int {
		return cmp.Or(cmp.Compare(degree[y.From]+degree[y.To], degree[x.From]+degree[x.To]), compareGraphEdges(x, y))
	})
	return ranked[:limit]
}

func compareGraphEdges(x, y GraphEdge) int {
	return cmp.Or(cmp.Compare(x.From, y.From), cmp.Compare(x.To, y.To), cmp.Compare(x.Type, y.Type))
}

func compareGraphNodes(x, y GraphNode) int {
	return cmp.Or(cmp.Compare(graphKindRank(x.Kind), graphKindRank(y.Kind)), cmp.Compare(x.ID, y.ID))
}

func graphKindRank(kind string) int {
	if index := slices.Index(graphNodeKinds, kind); index >= 0 {
		return index
	}
	return len(graphNodeKinds)
}
