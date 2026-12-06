package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// graphCLIFixture is a local instance with a decision and a note that links
// to it and carries a tag.
type graphCLIFixture struct {
	cfg, decision, note string
}

func newGraphCLIFixture(t *testing.T) graphCLIFixture {
	t.Helper()
	t.Setenv("BRAIN_CONFIG", "")
	dataDir := filepath.Join(t.TempDir(), "brain")
	cfg := filepath.Join(dataDir, "brain.yaml")
	recordCLIOK(t, "init", "--mode", "local", "--data-dir", dataDir)
	decision := strings.Fields(recordCLIOK(t, "decision", "--create", "--config", cfg, "--project", "demo",
		"--title", "Use fsstore", "--status", "accepted"))[1]
	note := strings.Fields(recordCLIOK(t, "note", "--config", cfg, "--project", "demo", "--title", `Why "]; click n1`,
		"--body", "per [["+decision+"]]", "--tags", "arch"))[1]
	return graphCLIFixture{cfg: cfg, decision: decision, note: note}
}

func TestGraphExportJSONIsTheOnlyStdout(t *testing.T) {
	// Arrange
	fx := newGraphCLIFixture(t)
	// Act
	code, stdout, stderr := recordCLI(t, "graph", "export", "--format", "json", "--project", "demo", "--config", fx.cfg)
	// Assert
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
	var graph domain.KnowledgeGraph
	decoder := json.NewDecoder(strings.NewReader(stdout))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&graph); err != nil {
		t.Fatalf("stdout is not one graph document: %v\n%s", err, stdout)
	}
	if _, err := decoder.Token(); err != io.EOF {
		t.Fatalf("stdout carries more than the document: %q", stdout)
	}
	ids := map[string]bool{}
	for _, node := range graph.Nodes {
		ids[node.ID] = true
	}
	if !ids["project:demo"] || !ids[fx.decision] || !ids[fx.note] || !ids["tag:arch"] || graph.Stats.Nodes != 4 {
		t.Fatalf("nodes %v", graph.Nodes)
	}
	again := recordCLIOK(t, "graph", "export", "--format", "json", "--project", "demo", "--config", fx.cfg)
	if again != stdout {
		t.Fatal("two exports of the same data differ")
	}
}

func TestGraphExportFormatsMatrix(t *testing.T) {
	// Arrange
	fx := newGraphCLIFixture(t)
	checks := map[string]func(string) bool{
		"graphml": func(out string) bool {
			return xml.Unmarshal([]byte(out), new(struct{})) == nil && strings.Contains(out, "<graphml")
		},
		"dot": func(out string) bool {
			return strings.HasPrefix(out, "digraph knowledge {\n") && strings.HasSuffix(out, "}\n")
		},
		"mermaid": func(out string) bool {
			// The hostile title survives only as quoted label text.
			for _, line := range strings.Split(strings.TrimSpace(out), "\n")[1:] {
				if strings.HasPrefix(strings.TrimSpace(line), "click") || strings.Count(line, `"`) > 2 {
					return false
				}
			}
			return strings.HasPrefix(out, "graph LR\n") && strings.Contains(out, `["Why click n1"]`)
		},
	}
	for format, check := range checks {
		t.Run(format, func(t *testing.T) {
			// Act
			out := recordCLIOK(t, "graph", "export", "--format", format, "--config", fx.cfg)
			// Assert
			if !check(out) {
				t.Fatalf("%s output:\n%s", format, out)
			}
		})
	}
}

func TestGraphExportOutWritesTheFileAndASummary(t *testing.T) {
	// Arrange
	fx := newGraphCLIFixture(t)
	out := filepath.Join(t.TempDir(), "graph.json")
	// Act
	stdout := recordCLIOK(t, "graph", "export", "--format", "json", "--out", out, "--max-nodes", "2", "--config", fx.cfg)
	// Assert
	if stdout != "wrote "+out+": nodes=2 edges=1 truncated=true\n" {
		t.Fatalf("summary %q", stdout)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var graph domain.KnowledgeGraph
	if err := json.Unmarshal(raw, &graph); err != nil || !graph.Truncated || graph.Stats.Nodes != 2 {
		t.Fatalf("file %s: %v", raw, err)
	}
	entries, _ := os.ReadDir(filepath.Dir(out))
	if len(entries) != 1 {
		t.Fatalf("temporary files left: %v", entries)
	}
}

func TestGraphExportUsageErrors(t *testing.T) {
	// Arrange
	fx := newGraphCLIFixture(t)
	cases := map[string][]string{
		"missing format":   {"graph", "export"},
		"unknown format":   {"graph", "export", "--format", "svg"},
		"unknown kind":     {"graph", "export", "--format", "json", "--kinds", "memo"},
		"bad since":        {"graph", "export", "--format", "json", "--since", "soon"},
		"negative cap":     {"graph", "export", "--format", "json", "--max-nodes", "-1"},
		"positional":       {"graph", "export", "--format", "json", "extra"},
		"unknown action":   {"graph", "draw"},
		"no action at all": {"graph"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			code, stdout, _ := recordCLI(t, append(args, "--config", fx.cfg)...)
			// Assert
			if code != 2 || stdout != "" {
				t.Fatalf("exit %d stdout %q", code, stdout)
			}
		})
	}
	code, _, stderr := recordCLI(t, "graph", "export", "--format", "json", "--project", "nope", "--config", fx.cfg)
	if code != 1 || !strings.Contains(stderr, "brain graph export:") {
		t.Fatalf("unknown project: exit %d stderr %q", code, stderr)
	}
}

func TestGraphExportRefusesASymlinkTarget(t *testing.T) {
	// Arrange
	fx := newGraphCLIFixture(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "real.json")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// Act
	code, _, stderr := recordCLI(t, "graph", "export", "--format", "json", "--out", link, "--config", fx.cfg)
	// Assert
	raw, _ := os.ReadFile(target)
	if code != 1 || !strings.Contains(stderr, "symbolic link") || string(raw) != "keep" {
		t.Fatalf("exit %d stderr %q target %q", code, stderr, raw)
	}
}

func TestGraphExportWarnsAboutUnavailableKinds(t *testing.T) {
	// Arrange
	var stderr, quiet bytes.Buffer
	graph := domain.KnowledgeGraph{Stats: domain.GraphStats{UnavailableKinds: []string{"session", "takeaway"}}}
	// Act
	warnUnavailableGraphKinds(&stderr, graph)
	warnUnavailableGraphKinds(&quiet, domain.KnowledgeGraph{})
	// Assert
	if stderr.String() != "brain graph export: warning: session, takeaway not available in this mode; the graph has none of them\n" || quiet.Len() != 0 {
		t.Fatalf("warning %q, quiet %q", stderr.String(), quiet.String())
	}
}
