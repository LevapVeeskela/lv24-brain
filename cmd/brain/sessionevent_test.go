package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// sessionEventFixture is a local brain with project demo registered at
// checkout, at the given capture level ("" keeps the default).
func sessionEventFixture(t *testing.T, level string) (cfgPath, dataDir, checkout string) {
	t.Helper()
	t.Setenv("BRAIN_HOOK_OFF", "")
	machineDir := t.TempDir()
	previous := sessionMachineDir
	sessionMachineDir = func() (string, error) { return machineDir, nil }
	t.Cleanup(func() { sessionMachineDir = previous })
	cfgPath, dataDir, checkout = codexFixture(t)
	if level != "" {
		appendFile(t, cfgPath, "capture:\n  level: "+level+"\n")
	}
	return cfgPath, dataDir, checkout
}

func appendFile(t *testing.T, path, text string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func hookPayload(t *testing.T, fields map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// sendEvent runs `brain session event --hook <hook>` with the payload and
// requires exit 0.
func sendEvent(t *testing.T, cfgPath, hook, payload string, extra ...string) string {
	t.Helper()
	args := append([]string{"session", "event", "--hook", hook, "--config", cfgPath}, extra...)
	code, stdout, stderr := runWithInputForTest(t, payload, args...)
	if code != 0 {
		t.Fatalf("session event exit %d: %s", code, stderr)
	}
	return stdout
}

func sessionFiles(t *testing.T, dataDir string) []string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dataDir, "projects", "demo", "sessions", "*.md"))
	return files
}

func readOnlySession(t *testing.T, dataDir string) string {
	t.Helper()
	files := sessionFiles(t, dataDir)
	if len(files) != 1 {
		t.Fatalf("session files = %v, want one", files)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(raw), "\r\n", "\n")
}

func eventLogText(t *testing.T, dataDir string) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dataDir, "index", "sessions", "ses-*.jsonl"))
	var b strings.Builder
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(raw)
	}
	return b.String()
}

