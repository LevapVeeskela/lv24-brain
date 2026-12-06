package graphformat_test

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/graphformat"
)

// hostileLabels are record texts that try to break out of every format.
var hostileLabels = []string{
	`"]; click n1 href "javascript:alert(1)"`,
	`</data><node id="x"/>`,
	`--> x`,
	"line one\nclick n1 call evil()\n%%{init: {'theme':'dark'}}%%",
	`{rank=same} "a" -> "b"`,
	"style n1 fill:#f00`code`<b>bold</b>|pipe|",
	"classDef evil fill:#000\r\nsubgraph x",
	"back\\slash\" and ]] [[ ))",
	"\x00\x07\u202e\u2028control",
}

func fixtureGraph(labels []string) domain.KnowledgeGraph {
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	nodes := []domain.GraphNode{{ID: "project:demo", Kind: domain.GraphNodeProject, Label: "Demo", Project: "demo", TS: at}}
	var edges []domain.GraphEdge
	for index, text := range labels {
		id := fmt.Sprintf("note-%02d\"]<x>", index)
		nodes = append(nodes, domain.GraphNode{ID: id, Kind: domain.GraphNodeNote, Label: domain.GraphLabel(text), Project: "demo", TS: at})
		edges = append(edges, domain.GraphEdge{From: id, To: "project:demo", Type: domain.GraphEdgeInProject})
		if index > 0 {
			status := domain.GraphStatusAccepted
			if index%2 == 0 {
				status = domain.GraphStatusPending
			}
			edges = append(edges, domain.GraphEdge{From: id, To: fmt.Sprintf("note-%02d\"]<x>", index-1), Type: "depends_on", Status: status})
		}
	}
	nodes = append(nodes, domain.GraphNode{ID: "tag:</key>", Kind: domain.GraphNodeTag, Label: domain.GraphLabel("</key>"), Project: "demo"})
	edges = append(edges, domain.GraphEdge{From: fmt.Sprintf("note-%02d\"]<x>", 0), To: "tag:</key>", Type: domain.GraphEdgeTagged})
	return domain.BuildKnowledgeGraph(nodes, edges, domain.GraphBuildOptions{})
}

func render(t *testing.T, format string, graph domain.KnowledgeGraph) string {
	t.Helper()
	var out bytes.Buffer
	if err := graphformat.Write(&out, format, graph); err != nil {
		t.Fatalf("Write %s: %v", format, err)
	}
	return out.String()
}

func TestWriteJSONMatchesSchemaAndIsStable(t *testing.T) {
	// Arrange
	graph := fixtureGraph(hostileLabels)
	// Act
	first := render(t, graphformat.JSON, graph)
	second := render(t, graphformat.JSON, fixtureGraph(hostileLabels))
	// Assert
	if first != second {
		t.Fatal("two renders of the same graph differ")
	}
	assertValidAgainstSchema(t, []byte(first))
	empty := render(t, graphformat.JSON, domain.KnowledgeGraph{})
	if !strings.Contains(empty, `"nodes": []`) || !strings.Contains(empty, `"edges": []`) {
		t.Fatalf("empty graph must write empty arrays:\n%s", empty)
	}
	assertValidAgainstSchema(t, []byte(empty))
	// Every optional stats key set: each one the Go struct emits must be
	// documented in the schema (strict check).
	full := fixtureGraph(hostileLabels)
	full.Truncated = true
	full.Stats.TotalNodes, full.Stats.DanglingEdges, full.Stats.CutEdges = 20, 3, 4
	full.Stats.UnavailableKinds = []string{domain.GraphNodeSession, domain.GraphNodeTakeaway}
	assertValidAgainstSchema(t, []byte(render(t, graphformat.JSON, full)))
}

// graphMLDocument is the part of GraphML the test reads back.
type graphMLDocument struct {
	XMLName xml.Name `xml:"graphml"`
	Keys    []struct {
		ID string `xml:"id,attr"`
	} `xml:"key"`
	Graph struct {
		EdgeDefault string `xml:"edgedefault,attr"`
		Nodes       []struct {
			ID   string `xml:"id,attr"`
			Data []struct {
				Key   string `xml:"key,attr"`
				Value string `xml:",chardata"`
			} `xml:"data"`
		} `xml:"node"`
		Edges []struct {
			Source string `xml:"source,attr"`
			Target string `xml:"target,attr"`
		} `xml:"edge"`
	} `xml:"graph"`
}

