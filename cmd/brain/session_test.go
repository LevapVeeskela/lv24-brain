package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionHooksForClaude(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	root := t.TempDir()
	dataDir := filepath.Join(root, "brain")
	cfgPath := filepath.Join(dataDir, "brain.yaml")
	checkout := filepath.Join(root, "demo")
	unrelated := filepath.Join(root, "elsewhere")
	for _, dir := range []string{checkout, unrelated} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if code, _, stderr := runForTest(t, "init", "--mode", "local", "--data-dir", dataDir); code != 0 {
		t.Fatalf("init: %s", stderr)
	}
	if code, _, stderr := runForTest(t, "note", "--create", "--config", cfgPath, "--project", "demo", "--title", "Seed", "--body", "x"); code != 0 {
		t.Fatalf("note: %s", stderr)
	}
	if code, _, stderr := runForTest(t, "project", "set", "demo", "--add-path", checkout, "--config", cfgPath); code != 0 {
		t.Fatalf("add-path: %s", stderr)
	}
	hookJSON := func(fields map[string]string) string {
		raw, _ := json.Marshal(fields)
		return string(raw)
	}

	// Start injects the project context as Claude Code additionalContext.
	code, stdout, stderr := runWithInputForTest(t, hookJSON(map[string]string{"cwd": checkout, "source": "startup"}),
		"session", "start", "--hook", "claude", "--config", cfgPath)
	if code != 0 {
		t.Fatalf("session start exit %d: %s", code, stderr)
	}
	var out claudeStartOutput
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}
	if out.HookSpecificOutput.HookEventName != "SessionStart" ||
		!strings.Contains(out.HookSpecificOutput.AdditionalContext, "Company Brain: demo") ||
		!strings.Contains(out.HookSpecificOutput.AdditionalContext, "Seed") {
		t.Fatalf("additionalContext = %+v", out)
	}

	// An unregistered directory is silent and never fails the agent.
	code, stdout, _ = runWithInputForTest(t, hookJSON(map[string]string{"cwd": unrelated}),
		"session", "start", "--hook", "claude", "--config", cfgPath)
	if code != 0 || stdout != "" {
		t.Fatalf("unregistered start = %d %q", code, stdout)
	}

	// End records the agent's last message as an automatic handoff.
	transcript := filepath.Join(root, "transcript.jsonl")
	lines := []string{
		`{"type":"user","message":{"role":"user","content":"do it"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"first reply"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"Bash"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Done:\n  shipped the   parser."}]}}`,
	}
	if err := os.WriteFile(transcript, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	endInput := hookJSON(map[string]string{"cwd": checkout, "transcript_path": transcript, "reason": "exit"})
	if code, _, stderr := runWithInputForTest(t, endInput, "session", "end", "--hook", "claude", "--config", cfgPath); code != 0 {
		t.Fatalf("session end exit %d: %s", code, stderr)
	}
	handoffs, _ := filepath.Glob(filepath.Join(dataDir, "projects", "demo", "handoffs", "*.md"))
	if len(handoffs) != 1 {
		t.Fatalf("handoffs after end = %v", handoffs)
	}
	raw, _ := os.ReadFile(handoffs[0])
	if !strings.Contains(string(raw), "[auto] Done: shipped the parser.") {
		t.Fatalf("handoff = %s", raw)
	}

	// A second end right away is skipped: a handoff was just written.
	if code, _, _ := runWithInputForTest(t, endInput, "session", "end", "--hook", "claude", "--config", cfgPath); code != 0 {
		t.Fatal("second session end failed")
	}
	if again, _ := filepath.Glob(filepath.Join(dataDir, "projects", "demo", "handoffs", "*.md")); len(again) != 1 {
		t.Fatalf("duplicate handoff written: %v", again)
	}
}

