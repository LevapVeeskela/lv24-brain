package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/config"
)

// TestCLIAttributionFlags covers the additive --session/--harness pair on the
// four CLI write commands: both flags make the write agent-authored with the
// pair, exactly one is a usage error, and neither keeps today's human write.
func TestCLIAttributionFlags(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	root := t.TempDir()
	dataDir := filepath.Join(root, "brain")
	cfgPath := filepath.Join(dataDir, "brain.yaml")
	if code, _, stderr := runForTest(t, "init", "--mode", "local", "--data-dir", dataDir); code != 0 {
		t.Fatalf("init: %s", stderr)
	}
	for _, id := range []string{"both", "single", "neither", "blank", "padded", "quarantined"} {
		checkout := filepath.Join(root, id)
		if err := os.MkdirAll(checkout, 0o755); err != nil {
			t.Fatal(err)
		}
		if code, _, stderr := runForTest(t, "project", "set", id, "--add-path", checkout, "--config", cfgPath); code != 0 {
			t.Fatalf("project set %s: %s", id, stderr)
		}
	}
	dir := func(projectID, kind string) string {
		return filepath.Join(dataDir, "projects", projectID, kind)
	}

	// Both flags: every write command stores origin: agent, the pair and the
	// default trust (verified is omitted from the file, as for human writes).
	writes := []struct {
		command string
		flags   []string
		kind    string
	}{
		{"note", []string{"--title", "Agent note", "--body", "agent text"}, "notes"},
		{"decision", []string{"--title", "Agent decision", "--context", "agent text"}, "decisions"},
		{"attempt", []string{"--title", "Agent attempt", "--reason", "agent text"}, "attempts"},
		{"handoff", []string{"--summary", "Agent handoff", "--no-git"}, "handoffs"},
	}
	for _, write := range writes {
		args := append([]string{write.command, "--config", cfgPath, "--project", "both",
			"--session", "ses_cli", "--harness", "opencode"}, write.flags...)
		if code, _, stderr := runForTest(t, args...); code != 0 {
			t.Fatalf("%s with both flags: exit %d, stderr %q", write.command, code, stderr)
		}
		recordDir := dir("both", write.kind)
		if write.kind == "notes" {
			// Notes share one daily file, so provenance lives in the note
			// marker JSON rather than in the file frontmatter.
			assertProvenanceFile(t, recordDir, `"origin":"agent"`, `"session":"ses_cli"`, `"harness":"opencode"`)
			assertProvenanceFileAbsent(t, recordDir, `"reviewed"`, `"trust"`)
			continue
		}
		assertProvenanceFile(t, recordDir, "origin: agent", "\nsession: ses_cli", "\nharness: opencode")
		assertProvenanceFileAbsent(t, recordDir, "reviewed: false", "\ntrust:")
	}

	// The pair is trimmed before it is stored, so a harness that quotes the
	// values around spaces does not create a different session.
	if code, _, stderr := runForTest(t, "note", "--config", cfgPath, "--project", "padded",
		"--title", "Padded note", "--body", "agent text",
		"--session", " ses_cli ", "--harness", " opencode "); code != 0 {
		t.Fatalf("note with padded flags: exit %d, stderr %q", code, stderr)
	}
	assertProvenanceFile(t, dir("padded", "notes"), `"session":"ses_cli"`, `"harness":"opencode"`)

	// Exactly one flag (or a blank one) is a usage error and writes nothing.
	single := []struct {
		command string
		flags   []string
	}{
		{"note", []string{"--title", "One flag", "--body", "text", "--session", "ses_cli"}},
		{"note", []string{"--title", "One flag", "--body", "text", "--harness", "opencode"}},
		{"note", []string{"--title", "One flag", "--body", "text", "--session", " ", "--harness", "opencode"}},
		{"decision", []string{"--title", "One flag", "--context", "text", "--harness", "opencode"}},
		{"attempt", []string{"--title", "One flag", "--reason", "text", "--session", "ses_cli"}},
		{"handoff", []string{"--summary", "One flag", "--no-git", "--harness", "opencode"}},
	}
	for _, write := range single {
		args := append([]string{write.command, "--config", cfgPath, "--project", "single"}, write.flags...)
		code, _, stderr := runForTest(t, args...)
		if code != 2 || !strings.Contains(stderr, "pass both --session and --harness") {
			t.Fatalf("%s with one flag: exit %d, stderr %q; want 2 naming both flags", write.command, code, stderr)
		}
	}
	for _, kind := range []string{"notes", "decisions", "attempts", "handoffs"} {
		if files, _ := filepath.Glob(filepath.Join(dir("single", kind), "*.md")); len(files) != 0 {
			t.Fatalf("%s wrote a record despite the usage error: %v", kind, files)
		}
	}

	// Neither flag, including blank values: the write stays human with no
	// session. This is the unchanged owner path.
	for _, write := range []struct {
		command string
		project string
		flags   []string
		kind    string
	}{
		{"note", "neither", []string{"--title", "Human note", "--body", "owner text"}, "notes"},
		{"decision", "neither", []string{"--title", "Human decision", "--context", "owner text"}, "decisions"},
		{"note", "blank", []string{"--title", "Blank note", "--body", "owner text", "--session", " ", "--harness", "  "}, "notes"},
	} {
		args := append([]string{write.command, "--config", cfgPath, "--project", write.project}, write.flags...)
		if code, _, stderr := runForTest(t, args...); code != 0 {
			t.Fatalf("%s without flags: exit %d, stderr %q", write.command, code, stderr)
		}
		recordDir := dir(write.project, write.kind)
		if write.kind == "notes" {
			assertProvenanceFile(t, recordDir, `"origin":"human"`)
			assertProvenanceFileAbsent(t, recordDir, `"session"`, `"harness"`)
			continue
		}
		assertProvenanceFile(t, recordDir, "origin: human")
		assertProvenanceFileAbsent(t, recordDir, "\nsession:", "\nharness:")
	}

	// security.quarantine_agent keeps the attributed write unreviewed.
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	loaded.Security.QuarantineAgent = true
	if err := config.Save(cfgPath, loaded); err != nil {
		t.Fatalf("config.Save: %v", err)
	}
	if code, _, stderr := runForTest(t, "note", "--config", cfgPath, "--project", "quarantined",
		"--title", "Quarantined note", "--body", "agent text",
		"--session", "ses_cli", "--harness", "opencode"); code != 0 {
		t.Fatalf("quarantined note: exit %d, stderr %q", code, stderr)
	}
	assertProvenanceFile(t, dir("quarantined", "notes"), `"origin":"agent"`, `"reviewed":false`,
		`"session":"ses_cli"`, `"harness":"opencode"`)
}
