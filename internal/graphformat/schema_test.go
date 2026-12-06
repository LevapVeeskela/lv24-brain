package graphformat_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// schemaPath is the contract schema in the repository.
var schemaPath = filepath.Join("..", "..", "docs", "schemas", "knowledge-graph.schema.json")

// jsonSchema is the subset of JSON Schema 2020-12 the contract uses: type,
// required, properties, items, enum, minimum, minLength, maxLength, format
// date-time (RFC 3339) and local $ref into $defs. checkSchemaKeywords fails
// the test when the schema file starts using any other keyword, so this
// checker can never silently accept what it does not understand. The schema
// has no additionalProperties: its objects are open, so a client validating
// against an older copy keeps accepting documents with added keys.
type jsonSchema struct {
	Ref        string                 `json:"$ref"`
	Type       string                 `json:"type"`
	Required   []string               `json:"required"`
	Properties map[string]*jsonSchema `json:"properties"`
	Items      *jsonSchema            `json:"items"`
	Enum       []string               `json:"enum"`
	Minimum    *float64               `json:"minimum"`
	MinLength  *int                   `json:"minLength"`
	MaxLength  *int                   `json:"maxLength"`
	Format     string                 `json:"format"`
	Defs       map[string]*jsonSchema `json:"$defs"`
}

var knownSchemaKeywords = []string{
	"$schema", "$id", "title", "description", "$ref", "type", "required", "properties",
	"items", "enum", "minimum", "minLength", "maxLength", "format", "$defs",
}

func loadSchema(t *testing.T) *jsonSchema {
	t.Helper()
	raw, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatalf("schema is not JSON: %v", err)
	}
	checkSchemaKeywords(t, generic, false)
	var schema jsonSchema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	return &schema
}

// checkSchemaKeywords walks every schema object; property-name maps are not
// schemas themselves.
func checkSchemaKeywords(t *testing.T, node any, nameMap bool) {
	t.Helper()
	object, ok := node.(map[string]any)
	if !ok {
		return
	}
	for key, value := range object {
		if nameMap {
			checkSchemaKeywords(t, value, false)
			continue
		}
		if !slices.Contains(knownSchemaKeywords, key) {
			t.Fatalf("schema uses keyword %q that the test checker does not implement", key)
		}
		if key == "format" && value != "date-time" {
			t.Fatalf("schema uses format %v that the test checker does not implement", value)
		}
		checkSchemaKeywords(t, value, key == "properties" || key == "$defs")
	}
}

// schemaChecker validates a document. In strict mode a key the schema does
// not list under properties is a violation: the test-side guard that the Go
// structs never emit an undocumented key. The schema itself stays open.
type schemaChecker struct {
	root   *jsonSchema
	strict bool
}

// validate returns the first violation of value against schema, or "".
func (c schemaChecker) validate(schema *jsonSchema, value any, path string) string {
	if schema.Ref != "" {
		name, ok := strings.CutPrefix(schema.Ref, "#/$defs/")
		target := c.root.Defs[name]
		if !ok || target == nil {
			return path + ": unresolvable $ref " + schema.Ref
		}
		return c.validate(target, value, path)
	}
	switch schema.Type {
	case "object":
		return c.validateObject(schema, value, path)
	case "array":
		items, ok := value.([]any)
		if !ok {
			return path + ": want array"
		}
		for index, item := range items {
			if problem := c.validate(schema.Items, item, fmt.Sprintf("%s[%d]", path, index)); problem != "" {
				return problem
			}
		}
	case "string":
		text, ok := value.(string)
		if !ok {
			return path + ": want string"
		}
		return validateString(schema, text, path)
	case "integer":
		number, ok := value.(float64)
		if !ok || number != float64(int64(number)) {
			return path + ": want integer"
		}
		if schema.Minimum != nil && number < *schema.Minimum {
			return path + ": below minimum"
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return path + ": want boolean"
		}
	default:
		return path + ": unsupported schema type " + schema.Type
	}
	return ""
}

func (c schemaChecker) validateObject(schema *jsonSchema, value any, path string) string {
	object, ok := value.(map[string]any)
	if !ok {
		return path + ": want object"
	}
	for _, name := range schema.Required {
		if _, ok := object[name]; !ok {
			return path + ": missing " + name
		}
	}
	for name, field := range object {
		property, known := schema.Properties[name]
		if !known {
			if c.strict {
				return path + ": key " + name + " is not documented in the schema"
			}
			continue
		}
		if problem := c.validate(property, field, path+"."+name); problem != "" {
			return problem
		}
	}
	return ""
}

