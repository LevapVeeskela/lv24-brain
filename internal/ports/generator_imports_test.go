package ports

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The generator port is reached only from the background reflection worker
// (spec S2 §6, acceptance 8). These tests scan every Go file of the module so
// that no write use case, MCP tool, local API route or daemon path can
// reference the port, the llm adapters or the worker package, and so that no
// other file of package ports re-exports the port under another name.
//
// Known limit: files of package main in cmd/brain share one package with the
// allowed wiring file cmd/brain/reflectworker.go, so they can call its
// helpers without an import. The scan sees imports and qualified names only
// and cannot see such a call; review cmd/brain changes for it.

// generatorSymbols are the port names guarded by the scan.
var generatorSymbols = map[string]bool{"TextGenerator": true, "TextRequest": true, "TextResponse": true}

// minPortsImporters is the canary: fewer files importing the ports package
// means the module path or the walk is wrong and the scan proved nothing.
const minPortsImporters = 20

const (
	portsDir         = "internal/ports"
	llmDir           = "internal/adapters/llm"
	reflectWorkerDir = "internal/reflectworker"
	generatorFile    = "internal/ports/generator.go"
)

// wiringFiles are the command files allowed to build the worker.
var wiringFiles = map[string]bool{"cmd/brain/reflectworker.go": true, "cmd/brain/reflectworker_test.go": true}

// scanResult is what one module scan found.
type scanResult struct {
	violations        []string
	files             int
	portsImporters    int
	declaresGenerator bool
}

// fileFacts is what the scan learned from one file.
type fileFacts struct {
	violations        []string
	importsPorts      bool
	declaresGenerator bool
}

func TestOnlyReflectionWorkerReachesTextGenerator(t *testing.T) {
	root, modulePath := moduleRoot(t)
	result, err := scanModule(root, modulePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, violation := range result.violations {
		t.Errorf("%s", violation)
	}
	if err := checkCanary(result, minPortsImporters); err != nil {
		t.Fatalf("module %s: %v", modulePath, err)
	}
	t.Logf("scanned %d files, %d import the ports package", result.files, result.portsImporters)
}

func TestGeneratorScanCatchesViolations(t *testing.T) {
	const module = "example.test/brain"
	cases := []struct {
		name, path, src string
		want            int
	}{
		{"aliased port in app", "internal/app/reflect.go", `package app
import p "example.test/brain/internal/ports"
type uses struct{ g p.TextGenerator; r p.TextRequest }
func f() p.TextResponse { return p.TextResponse{} }`, 4},
		{"default name in mcp", "internal/mcpserver/x.go", `package mcpserver
import "example.test/brain/internal/ports"
var _ ports.TextGenerator`, 1},
		{"dot import in localapi", "internal/adapters/localapi/x.go", `package localapi
import . "example.test/brain/internal/ports"
var _ TextRequest`, 1},
		{"llm import in daemon", "internal/daemon/x.go", `package daemon
import _ "example.test/brain/internal/adapters/llm"`, 1},
		{"other port names are fine", "internal/app/ok.go", `package app
import "example.test/brain/internal/ports"
var _ ports.SecretStore`, 0},
		{"worker package allowed", "internal/reflectworker/worker.go", `package reflectworker
import (
	"example.test/brain/internal/adapters/llm"
	"example.test/brain/internal/ports"
)
var _ ports.TextGenerator
var _ = llm.New`, 0},
		{"worker command allowed", "cmd/brain/reflectworker.go", `package main
import (
	"example.test/brain/internal/adapters/llm"
	"example.test/brain/internal/reflectworker"
)
var _ = llm.New
var _ = reflectworker.Run`, 0},
		{"other command file", "cmd/brain/main.go", `package main
import "example.test/brain/internal/adapters/llm"
var _ = llm.New`, 1},
		// a: the worker package is wiring only.
		{"worker import in app", "internal/app/run.go", `package app
import "example.test/brain/internal/reflectworker"
var _ = reflectworker.Run`, 1},
		{"worker import in another command", "cmd/brain-server/main.go", `package main
import w "example.test/brain/internal/reflectworker"
var _ = w.Run`, 1},
		{"worker subpackage imports worker", "internal/reflectworker/stub/stub.go", `package stub
import "example.test/brain/internal/reflectworker"
var _ = reflectworker.Run`, 0},
		// b: package ports itself.
		{"type alias in ports", "internal/ports/alias.go", `package ports
type Generator = TextGenerator`, 1},
		{"named type in ports", "internal/ports/named.go", `package ports
type Request TextRequest`, 1},
		{"embedded field in ports", "internal/ports/embed.go", `package ports
type Wide interface{ TextGenerator; Close() error }`, 1},
		{"signature in ports", "internal/ports/sig.go", `package ports
type Factory func(r TextRequest) (TextResponse, error)`, 2},
		{"external test in ports", "internal/ports/other_test.go", `package ports_test
import "example.test/brain/internal/ports"
var _ ports.TextGenerator`, 1},
		{"ports imports llm", generatorFile, `package ports
import _ "example.test/brain/internal/adapters/llm"
type TextGenerator interface{}`, 1},
		{"generator tests allowed", "internal/ports/generator_extra_test.go", `package ports
var _ TextGenerator`, 0},
		// c: outside internal and cmd.
		{"tool outside internal", "tools/gen/main.go", `package main
import "example.test/brain/internal/ports"
var _ ports.TextResponse`, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			facts, err := scanFile(tc.path, []byte(tc.src), module)
			if err != nil {
				t.Fatal(err)
			}
			if len(facts.violations) != tc.want {
				t.Fatalf("violations = %q, want %d", facts.violations, tc.want)
			}
			for _, violation := range facts.violations {
				if !strings.HasPrefix(violation, tc.path+":") {
					t.Errorf("violation %q does not name the file", violation)
				}
			}
		})
	}
}

