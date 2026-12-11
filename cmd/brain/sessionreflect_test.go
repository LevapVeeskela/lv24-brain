package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const (
	reflectTestAttempt = "attempt-2026-12-06-postgres-parallel-01jd0000000000000000000001"
	reflectTestSession = "ses-2026-12-06-claude-3fa9000000000001"
)

// reflectFixture is sessionEventFixture with extra brain.yaml blocks.
func reflectFixture(t *testing.T, yaml string) (cfgPath, dataDir, checkout string) {
	t.Helper()
	cfgPath, dataDir, checkout = sessionEventFixture(t, "")
	if yaml != "" {
		appendFile(t, cfgPath, yaml)
	}
	return cfgPath, dataDir, checkout
}

// claudeHook builds one Claude Code hook payload of session nativeID.
func claudeHook(t *testing.T, nativeID, checkout, event string, extra map[string]any) string {
	t.Helper()
	fields := map[string]any{"session_id": nativeID, "cwd": checkout, "hook_event_name": event}
	for k, v := range extra {
		fields[k] = v
	}
	return hookPayload(t, fields)
}

// claudeToolCalls starts session nativeID and records n tool calls.
func claudeToolCalls(t *testing.T, cfgPath, checkout, nativeID string, n int) {
	t.Helper()
	sendEvent(t, cfgPath, "claude", claudeHook(t, nativeID, checkout, "SessionStart", map[string]any{"source": "startup"}))
	for range n {
		sendEvent(t, cfgPath, "claude", claudeHook(t, nativeID, checkout, "PostToolUse",
			map[string]any{"tool_name": "Read", "tool_input": map[string]any{"file_path": "a.go"}}))
	}
}

// decodeAsk returns the reason of a {"decision":"block"} stop response.
func decodeAsk(t *testing.T, stdout string) string {
	t.Helper()
	var ask struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(stdout), &ask); err != nil || ask.Decision != "block" {
		t.Fatalf("stop output = %q (%v), want a block decision", stdout, err)
	}
	return ask.Reason
}

// Spec S2 acceptance 5: a due session is asked once, with the fixed
// instruction, and the marker is in the event log; the next stop passes.
func TestStopAsksForReflectionOnce(t *testing.T) {
	cfgPath, dataDir, checkout := reflectFixture(t, "reflection:\n  min_tool_calls: 2\n")
	claudeToolCalls(t, cfgPath, checkout, "cc-r1", 2)

	first := sendEvent(t, cfgPath, "claude", claudeHook(t, "cc-r1", checkout, "Stop", nil))
	second := sendEvent(t, cfgPath, "claude", claudeHook(t, "cc-r1", checkout, "Stop", nil))

	reason := decodeAsk(t, first)
	for _, want := range []string{
		"brain_reflect with action prepare", "then with action submit",
		`brain reflect prepare --session "cc-r1" --harness "claude"`, "brain reflect submit --file -",
	} {
		if !strings.Contains(reason, want) {
			t.Errorf("reason lacks %q: %s", want, reason)
		}
	}
	if want := fmt.Sprintf(reflectionAskText, "cc-r1", "claude"); reason != want {
		t.Errorf("reason = %q, want the fixed instruction", reason)
	}
	if second != "" {
		t.Errorf("second stop printed %q, want nothing", second)
	}
	if log := eventLogText(t, dataDir); strings.Count(log, `"e":"reflection_asked"`) != 1 {
		t.Errorf("reflection_asked markers = %d, want 1:\n%s", strings.Count(log, `"e":"reflection_asked"`), log)
	}
	if record := readOnlySession(t, dataDir); !strings.Contains(record, "tool_calls: 2") {
		t.Errorf("the marker moved the counters:\n%s", record)
	}
}

