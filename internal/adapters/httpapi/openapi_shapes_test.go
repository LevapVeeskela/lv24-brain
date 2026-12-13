package httpapi

import (
	"encoding/json"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The response-shape half of the OpenAPI drift tests: a handler answer whose
// keys differ from the documented schema fails, and every 2xx JSON answer
// has a schema unless it is listed below with the reason it has none.

// filled returns a T with every field set, so omitempty keys appear too.
func filled[T any]() T {
	var value T
	fill(reflect.ValueOf(&value).Elem(), 0)
	return value
}

func fill(v reflect.Value, depth int) {
	if depth > 6 || !v.CanSet() {
		return
	}
	if v.Type() == reflect.TypeOf(time.Time{}) {
		v.Set(reflect.ValueOf(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)))
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1.5)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem(), depth+1)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0), depth+1)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		key, elem := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fill(key, depth+1)
		fill(elem, depth+1)
		m.SetMapIndex(key, elem)
		v.Set(m)
	case reflect.Struct:
		for i := range v.NumField() {
			fill(v.Field(i), depth+1)
		}
	}
}

// jsonKeys are the top-level keys value marshals to.
func jsonKeys(t *testing.T, value any) []string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		t.Fatalf("%T is not a JSON object: %v", value, err)
	}
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// resolveSchema follows $ref and then each step: a property name, or "[]"
// for the items of an array.
func resolveSchema(t *testing.T, document map[string]any, schema map[string]any, steps ...string) map[string]any {
	t.Helper()
	deref := func(schema map[string]any) map[string]any {
		for {
			ref, ok := schema["$ref"].(string)
			if !ok {
				return schema
			}
			node := any(document)
			for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
				node = node.(map[string]any)[part]
			}
			schema = node.(map[string]any)
		}
	}
	schema = deref(schema)
	for _, step := range steps {
		if step == "[]" {
			schema = deref(schema["items"].(map[string]any))
			continue
		}
		properties, _ := schema["properties"].(map[string]any)
		next, ok := properties[step].(map[string]any)
		if !ok {
			t.Fatalf("schema has no property %q", step)
		}
		schema = deref(next)
	}
	return schema
}

// responseSchema is the application/json schema of one documented answer.
func responseSchema(t *testing.T, document map[string]any, operation, status string) (map[string]any, bool) {
	op, ok := documentedOperations(t, document)[operation]
	if !ok {
		return nil, false
	}
	response, _ := op["responses"].(map[string]any)[status].(map[string]any)
	content, _ := response["content"].(map[string]any)
	media, _ := content["application/json"].(map[string]any)
	schema, ok := media["schema"].(map[string]any)
	return schema, ok
}