func TestGeneratorScanWalksWholeModule(t *testing.T) {
	root := t.TempDir()
	bad := "package x\nimport \"example.test/brain/internal/ports\"\nvar _ ports.TextGenerator\n"
	files := map[string]string{
		"go.mod":                        "module example.test/brain // the module\n\ngo 1.22\n",
		generatorFile:                   "package ports\ntype TextGenerator interface{}\n",
		"internal/app/ok.go":            "package app\nimport \"example.test/brain/internal/ports\"\nvar _ ports.SecretStore\n",
		"tools/bad.go":                  bad,
		"bad_root.go":                   bad,
		"node_modules/pkg/skip.go":      bad,
		".hidden/skip.go":               bad,
		"internal/app/testdata/skip.go": bad,
		"vendor/x/skip.go":              bad,
	}
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gomod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	modulePath, err := modulePathOf(gomod)
	if err != nil || modulePath != "example.test/brain" {
		t.Fatalf("module path = %q, %v", modulePath, err)
	}

	result, err := scanModule(root, modulePath)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"bad_root.go: references ports.TextGenerator", "tools/bad.go: references ports.TextGenerator"}
	if strings.Join(result.violations, "|") != strings.Join(want, "|") {
		t.Fatalf("violations = %q, want %q", result.violations, want)
	}
	if !result.declaresGenerator || result.portsImporters != 3 {
		t.Fatalf("facts = %+v", result)
	}
}

func TestGeneratorScanCanary(t *testing.T) {
	ok := scanResult{portsImporters: 5, declaresGenerator: true}
	if err := checkCanary(ok, 5); err != nil {
		t.Fatalf("healthy scan refused: %v", err)
	}
	for name, result := range map[string]scanResult{
		"wrong module path":       {portsImporters: 0, declaresGenerator: true},
		"port declaration unseen": {portsImporters: 5},
	} {
		if checkCanary(result, 5) == nil {
			t.Errorf("%s: canary passed", name)
		}
	}
	// A wrong module path finds no importer at all.
	facts, err := scanFile("internal/app/ok.go", []byte("package app\nimport \"example.test/brain/internal/ports\"\n"), "example.test/other")
	if err != nil || facts.importsPorts {
		t.Fatalf("wrong module path still matched: %+v, %v", facts, err)
	}
}

func TestModulePathParsing(t *testing.T) {
	cases := map[string]string{
		"module example.test/brain\n":                   "example.test/brain",
		"// header\nmodule example.test/brain // c\n":   "example.test/brain",
		"module \"example.test/brain\"\n":               "example.test/brain",
		"  module\texample.test/brain   \ngo 1.22\n":    "example.test/brain",
		"module example.test/brain//no space comment\n": "example.test/brain",
	}
	for gomod, want := range cases {
		got, err := modulePathOf([]byte(gomod))
		if err != nil || got != want {
			t.Errorf("modulePathOf(%q) = %q, %v; want %q", gomod, got, err, want)
		}
	}
	for _, gomod := range []string{"", "go 1.22\n", "module\n", "module // only a comment\n"} {
		if got, err := modulePathOf([]byte(gomod)); err == nil {
			t.Errorf("modulePathOf(%q) = %q, want an error", gomod, got)
		}
	}
}