func TestSessionEndWithoutTranscriptNeedsActivity(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	root := t.TempDir()
	dataDir := filepath.Join(root, "brain")
	cfgPath := filepath.Join(dataDir, "brain.yaml")
	if code, _, stderr := runForTest(t, "init", "--mode", "local", "--data-dir", dataDir); code != 0 {
		t.Fatalf("init: %s", stderr)
	}
	if code, _, stderr := runForTest(t, "note", "--create", "--config", cfgPath, "--project", "demo", "--title", "Found the bug", "--body", "x"); code != 0 {
		t.Fatalf("note: %s", stderr)
	}
	code, stdout, stderr := runForTest(t, "session", "end", "--hook", "opencode", "--cwd", filepath.Join(root, "nowhere"), "--config", cfgPath)
	if code != 0 || stdout != "" {
		t.Fatalf("unregistered end = %d %q %s", code, stdout, stderr)
	}
	if code, _, _ := runForTest(t, "session", "end", "--hook", "bogus", "--config", cfgPath); code != 2 {
		t.Fatal("unknown hook accepted")
	}
	if code, _, _ := runForTest(t, "session", "middle"); code != 2 {
		t.Fatal("unknown action accepted")
	}

	checkout := filepath.Join(root, "demo")
	if err := os.MkdirAll(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runForTest(t, "project", "set", "demo", "--add-path", checkout, "--config", cfgPath); code != 0 {
		t.Fatalf("add-path: %s", stderr)
	}
	if code, _, stderr := runForTest(t, "session", "end", "--hook", "opencode", "--cwd", checkout, "--config", cfgPath); code != 0 {
		t.Fatalf("opencode end: %s", stderr)
	}
	handoffs, _ := filepath.Glob(filepath.Join(dataDir, "projects", "demo", "handoffs", "*.md"))
	if len(handoffs) != 1 {
		t.Fatalf("handoffs = %v", handoffs)
	}
	raw, _ := os.ReadFile(handoffs[0])
	if !strings.Contains(string(raw), "[auto] session activity: 1 notes (latest: Found the bug)") {
		t.Fatalf("handoff = %s", raw)
	}
}

// HOK-4: the OpenCode plugin passes the same stdin JSON contract as Claude
// Code and Codex, so "Decision:" lines in the final message are captured.
func TestOpenCodeSessionEndReadsFinalMessage(t *testing.T) {
	cfgPath, _, checkout := codexFixture(t)
	message := "Done with the plugin.\nDecision: OpenCode hooks pass stdin JSON"
	input := codexInput(t, map[string]string{
		"session_id": "oc1", "cwd": checkout, "hook_event_name": "SessionEnd",
		"last_assistant_message": message,
	})
	if code, _, stderr := runWithInputForTest(t, input, "session", "end", "--hook", "opencode", "--config", cfgPath); code != 0 {
		t.Fatalf("opencode session end: %s", stderr)
	}
	code, stdout, stderr := runForTest(t, "record", "list", "demo", "--kind", "decision", "--json", "--config", cfgPath)
	if code != 0 {
		t.Fatalf("record list: %s", stderr)
	}
	if !strings.Contains(stdout, "OpenCode hooks pass stdin JSON") {
		t.Fatalf("decision not captured from the OpenCode message:\n%s", stdout)
	}
}

// HOK-2: every hook invocation appends one liveness line with host, event,
// duration, exit and the first stderr line.
func TestSessionHookLogRecordsRuns(t *testing.T) {
	t.Setenv("BRAIN_HOOK_OFF", "")
	cfgPath, dataDir, checkout := codexFixture(t)

	if code, _, stderr := runWithInputForTest(t, codexInput(t, map[string]string{
		"session_id": "s1", "cwd": checkout, "hook_event_name": "SessionStart",
	}), "session", "start", "--hook", "claude", "--config", cfgPath); code != 0 {
		t.Fatalf("start: %s", stderr)
	}
	if code, _, stderr := runWithInputForTest(t, codexInput(t, map[string]string{
		"session_id": "s1", "cwd": checkout, "hook_event_name": "SessionEnd",
		"last_assistant_message": "Done: shipped the log.",
	}), "session", "end", "--hook", "claude", "--config", cfgPath); code != 0 {
		t.Fatalf("end: %s", stderr)
	}

	entries := readHookLog(dataDir)
	if len(entries) != 2 {
		t.Fatalf("hook log entries = %d, want 2: %+v", len(entries), entries)
	}
	if entries[0].Host != "claude" || entries[0].Event != "session.start" ||
		entries[1].Event != "session.end" {
		t.Errorf("entries = %+v", entries)
	}
	for _, entry := range entries {
		if entry.Exit != 0 || entry.DurationMS < 0 || entry.Time.IsZero() {
			t.Errorf("entry fields = %+v", entry)
		}
	}
	raw, err := os.ReadFile(hookLogPath(dataDir))
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(string(raw), "\n"); lines != 2 {
		t.Errorf("log lines = %d, want one per invocation", lines)
	}

	// The first stderr line is logged with credentials redacted.
	rec := &firstLineWriter{w: io.Discard}
	fmt.Fprint(rec, "brain session end: token=supersecret exploded\nignored second line")
	logSessionHookRun(sessionOptions{hook: "claude", cfgPath: cfgPath}, "end", time.Now(), 0, rec.firstLine())
	entries = readHookLog(dataDir)
	last := entries[len(entries)-1]
	if strings.Contains(last.Error, "supersecret") || !strings.Contains(last.Error, "<redacted>") {
		t.Errorf("logged error = %q", last.Error)
	}
	if strings.Contains(last.Error, "ignored second line") {
		t.Errorf("only the first stderr line may be logged: %q", last.Error)
	}
}

// sessionAttributionWant is the exact block from the design: one line per
// instruction, quoting the pair the agent must pass.
func sessionAttributionWant(sessionID, harness string) string {
	return "## Session attribution\n" +
		`MCP: pass session_id="` + sessionID + `" and harness="` + harness +
		`" to brain_note, brain_decision, brain_attempt and brain_handoff (required).` + "\n" +
		`CLI: add --session "` + sessionID + `" --harness "` + harness +
		`" to brain note, brain decision, brain attempt and brain handoff.`
}

// The start context names the exact pair for every hook protocol, so an agent
// can attribute its writes without guessing.
func TestSessionAttributionStartBlock(t *testing.T) {
	cfgPath, _, checkout := codexFixture(t)

	for _, harness := range []string{"claude", "codex"} {
		sessionID := "s_" + harness
		input := codexInput(t, map[string]string{
			"session_id": sessionID, "cwd": checkout,
			"hook_event_name": "SessionStart", "source": "startup",
		})
		code, stdout, stderr := runWithInputForTest(t, input, "session", "start", "--hook", harness, "--config", cfgPath)
		if code != 0 {
			t.Fatalf("%s start exit %d: %s", harness, code, stderr)
		}
		var out claudeStartOutput
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatalf("%s decode %q: %v", harness, stdout, err)
		}
		text := out.HookSpecificOutput.AdditionalContext
		if want := sessionAttributionWant(sessionID, harness); !strings.Contains(text, want) {
			t.Fatalf("%s context has no attribution block, want\n%s\ngot\n%s", harness, want, text)
		}
	}

	// OpenCode reads the start context as plain text.
	input := codexInput(t, map[string]string{
		"session_id": "s_opencode", "cwd": checkout,
		"hook_event_name": "SessionStart", "source": "startup",
	})
	code, stdout, stderr := runWithInputForTest(t, input, "session", "start", "--hook", "opencode", "--config", cfgPath)
	if code != 0 {
		t.Fatalf("opencode start exit %d: %s", code, stderr)
	}
	if want := sessionAttributionWant("s_opencode", "opencode"); !strings.Contains(stdout, want) {
		t.Fatalf("opencode context has no attribution block, want\n%s\ngot\n%s", want, stdout)
	}
}