func TestWriteGraphMLStaysWellFormedWithHostileText(t *testing.T) {
	// Arrange
	graph := fixtureGraph(hostileLabels)
	// Act
	out := render(t, graphformat.GraphML, graph)
	// Assert
	decoder := xml.NewDecoder(strings.NewReader(out))
	for {
		if _, err := decoder.Token(); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("GraphML is not well-formed: %v\n%s", err, out)
		}
	}
	var doc graphMLDocument
	if err := xml.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Keys) != 7 || doc.Graph.EdgeDefault != "directed" {
		t.Fatalf("keys %d, edgedefault %q", len(doc.Keys), doc.Graph.EdgeDefault)
	}
	if len(doc.Graph.Nodes) != len(graph.Nodes) || len(doc.Graph.Edges) != len(graph.Edges) {
		t.Fatalf("read back %d nodes, %d edges; want %d, %d", len(doc.Graph.Nodes), len(doc.Graph.Edges), len(graph.Nodes), len(graph.Edges))
	}
	ids := map[string]bool{}
	for index, node := range doc.Graph.Nodes {
		if node.ID != graph.Nodes[index].ID {
			t.Fatalf("node id round trip: %q != %q", node.ID, graph.Nodes[index].ID)
		}
		ids[node.ID] = true
		for _, data := range node.Data {
			if data.Key == "label" && data.Value != graph.Nodes[index].Label {
				t.Fatalf("label round trip: %q != %q", data.Value, graph.Nodes[index].Label)
			}
		}
	}
	for _, edge := range doc.Graph.Edges {
		if !ids[edge.Source] || !ids[edge.Target] {
			t.Fatalf("edge %s -> %s references an undeclared node", edge.Source, edge.Target)
		}
	}
}

// dotLine matches the only two statement shapes the DOT writer emits.
var (
	dotQuoted   = `"(?:[^"\\]|\\.)*"`
	dotNodeLine = regexp.MustCompile(`^  (` + dotQuoted + `) \[label=` + dotQuoted + `, kind=` + dotQuoted + `, weight=\d+\];$`)
	dotEdgeLine = regexp.MustCompile(`^  (` + dotQuoted + `) -> (` + dotQuoted + `) \[label=` + dotQuoted + `(, style=dashed)?\];$`)
)

func TestWriteDOTQuotesEveryIDAndLabel(t *testing.T) {
	// Arrange
	graph := fixtureGraph(hostileLabels)
	// Act
	out := render(t, graphformat.DOT, graph)
	// Assert
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if lines[0] != "digraph knowledge {" || lines[1] != "  rankdir=LR;" || lines[len(lines)-1] != "}" {
		t.Fatalf("unexpected frame:\n%s", out)
	}
	declared := map[string]bool{}
	nodes, edges, dashed := 0, 0, 0
	for _, line := range lines[2 : len(lines)-1] {
		if match := dotNodeLine.FindStringSubmatch(line); match != nil {
			declared[match[1]] = true
			nodes++
			continue
		}
		match := dotEdgeLine.FindStringSubmatch(line)
		if match == nil {
			t.Fatalf("line is not a single node or edge statement: %q", line)
		}
		if !declared[match[1]] || !declared[match[2]] {
			t.Fatalf("edge references an undeclared node: %q", line)
		}
		if match[3] != "" {
			dashed++
		}
		edges++
	}
	if nodes != len(graph.Nodes) || edges != len(graph.Edges) || dashed == 0 {
		t.Fatalf("nodes %d edges %d dashed %d", nodes, edges, dashed)
	}
}

var (
	mermaidNodeLine = regexp.MustCompile(`^  (n\d+)\["([\p{L}\p{N} .,:!?\-_/+=@'()]*)"\]$`)
	mermaidEdgeLine = regexp.MustCompile(`^  (n\d+) (-->|-\.->)\|([\p{L}\p{N}_\-]+)\| (n\d+)$`)
)