func TestStopDoesNotAskForReflection(t *testing.T) {
	const due = "reflection:\n  min_tool_calls: 2\n"
	worker := "reflection:\n  mode: worker\n  min_tool_calls: 2\n  provider:\n    kind: openai-compatible\n" +
		"    base_url: http://127.0.0.1:1/v1\n    model: test-model\n"
	cases := []struct {
		name, yaml, hookOff string
		tools               int
		stop                map[string]any
	}{
		{"below threshold", due, "", 1, nil},
		{"mode off", "reflection:\n  mode: off\n  min_tool_calls: 2\n", "", 2, nil},
		{"mode worker", worker, "", 2, nil},
		{"stop hook active", due, "", 2, map[string]any{"stop_hook_active": true}},
		{"BRAIN_HOOK_OFF", due, "1", 2, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfgPath, dataDir, checkout := reflectFixture(t, tc.yaml)
			claudeToolCalls(t, cfgPath, checkout, "cc-r2", tc.tools)
			t.Setenv("BRAIN_HOOK_OFF", tc.hookOff)

			stdout := sendEvent(t, cfgPath, "claude", claudeHook(t, "cc-r2", checkout, "Stop", tc.stop))

			if stdout != "" {
				t.Errorf("stop printed %q, want nothing", stdout)
			}
			if log := eventLogText(t, dataDir); strings.Contains(log, "reflection_asked") {
				t.Errorf("marker written:\n%s", log)
			}
		})
	}
}

// A sub-agent stop never asks (Q-S2-3), and the stop of the main agent
// still asks afterwards.
func TestSubagentStopNeverAsksForReflection(t *testing.T) {
	cfgPath, _, checkout := reflectFixture(t, "reflection:\n  min_tool_calls: 2\n")
	claudeToolCalls(t, cfgPath, checkout, "cc-r3", 3)

	sub := sendEvent(t, cfgPath, "claude", claudeHook(t, "cc-r3", checkout, "SubagentStop", nil))
	mainStop := sendEvent(t, cfgPath, "claude", claudeHook(t, "cc-r3", checkout, "Stop", nil))

	if sub != "" {
		t.Fatalf("subagent stop printed %q", sub)
	}
	decodeAsk(t, mainStop)
}

// A marker that cannot be read fails open: exit 0, nothing on stdout, a
// diagnostic on stderr.
func TestStopReflectionAskFailsOpen(t *testing.T) {
	cfgPath, dataDir, checkout := reflectFixture(t, "reflection:\n  min_tool_calls: 2\n")
	claudeToolCalls(t, cfgPath, checkout, "cc-r4", 2)
	logs, _ := filepath.Glob(filepath.Join(dataDir, "index", "sessions", "ses-*.jsonl"))
	if len(logs) != 1 {
		t.Fatalf("event logs = %v", logs)
	}
	if err := os.Remove(logs[0]); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(logs[0], 0o700); err != nil { // a directory cannot be read as a log
		t.Fatal(err)
	}

	code, stdout, stderr := runWithInputForTest(t, claudeHook(t, "cc-r4", checkout, "Stop", nil),
		"session", "event", "--hook", "claude", "--config", cfgPath)

	if code != 0 || stdout != "" {
		t.Fatalf("stop = exit %d, stdout %q; want 0 and nothing", code, stdout)
	}
	if !strings.Contains(stderr, "reflection ask") {
		t.Errorf("stderr = %q, want a reflection ask diagnostic", stderr)
	}
}

func TestCodexStopAsksForReflectionOnce(t *testing.T) {
	cfgPath, dataDir, checkout := reflectFixture(t, "reflection:\n  min_tool_calls: 2\n")
	codex := func(event string, extra map[string]string) string {
		fields := map[string]string{"session_id": "cx-1", "cwd": checkout, "hook_event_name": event}
		for k, v := range extra {
			fields[k] = v
		}
		return codexInput(t, fields)
	}
	end := func(event string, extra map[string]string) string {
		code, stdout, stderr := runWithInputForTest(t, codex(event, extra), "session", "end", "--hook", "codex", "--config", cfgPath)
		if code != 0 {
			t.Fatalf("%s: exit %d %s", event, code, stderr)
		}
		return stdout
	}
	if code, _, stderr := runWithInputForTest(t, codex("SessionStart", map[string]string{"source": "startup"}),
		"session", "start", "--hook", "codex", "--config", cfgPath); code != 0 {
		t.Fatalf("start: %s", stderr)
	}
	for range 2 {
		sendEvent(t, cfgPath, "codex", codex("PostToolUse", map[string]string{"tool_name": "shell"}))
	}

	first := end("Stop", map[string]string{"last_assistant_message": "Done: shipped."})
	second := end("Stop", map[string]string{"last_assistant_message": "Done: shipped."})
	end("SessionEnd", map[string]string{"reason": "other"})

	if reason := decodeAsk(t, first); !strings.Contains(reason, `--session "cx-1" --harness "codex"`) {
		t.Errorf("reason = %s", reason)
	}
	if second != "" {
		t.Errorf("second stop printed %q", second)
	}
	if files := handoffFiles(t, dataDir); len(files) != 1 {
		t.Errorf("the ask lost the session-end handoff: %v", files)
	}
}