func validateString(schema *jsonSchema, text, path string) string {
	length := utf8.RuneCountInString(text)
	if schema.MinLength != nil && length < *schema.MinLength {
		return path + ": shorter than minLength"
	}
	if schema.MaxLength != nil && length > *schema.MaxLength {
		return path + ": longer than maxLength"
	}
	if len(schema.Enum) > 0 && !slices.Contains(schema.Enum, text) {
		return path + ": not in enum: " + text
	}
	if schema.Format == "date-time" {
		if _, err := time.Parse(time.RFC3339, text); err != nil {
			return path + ": not an RFC 3339 date-time: " + text
		}
	}
	return ""
}

// assertValidAgainstSchema decodes raw and validates it strictly against the
// repository schema: every key the export emits must be documented.
func assertValidAgainstSchema(t *testing.T, raw []byte) {
	t.Helper()
	schema := loadSchema(t)
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("export is not JSON: %v", err)
	}
	if problem := (schemaChecker{root: schema, strict: true}).validate(schema, value, "$"); problem != "" {
		t.Fatalf("export does not match the schema: %s\n%s", problem, raw)
	}
}

func decodeSchemaCase(t *testing.T, raw string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestSchemaCheckerRejectsViolations(t *testing.T) {
	// Arrange
	schema := loadSchema(t)
	strict := schemaChecker{root: schema, strict: true}
	cases := map[string]string{
		"missing stats":         `{"nodes":[],"edges":[],"truncated":false}`,
		"undocumented top key":  `{"nodes":[],"edges":[],"truncated":false,"stats":{"nodes":0,"edges":0},"x":1}`,
		"undocumented node key": `{"nodes":[{"id":"a","kind":"note","label":"a","weight":0,"body":"x"}],"edges":[],"truncated":false,"stats":{"nodes":1,"edges":0}}`,
		"undocumented stats":    `{"nodes":[],"edges":[],"truncated":false,"stats":{"nodes":0,"edges":0,"secret":1}}`,
		"unknown kind":          `{"nodes":[{"id":"a","kind":"memo","label":"a","weight":0}],"edges":[],"truncated":false,"stats":{"nodes":1,"edges":0}}`,
		"rejected status":       `{"nodes":[],"edges":[{"from":"a","to":"b","type":"links","status":"rejected"}],"truncated":false,"stats":{"nodes":0,"edges":1}}`,
		"negative weight":       `{"nodes":[{"id":"a","kind":"note","label":"a","weight":-1}],"edges":[],"truncated":false,"stats":{"nodes":1,"edges":0}}`,
		"empty id":              `{"nodes":[{"id":"","kind":"note","label":"a","weight":0}],"edges":[],"truncated":false,"stats":{"nodes":1,"edges":0}}`,
		"label too long":        `{"nodes":[{"id":"a","kind":"note","label":"` + strings.Repeat("x", 81) + `","weight":0}],"edges":[],"truncated":false,"stats":{"nodes":1,"edges":0}}`,
		"ts not a date-time":    `{"nodes":[{"id":"a","kind":"note","label":"a","ts":"2026-12-06 09:00","weight":0}],"edges":[],"truncated":false,"stats":{"nodes":1,"edges":0}}`,
		"unknown unavailable":   `{"nodes":[],"edges":[],"truncated":false,"stats":{"nodes":0,"edges":0,"unavailable_kinds":["note"]}}`,
		"truncated string":      `{"nodes":[],"edges":[],"truncated":"no","stats":{"nodes":0,"edges":0}}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			problem := strict.validate(schema, decodeSchemaCase(t, raw), "$")
			// Assert
			if problem == "" {
				t.Fatalf("checker accepted %s", raw)
			}
		})
	}
}

func TestSchemaIsOpenForAddedKeys(t *testing.T) {
	// Arrange: a document from a newer engine with keys this schema copy
	// does not know, at every level.
	schema := loadSchema(t)
	raw := `{"nodes":[{"id":"a","kind":"note","label":"a","ts":"2026-12-06T09:00:00Z","weight":1,"color":"red"}],` +
		`"edges":[{"from":"a","to":"b","type":"links","status":"accepted","score":0.5}],` +
		`"truncated":false,"stats":{"nodes":1,"edges":1,"future":2},"version":2}`
	// Act
	problem := (schemaChecker{root: schema}).validate(schema, decodeSchemaCase(t, raw), "$")
	// Assert
	if problem != "" {
		t.Fatalf("an open schema refused added keys: %s", problem)
	}
}
