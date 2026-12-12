package httpapi

import (
	"go/ast"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// reasonSinks are the functions that read the access-reason headers: a route
// whose handler reaches one of them honours X-Access-Reason and
// X-Access-Reason-Encoded, so its OpenAPI operation must declare both.
var reasonSinks = []string{"accessReason", "requireAccessReason", "allowPrivateReads", "notePrivateReads"}

// packageCalls maps every function and method of the package (by name) to
// the names it calls. Names, not types: a name shared by two receivers merges
// their calls, which can only over-report.
func packageCalls(t *testing.T) map[string][]string {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string][]string{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
		for _, decl := range parseGoFile(t, path).Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if name := calledName(call.Fun); name != "" {
						calls[fn.Name.Name] = append(calls[fn.Name.Name], name)
					}
				}
				return true
			})
		}
	}
	return calls
}

// calledName is the bare name of a call target: f, a.f, f[T].
func calledName(expr ast.Expr) string {
	switch fun := expr.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	case *ast.IndexExpr:
		return calledName(fun.X)
	case *ast.IndexListExpr:
		return calledName(fun.X)
	}
	return ""
}

// reaches reports whether name calls one of targets, directly or through
// other functions of the package.
func reaches(calls map[string][]string, name string, targets []string) bool {
	seen := map[string]bool{}
	stack := []string{name}
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[current] {
			continue
		}
		seen[current] = true
		for _, callee := range calls[current] {
			if slices.Contains(targets, callee) {
				return true
			}
			stack = append(stack, callee)
		}
	}
	return false
}

// routeHandlers maps each authed* route pattern of api.go to its handler name.
func routeHandlers(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, decl := range parseGoFile(t, "api.go").Decls {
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
			if name := calledName(call.Args[1]); name != "" {
				out[stringLiteral(t, call.Args[0])] = name
			}
			return true
		})
	}
	return out
}

func operationParameterRefs(operation map[string]any) []string {
	var refs []string
	parameters, _ := operation["parameters"].([]any)
	for _, parameter := range parameters {
		if object, ok := parameter.(map[string]any); ok {
			if ref, ok := object["$ref"].(string); ok {
				refs = append(refs, ref)
			}
		}
	}
	return refs
}

func TestOpenAPIDeclaresReasonHeadersWhereHandlersReadThem(t *testing.T) {
	// Arrange
	calls := packageCalls(t)
	operations := documentedOperations(t, loadOpenAPIDocument(t))
	findings := map[string][]string{}
	checked := 0
	// Act
	for pattern, handler := range routeHandlers(t) {
		if !reaches(calls, handler, reasonSinks) {
			continue
		}
		operation, ok := operations[pattern]
		if !ok {
			continue // TestOpenAPIMatchesTheRegisteredRoutes reports it
		}
		checked++
		refs := operationParameterRefs(operation)
		for _, want := range []string{"#/components/parameters/AccessReason", "#/components/parameters/AccessReasonEncoded"} {
			if !slices.Contains(refs, want) {
				findings["access-reason header missing"] = append(findings["access-reason header missing"], pattern+" lacks "+want)
			}
		}
	}
	// Assert
	if checked == 0 {
		t.Fatal("no route reaches the reason check: the call walk is broken")
	}
	reportDriftFindings(t, findings)
}
