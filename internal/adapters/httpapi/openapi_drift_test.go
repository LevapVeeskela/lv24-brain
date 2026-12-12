package httpapi

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The whole-API drift test (S4 WP9b): the routes the server registers and
// the operations openapi.json documents are the same set, every operation
// has a 401 unless it is public (security: []), a 403 when its gate can
// refuse a signed-in caller, and every $ref resolves. The per-area
// TestOpenAPIDocuments... tests stay for the details of each area.

// openAPIDriftPending lists the findings tolerated in operations another
// work package owns; a finding not listed fails, and an entry with no
// finding left fails so it is removed.
var openAPIDriftPending = map[string]string{}

// routeGate is how routes() registers one pattern.
type routeGate struct {
	helper     string
	role       domain.Role
	capability domain.Capability
}

// canRefuse reports whether the gate refuses some signed-in caller: a role
// below the floor or a token scope below what the route needs.
func (g routeGate) canRefuse(pattern string) bool {
	switch g.helper {
	case "authed", "authedOrRefreshCookie":
		return g.role != domain.RoleViewer || requiredScope(pattern, g.role) != domain.TokenScopeRead
	default:
		return domain.MinRoleFor(g.capability) != domain.RoleViewer || g.capability.Scope() != domain.TokenScopeRead
	}
}

// registrationGates reads routes() in api.go and returns the gate of every
// pattern registered through the authenticated helpers.
func registrationGates(t *testing.T) map[string]routeGate {
	t.Helper()
	capabilities := capabilityConstants(t)
	roles := map[string]domain.Role{
		"RoleViewer": domain.RoleViewer, "RoleMember": domain.RoleMember,
		"RoleAdmin": domain.RoleAdmin, "RoleSuperadmin": domain.RoleSuperadmin,
	}
	file := parseGoFile(t, "api.go")
	gates := map[string]routeGate{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "routes" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !strings.HasPrefix(selector.Sel.Name, "authed") || len(call.Args) < 3 {
				return true
			}
			pattern := stringLiteral(t, call.Args[0])
			gateIdent := call.Args[2].(*ast.SelectorExpr).Sel.Name
			gate := routeGate{helper: selector.Sel.Name}
			// authedOrRefreshCookie (POST /v1/auth/logout) gates by role like
			// authed; its cookie path is the console sign-out (S5 §4.1).
			if gate.helper == "authed" || gate.helper == "authedOrRefreshCookie" {
				gate.role = roles[gateIdent]
			} else {
				gate.capability = capabilities[gateIdent]
			}
			if gate.role == "" && gate.capability == "" {
				t.Fatalf("%s: unknown gate %s", pattern, gateIdent)
			}
			gates[pattern] = gate
			return true
		})
	}
	return gates
}

// capabilityConstants maps the Go names of the capabilities to their values.
func capabilityConstants(t *testing.T) map[string]domain.Capability {
	t.Helper()
	file := parseGoFile(t, "../../domain/capability.go")
	out := map[string]domain.Capability{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			for i, name := range value.Names {
				out[name.Name] = domain.Capability(stringLiteral(t, value.Values[i]))
			}
		}
	}
	return out
}

func parseGoFile(t *testing.T, path string) *ast.File {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func stringLiteral(t *testing.T, expr ast.Expr) string {
	t.Helper()
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		t.Fatalf("not a string literal: %#v", expr)
	}
	value, err := strconv.Unquote(literal.Value)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// documentedOperations returns the operations of openapi.json by
// "METHOD /path".
func documentedOperations(t *testing.T, document map[string]any) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for path, item := range document["paths"].(map[string]any) {
		for method, operation := range item.(map[string]any) {
			switch method {
			case "get", "put", "post", "patch", "delete", "head", "options":
				out[strings.ToUpper(method)+" "+path] = operation.(map[string]any)
			}
		}
	}
	return out
}

func loadOpenAPIDocument(t *testing.T) map[string]any {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal(openAPISpec, &document); err != nil {
		t.Fatal(err)
	}
	return document
}

