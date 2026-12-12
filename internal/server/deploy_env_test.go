package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The stock deploy (program finding F2): deploy/docker-compose.yml passes
// every BRAIN_* variable the brain-server binary reads, and nothing else;
// deploy/.env.example lists every one of them (commented when optional) and
// nothing the server or Compose does not read. The variables are found in
// every package of the module that cmd/brain-server imports (go list -deps),
// so a new read anywhere on the server's import graph is caught.

const modulePath = "github.com/levapveeskela/lv24-brain/"

var brainVarName = regexp.MustCompile(`^BRAIN_[A-Z0-9_]+$`)

// composeOnlyVars are read by Compose itself (image, database password, host
// port binding), not by the server.
var composeOnlyVars = []string{"BRAIN_SERVER_IMAGE", "BRAIN_DB_PASSWORD", "BRAIN_BIND_ADDR", "BRAIN_PORT"}

// notDeployedVars are BRAIN_* names on the server's import graph that the
// deployed server does not read, with the reason.
var notDeployedVars = map[string]string{
	"BRAIN_IMAP_STATE":        "IMAP cursor file of the CLI's legacy snapshot (connectorbuild.Build via bootstrap); server runs keep cursors in the database",
	"BRAIN_RANKING_PATHS":     "local engine search ranking switch (internal/app); server search does not use it",
	"BRAIN_TOKEN":             "client credential; internal/adapters/mcpsource only strips it from child environments",
	"BRAIN_SECRET_":           "prefix of the secret variables (BRAIN_SECRET_<KEY>), added to Compose by the operator per connector",
	"BRAIN_TEST_DATABASE_URL": "test database of the integration tests",
}

// nonLiteralEnvReads are the os.Getenv / os.LookupEnv calls with a
// non-literal name allowed on the server's import graph ("package.function"),
// each reading names that appear as literals elsewhere.
var nonLiteralEnvReads = map[string]string{
	"internal/adapters/postgres.OpenFromEnv": "DatabaseURLEnv (BRAIN_DATABASE_URL)",
	"internal/connectorbuild.envList":        "BRAIN_GITHUB_REPOS, BRAIN_GITLAB_PROJECTS, BRAIN_IMAP_FOLDERS",
	"internal/app.rankingPathsEnabled":       "RankingPathsEnv (BRAIN_RANKING_PATHS)",
	"internal/server.serverEnvList":          "BRAIN_GITHUB_REPOS, BRAIN_GITLAB_PROJECTS, BRAIN_IMAP_FOLDERS",
}

// serverPackages lists the module packages cmd/brain-server is built from as
// import path (module-relative) and directory.
func serverPackages(t *testing.T) map[string]string {
	t.Helper()
	cmd := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}|{{.Dir}}{{end}}", "./cmd/brain-server")
	cmd.Dir = filepath.Join("..", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps ./cmd/brain-server: %v", err)
	}
	packages := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		path, dir, ok := strings.Cut(strings.TrimSpace(line), "|")
		if ok && strings.HasPrefix(path, modulePath) {
			packages[strings.TrimPrefix(path, modulePath)] = dir
		}
	}
	if _, ok := packages["internal/server"]; !ok {
		t.Fatalf("go list found no internal/server among %d packages", len(packages))
	}
	return packages
}

// serverReadVars returns every BRAIN_* string literal of the server's
// non-test sources, and fails on an os.Getenv / os.LookupEnv whose name is
// not a literal unless nonLiteralEnvReads allows it.
func serverReadVars(t *testing.T) []string {
	t.Helper()
	var out []string
	for pkg, dir := range serverPackages(t) {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, name, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			for _, decl := range file.Decls {
				function := ""
				if fn, ok := decl.(*ast.FuncDecl); ok {
					function = fn.Name.Name
				}
				ast.Inspect(decl, func(node ast.Node) bool {
					switch node := node.(type) {
					case *ast.BasicLit:
						if value, err := strconv.Unquote(node.Value); err == nil && node.Kind == token.STRING && brainVarName.MatchString(value) && !slices.Contains(out, value) {
							out = append(out, value)
						}
					case *ast.CallExpr:
						if envCall(node) && len(node.Args) > 0 {
							if _, literal := node.Args[0].(*ast.BasicLit); !literal && nonLiteralEnvReads[pkg+"."+function] == "" {
								t.Errorf("%s: %s.%s reads an environment variable by a non-literal name; use a literal or allow it in nonLiteralEnvReads",
									fset.Position(node.Pos()), pkg, function)
							}
						}
					}
					return true
				})
			}
		}
	}
	slices.Sort(out)
	return out
}

// envCall reports a call of os.Getenv or os.LookupEnv.
func envCall(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	ident, ok := selector.X.(*ast.Ident)
	return ok && ident.Name == "os" && (selector.Sel.Name == "Getenv" || selector.Sel.Name == "LookupEnv")
}

