package httpapi

import (
	"go/ast"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

// The request half of the OpenAPI drift tests: every operation whose handler
// decodes a JSON body documents an application/json request schema, and the
// schema of the bodies listed below names exactly the fields the handler
// accepts (the decoder refuses unknown fields, so an undocumented field is a
// 400 a generated client cannot avoid).

// jsonDecoders are the functions that read a JSON request body: the shared
// decode helper and readBodyCapped, whose bytes the session-event batch
// decodes.
var jsonDecoders = []string{"decodeJSON", "decodeOptionalJSON", "decodeJSONBody", "readBodyCapped"}

// bodyReaders are the only functions that may read a request body. The
// JSON ones are jsonDecoders, which the request-schema test follows; the
// others read a non-JSON body, with the reason. An entry no longer needed
// fails, and a body read anywhere else fails, so a handler cannot bypass
// the discovery of JSON bodies.
var bodyReaders = map[string]string{
	"decodeJSONBody":      "the shared JSON decode helper",
	"readBodyCapped":      "the capped read of a session-event batch, decoded by decodeJSONBytes",
	"readUploadedArchive": "POST /v1/import takes an LvEF zip archive, not JSON",
	"storeTranscript":     "PUT /v1/sessions/{id}/transcript takes a gzip transcript, not JSON",
}

// requestBodyAccess names the *http.Request fields and methods that read
// the body.
var requestBodyAccess = map[string]bool{
	"Body": true, "GetBody": true, "Form": true, "PostForm": true, "MultipartForm": true,
	"ParseForm": true, "ParseMultipartForm": true, "FormValue": true, "PostFormValue": true,
	"FormFile": true, "MultipartReader": true,
}

// bodylessDecodes lists handlers that reach a decoder but whose route takes
// no JSON body, with the reason. An entry no longer needed fails.
var bodylessDecodes = map[string]string{}

// apiMethodCalls maps every *API method of the package to the *API methods
// it calls through its receiver and the package functions it calls.
func apiMethodCalls(t *testing.T) map[string][]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string][]string{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
		for _, decl := range parseGoFile(t, path).Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Body == nil || len(fn.Recv.List) != 1 || len(fn.Recv.List[0].Names) != 1 {
				continue
			}
			star, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			if ident, ok := star.X.(*ast.Ident); !ok || ident.Name != "API" {
				continue
			}
			receiver := fn.Recv.List[0].Names[0].Name
			var called []string
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				selector, ok := node.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if ident, ok := selector.X.(*ast.Ident); ok && ident.Name == receiver {
					called = append(called, selector.Sel.Name)
				}
				return true
			})
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if ident, ok := call.Fun.(*ast.Ident); ok {
						called = append(called, ident.Name)
					}
				}
				return true
			})
			calls[fn.Name.Name] = called
		}
	}
	return calls
}

// bodyDecodingMethods returns the *API methods that decode a JSON body
// themselves or through other *API methods.
func bodyDecodingMethods(t *testing.T) map[string]bool {
	t.Helper()
	calls := apiMethodCalls(t)
	decodes := map[string]bool{}
	for _, name := range jsonDecoders {
		decodes[name] = true
	}
	for changed := true; changed; {
		changed = false
		for method, called := range calls {
			if decodes[method] {
				continue
			}
			for _, name := range called {
				if decodes[name] {
					decodes[method], changed = true, true
					break
				}
			}
		}
	}
	return decodes
}

// registeredHandlers maps each pattern routes() registers to the *API
// method that serves it.
func registeredHandlers(t *testing.T) map[string]string {
	t.Helper()
	handlers := map[string]string{}
	for _, decl := range parseGoFile(t, "api.go").Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "routes" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			literal, ok := call.Args[0].(*ast.BasicLit)
			if !ok || !strings.Contains(literal.Value, " /") {
				return true
			}
			handler, ok := call.Args[1].(*ast.SelectorExpr)
			if !ok {
				return true
			}
			handlers[stringLiteral(t, literal)] = handler.Sel.Name
			return true
		})
	}
	return handlers
}

// requestSchema is the application/json request schema of one operation.
func requestSchema(t *testing.T, document map[string]any, operation string) (map[string]any, bool) {
	op, ok := documentedOperations(t, document)[operation]
	if !ok {
		return nil, false
	}
	body, _ := op["requestBody"].(map[string]any)
	content, _ := body["content"].(map[string]any)
	media, _ := content["application/json"].(map[string]any)
	schema, ok := media["schema"].(map[string]any)
	return schema, ok
}