func TestSessionEventRejectsMarkerKinds(t *testing.T) {
	cfgPath, _, _ := sessionEventFixture(t, "")
	for _, kind := range []string{"reflection_asked", "takeaway_feedback"} {
		if code, _, _ := runWithInputForTest(t, "{}", "session", "event", "--hook", "claude", "--event", kind, "--config", cfgPath); code != 2 {
			t.Errorf("--event %s exit %d, want 2", kind, code)
		}
		if _, ok := resolveSessionEvent("claude", kind, ""); ok {
			t.Errorf("resolveSessionEvent accepted %s", kind)
		}
	}
}

// seedLesson stores a negative takeaway of project demo and moves it through
// statuses as reviewer.
func seedLesson(t *testing.T, dataDir, recommendation string, reviewer domain.TakeawayReviewer, statuses ...domain.TakeawayStatus) domain.Takeaway {
	t.Helper()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	draft, err := domain.NewTakeaway(domain.TakeawayDraft{
		ProjectID: "demo", Polarity: domain.TakeawayNegative, Category: domain.TakeawayTooling, Scope: domain.TakeawayScopeProject,
		Trigger: "Running the kiwi integration packages", Recommendation: recommendation,
		Confidence: 0.8, Origin: domain.TakeawayOriginAgent, Session: "native-1", Harness: "claude",
		Evidence: []domain.TakeawayEvidence{
			{Kind: domain.TakeawayEvidenceAttempt, ID: reflectTestAttempt},
			{Kind: domain.TakeawayEvidenceSession, ID: reflectTestSession},
		},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	takeaway, err := store.CreateTakeaway(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	for i, status := range statuses {
		takeaway, err = store.MutateTakeaway(ctx, "demo", takeaway.ID, time.Time{}, func(t *domain.Takeaway) error {
			next, err := domain.ApplyTakeawayTransition(*t, status, reviewer, now.Add(time.Duration(i+1)*time.Second))
			*t = next
			return err
		})
		if err != nil {
			t.Fatalf("%s: %v", status, err)
		}
	}
	return takeaway
}

func startContext(t *testing.T, cfgPath, checkout, nativeID string) string {
	t.Helper()
	return sendEvent(t, cfgPath, "claude", claudeHook(t, nativeID, checkout, "SessionStart", map[string]any{"source": "startup"}))
}

// Spec S2 acceptance 4 at session start: a proposed takeaway is absent, an
// accepted one is shown after the ideas block, a retired one is gone.
func TestSessionStartLessonsBlock(t *testing.T) {
	cfgPath, dataDir, checkout := reflectFixture(t, "")
	proposed := seedLesson(t, dataDir, "Stays proposed and is never shown", domain.TakeawayReviewerHuman)
	accepted := seedLesson(t, dataDir, "Run them serially with one database", domain.TakeawayReviewerHuman, domain.TakeawayAccepted)
	retired := seedLesson(t, dataDir, "Retired and never shown", domain.TakeawayReviewerHuman,
		domain.TakeawayAccepted, domain.TakeawayRetired)
	// Shown with quarantine off (the default); TestSessionStartLessonsBlockAbsent
	// hides the same kind of lesson with each switch.
	auto := seedLesson(t, dataDir, "Pin the database image first", domain.TakeawayReviewerAuto, domain.TakeawayAccepted)

	out := startContext(t, cfgPath, checkout, "cc-l1")

	for _, shown := range []string{accepted.ID, auto.ID} {
		if !strings.Contains(out, "## Lessons") || !strings.Contains(out, "["+shown+"]") {
			t.Fatalf("start context lacks lesson %s:\n%s", shown, out)
		}
	}
	for _, absent := range []string{proposed.ID, retired.ID} {
		if strings.Contains(out, absent) {
			t.Errorf("start context shows %s:\n%s", absent, out)
		}
	}
	lessons := strings.Index(out, "## Lessons")
	if since := strings.Index(out, "## Since the latest handoff"); since >= 0 && since < lessons {
		t.Errorf("lessons come after the handoff section:\n%s", out)
	}
	if ideas := strings.Index(out, "## Backlog"); ideas > lessons {
		t.Errorf("lessons come before the ideas block:\n%s", out)
	}
}

func TestSessionStartLessonsBlockAbsent(t *testing.T) {
	cases := map[string]string{
		"inject 0":   "reflection:\n  inject: 0\n",
		"mode off":   "reflection:\n  mode: off\n",
		"quarantine": "security:\n  quarantine_agent: true\n",
	}
	names := make([]string, 0, len(cases))
	for name := range cases {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			cfgPath, dataDir, checkout := reflectFixture(t, cases[name])
			// Auto-accepted: shown unless quarantine is on, so each case
			// proves its own switch.
			seedLesson(t, dataDir, "Run them serially with one database", domain.TakeawayReviewerAuto, domain.TakeawayAccepted)

			out := startContext(t, cfgPath, checkout, "cc-l2")

			if strings.Contains(out, "## Lessons") {
				t.Fatalf("start context has a lessons block:\n%s", out)
			}
			if !strings.Contains(out, "Company Brain: demo") {
				t.Fatalf("start context lost the summary:\n%s", out)
			}
		})
	}
}

func TestFitSessionLessonsDropsWholeLessons(t *testing.T) {
	lessons := sessionLessonsForFit(4)

	full := fitSessionLessons(lessons, 1<<20)
	cut := fitSessionLessons(lessons, len([]rune(full))-1)

	if strings.Count(full, "\n- ") != 4 || strings.Count(cut, "\n- ") != 3 {
		t.Fatalf("full:\n%s\ncut:\n%s", full, cut)
	}
	if fitSessionLessons(lessons, 10) != "" {
		t.Error("a budget smaller than one lesson rendered a block")
	}
}

func sessionLessonsForFit(n int) []app.Lesson {
	lessons := make([]app.Lesson, 0, n)
	for i := range n {
		lessons = append(lessons, app.Lesson{
			ID: fmt.Sprintf("tk-%d", i), Polarity: domain.TakeawayNegative, Scope: domain.TakeawayScopeProject,
			Trigger: "Running the kiwi integration packages", Recommendation: "Run them serially with one database",
		})
	}
	return lessons
}

// moveLesson moves a stored takeaway of project demo through statuses.
func moveLesson(t *testing.T, dataDir, id string, reviewer domain.TakeawayReviewer, statuses ...domain.TakeawayStatus) {
	t.Helper()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range statuses {
		if _, err := store.MutateTakeaway(context.Background(), "demo", id, time.Time{}, func(t *domain.Takeaway) error {
			next, err := domain.ApplyTakeawayTransition(*t, status, reviewer, time.Now().UTC().Add(time.Second))
			*t = next
			return err
		}); err != nil {
			t.Fatalf("%s: %v", status, err)
		}
	}
}

func decisionTexts(t *testing.T, dataDir string) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dataDir, "projects", "demo", "decisions", "*.md"))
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