// A hook without a session id and a manual run (no hook) keep the old context.
func TestSessionAttributionAbsentWithoutAPair(t *testing.T) {
	cfgPath, _, checkout := codexFixture(t)

	input := codexInput(t, map[string]string{
		"cwd": checkout, "hook_event_name": "SessionStart", "source": "startup",
	})
	code, stdout, stderr := runWithInputForTest(t, input, "session", "start", "--hook", "claude", "--config", cfgPath)
	if code != 0 {
		t.Fatalf("hook start exit %d: %s", code, stderr)
	}
	if strings.Contains(stdout, "## Session attribution") {
		t.Fatalf("a hook without a session id got the block: %s", stdout)
	}

	code, stdout, stderr = runForTest(t, "session", "start", "--cwd", checkout, "--config", cfgPath)
	if code != 0 {
		t.Fatalf("manual start exit %d: %s", code, stderr)
	}
	if !strings.Contains(stdout, "Company Brain: demo") || strings.Contains(stdout, "## Session attribution") {
		t.Fatalf("manual start context = %s", stdout)
	}
}

// A padded hook session id is normalized once, so it renders trimmed and the
// handoff write does not fail strict provenance validation.
func TestSessionAttributionTrimsHookSessionID(t *testing.T) {
	cfgPath, dataDir, checkout := codexFixture(t)
	const padded = "  claude-padded  "

	start := codexInput(t, map[string]string{
		"session_id": padded, "cwd": checkout,
		"hook_event_name": "SessionStart", "source": "startup",
	})
	code, stdout, stderr := runWithInputForTest(t, start, "session", "start", "--hook", "claude", "--config", cfgPath)
	if code != 0 {
		t.Fatalf("start exit %d: %s", code, stderr)
	}
	var out claudeStartOutput
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}
	if want := sessionAttributionWant("claude-padded", "claude"); !strings.Contains(out.HookSpecificOutput.AdditionalContext, want) {
		t.Fatalf("padded session id was not trimmed in the block:\n%s", out.HookSpecificOutput.AdditionalContext)
	}

	end := codexInput(t, map[string]string{
		"session_id": padded, "cwd": checkout, "hook_event_name": "SessionEnd",
		"last_assistant_message": "Done: the padded id was trimmed.",
	})
	if code, _, stderr := runWithInputForTest(t, end, "session", "end", "--hook", "claude", "--config", cfgPath); code != 0 {
		t.Fatalf("end exit %d: %s", code, stderr)
	}
	files := handoffFiles(t, dataDir)
	if len(files) != 1 {
		t.Fatalf("padded session id lost the handoff: %v", files)
	}
	raw, _ := os.ReadFile(files[0])
	if !strings.Contains(string(raw), "session: claude-padded") {
		t.Fatalf("handoff has no trimmed session: %s", raw)
	}
}

