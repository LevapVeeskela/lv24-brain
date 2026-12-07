package localapi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// graphSchemaRefs maps the $defs of the graph-export schema to the OpenAPI
// components that describe the same objects.
var graphSchemaRefs = map[string]string{
	"#/$defs/node": "#/components/schemas/KnowledgeGraphNode",
	"#/$defs/edge": "#/components/schemas/KnowledgeGraphEdge",
}

// graphShape reduces a schema object to what the contract fixes: types,
// required lists, property names and their constraints. Prose (title,
// description) and schema metadata are left out; $ref targets are mapped to
// the OpenAPI component names.
func graphShape(node any) any {
	switch value := node.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, field := range value {
			switch key {
			case "description", "title", "$schema", "$id", "$defs":
				continue
			case "$ref":
				ref, _ := field.(string)
				if mapped, ok := graphSchemaRefs[ref]; ok {
					ref = mapped
				}
				out[key] = ref
			default:
				out[key] = graphShape(field)
			}
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = graphShape(item)
		}
		return out
	}
	return node
}

func readJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return out
}

// TestGraphOpenAPIMatchesTheExportSchema keeps the two descriptions of the
// knowledge graph JSON (docs/schemas/knowledge-graph.schema.json and the
// OpenAPI components of GET /v1/graph) from drifting apart.
func TestGraphOpenAPIMatchesTheExportSchema(t *testing.T) {
	// Arrange
	schema := readJSONFile(t, filepath.Join("..", "..", "..", "docs", "schemas", "knowledge-graph.schema.json"))
	components := readJSONFile(t, "openapi.json")["components"].(map[string]any)["schemas"].(map[string]any)
	defs := schema["$defs"].(map[string]any)
	pairs := map[string]any{
		"KnowledgeGraph":     schema,
		"KnowledgeGraphNode": defs["node"],
		"KnowledgeGraphEdge": defs["edge"],
	}
	for name, want := range pairs {
		t.Run(name, func(t *testing.T) {
			// Act
			got, wantShape := graphShape(components[name]), graphShape(want)
			// Assert
			if !reflect.DeepEqual(got, wantShape) {
				gotJSON, _ := json.MarshalIndent(got, "", " ")
				wantJSON, _ := json.MarshalIndent(wantShape, "", " ")
				t.Fatalf("OpenAPI %s drifted from the export schema\nopenapi: %s\nschema: %s", name, gotJSON, wantJSON)
			}
		})
	}
}