// assertMermaidStructure checks that every line is one statement, that labels
// carry no Mermaid syntax and that every edge references a declared node.
func assertMermaidStructure(t *testing.T, out string, wantNodes, wantEdges int) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if lines[0] != "graph LR" {
		t.Fatalf("first line %q", lines[0])
	}
	declared := map[string]bool{}
	nodes, edges := 0, 0
	for _, line := range lines[1:] {
		if match := mermaidNodeLine.FindStringSubmatch(line); match != nil {
			if declared[match[1]] {
				t.Fatalf("node %s declared twice", match[1])
			}
			declared[match[1]] = true
			nodes++
			continue
		}
		match := mermaidEdgeLine.FindStringSubmatch(line)
		if match == nil {
			t.Fatalf("line is not a single safe statement: %q", line)
		}
		if !declared[match[1]] || !declared[match[4]] {
			t.Fatalf("edge references an undeclared node: %q", line)
		}
		edges++
	}
	for _, keyword := range []string{"click", "classDef", "style", "%%", "subgraph", "href"} {
		for _, line := range lines[1:] {
			if strings.HasPrefix(strings.TrimSpace(line), keyword) {
				t.Fatalf("line starts with %s: %q", keyword, line)
			}
		}
	}
	if nodes != wantNodes || edges != wantEdges {
		t.Fatalf("nodes %d edges %d; want %d, %d", nodes, edges, wantNodes, wantEdges)
	}
}

func TestWriteMermaidSanitisesHostileLabels(t *testing.T) {
	// Arrange
	graph := fixtureGraph(hostileLabels)
	// Act
	out := render(t, graphformat.Mermaid, graph)
	// Assert
	assertMermaidStructure(t, out, len(graph.Nodes), len(graph.Edges))
	if !strings.Contains(out, "-.->") {
		t.Fatal("pending edges must be dotted")
	}
	for _, forbidden := range []string{"%%", "`", "<", ">", "{", "}", "#", ";", "\""} {
		for _, line := range strings.Split(out, "\n") {
			label := line
			if start := strings.Index(line, `["`); start >= 0 {
				label = line[start+2 : len(line)-2]
			} else {
				continue
			}
			if strings.Contains(label, forbidden) {
				t.Fatalf("label %q keeps %q", label, forbidden)
			}
		}
	}
}

func TestWriteMermaidThirtyNodeProject(t *testing.T) {
	// Arrange: a 30-node project (1 project, 29 records) with a chain of
	// relations, as in spec acceptance 9.
	labels := make([]string, 29)
	for index := range labels {
		labels[index] = fmt.Sprintf("Record %d: [[link]] \"quoted\" <tag>", index)
	}
	nodes := []domain.GraphNode{{ID: "project:demo", Kind: domain.GraphNodeProject, Label: "Demo", Project: "demo"}}
	var edges []domain.GraphEdge
	for index, text := range labels {
		id := fmt.Sprintf("note-%02d", index)
		nodes = append(nodes, domain.GraphNode{ID: id, Kind: domain.GraphNodeNote, Label: domain.GraphLabel(text), Project: "demo"})
		edges = append(edges, domain.GraphEdge{From: id, To: "project:demo", Type: domain.GraphEdgeInProject})
		if index > 0 {
			edges = append(edges, domain.GraphEdge{From: id, To: fmt.Sprintf("note-%02d", index-1), Type: domain.GraphEdgeLinks})
		}
	}
	graph := domain.BuildKnowledgeGraph(nodes, edges, domain.GraphBuildOptions{})
	// Act
	out := render(t, graphformat.Mermaid, graph)
	// Assert
	assertMermaidStructure(t, out, 30, 29+28)
}

func TestWriteRejectsUnknownFormat(t *testing.T) {
	// Act
	err := graphformat.Write(io.Discard, "svg", domain.KnowledgeGraph{})
	// Assert
	if err == nil || graphformat.Valid("svg") || !graphformat.Valid("mermaid") {
		t.Fatalf("err %v", err)
	}
}
