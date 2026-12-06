// Package graphformat writes a domain.KnowledgeGraph as JSON, GraphML, DOT or
// Mermaid. Every label and id is untrusted record text: each writer escapes
// it for its format so that no record can change the structure of the
// document. The writers are pure: they depend only on the domain and the
// standard library.
package graphformat

import (
	"bufio"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Format names.
const (
	JSON    = "json"
	GraphML = "graphml"
	DOT     = "dot"
	Mermaid = "mermaid"
)

// Formats lists the supported formats in documentation order.
func Formats() []string { return []string{JSON, GraphML, DOT, Mermaid} }

// Valid reports whether format is supported.
func Valid(format string) bool {
	for _, known := range Formats() {
		if format == known {
			return true
		}
	}
	return false
}

// Write renders graph in format to w.
func Write(w io.Writer, format string, graph domain.KnowledgeGraph) error {
	switch format {
	case JSON:
		return WriteJSON(w, graph)
	case GraphML:
		return WriteGraphML(w, graph)
	case DOT:
		return WriteDOT(w, graph)
	case Mermaid:
		return WriteMermaid(w, graph)
	default:
		return fmt.Errorf("unknown graph format %q (%s)", format, strings.Join(Formats(), ", "))
	}
}

// WriteJSON writes the contract JSON, indented, with a trailing newline.
// Nil node or edge lists are written as empty arrays.
func WriteJSON(w io.Writer, graph domain.KnowledgeGraph) error {
	if graph.Nodes == nil {
		graph.Nodes = []domain.GraphNode{}
	}
	if graph.Edges == nil {
		graph.Edges = []domain.GraphEdge{}
	}
	raw, err := json.MarshalIndent(graph, "", "  ")
	if err != nil {
		return err
	}
	_, err = w.Write(append(raw, '\n'))
	return err
}

// graphMLKeys declares the node and edge attributes in output order.
var graphMLKeys = []struct{ id, scope, name, kind string }{
	{"kind", "node", "kind", "string"},
	{"label", "node", "label", "string"},
	{"project", "node", "project", "string"},
	{"ts", "node", "ts", "string"},
	{"weight", "node", "weight", "int"},
	{"type", "edge", "type", "string"},
	{"status", "edge", "status", "string"},
}

// WriteGraphML writes a directed GraphML document. Every value goes through
// encoding/xml escaping; runes that XML cannot carry become U+FFFD.
func WriteGraphML(w io.Writer, graph domain.KnowledgeGraph) error {
	out := bufio.NewWriter(w)
	out.WriteString(xml.Header)
	out.WriteString(`<graphml xmlns="http://graphml.graphdrawing.org/xmlns" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:schemaLocation="http://graphml.graphdrawing.org/xmlns http://graphml.graphdrawing.org/xmlns/1.0/graphml.xsd">` + "\n")
	for _, key := range graphMLKeys {
		fmt.Fprintf(out, `  <key id="%s" for="%s" attr.name="%s" attr.type="%s"/>`+"\n", key.id, key.scope, key.name, key.kind)
	}
	out.WriteString(`  <graph id="knowledge" edgedefault="directed">` + "\n")
	for _, node := range graph.Nodes {
		fmt.Fprintf(out, `    <node id="%s">`+"\n", xmlText(node.ID))
		writeGraphMLData(out, "kind", node.Kind)
		writeGraphMLData(out, "label", node.Label)
		if node.Project != "" {
			writeGraphMLData(out, "project", node.Project)
		}
		if !node.TS.IsZero() {
			writeGraphMLData(out, "ts", node.TS.UTC().Format("2006-01-02T15:04:05Z07:00"))
		}
		writeGraphMLData(out, "weight", strconv.Itoa(node.Weight))
		out.WriteString("    </node>\n")
	}
	for index, edge := range graph.Edges {
		fmt.Fprintf(out, `    <edge id="e%d" source="%s" target="%s">`+"\n", index+1, xmlText(edge.From), xmlText(edge.To))
		writeGraphMLData(out, "type", edge.Type)
		writeGraphMLData(out, "status", edge.Status)
		out.WriteString("    </edge>\n")
	}
	out.WriteString("  </graph>\n</graphml>\n")
	return out.Flush()
}

func writeGraphMLData(out *bufio.Writer, key, value string) {
	fmt.Fprintf(out, `      <data key="%s">%s</data>`+"\n", key, xmlText(value))
}

// xmlText escapes text for both element content and a double-quoted
// attribute value.
func xmlText(value string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(value))
	return b.String()
}

// WriteDOT writes a Graphviz digraph. Ids and labels are double-quoted with
// backslash and quote escaped and every control rune removed; pending edges
// are dashed.
func WriteDOT(w io.Writer, graph domain.KnowledgeGraph) error {
	out := bufio.NewWriter(w)
	out.WriteString("digraph knowledge {\n")
	out.WriteString("  rankdir=LR;\n")
	for _, node := range graph.Nodes {
		fmt.Fprintf(out, "  %s [label=%s, kind=%s, weight=%d];\n",
			dotQuote(node.ID), dotQuote(node.Label), dotQuote(node.Kind), node.Weight)
	}
	for _, edge := range graph.Edges {
		style := ""
		if edge.Status == domain.GraphStatusPending {
			style = ", style=dashed"
		}
		fmt.Fprintf(out, "  %s -> %s [label=%s%s];\n", dotQuote(edge.From), dotQuote(edge.To), dotQuote(edge.Type), style)
	}
	out.WriteString("}\n")
	return out.Flush()
}

// dotQuote returns value as a DOT double-quoted string.
func dotQuote(value string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range value {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case unicode.IsControl(r) || domain.IsHiddenOrBreakingRune(r) || r == unicode.ReplacementChar:
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// WriteMermaid writes a Mermaid flowchart. Node ids are generated (n1, n2, …)
// in node order, never taken from record text; labels keep only letters,
// digits, spaces and a small punctuation set, so no record text can open a
// directive, a comment, a link, a style or a new statement. Pending edges are
// dotted. One statement per line.
func WriteMermaid(w io.Writer, graph domain.KnowledgeGraph) error {
	out := bufio.NewWriter(w)
	out.WriteString("graph LR\n")
	ids := make(map[string]string, len(graph.Nodes))
	for index, node := range graph.Nodes {
		id := "n" + strconv.Itoa(index+1)
		ids[node.ID] = id
		label := mermaidText(node.Label)
		if label == "" {
			label = mermaidText(node.Kind)
		}
		fmt.Fprintf(out, "  %s[\"%s\"]\n", id, label)
	}
	for _, edge := range graph.Edges {
		from, fromOK := ids[edge.From]
		to, toOK := ids[edge.To]
		if !fromOK || !toOK {
			continue
		}
		arrow := "-->"
		if edge.Status == domain.GraphStatusPending {
			arrow = "-.->"
		}
		fmt.Fprintf(out, "  %s %s|%s| %s\n", from, arrow, mermaidText(edge.Type), to)
	}
	return out.Flush()
}

// mermaidText keeps letters, digits, single spaces and . , : ! ? - _ / + =
// @ ' ( ); everything else (quotes, brackets, braces, pipes, backticks, <, >,
// %, #, &, ;, newlines) becomes a space.
func mermaidText(value string) string {
	var b strings.Builder
	space := false
	for _, r := range value {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(".,:!?-_/+=@'()", r) {
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
			continue
		}
		space = true
	}
	return b.String()
}