// composeServerVars returns the environment keys of the brain-server service
// and the variables the file requires (${NAME:?...}).
func composeServerVars(t *testing.T) (keys, required []string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "deploy", "docker-compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	start := strings.Index(text, "\n  brain-server:\n")
	if start < 0 {
		t.Fatal("docker-compose.yml has no brain-server service")
	}
	service := text[start:]
	envStart := strings.Index(service, "\n    environment:\n")
	if envStart < 0 {
		t.Fatal("brain-server has no environment block")
	}
	for _, line := range strings.Split(service[envStart+len("\n    environment:\n"):], "\n") {
		if !strings.HasPrefix(line, "      ") {
			break
		}
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue // a comment inside the environment block
		}
		key, _, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok {
			keys = append(keys, key)
		}
	}
	for _, match := range regexp.MustCompile(`\$\{(BRAIN_[A-Z0-9_]+):\?`).FindAllStringSubmatch(text, -1) {
		required = append(required, match[1])
	}
	return keys, required
}

// envExampleVars returns the variables of .env.example: set lines and
// commented "# BRAIN_X=" lines.
func envExampleVars(t *testing.T) (set, commented []string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "deploy", ".env.example"))
	if err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(`^(#\s*)?(BRAIN_[A-Z0-9_]+)=`)
	for _, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		match := line.FindStringSubmatch(strings.TrimSpace(raw))
		switch {
		case match == nil:
		case match[1] == "":
			set = append(set, match[2])
		default:
			commented = append(commented, match[2])
		}
	}
	return set, commented
}

func TestDeployComposeAndEnvExampleMatchTheServer(t *testing.T) {
	// Arrange
	read := serverReadVars(t)
	keys, required := composeServerVars(t)
	set, commented := envExampleVars(t)
	example := append(slices.Clone(set), commented...)
	// Assert: Compose passes exactly what the server reads.
	for _, name := range read {
		if notDeployedVars[name] != "" {
			if slices.Contains(keys, name) {
				t.Errorf("%s is marked not deployed (%s) but docker-compose.yml passes it", name, notDeployedVars[name])
			}
			continue
		}
		if !slices.Contains(keys, name) {
			t.Errorf("the server reads %s but docker-compose.yml does not pass it", name)
		}
		if name != "BRAIN_ADDR" && !slices.Contains(example, name) {
			t.Errorf("the server reads %s but .env.example does not list it", name)
		}
	}
	for _, key := range keys {
		if !slices.Contains(read, key) {
			t.Errorf("docker-compose.yml passes %s, which the server does not read", key)
		}
	}
	// Every name in the example is read by the server or by Compose, and
	// every variable Compose requires is set (uncommented) in the example.
	for _, name := range example {
		if !slices.Contains(read, name) && !slices.Contains(composeOnlyVars, name) {
			t.Errorf(".env.example lists %s, which neither the server nor Compose reads", name)
		}
	}
	for _, name := range required {
		if !slices.Contains(set, name) {
			t.Errorf("docker-compose.yml requires %s but .env.example does not set it", name)
		}
	}
	for name := range notDeployedVars {
		if !slices.Contains(read, name) {
			t.Errorf("notDeployedVars lists %s, which the server's packages no longer contain", name)
		}
	}
	if len(keys) == 0 || len(required) == 0 || len(read) < len(keys) {
		t.Fatalf("parsed nothing: keys %v, required %v", keys, required)
	}
}

// Compose passes every optional variable as "" when deploy/.env leaves it
// out; the server must treat an empty value as unset.
func TestEmptyComposeVariablesKeepTheDefaults(t *testing.T) {
	// Arrange
	keys, _ := composeServerVars(t)
	env := map[string]string{}
	for _, key := range keys {
		env[key] = ""
	}
	env["BRAIN_JWT_SECRET"] = strings.Repeat("k", 32)
	env["BRAIN_ADDR"] = "127.0.0.1:0"
	// Act
	cfg, err := LoadConfig(nil, func(name string) string { return env[name] })
	// Assert
	if err != nil {
		t.Fatalf("LoadConfig with empty optional variables: %v", err)
	}
	defaults := DefaultConfig()
	if cfg.Issuer != defaults.Issuer || cfg.Audience != defaults.Audience || cfg.MaxBodyBytes != defaults.MaxBodyBytes ||
		cfg.SSEHeartbeat != defaults.SSEHeartbeat || cfg.ShutdownTimeout != defaults.ShutdownTimeout || cfg.ConnectorTimeout != defaults.ConnectorTimeout {
		t.Fatalf("empty variables changed defaults: issuer %q audience %q body %d heartbeat %s shutdown %s connector %s",
			cfg.Issuer, cfg.Audience, cfg.MaxBodyBytes, cfg.SSEHeartbeat, cfg.ShutdownTimeout, cfg.ConnectorTimeout)
	}
}