// A workspace root has no single project, but the agent still learns the pair.
func TestSessionAttributionAtWorkspaceRoot(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	root := t.TempDir()
	dataDir := filepath.Join(root, "brain")
	cfgPath := filepath.Join(dataDir, "brain.yaml")
	workspace := filepath.Join(root, "workspace")
	alpha := filepath.Join(workspace, "alpha")
	beta := filepath.Join(workspace, "beta")
	for _, dir := range []string{alpha, beta} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if code, _, stderr := runForTest(t, "init", "--mode", "local", "--data-dir", dataDir); code != 0 {
		t.Fatalf("init: %s", stderr)
	}
	for _, step := range [][]string{
		{"note", "--create", "--config", cfgPath, "--project", "alpha", "--title", "Seed", "--body", "x"},
		{"project", "set", "alpha", "--add-path", alpha, "--config", cfgPath},
		{"project", "set", "beta", "--add-path", beta, "--config", cfgPath},
	} {
		if code, _, stderr := runForTest(t, step...); code != 0 {
			t.Fatalf("%v: %s", step, stderr)
		}
	}
	text := runClaudeSessionStart(t, cfgPath, workspace, map[string]string{
		"session_id": "ws1", "source": "startup",
	})
	if !strings.Contains(text, "alpha") || !strings.Contains(text, "beta") {
		t.Fatalf("workspace overview is missing:\n%s", text)
	}
	if want := sessionAttributionWant("ws1", "claude"); !strings.Contains(text, want) {
		t.Fatalf("workspace context has no attribution block, want\n%s\ngot\n%s", want, text)
	}
}

// An unregistered cwd gets the block alone: no project context, but the pair
// stays available for writes that select a project explicitly.
func TestSessionAttributionForUnregisteredCwd(t *testing.T) {
	cfgPath, _, _ := codexFixture(t)
	unrelated := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.MkdirAll(unrelated, 0o755); err != nil {
		t.Fatal(err)
	}

	text := runClaudeSessionStart(t, cfgPath, unrelated, map[string]string{"session_id": "u1"})
	if got, want := strings.TrimSpace(text), sessionAttributionWant("u1", "claude"); got != want {
		t.Fatalf("unregistered context = %q, want only the block %q", got, want)
	}

	// OpenCode prints the same block as plain text.
	input := codexInput(t, map[string]string{"session_id": "u2", "cwd": unrelated})
	code, stdout, stderr := runWithInputForTest(t, input, "session", "start", "--hook", "opencode", "--config", cfgPath)
	if code != 0 {
		t.Fatalf("opencode start exit %d: %s", code, stderr)
	}
	if got, want := strings.TrimSpace(stdout), sessionAttributionWant("u2", "opencode"); got != want {
		t.Fatalf("opencode unregistered context = %q, want %q", got, want)
	}

	// Without a session id the unregistered start stays silent.
	code, stdout, _ = runWithInputForTest(t, codexInput(t, map[string]string{"cwd": unrelated}),
		"session", "start", "--hook", "claude", "--config", cfgPath)
	if code != 0 || stdout != "" {
		t.Fatalf("unregistered start without a session id = %d %q", code, stdout)
	}
}