func TestOpenAPIRequestBodiesHaveSchemas(t *testing.T) {
	document := loadOpenAPIDocument(t)
	decodes := bodyDecodingMethods(t)
	var missing []string
	used := map[string]bool{}
	for pattern, handler := range registeredHandlers(t) {
		if !decodes[handler] {
			continue
		}
		if _, ok := bodylessDecodes[pattern]; ok {
			used[pattern] = true
			continue
		}
		if _, ok := requestSchema(t, document, pattern); !ok {
			missing = append(missing, pattern+" ("+handler+")")
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("%d operations decode a JSON body without a documented request schema:\n%s", len(missing), strings.Join(missing, "\n"))
	}
	for pattern := range bodylessDecodes {
		if !used[pattern] {
			t.Errorf("bodylessDecodes lists %s, which no longer reaches a decoder", pattern)
		}
	}
}

// jsonFieldNames are the JSON names a decoder accepts for typ: exported
// fields by tag, embedded structs without a tag flattened.
func jsonFieldNames(typ reflect.Type) []string {
	var names []string
	for i := range typ.NumField() {
		field := typ.Field(i)
		tag, hasTag := field.Tag.Lookup("json")
		if field.Anonymous && !hasTag && field.Type.Kind() == reflect.Struct {
			names = append(names, jsonFieldNames(field.Type)...)
			continue
		}
		if !field.IsExported() || tag == "-" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		if name == "" {
			name = field.Name
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func TestOpenAPIRequestShapesMatchHandlers(t *testing.T) {
	document := loadOpenAPIDocument(t)
	// ignored are fields of a struct shared by several routes that a route
	// accepts but does not use; they stay undocumented for that route.
	ignored := map[string][]string{
		"POST /v1/proposals/{id}/promote": {"reason", "status", "until"},
	}
	cases := []struct {
		operation string
		body      reflect.Type
	}{
		{"PATCH /v1/users/{id}", reflect.TypeFor[updateUserRequest]()},
		{"POST /v1/users/{id}/disable", reflect.TypeFor[userStateRequest]()},
		{"POST /v1/users/{id}/enable", reflect.TypeFor[userStateRequest]()},
		{"PATCH /v1/projects/{id}", reflect.TypeFor[updateProjectRequest]()},
		{"PUT /v1/projects/{id}/state", reflect.TypeFor[putStateRequest]()},
		{"PATCH /v1/notes/{id}", reflect.TypeFor[noteRequest]()},
		{"PATCH /v1/decisions/{id}", reflect.TypeFor[decisionRequest]()},
		{"PATCH /v1/attempts/{id}", reflect.TypeFor[attemptRequest]()},
		{"POST /v1/projects/{id}/handoffs", reflect.TypeFor[handoffRequest]()},
		{"POST /v1/records/{kind}/{id}/review", reflect.TypeFor[reviewRecordRequest]()},
		{"POST /v1/projects/{project}/records/{kind}/{id}/review", reflect.TypeFor[reviewRecordRequest]()},
		{"PUT /v1/projects/{id}/members/{user}", reflect.TypeFor[putProjectMemberRequest]()},
		{"PUT /v1/projects/{id}/access", reflect.TypeFor[putProjectAccessRequest]()},
		// Security-relevant bodies: credentials, accounts, sharing, settings.
		{"POST /v1/auth/login", reflect.TypeFor[loginRequest]()},
		{"POST /v1/auth/password", reflect.TypeFor[changePasswordRequest]()},
		{"POST /v1/tokens", reflect.TypeFor[createTokenRequest]()},
		{"POST /v1/users", reflect.TypeFor[createUserRequest]()},
		{"POST /v1/auth/device/approve", reflect.TypeFor[deviceApproveRequest]()},
		{"POST /v1/records/{kind}/{id}/share", reflect.TypeFor[shareRecordRequest]()},
		{"POST /v1/takeaways/{id}/share", reflect.TypeFor[takeawayShareRequest]()},
		{"POST /v1/sessions/{id}/share", reflect.TypeFor[shareSessionRequest]()},
		{"PUT /v1/settings/{key}", reflect.TypeFor[putSettingRequest]()},
		{"POST /v1/proposals/{id}/promote", reflect.TypeFor[proposalWriteRequest]()},
		{"POST /v1/proposals/{id}/promotion", reflect.TypeFor[proposalPromotionRequest]()},
	}
	for _, tc := range cases {
		schema, ok := requestSchema(t, document, tc.operation)
		if !ok {
			t.Errorf("%s: no application/json request schema", tc.operation)
			continue
		}
		got := schemaPropertyNames(resolveSchema(t, document, schema))
		fields := jsonFieldNames(tc.body)
		skip := ignored[tc.operation]
		for _, name := range skip {
			if !slices.Contains(fields, name) {
				t.Errorf("%s: ignored field %s is not a field of the body", tc.operation, name)
			}
		}
		want := slices.DeleteFunc(fields, func(name string) bool { return slices.Contains(skip, name) })
		if !slices.Equal(got, want) {
			t.Errorf("%s: documented properties %v, handler fields %v", tc.operation, got, want)
		}
	}
}

// requestParams are the names of fn's *http.Request parameters.
func requestParams(fn *ast.FuncType) map[string]bool {
	names := map[string]bool{}
	for _, field := range fn.Params.List {
		star, ok := field.Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		selector, ok := star.X.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "Request" {
			continue
		}
		if pkg, ok := selector.X.(*ast.Ident); !ok || pkg.Name != "http" {
			continue
		}
		for _, name := range field.Names {
			names[name.Name] = true
		}
	}
	return names
}

// TestRequestBodiesAreReadOnlyByTheSharedHelpers fails on a request-body
// read (r.Body, a form parse) outside bodyReaders.
func TestRequestBodiesAreReadOnlyByTheSharedHelpers(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	var stray []string
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		for _, decl := range parseGoFile(t, path).Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			params := requestParams(fn.Type)
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if lit, ok := node.(*ast.FuncLit); ok {
					for name := range requestParams(lit.Type) {
						params[name] = true
					}
				}
				selector, ok := node.(*ast.SelectorExpr)
				if !ok || !requestBodyAccess[selector.Sel.Name] {
					return true
				}
				ident, ok := selector.X.(*ast.Ident)
				if !ok || !params[ident.Name] {
					return true
				}
				if _, allowed := bodyReaders[fn.Name.Name]; allowed {
					used[fn.Name.Name] = true
					return true
				}
				stray = append(stray, path+": "+fn.Name.Name+" reads "+ident.Name+"."+selector.Sel.Name)
				return true
			})
		}
	}
	sort.Strings(stray)
	if len(stray) > 0 {
		t.Errorf("request bodies read outside the shared helpers (use decodeJSON, or list the reader in bodyReaders):\n%s", strings.Join(stray, "\n"))
	}
	for name := range bodyReaders {
		if !used[name] {
			t.Errorf("bodyReaders lists %s, which no longer reads a request body", name)
		}
	}
}