func TestOpenAPIMatchesTheRegisteredRoutes(t *testing.T) {
	// Arrange
	api, err := New(testConfig(), NewMemoryStore())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(api.Close)
	registered := api.mux.registered()
	authenticated := api.Routes()
	gates := registrationGates(t)
	document := loadOpenAPIDocument(t)
	operations := documentedOperations(t, document)
	findings := map[string][]string{}
	add := func(pattern, finding string) { findings[pattern] = append(findings[pattern], finding) }
	// Act: compare both directions.
	for _, pattern := range registered {
		if _, ok := operations[pattern]; !ok {
			add(pattern, "registered but not documented")
		}
	}
	for pattern, operation := range operations {
		if !slices.Contains(registered, pattern) {
			add(pattern, "documented but not registered")
			continue
		}
		responses, _ := operation["responses"].(map[string]any)
		security, hasSecurity := operation["security"].([]any)
		public := hasSecurity && len(security) == 0
		switch {
		case public && slices.Contains(authenticated, pattern):
			add(pattern, "security: [] on an authenticated route")
		case !public && !slices.Contains(authenticated, pattern):
			add(pattern, "public route without security: []")
		case !public && responses["401"] == nil:
			add(pattern, "no 401")
		}
		if gate, ok := gates[pattern]; ok && gate.canRefuse(pattern) && responses["403"] == nil {
			add(pattern, "no 403 although its gate can refuse")
		}
	}
	// Assert
	if len(gates) != len(authenticated) {
		t.Errorf("routes() registers %d authenticated patterns through the helpers, Routes() has %d", len(gates), len(authenticated))
	}
	ids := map[string]string{}
	for pattern, operation := range operations {
		if id, ok := operation["operationId"].(string); ok {
			if other, seen := ids[id]; seen {
				t.Errorf("operationId %q on %s and %s", id, other, pattern)
			}
			ids[id] = pattern
		}
	}
	reportDriftFindings(t, findings)
}

func reportDriftFindings(t *testing.T, findings map[string][]string) {
	t.Helper()
	patterns := make([]string, 0, len(findings))
	for pattern := range findings {
		patterns = append(patterns, pattern)
	}
	sort.Strings(patterns)
	for _, pattern := range patterns {
		got := strings.Join(findings[pattern], "; ")
		if pending, ok := openAPIDriftPending[pattern]; ok {
			for _, finding := range findings[pattern] {
				if !slices.Contains(strings.Split(pending, "; "), finding) {
					t.Errorf("%s: %s (not among the pending findings)", pattern, finding)
				}
			}
			continue
		}
		t.Errorf("%s: %s", pattern, got)
	}
	for pattern := range openAPIDriftPending {
		if findings[pattern] == nil {
			t.Errorf("%s: pending entry no longer applies; remove it", pattern)
		}
	}
}

func TestOpenAPIReferencesResolve(t *testing.T) {
	// Arrange
	document := loadOpenAPIDocument(t)
	var refs []string
	var walk func(node any)
	walk = func(node any) {
		switch node := node.(type) {
		case map[string]any:
			for key, child := range node {
				if ref, ok := child.(string); ok && key == "$ref" {
					refs = append(refs, ref)
				}
				walk(child)
			}
		case []any:
			for _, child := range node {
				walk(child)
			}
		}
	}
	// Act
	walk(document)
	// Assert
	if len(refs) == 0 {
		t.Fatal("no $ref found")
	}
	for _, ref := range refs {
		if !resolvesJSONPointer(document, ref) {
			t.Errorf("$ref %q does not resolve", ref)
		}
	}
}

// resolvesJSONPointer reports whether a local reference ("#/a/b") names a
// node of document.
func resolvesJSONPointer(document map[string]any, ref string) bool {
	pointer, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return false
	}
	var node any = document
	for _, part := range strings.Split(pointer, "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		object, ok := node.(map[string]any)
		if !ok {
			return false
		}
		if node, ok = object[part]; !ok {
			return false
		}
	}
	return true
}
