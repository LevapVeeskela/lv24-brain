package httpapi

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// alwaysSentFields returns the JSON names of the fields encoding/json always
// writes for a value of type typ: no omitempty or omitzero, embedded structs
// without a tag flattened.
func alwaysSentFields(typ reflect.Type) []string {
	var names []string
	for i := range typ.NumField() {
		field := typ.Field(i)
		tag, hasTag := field.Tag.Lookup("json")
		if field.Anonymous && !hasTag && field.Type.Kind() == reflect.Struct {
			names = append(names, alwaysSentFields(field.Type)...)
			continue
		}
		if !field.IsExported() || tag == "-" {
			continue
		}
		parts := strings.Split(tag, ",")
		if slices.Contains(parts[1:], "omitempty") || slices.Contains(parts[1:], "omitzero") {
			continue
		}
		name := parts[0]
		if name == "" {
			name = field.Name
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// TestOpenAPIRequiredListsTheFieldsAlwaysSent checks that the schemas written
// for the console mark exactly the fields the server always sends as
// required, so a generated client can rely on them.
func TestOpenAPIRequiredListsTheFieldsAlwaysSent(t *testing.T) {
	document := loadOpenAPIDocument(t)
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	cases := map[string]reflect.Type{
		"WorkSession":       reflect.TypeFor[ports.WorkSession](),
		"AccessAuditEntry":  reflect.TypeFor[AccessAuditEntry](),
		"GraphNode":         reflect.TypeFor[domain.GraphNode](),
		"GraphEdge":         reflect.TypeFor[domain.GraphEdge](),
		"GraphStats":        reflect.TypeFor[domain.GraphStats](),
		"Proposal":          reflect.TypeFor[ports.ServerProposal](),
		"ProposalPromotion": reflect.TypeFor[proposalPromotionResponse](),
		"PromotionRecord":   reflect.TypeFor[promotionRecord](),
		"RecordRef":         reflect.TypeFor[promotedRecordRef](),
		"Takeaway":          reflect.TypeFor[domain.Takeaway](),
		"ProjectMember":     reflect.TypeFor[domain.ProjectMember](),
		"ProjectAccess":     reflect.TypeFor[ProjectAccessRecord](),
		"UserStats":         reflect.TypeFor[userStatsResponse](),
		"DatasetRecipes":    reflect.TypeFor[datasetRecipesResponse](),
		"LogList":           reflect.TypeFor[logListResponse](),
		"DownloadLink":      reflect.TypeFor[linkAnswer](),
		"RetentionStatus":   reflect.TypeFor[retentionStatus](),
		"RetentionRun":      reflect.TypeFor[RetentionRun](),
		"TableCounts":       reflect.TypeFor[tableCounts](),
		"TableCount":        reflect.TypeFor[TableCount](),
		"DatasetRecipe":     reflect.TypeFor[datasetRecipeItem](),
		"DatasetScope":      reflect.TypeFor[datasetScopeItem](),
	}
	for name, typ := range cases {
		schema, ok := schemas[name].(map[string]any)
		if !ok {
			t.Errorf("schema %s is missing", name)
			continue
		}
		var required []string
		if list, ok := schema["required"].([]any); ok {
			for _, value := range list {
				required = append(required, value.(string))
			}
		}
		slices.Sort(required)
		if want := alwaysSentFields(typ); !slices.Equal(required, want) {
			t.Errorf("%s required = %v, want the always-sent fields %v", name, required, want)
		}
	}
}