// scanModule walks every Go file under root, skipping vendor, testdata,
// node_modules and hidden folders.
func scanModule(root, modulePath string) (scanResult, error) {
	var result scanResult
	err := filepath.WalkDir(root, func(full string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if full != root && skipDir(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(full, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, full)
		if err != nil {
			return err
		}
		src, err := os.ReadFile(full)
		if err != nil {
			return err
		}
		facts, err := scanFile(filepath.ToSlash(rel), src, modulePath)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		result.add(facts)
		return nil
	})
	return result, err
}

func (r *scanResult) add(facts fileFacts) {
	r.files++
	r.violations = append(r.violations, facts.violations...)
	if facts.importsPorts {
		r.portsImporters++
	}
	r.declaresGenerator = r.declaresGenerator || facts.declaresGenerator
}

// checkCanary fails a scan that cannot have seen the real source tree.
func checkCanary(result scanResult, minImporters int) error {
	if result.portsImporters < minImporters {
		return fmt.Errorf("only %d files import the ports package (want at least %d): wrong module path or walk", result.portsImporters, minImporters)
	}
	if !result.declaresGenerator {
		return errors.New(generatorFile + " was not seen declaring TextGenerator")
	}
	return nil
}

func skipDir(name string) bool {
	return name == "vendor" || name == "testdata" || name == "node_modules" || strings.HasPrefix(name, ".")
}

// scanFile reports the guarded references of one source file.
func scanFile(rel string, src []byte, modulePath string) (fileFacts, error) {
	file, err := parser.ParseFile(token.NewFileSet(), rel, src, parser.SkipObjectResolution)
	if err != nil {
		return fileFacts{}, err
	}
	facts := fileFacts{declaresGenerator: rel == generatorFile && declaresTextGenerator(file)}
	portsName, err := facts.checkImports(rel, file, modulePath)
	if err != nil {
		return fileFacts{}, err
	}
	switch {
	case under(rel, portsDir):
		if !isGeneratorPortsFile(rel) {
			facts.checkBareNames(rel, file)
		}
	case portsName != "" && portsName != "_" && !mayUsePort(rel):
		facts.checkQualifiedNames(rel, file, portsName)
	}
	return facts, nil
}

// checkImports records forbidden imports and returns the local name of the
// ports package ("" when the file does not import it).
func (f *fileFacts) checkImports(rel string, file *ast.File, modulePath string) (string, error) {
	portsName := ""
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return "", err
		}
		switch importPath {
		case modulePath + "/" + llmDir:
			if !mayImportLLM(rel) {
				f.violations = append(f.violations, rel+": imports "+llmDir)
			}
		case modulePath + "/" + reflectWorkerDir:
			if !isWiring(rel) {
				f.violations = append(f.violations, rel+": imports "+reflectWorkerDir)
			}
		case modulePath + "/" + portsDir:
			f.importsPorts = true
			portsName = path.Base(portsDir)
			if spec.Name != nil {
				portsName = spec.Name.Name
			}
		}
	}
	return portsName, nil
}

// checkBareNames fails any mention of a guarded name in a ports file other
// than generator.go and its tests: a declaration, alias, field, embedding,
// signature or selector.
func (f *fileFacts) checkBareNames(rel string, file *ast.File) {
	ast.Inspect(file, func(node ast.Node) bool {
		if ident, ok := node.(*ast.Ident); ok && generatorSymbols[ident.Name] {
			f.violations = append(f.violations, rel+": mentions ports."+ident.Name)
		}
		return true
	})
}

// checkQualifiedNames fails alias.Symbol, or a bare Symbol under a dot
// import.
func (f *fileFacts) checkQualifiedNames(rel string, file *ast.File, portsName string) {
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.SelectorExpr:
			if ident, ok := n.X.(*ast.Ident); ok && ident.Name == portsName && generatorSymbols[n.Sel.Name] {
				f.violations = append(f.violations, rel+": references ports."+n.Sel.Name)
			}
		case *ast.Ident:
			if portsName == "." && generatorSymbols[n.Name] {
				f.violations = append(f.violations, rel+": references ports."+n.Name)
			}
		}
		return true
	})
}

func declaresTextGenerator(file *ast.File) bool {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			if typeSpec, ok := spec.(*ast.TypeSpec); ok && typeSpec.Name.Name == "TextGenerator" {
				return true
			}
		}
	}
	return false
}

func under(rel, dir string) bool { return strings.HasPrefix(rel, dir+"/") }

func isWiring(rel string) bool { return under(rel, reflectWorkerDir) || wiringFiles[rel] }

func mayImportLLM(rel string) bool { return isWiring(rel) || under(rel, llmDir) }

func mayUsePort(rel string) bool { return isWiring(rel) || under(rel, llmDir) }

// isGeneratorPortsFile reports generator.go and its tests (generator*_test.go).
func isGeneratorPortsFile(rel string) bool {
	if rel == generatorFile {
		return true
	}
	dir, base := path.Split(rel)
	return dir == portsDir+"/" && strings.HasPrefix(base, "generator") && strings.HasSuffix(base, "_test.go")
}

// moduleRoot walks up from the test's directory to go.mod and returns the
// directory and the module path.
func moduleRoot(t *testing.T) (string, string) {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil {
			modulePath, err := modulePathOf(data)
			if err != nil {
				t.Fatal(err)
			}
			return dir, modulePath
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the test directory")
		}
		dir = parent
	}
}

// modulePathOf reads the module directive, ignoring a trailing comment and
// quotes.
func modulePathOf(gomod []byte) (string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(gomod))
	for scanner.Scan() {
		line := scanner.Text()
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "module" {
			continue
		}
		if len(fields) != 2 {
			return "", errors.New("go.mod module line has no single path")
		}
		modulePath, err := strconv.Unquote(fields[1])
		if err != nil {
			modulePath = fields[1]
		}
		return modulePath, nil
	}
	return "", errors.New("go.mod has no module line")
}
