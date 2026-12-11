package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The server's GET /v1/graph output against the shared graph-export contract
// (docs/schemas/knowledge-graph.schema.json; S4 WP9b). The schema checker of
// internal/graphformat is in a test package, so this file carries the same
// keyword subset: type, required, properties, items, enum, minimum,
// minLength, maxLength, format date-time and local $ref into $defs.

type graphContractSchema struct {
	Ref        string                          `json:"$ref"`
	Type       string                          `json:"type"`
	Required   []string                        `json:"required"`
	Properties map[string]*graphContractSchema `json:"properties"`
	Items      *graphContractSchema            `json:"items"`
	Enum       []string                        `json:"enum"`
	Minimum    *float64                        `json:"minimum"`
	MinLength  *int                            `json:"minLength"`
	MaxLength  *int                            `json:"maxLength"`
	Format     string                          `json:"format"`
	Defs       map[string]*graphContractSchema `json:"$defs"`
}

func (s *graphContractSchema) validate(root *graphContractSchema, value any, path string) error {
	if s.Ref != "" {
		return root.Defs[filepath.Base(s.Ref)].validate(root, value, path)
	}
	switch s.Type {
	case "object":
		object, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: not an object", path)
		}
		for _, key := range s.Required {
			if _, ok := object[key]; !ok {
				return fmt.Errorf("%s: missing %s", path, key)
			}
		}
		for key, property := range s.Properties {
			if child, ok := object[key]; ok {
				if err := property.validate(root, child, path+"."+key); err != nil {
					return err
				}
			}
		}
	case "array":
		items, ok := value.([]any)
		if !ok {
			return fmt.Errorf("%s: not an array", path)
		}
		for i, item := range items {
			if err := s.Items.validate(root, item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case "string":
		return s.validateString(value, path)
	case "integer":
		number, ok := value.(float64)
		if !ok || number != float64(int64(number)) || (s.Minimum != nil && number < *s.Minimum) {
			return fmt.Errorf("%s: bad integer %v", path, value)
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s: not a boolean", path)
		}
	default:
		return fmt.Errorf("%s: type %q not implemented by this checker", path, s.Type)
	}
	return nil
}

func (s *graphContractSchema) validateString(value any, path string) error {
	text, ok := value.(string)
	switch {
	case !ok:
		return fmt.Errorf("%s: not a string", path)
	case len(s.Enum) > 0 && !slices.Contains(s.Enum, text):
		return fmt.Errorf("%s: %q not in enum %v", path, text, s.Enum)
	case s.MinLength != nil && len([]rune(text)) < *s.MinLength,
		s.MaxLength != nil && len([]rune(text)) > *s.MaxLength:
		return fmt.Errorf("%s: length of %q out of bounds", path, text)
	case s.Format == "date-time":
		if _, err := time.Parse(time.RFC3339, text); err != nil {
			return fmt.Errorf("%s: %q is not RFC 3339", path, text)
		}
	}
	return nil
}

func TestServerGraphMatchesTheExportContract(t *testing.T) {
	// Arrange: an org graph has users, machines, sessions and the idea kind
	// in unavailable_kinds.
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "schemas", "knowledge-graph.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema graphContractSchema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	f := newGraphFixture(t, nil)
	admin := f.sessions["admin"].AccessToken
	// Act
	orgPayload, org := f.graph(t, admin, "?scope=org", http.StatusOK)
	mePayload, _ := f.graph(t, f.sessions["member"].AccessToken, "", http.StatusOK)
	// Assert
	kinds := graphKinds(org)
	if !slices.Contains(kinds, domain.GraphNodeUser) || !slices.Contains(kinds, domain.GraphNodeMachine) {
		t.Fatalf("org graph lacks users or machines: %v", kinds)
	}
	for name, payload := range map[string][]byte{"org": orgPayload, "me": mePayload} {
		var document any
		if err := json.Unmarshal(payload, &document); err != nil {
			t.Fatal(err)
		}
		if err := schema.validate(&schema, document, name); err != nil {
			t.Errorf("%s graph does not validate: %v", name, err)
		}
	}
}