// runClaudeSession drives a Claude Code session: start, two prompts,
// three tool calls (one failing) and a stop.
func runClaudeSession(t *testing.T, cfgPath, checkout, command string) {
	t.Helper()
	base := map[string]any{"session_id": "cc-1", "cwd": checkout, "transcript_path": ""}
	with := func(extra map[string]any) string {
		fields := map[string]any{}
		for k, v := range base {
			fields[k] = v
		}
		for k, v := range extra {
			fields[k] = v
		}
		return hookPayload(t, fields)
	}
	stdout := sendEvent(t, cfgPath, "claude", with(map[string]any{"hook_event_name": "SessionStart", "source": "startup", "model": "test-model"}))
	if !strings.Contains(stdout, "Company Brain: demo") || !strings.Contains(stdout, "Session: ses-") {
		t.Fatalf("start context = %q", stdout)
	}
	for _, prompt := range []string{"please fix the parser", "now run the tests"} {
		if out := sendEvent(t, cfgPath, "claude", with(map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": prompt})); out != "" {
			t.Fatalf("prompt printed %q", out)
		}
	}
	tools := []map[string]any{
		{"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_input": map[string]any{"command": command},
			"tool_response": map[string]any{"stdout": "ok"}, "duration_ms": 12},
		{"hook_event_name": "PostToolUse", "tool_name": "Edit", "tool_input": map[string]any{"file_path": filepath.Join(checkout, "parser.go")},
			"tool_response": map[string]any{"filePath": "x"}},
		{"hook_event_name": "PostToolUseFailure", "tool_name": "Bash", "tool_input": map[string]any{"command": "go test ./..."},
			"error": "Exit code 1", "duration_ms": 40},
	}
	for _, tool := range tools {
		if out := sendEvent(t, cfgPath, "claude", with(tool)); out != "" {
			t.Fatalf("tool printed %q", out)
		}
	}
	if out := sendEvent(t, cfgPath, "claude", with(map[string]any{"hook_event_name": "Stop", "last_assistant_message": "done"})); out != "" {
		t.Fatalf("stop printed %q", out)
	}
}

// Spec S1 §9 item 1: two prompts and three tool calls at the default level
// leave one session record with the right counters and an event log without
// prompt or command text.
func TestSessionEventDefaultLevelCountsWithoutText(t *testing.T) {
	cfgPath, dataDir, checkout := sessionEventFixture(t, "")
	runClaudeSession(t, cfgPath, checkout, "go build ./cmd/brain")

	record := readOnlySession(t, dataDir)
	for _, want := range []string{"status: open", "prompts: 2", "tool_calls: 3", "tool_errors: 1", "capture: metadata", "model: test-model", "harness: claude"} {
		if !strings.Contains(record, want) {
			t.Errorf("session record lacks %q:\n%s", want, record)
		}
	}
	log := eventLogText(t, dataDir)
	if strings.Count(log, "\n") != 7 { // start, 2 prompts, 3 tools, stop
		t.Errorf("event log lines = %d:\n%s", strings.Count(log, "\n"), log)
	}
	for _, leaked := range []string{"parser", "run the tests", "go build", "go test", "Exit code"} {
		if strings.Contains(log, leaked) {
			t.Errorf("event log holds %q at metadata level:\n%s", leaked, log)
		}
	}
	if !strings.Contains(log, `"tool":"Bash"`) || !strings.Contains(log, `"ok":false`) {
		t.Errorf("event log lacks the tool metadata:\n%s", log)
	}
}

// Spec S1 §9 item 2: at excerpt the command lines are stored, redacted, and
// a planted fake token appears in no file under the data directory.
func TestSessionEventExcerptRedactsCommands(t *testing.T) {
	cfgPath, dataDir, checkout := sessionEventFixture(t, "excerpt")
	fakeToken := "ghp_" + strings.Repeat("Zx9", 12) // recognised shape, not a real token
	runClaudeSession(t, cfgPath, checkout, "git push https://example.invalid --token-arg "+fakeToken)

	log := eventLogText(t, dataDir)
	if !strings.Contains(log, "git push https://example.invalid --token-arg [redacted]") {
		t.Errorf("redacted command line missing:\n%s", log)
	}
	if !strings.Contains(log, "please fix the parser") || !strings.Contains(log, `"out":"Exit code 1"`) {
		t.Errorf("excerpt level lost prompt or failing output:\n%s", log)
	}
	record := readOnlySession(t, dataDir)
	if !strings.Contains(record, "files_touched: 1") {
		t.Errorf("files_touched not counted:\n%s", record)
	}
	err := filepath.WalkDir(dataDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(raw), fakeToken) {
			t.Errorf("fake token found in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Spec S1 §9 item 3: a compaction produces exactly one [checkpoint] handoff
// and session end still writes its own handoff.
func TestSessionEventCompactionCheckpoint(t *testing.T) {
	cfgPath, dataDir, checkout := sessionEventFixture(t, "")
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	lines := []string{
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Decision: keep the parser streaming"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Halfway: parser refactored."}]}}`,
	}
	if err := os.WriteFile(transcript, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	payload := func(event string, extra map[string]any) string {
		fields := map[string]any{"session_id": "cc-2", "cwd": checkout, "transcript_path": transcript, "hook_event_name": event}
		for k, v := range extra {
			fields[k] = v
		}
		return hookPayload(t, fields)
	}
	sendEvent(t, cfgPath, "claude", payload("SessionStart", map[string]any{"source": "startup"}))
	sendEvent(t, cfgPath, "claude", payload("PreCompact", map[string]any{"trigger": "auto", "custom_instructions": nil}))
	// The same compaction fired twice keeps one checkpoint.
	sendEvent(t, cfgPath, "claude", payload("PreCompact", map[string]any{"trigger": "auto"}))

	files := handoffFiles(t, dataDir)
	if len(files) != 1 {
		t.Fatalf("handoffs after compaction = %v", files)
	}
	raw, _ := os.ReadFile(files[0])
	for _, want := range []string{"[checkpoint] compaction 1 (auto): Halfway: parser refactored.", "keep the parser streaming"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("checkpoint lacks %q:\n%s", want, raw)
		}
	}
	if !strings.Contains(readOnlySession(t, dataDir), "compactions: 1") {
		t.Errorf("compaction not counted:\n%s", readOnlySession(t, dataDir))
	}

	sendEvent(t, cfgPath, "claude", payload("SessionEnd", map[string]any{"reason": "prompt_input_exit"}))
	if files := handoffFiles(t, dataDir); len(files) != 2 {
		t.Fatalf("session end did not write its own handoff: %v", files)
	}
	record := readOnlySession(t, dataDir)
	for _, want := range []string{"status: closed", "end_reason: exit", "records_written: 2", "[auto] Halfway: parser refactored."} {
		if !strings.Contains(record, want) {
			t.Errorf("closed record lacks %q:\n%s", want, record)
		}
	}
}

func TestSessionStartTwiceAndEndWithoutStart(t *testing.T) {
	cfgPath, dataDir, checkout := sessionEventFixture(t, "")
	start := hookPayload(t, map[string]any{"session_id": "cc-3", "cwd": checkout, "hook_event_name": "SessionStart"})
	sendEvent(t, cfgPath, "claude", start)
	// The legacy verb opens the same record.
	if code, stdout, stderr := runWithInputForTest(t, start, "session", "start", "--hook", "claude", "--config", cfgPath); code != 0 || !strings.Contains(stdout, "Session: ses-") {
		t.Fatalf("session start = %d %q %s", code, stdout, stderr)
	}
	readOnlySession(t, dataDir)
	if log := eventLogText(t, dataDir); strings.Count(log, `"e":"start"`) != 1 {
		t.Errorf("start events = %d, want 1:\n%s", strings.Count(log, `"e":"start"`), log)
	}

	// End of a session that never started writes the handoff as today and
	// invents no record.
	end := hookPayload(t, map[string]any{"session_id": "never-started", "cwd": checkout, "hook_event_name": "SessionEnd",
		"last_assistant_message": "Done: nothing to see."})
	sendEvent(t, cfgPath, "claude", end)
	if files := sessionFiles(t, dataDir); len(files) != 1 {
		t.Errorf("end without start created a record: %v", files)
	}
	if files := handoffFiles(t, dataDir); len(files) != 1 {
		t.Errorf("end without start handoffs = %v", files)
	}
}

func TestSessionEventStopRefreshesCounters(t *testing.T) {
	cfgPath, dataDir, checkout := sessionEventFixture(t, "")
	payload := func(event string, extra map[string]any) string {
		fields := map[string]any{"session_id": "cc-4", "cwd": checkout, "hook_event_name": event}
		for k, v := range extra {
			fields[k] = v
		}
		return hookPayload(t, fields)
	}
	sendEvent(t, cfgPath, "claude", payload("SessionStart", nil))
	sendEvent(t, cfgPath, "claude", payload("PostToolUse", map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": "a"}}))
	sendEvent(t, cfgPath, "claude", payload("SubagentStop", nil))
	if record := readOnlySession(t, dataDir); !strings.Contains(record, "tool_calls: 0") {
		t.Fatalf("counters moved before stop:\n%s", record)
	}
	sendEvent(t, cfgPath, "claude", payload("Stop", nil))
	record := readOnlySession(t, dataDir)
	if !strings.Contains(record, "tool_calls: 1") || !strings.Contains(record, "subagents: 1") {
		t.Fatalf("stop did not refresh counters:\n%s", record)
	}
}

func TestSessionEventCaptureOffAndHookOff(t *testing.T) {
	for _, tc := range []struct {
		name, level, hookOff string
	}{
		{"capture off", "off", ""},
		{"BRAIN_HOOK_OFF", "", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfgPath, dataDir, checkout := sessionEventFixture(t, tc.level)
			t.Setenv("BRAIN_HOOK_OFF", tc.hookOff)
			base := map[string]any{"session_id": "cc-5", "cwd": checkout}
			payload := func(event string, extra map[string]any) string {
				fields := map[string]any{"hook_event_name": event}
				for k, v := range base {
					fields[k] = v
				}
				for k, v := range extra {
					fields[k] = v
				}
				return hookPayload(t, fields)
			}
			stdout := sendEvent(t, cfgPath, "claude", payload("SessionStart", nil))
			if !strings.Contains(stdout, "Company Brain: demo") || strings.Contains(stdout, "Session: ses-") {
				t.Fatalf("start context = %q", stdout)
			}
			sendEvent(t, cfgPath, "claude", payload("PostToolUse", map[string]any{"tool_name": "Bash"}))
			sendEvent(t, cfgPath, "claude", payload("PreCompact", map[string]any{"trigger": "manual"}))
			sendEvent(t, cfgPath, "claude", payload("SessionEnd", map[string]any{"last_assistant_message": "Done: off level."}))
			if files := sessionFiles(t, dataDir); len(files) != 0 {
				t.Errorf("session records written: %v", files)
			}
			if logs, _ := filepath.Glob(filepath.Join(dataDir, "index", "sessions", "ses-*")); len(logs) != 0 {
				t.Errorf("event logs written: %v", logs)
			}
			files := handoffFiles(t, dataDir)
			if len(files) != 1 {
				t.Fatalf("handoffs = %v, want only the end handoff", files)
			}
			if raw, _ := os.ReadFile(files[0]); !strings.Contains(string(raw), "[auto] Done: off level.") {
				t.Errorf("end handoff = %s", raw)
			}
		})
	}
}

func TestSessionEventServerModeIsQuiet(t *testing.T) {
	t.Setenv("BRAIN_HOOK_OFF", "")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "brain.yaml")
	if err := os.WriteFile(cfgPath, []byte("mode: server\nserver_url: http://127.0.0.1:1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	payload := hookPayload(t, map[string]any{"session_id": "srv", "hook_event_name": "PostToolUse", "tool_name": "Bash"})
	if out := sendEvent(t, cfgPath, "claude", payload); out != "" {
		t.Fatalf("server-mode tool event printed %q", out)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("server-mode tool event wrote files: %v", entries)
	}
}

func TestSessionEventInputLimits(t *testing.T) {
	cfgPath, dataDir, checkout := sessionEventFixture(t, "excerpt")
	sendEvent(t, cfgPath, "claude", hookPayload(t, map[string]any{"session_id": "cc-6", "cwd": checkout, "hook_event_name": "SessionStart"}))

	huge := strings.Repeat("x", 100<<10)
	// An oversized prompt is cut by the stdin cap: the prompt still counts,
	// its text is never stored.
	sendEvent(t, cfgPath, "claude", `{"session_id":"cc-6","hook_event_name":"UserPromptSubmit","prompt":"`+huge+`TAILMARK"}`)
	// Fields before a large tool_response survive the cut.
	sendEvent(t, cfgPath, "claude", `{"hook_event_name":"PostToolUse","session_id":"cc-6","tool_name":"Bash","tool_input":{"command":"make all"},"tool_response":{"stdout":"`+huge+`"}}`)
	// Malformed and empty input exit 0 and print nothing.
	for _, bad := range []string{"not json", "", "[1,2]", `{"hook_event_name":"PostToolUse","session_id":`} {
		if out := sendEvent(t, cfgPath, "claude", bad); out != "" {
			t.Errorf("bad input %q printed %q", bad, out)
		}
	}
	// An event the adapter does not map is ignored.
	if out := sendEvent(t, cfgPath, "claude", hookPayload(t, map[string]any{"hook_event_name": "Notification", "session_id": "cc-6"})); out != "" {
		t.Errorf("unmapped event printed %q", out)
	}
	// A session without a pointer (hooks installed mid-session) is skipped.
	sendEvent(t, cfgPath, "claude", hookPayload(t, map[string]any{"hook_event_name": "PostToolUse", "session_id": "unknown", "tool_name": "Bash"}))

	log := eventLogText(t, dataDir)
	if strings.Contains(log, "TAILMARK") || strings.Contains(log, "xxxxxxxx") {
		t.Errorf("cut prompt text stored")
	}
	if !strings.Contains(log, `"e":"prompt"`) || !strings.Contains(log, `"target":"make all"`) {
		t.Errorf("events lost:\n%s", log)
	}
	if files, _ := filepath.Glob(filepath.Join(dataDir, "index", "sessions", "ses-*.jsonl")); len(files) != 1 {
		t.Errorf("event logs = %v, want one", files)
	}
}

func TestSessionEventFlagErrors(t *testing.T) {
	cfgPath, _, _ := sessionEventFixture(t, "")
	cases := [][]string{
		{"session", "event", "--config", cfgPath},
		{"session", "event", "--hook", "cursor", "--config", cfgPath},
		{"session", "event", "--hook", "claude", "--event", "bogus", "--config", cfgPath},
		{"session", "event", "--hook", "claude", "extra", "--config", cfgPath},
	}
	for _, args := range cases {
		if code, _, _ := runWithInputForTest(t, "{}", args...); code != 2 {
			t.Errorf("%v exit %d, want 2", args, code)
		}
	}
}

func TestResolveSessionEvent(t *testing.T) {
	cases := []struct {
		harness, flag, hook string
		want                domain.SessionEventKind
		ok                  bool
	}{
		{"claude", "", "PostToolUseFailure", domain.SessionEventTool, true},
		{"claude", "", "Notification", "", false},
		{"codex", "", "PreCompact", domain.SessionEventCompact, true},
		{"codex", "", "PostToolUseFailure", "", false},
		{"opencode", "", "session.idle", domain.SessionEventStop, true},
		{"opencode", "tool", "", domain.SessionEventTool, true},
		{"opencode", "", "tool.execute.after", "", false},
		{"claude", "Stop", "SessionEnd", domain.SessionEventStop, true},
		{"claude", "nope", "", "nope", false},
	}
	for _, tc := range cases {
		got, ok := resolveSessionEvent(tc.harness, tc.flag, tc.hook)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Errorf("resolveSessionEvent(%q, %q, %q) = %q, %v; want %q, %v", tc.harness, tc.flag, tc.hook, got, ok, tc.want, tc.ok)
		}
	}
}