func schemaPropertyNames(schema map[string]any) []string {
	properties, _ := schema["properties"].(map[string]any)
	names := make([]string, 0, len(properties))
	for name := range properties {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func TestOpenAPIResponseShapesMatchHandlers(t *testing.T) {
	document := loadOpenAPIDocument(t)
	cases := []struct {
		operation string
		steps     []string
		value     any
	}{
		{"GET /v1/search", []string{"items", "[]"}, filled[searchHitResponse]()},
		{"GET /v1/search", []string{"items", "[]", "explain"}, filled[searchExplainResponse]()},
		{"GET /v1/search", []string{"items", "[]", "explain", "hybrid"}, filled[searchHybridExplained]()},
		{"GET /v1/projects/{id}/notes", []string{"items", "[]"}, filled[NoteRecord]()},
		{"GET /v1/notes/{id}", nil, filled[NoteRecord]()},
		{"GET /v1/projects/{id}/decisions", []string{"items", "[]"}, filled[DecisionRecord]()},
		{"GET /v1/decisions/{id}", nil, filled[DecisionRecord]()},
		{"GET /v1/projects/{id}/attempts", []string{"items", "[]"}, filled[AttemptRecord]()},
		{"GET /v1/attempts/{id}", nil, filled[AttemptRecord]()},
		{"GET /v1/projects/{id}/handoffs", []string{"items", "[]"}, filled[HandoffRecord]()},
		{"GET /v1/handoffs/{id}", nil, filled[HandoffRecord]()},
		{"GET /v1/projects", []string{"items", "[]"}, filled[ProjectRecord]()},
		{"GET /v1/projects/{id}", nil, filled[ProjectRecord]()},
		{"GET /v1/users", []string{"items", "[]"}, filled[UserRecord]()},
		{"GET /v1/users/{id}", nil, filled[UserRecord]()},
		{"GET /v1/users", nil, filled[pagedList[UserRecord]]()},
		{"GET /v1/projects", nil, filled[pagedList[ProjectRecord]]()},
		{"PATCH /v1/users/{id}", nil, filled[UserRecord]()},
		{"POST /v1/users/{id}/disable", nil, filled[UserRecord]()},
		{"POST /v1/users/{id}/enable", nil, filled[UserRecord]()},
		{"GET /v1/users/{id}/stats", nil, filled[userStatsResponse]()},
		{"GET /v1/users/{id}/stats", []string{"records"}, filled[myRecordCounts]()},
		{"GET /v1/projects/{id}/members", nil, filled[ProjectAccessRecord]()},
		{"GET /v1/projects/{id}/members", []string{"items", "[]"}, filled[domain.ProjectMember]()},
		{"PUT /v1/projects/{id}/access", nil, filled[ProjectAccessRecord]()},
		{"PUT /v1/projects/{id}/members/{user}", nil, filled[domain.ProjectMember]()},
		{"GET /v1/projects/{id}/state", nil, filled[StateRecord]()},
		{"GET /v1/stats/mine", nil, filled[myStatsResponse]()},
		{"GET /v1/stats/mine", []string{"records"}, filled[myRecordCounts]()},
		{"GET /v1/admin/status", nil, filled[serverStatusResponse]()},
		{"GET /v1/admin/status", []string{"build"}, filled[BuildInfo]()},
		{"PUT /v1/projects/{id}/state", nil, filled[StateRecord]()},
		{"GET /v1/relations", []string{"items", "[]"}, filled[ports.ServerRelation]()},
		{"GET /v1/relations/{id}", nil, filled[ports.ServerRelation]()},
		{"POST /v1/relations/{id}/judge", nil, filled[ports.ServerRelation]()},
		{"GET /v1/sessions", []string{"items", "[]"}, filled[ports.WorkSession]()},
		{"GET /v1/sessions/{id}", nil, filled[ports.WorkSession]()},
		{"GET /v1/sessions/{id}", []string{"git"}, filled[domain.SessionGit]()},
		{"GET /v1/sessions/{id}", []string{"counters"}, filled[domain.SessionCounters]()},
		{"POST /v1/sessions/{id}/share", []string{"session"}, filled[ports.WorkSession]()},
		{"GET /v1/access-audit", []string{"items", "[]"}, filled[AccessAuditEntry]()},
		{"GET /v1/graph", nil, filled[domain.KnowledgeGraph]()},
		{"GET /v1/graph", []string{"nodes", "[]"}, filled[domain.GraphNode]()},
		{"GET /v1/graph", []string{"edges", "[]"}, filled[domain.GraphEdge]()},
		{"GET /v1/graph", []string{"stats"}, filled[domain.GraphStats]()},
		{"GET /v1/access-audit/mine", []string{"items", "[]"}, filled[AccessAuditEntry]()},
		{"POST /v1/proposals/{id}/promotion", nil, filled[proposalPromotionResponse]()},
		{"POST /v1/proposals/{id}/promotion", []string{"proposal"}, filled[ports.ServerProposal]()},
		{"POST /v1/proposals/{id}/promotion", []string{"record"}, filled[promotionRecord]()},
		{"GET /v1/settings/{key}", nil, filled[settingItem]()},
		{"PUT /v1/settings/{key}", nil, filled[settingItem]()},
		{"GET /v1/logs", nil, filled[logListResponse]()},
		{"GET /v1/datasets/recipes", nil, filled[datasetRecipesResponse]()},
		{"GET /v1/datasets/recipes", []string{"items", "[]"}, filled[datasetRecipeItem]()},
		{"GET /v1/datasets/recipes", []string{"scopes", "[]"}, filled[datasetScopeItem]()},
	}
	for _, tc := range cases {
		name := tc.operation + " " + strings.Join(tc.steps, ".")
		schema, ok := responseSchema(t, document, tc.operation, "200")
		if !ok {
			t.Errorf("%s: the 200 answer has no application/json schema", name)
			continue
		}
		got := schemaPropertyNames(resolveSchema(t, document, schema, tc.steps...))
		want := jsonKeys(t, tc.value)
		if !slices.Equal(got, want) {
			t.Errorf("%s: documented properties %v, handler keys %v", name, got, want)
		}
	}
}

// untypedResponses lists the operations whose 2xx JSON answer has no schema
// yet, with the reason. A new operation must document its answer or join
// this list; an entry that gained a schema must leave it.
var untypedResponses = map[string]string{
	"GET /health":         "fixed {status} probe kept minimal",
	"GET /ready":          "fixed {status} probe kept minimal",
	"GET /version":        "BuildInfo; documented in the description",
	"GET /openapi.json":   "this document",
	"GET /v1/logs/stream": "text/event-stream, not JSON",

	// The takeaway and proposal answers carry the whole domain record
	// (domain.Takeaway, domain.Proposal: dozens of nested fields shared with
	// the git and local modes); their schema waits for a generated one.
	"GET /v1/takeaways":                "domain.Takeaway list; nested domain schema not written yet",
	"GET /v1/takeaways/{id}":           "domain.Takeaway; nested domain schema not written yet",
	"POST /v1/takeaways":               "domain.Takeaway; nested domain schema not written yet",
	"PUT /v1/takeaways/{id}":           "domain.Takeaway; nested domain schema not written yet",
	"POST /v1/takeaways/{id}/feedback": "domain.Takeaway; nested domain schema not written yet",
	"POST /v1/takeaways/{id}/share":    "domain.Takeaway; nested domain schema not written yet",
	"POST /v1/takeaways/{id}/status":   "domain.Takeaway; nested domain schema not written yet",
	"GET /v1/proposals":                "domain.Proposal list; nested domain schema not written yet",
	"GET /v1/proposals/{id}":           "domain.Proposal; nested domain schema not written yet",
	"PUT /v1/proposals/{id}":           "domain.Proposal; nested domain schema not written yet",
	"POST /v1/proposals/{id}/promote":  "proposal plus the promoted record; shape varies by kind",
	"POST /v1/proposals/{id}/reject":   "domain.Proposal; nested domain schema not written yet",
	"POST /v1/proposals/{id}/reopen":   "domain.Proposal; nested domain schema not written yet",
	"POST /v1/proposals/{id}/snooze":   "domain.Proposal; nested domain schema not written yet",
	"POST /v1/proposals/{id}/status":   "domain.Proposal; nested domain schema not written yet",

	// Answers whose shape depends on the record kind in the path.
	"POST /v1/records/{kind}/{id}/review":                    "the reviewed record; shape depends on kind",
	"POST /v1/projects/{project}/records/{kind}/{id}/review": "the reviewed record; shape depends on kind",
	"POST /v1/records/{kind}/{id}/share":                     "the shared record; shape depends on kind",
	"GET /v1/sessions/{id}/records":                          "records of several kinds in one list",
	"GET /v1/revisions":                                      "revision rows carry the record of the revision's kind",

	// Admin answers not yet described; small and stable, next candidates.
	"GET /v1/audit":   "security audit rows; schema to write",
	"GET /v1/tokens":  "API token rows (no secret); schema to write",
	"POST /v1/tokens": "the token and its one-time secret; schema to write",
}

func TestOpenAPISuccessResponsesHaveSchemas(t *testing.T) {
	document := loadOpenAPIDocument(t)
	var missing, stale []string
	for operation, op := range documentedOperations(t, document) {
		responses, _ := op["responses"].(map[string]any)
		has, untyped := false, false
		for status, raw := range responses {
			if !strings.HasPrefix(status, "2") || status == "204" {
				continue
			}
			response, _ := raw.(map[string]any)
			content, _ := response["content"].(map[string]any)
			if len(content) > 0 {
				has = true
				continue
			}
			untyped = true
		}
		_, listed := untypedResponses[operation]
		switch {
		case untyped && !listed:
			missing = append(missing, operation)
		case listed && has && !untyped:
			stale = append(stale, operation)
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	if len(missing) > 0 {
		t.Errorf("%d operations answer 2xx without a schema; document it or add a reason to untypedResponses:\n%s", len(missing), strings.Join(missing, "\n"))
	}
	if len(stale) > 0 {
		t.Errorf("untypedResponses lists operations that now have a schema:\n%s", strings.Join(stale, "\n"))
	}
}