func onlyHandoff(t *testing.T, dataDir string) string {
	t.Helper()
	files := handoffFiles(t, dataDir)
	if len(files) != 1 {
		t.Fatalf("handoffs = %v, want one", files)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

const (
	workMessage    = "Shipped the parser.\nDecision: keep the streaming parser for large inputs"
	reflectMessage = "Reflection submitted."
)

// Review blocker 1, Claude Code: the reflection turn's reply never replaces
// the work summary; the handoff and the Decision: lines use the message that
// was final when the ask went out.
func TestClaudeAskKeepsTheFinalMessageForTheHandoff(t *testing.T) {
	cfgPath, dataDir, checkout := reflectFixture(t, "reflection:\n  min_tool_calls: 2\n")
	claudeToolCalls(t, cfgPath, checkout, "cc-k1", 2)
	transcript := filepath.Join(t.TempDir(), "transcript.jsonl")
	line := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + reflectMessage + `"}]}}`
	if err := os.WriteFile(transcript, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ask := sendEvent(t, cfgPath, "claude", claudeHook(t, "cc-k1", checkout, "Stop", map[string]any{"last_assistant_message": workMessage}))
	again := sendEvent(t, cfgPath, "claude", claudeHook(t, "cc-k1", checkout, "Stop",
		map[string]any{"stop_hook_active": true, "last_assistant_message": reflectMessage}))
	sendEvent(t, cfgPath, "claude", claudeHook(t, "cc-k1", checkout, "SessionEnd",
		map[string]any{"reason": "prompt_input_exit", "transcript_path": transcript}))

	decodeAsk(t, ask)
	if again != "" {
		t.Fatalf("reflection-turn stop printed %q", again)
	}
	handoff := onlyHandoff(t, dataDir)
	if !strings.Contains(handoff, "[auto] Shipped the parser.") || strings.Contains(handoff, reflectMessage) {
		t.Errorf("handoff does not carry the pre-ask message:\n%s", handoff)
	}
	if !strings.Contains(decisionTexts(t, dataDir), "keep the streaming parser for large inputs") {
		t.Errorf("the Decision: line of the pre-ask message was not captured")
	}
	if kept, _ := filepath.Glob(filepath.Join(dataDir, "index", "sessions", "claude-preask-*")); len(kept) != 0 {
		t.Errorf("kept message not removed at session end: %v", kept)
	}
}

// A later stop that ended new work (not the reflection turn) replaces the
// kept message: the transcript is the final message again.
func TestClaudeNewWorkAfterTheAskDropsTheKeptMessage(t *testing.T) {
	cfgPath, dataDir, checkout := reflectFixture(t, "reflection:\n  min_tool_calls: 2\n")
	claudeToolCalls(t, cfgPath, checkout, "cc-k2", 2)
	decodeAsk(t, sendEvent(t, cfgPath, "claude", claudeHook(t, "cc-k2", checkout, "Stop", map[string]any{"last_assistant_message": workMessage})))
	if kept, _ := filepath.Glob(filepath.Join(dataDir, "index", "sessions", "claude-preask-*")); len(kept) != 1 {
		t.Fatalf("kept message files = %v, want one", kept)
	}

	sendEvent(t, cfgPath, "claude", claudeHook(t, "cc-k2", checkout, "Stop", map[string]any{"last_assistant_message": "Fixed the lexer too."}))

	if kept, _ := filepath.Glob(filepath.Join(dataDir, "index", "sessions", "claude-preask-*")); len(kept) != 0 {
		t.Fatalf("kept message survived new work: %v", kept)
	}
}

// Review blocker 1, Codex: the reflection turn's Stop leaves the checkpoint
// of the pre-ask message alone.
func TestCodexAskKeepsTheCheckpointForTheHandoff(t *testing.T) {
	cfgPath, dataDir, checkout := reflectFixture(t, "reflection:\n  min_tool_calls: 2\n")
	codex := func(event string, extra map[string]any) string {
		fields := map[string]any{"session_id": "cx-k1", "cwd": checkout, "hook_event_name": event}
		for k, v := range extra {
			fields[k] = v
		}
		return hookPayload(t, fields)
	}
	run := func(action, event string, extra map[string]any) string {
		code, stdout, stderr := runWithInputForTest(t, codex(event, extra), "session", action, "--hook", "codex", "--config", cfgPath)
		if code != 0 {
			t.Fatalf("%s: exit %d %s", event, code, stderr)
		}
		return stdout
	}
	run("start", "SessionStart", map[string]any{"source": "startup"})
	for range 2 {
		sendEvent(t, cfgPath, "codex", codex("PostToolUse", map[string]any{"tool_name": "shell"}))
	}

	ask := run("end", "Stop", map[string]any{"last_assistant_message": workMessage})
	again := run("end", "Stop", map[string]any{"stop_hook_active": true, "last_assistant_message": reflectMessage})
	run("end", "SessionEnd", map[string]any{"reason": "other"})

	decodeAsk(t, ask)
	if again != "" {
		t.Fatalf("reflection-turn stop printed %q", again)
	}
	handoff := onlyHandoff(t, dataDir)
	if !strings.Contains(handoff, "[auto] Shipped the parser.") || strings.Contains(handoff, reflectMessage) {
		t.Errorf("handoff does not carry the pre-ask message:\n%s", handoff)
	}
	if !strings.Contains(decisionTexts(t, dataDir), "keep the streaming parser for large inputs") {
		t.Errorf("the Decision: line of the pre-ask message was not captured")
	}
}

// Review item 5: once the session was asked, a Codex Stop skips the runtime:
// the counters of the record are no longer refreshed at stop.
func TestCodexStopSkipsTheRuntimeAfterTheAsk(t *testing.T) {
	cfgPath, dataDir, checkout := reflectFixture(t, "reflection:\n  min_tool_calls: 2\n")
	input := func(event string) string {
		return hookPayload(t, map[string]any{"session_id": "cx-k2", "cwd": checkout, "hook_event_name": event,
			"tool_name": "shell", "last_assistant_message": "Done.", "source": "startup"})
	}
	stop := func() string {
		code, stdout, stderr := runWithInputForTest(t, input("Stop"), "session", "end", "--hook", "codex", "--config", cfgPath)
		if code != 0 {
			t.Fatalf("stop: %d %s", code, stderr)
		}
		return stdout
	}
	if code, _, stderr := runWithInputForTest(t, input("SessionStart"), "session", "start", "--hook", "codex", "--config", cfgPath); code != 0 {
		t.Fatalf("start: %s", stderr)
	}
	for range 2 {
		sendEvent(t, cfgPath, "codex", input("PostToolUse"))
	}
	decodeAsk(t, stop())
	for range 3 {
		sendEvent(t, cfgPath, "codex", input("PostToolUse"))
	}

	if out := stop(); out != "" {
		t.Fatalf("second stop printed %q", out)
	}
	if record := readOnlySession(t, dataDir); !strings.Contains(record, "tool_calls: 2") {
		t.Errorf("the stop after the ask refreshed the counters (it built the runtime):\n%s", record)
	}
}

// Review item 2: a panic in hook mode exits 0 with nothing on stdout, for
// `session event` and for the Codex Stop path of `session end`.
func TestHookPanicExitsZeroWithEmptyStdout(t *testing.T) {
	cfgPath, _, checkout := reflectFixture(t, "")
	saved := sessionMachineDir
	t.Cleanup(func() { sessionMachineDir = saved })
	sessionMachineDir = func() (string, error) { panic("injected\nfailure") }
	cases := map[string][]string{
		"session event": {"session", "event", "--hook", "claude", "--config", cfgPath},
		"codex stop":    {"session", "end", "--hook", "codex", "--config", cfgPath},
		"session start": {"session", "start", "--hook", "claude", "--config", cfgPath},
	}
	inputs := map[string]string{
		"session event": claudeHook(t, "cc-p1", checkout, "SessionStart", map[string]any{"source": "startup"}),
		"session start": claudeHook(t, "cc-p2", checkout, "SessionStart", map[string]any{"source": "startup"}),
		"codex stop":    hookPayload(t, map[string]any{"session_id": "cx-p1", "cwd": checkout, "hook_event_name": "Stop", "last_assistant_message": "Done."}),
	}
	for name, args := range cases {
		code, stdout, stderr := runWithInputForTest(t, inputs[name], args...)
		if code != 0 || stdout != "" {
			t.Errorf("%s: exit %d, stdout %q; want 0 and nothing", name, code, stdout)
		}
		if !strings.Contains(stderr, "internal error: injected failure") || strings.Count(strings.TrimSpace(stderr), "\n") > 1 {
			t.Errorf("%s: stderr = %q, want the one-line diagnostic", name, stderr)
		}
	}
}

func TestRunHookSafely(t *testing.T) {
	var stdout, stderr strings.Builder
	panicking := func(hook bool) func(io.Writer, *bool) int {
		return func(out io.Writer, hookMode *bool) int {
			*hookMode = hook
			fmt.Fprint(out, `{"decision":"block"`)
			panic("boom")
		}
	}

	hookCode := runHookSafely(&stdout, &stderr, panicking(true))
	manualCode := runHookSafely(&stdout, &stderr, panicking(false))
	okCode := runHookSafely(&stdout, &stderr, func(out io.Writer, _ *bool) int { fmt.Fprint(out, "ok"); return 0 })

	if hookCode != 0 || manualCode != 1 || okCode != 0 {
		t.Fatalf("codes = %d, %d, %d; want 0, 1, 0", hookCode, manualCode, okCode)
	}
	if stdout.String() != "ok" {
		t.Fatalf("stdout = %q, want only the output of the run that did not panic", stdout.String())
	}
}

// Review item 7: a native session id that is not a plain id is never put
// into the instruction; the stop passes.
func TestStopDoesNotAskWithAnUnsafeSessionID(t *testing.T) {
	cfgPath, dataDir, checkout := reflectFixture(t, "reflection:\n  min_tool_calls: 2\n")
	nativeID := `cc "quoted" id`
	claudeToolCalls(t, cfgPath, checkout, nativeID, 2)

	stdout := sendEvent(t, cfgPath, "claude", claudeHook(t, nativeID, checkout, "Stop", nil))

	if stdout != "" {
		t.Fatalf("stop printed %q", stdout)
	}
	if log := eventLogText(t, dataDir); strings.Contains(log, "reflection_asked") {
		t.Errorf("marker written for an unsafe id:\n%s", log)
	}
}

// Review item 11: the marker cannot be written while the log still reads
// (the log reached the read limit): no ask, exit 0, empty stdout, and the
// next stop does not ask either.
func TestStopDoesNotAskWhenTheMarkerCannotBeWritten(t *testing.T) {
	cfgPath, dataDir, checkout := reflectFixture(t, "reflection:\n  min_tool_calls: 2\n")
	claudeToolCalls(t, cfgPath, checkout, "cc-f1", 2)
	logs, _ := filepath.Glob(filepath.Join(dataDir, "index", "sessions", "ses-*.jsonl"))
	if len(logs) != 1 {
		t.Fatalf("event logs = %v", logs)
	}
	appendFile(t, logs[0], strings.Repeat(" ", 2*domain.MaxSessionLogBytes)+"\n")

	for range 2 {
		code, stdout, stderr := runWithInputForTest(t, claudeHook(t, "cc-f1", checkout, "Stop", nil),
			"session", "event", "--hook", "claude", "--config", cfgPath)
		if code != 0 || stdout != "" {
			t.Fatalf("stop = exit %d, stdout %q; want 0 and nothing", code, stdout)
		}
		if !strings.Contains(stderr, "reflection ask") {
			t.Errorf("stderr = %q, want the reflection ask diagnostic", stderr)
		}
	}
}

// Review item 11 / spec acceptance 4 through the session-start output, with
// quarantine on: one agent takeaway is absent while proposed, present once a
// person accepts it, absent again after retire.
func TestSessionStartLessonLifecycleWithQuarantine(t *testing.T) {
	cfgPath, dataDir, checkout := reflectFixture(t, "security:\n  quarantine_agent: true\n")
	lesson := seedLesson(t, dataDir, "Run them serially with one database", domain.TakeawayReviewerHuman)

	proposed := startContext(t, cfgPath, checkout, "cc-q1")
	moveLesson(t, dataDir, lesson.ID, domain.TakeawayReviewerHuman, domain.TakeawayAccepted)
	accepted := startContext(t, cfgPath, checkout, "cc-q2")
	moveLesson(t, dataDir, lesson.ID, domain.TakeawayReviewerHuman, domain.TakeawayRetired)
	retired := startContext(t, cfgPath, checkout, "cc-q3")

	if strings.Contains(proposed, lesson.ID) || strings.Contains(proposed, "## Lessons") {
		t.Errorf("proposed lesson shown:\n%s", proposed)
	}
	if !strings.Contains(accepted, "["+lesson.ID+"]") {
		t.Errorf("accepted lesson missing:\n%s", accepted)
	}
	if strings.Contains(retired, lesson.ID) {
		t.Errorf("retired lesson shown:\n%s", retired)
	}
}

// The ## Lessons block follows a real ## Backlog block (the project ideas).
func TestSessionStartLessonsFollowTheIdeas(t *testing.T) {
	cfgPath, dataDir, checkout := reflectFixture(t, "")
	addSessionIdeas(t, cfgPath, "Try the streaming parser on the large fixtures")
	lesson := seedLesson(t, dataDir, "Run them serially with one database", domain.TakeawayReviewerHuman, domain.TakeawayAccepted)

	out := startContext(t, cfgPath, checkout, "cc-i1")

	ideas, lessons := strings.Index(out, "## Backlog"), strings.Index(out, "## Lessons")
	if ideas < 0 || lessons < 0 || !strings.Contains(out, "["+lesson.ID+"]") {
		t.Fatalf("start context lacks ideas or lessons:\n%s", out)
	}
	if lessons < ideas {
		t.Errorf("lessons come before the ideas:\n%s", out)
	}
	if since := strings.Index(out, "## Since the latest handoff"); since >= 0 && since < lessons {
		t.Errorf("lessons come after the handoff section:\n%s", out)
	}
}
