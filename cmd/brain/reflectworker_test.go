package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/daemon"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const workerStubModel = "stub-worker-model"

// workerStub answers every request with answer(sessionID) and counts calls.
type workerStub struct {
	mu     sync.Mutex
	calls  int
	answer func(sessionID string) string
}

func (s *workerStub) Generate(_ context.Context, req ports.TextRequest) (ports.TextResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	var doc struct {
		Pack struct {
			Session struct {
				ID string `json:"id"`
			} `json:"session"`
		} `json:"pack"`
	}
	if err := json.Unmarshal([]byte(req.Prompt), &doc); err != nil {
		return ports.TextResponse{}, &ports.GeneratorError{Kind: ports.GeneratorBlocked, Message: "bad prompt"}
	}
	return ports.TextResponse{Text: s.answer(doc.Pack.Session.ID), Model: workerStubModel}, nil
}

func (s *workerStub) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func validWorkerAnswer(sessionID string) string {
	return `{"outcome":"partial","outcome_note":"The parser fix landed but one test still fails.","takeaways":[` +
		`{"polarity":"negative","category":"verification","trigger":"Running the full test suite after a parser change",` +
		`"recommendation":"Run the parser package tests first and fix them before the full suite",` +
		`"evidence":[{"kind":"session","id":"` + sessionID + `"}]}]}`
}

// workerFixture is a local brain in worker mode with one closed Claude
// session at capture level excerpt, the worker clock an hour later, and a
// stub provider.
func workerFixture(t *testing.T, answer func(string) string) (cfgPath, dataDir string, stub *workerStub) {
	t.Helper()
	cfgPath, dataDir, checkout := sessionEventFixture(t, "excerpt")
	appendFile(t, cfgPath, "reflection:\n  mode: worker\n  min_tool_calls: 1\n  provider:\n"+
		"    kind: openai-compatible\n    base_url: http://127.0.0.1:11434/v1\n    model: configured-model\n")
	payload := func(event string, extra map[string]any) string {
		fields := map[string]any{"session_id": "cc-worker", "cwd": checkout, "transcript_path": "", "hook_event_name": event}
		for k, v := range extra {
			fields[k] = v
		}
		return hookPayload(t, fields)
	}
	sendEvent(t, cfgPath, "claude", payload("SessionStart", map[string]any{"source": "startup", "model": "test-model"}))
	sendEvent(t, cfgPath, "claude", payload("UserPromptSubmit", map[string]any{"prompt": "please fix the parser"}))
	sendEvent(t, cfgPath, "claude", payload("PostToolUse", map[string]any{"tool_name": "Bash",
		"tool_input": map[string]any{"command": "go build ./..."}, "tool_response": map[string]any{"stdout": "ok"}}))
	sendEvent(t, cfgPath, "claude", payload("PostToolUseFailure", map[string]any{"tool_name": "Bash",
		"tool_input": map[string]any{"command": "go test ./..."}, "error": "Exit code 1"}))
	sendEvent(t, cfgPath, "claude", payload("SessionEnd", map[string]any{"reason": "prompt_input_exit"}))

	previousNow, previousFactory := reflectWorkerNow, reflectGeneratorFactory
	t.Cleanup(func() { reflectWorkerNow, reflectGeneratorFactory = previousNow, previousFactory })
	reflectWorkerNow = func() time.Time { return time.Now().Add(time.Hour) }
	stub = &workerStub{answer: answer}
	reflectGeneratorFactory = func(context.Context, config.ReflectionProviderConfig, ports.SecretStore) (ports.TextGenerator, error) {
		return stub, nil
	}
	return cfgPath, dataDir, stub
}

func takeawayFiles(t *testing.T, dataDir string) []string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dataDir, "projects", "demo", "takeaways", "*.md"))
	return files
}

// Spec S2 acceptance 6 (first half): the worker with a stub provider stores
// takeaways for a fixture session, origin worker, with the provider's model.
func TestReflectWorkerReflectsAFixtureSession(t *testing.T) {
	cfgPath, dataDir, stub := workerFixture(t, validWorkerAnswer)

	code, stdout, stderr := runForTest(t, "reflect", "worker", "--json", "--config", cfgPath)

	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	var report struct {
		Candidates int `json:"candidates"`
		Reflected  int `json:"reflected"`
		Created    int `json:"created"`
		Calls      int `json:"provider_calls"`
		BudgetUsed int `json:"budget_used"`
		Limit      int `json:"budget_limit"`
		Sessions   []struct {
			SessionID string `json:"session_id"`
			Result    string `json:"result"`
		} `json:"sessions"`
	}
	if err := decodeWorkerData(stdout, &report); err != nil {
		t.Fatalf("json: %v\n%s", err, stdout)
	}
	if report.Candidates != 1 || report.Reflected != 1 || report.Created != 1 || report.Calls != 1 ||
		report.BudgetUsed != 1 || report.Limit != config.DefaultReflectionDailyBudgetCalls || report.Sessions[0].Result != "reflected" {
		t.Fatalf("report = %s", stdout)
	}
	files := takeawayFiles(t, dataDir)
	if len(files) != 1 {
		t.Fatalf("takeaway files = %v", files)
	}
	raw, _ := os.ReadFile(files[0])
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	for _, want := range []string{"origin: worker", "model: " + workerStubModel, "status: proposed"} {
		if !strings.Contains(text, want) {
			t.Errorf("takeaway lacks %q:\n%s", want, text)
		}
	}
	if session := readOnlySession(t, dataDir); !strings.Contains(session, "outcome: partial") {
		t.Errorf("outcome not stored:\n%s", session)
	}
	code, stdout, _ = runForTest(t, "reflect", "worker", "--config", cfgPath)
	if code != 0 || !strings.Contains(stdout, "0 candidates") || stub.count() != 1 {
		t.Errorf("second pass exit %d calls %d:\n%s", code, stub.count(), stdout)
	}
}

// Spec S2 acceptance 6 (second half): invalid JSON twice marks the session
// failed and writes nothing; the next pass makes no call; --retry-failed
// picks it again.
func TestReflectWorkerMarksInvalidAnswersAndRetriesOnRequest(t *testing.T) {
	cfgPath, dataDir, stub := workerFixture(t, func(string) string { return "not JSON at all" })

	code, stdout, stderr := runForTest(t, "reflect", "worker", "--config", cfgPath)

	if code != 0 || stub.count() != 2 || !strings.Contains(stdout, "1 failed (marked)") {
		t.Fatalf("exit %d calls %d: %s %s", code, stub.count(), stdout, stderr)
	}
	if files := takeawayFiles(t, dataDir); len(files) != 0 {
		t.Errorf("takeaways written: %v", files)
	}
	if session := readOnlySession(t, dataDir); strings.Contains(session, "outcome:") {
		t.Errorf("an outcome was stored:\n%s", session)
	}
	if !strings.Contains(eventLogText(t, dataDir), `"e":"reflection_failed"`) {
		t.Error("the reflection_failed marker is missing")
	}
	if code, _, _ := runForTest(t, "reflect", "worker", "--config", cfgPath); code != 0 || stub.count() != 2 {
		t.Fatalf("next pass exit %d calls %d; want no call", code, stub.count())
	}
	stub.answer = validWorkerAnswer
	code, stdout, stderr = runForTest(t, "reflect", "worker", "--retry-failed", "--config", cfgPath)
	if code != 0 || !strings.Contains(stdout, "1 reflected") || len(takeawayFiles(t, dataDir)) != 1 {
		t.Errorf("--retry-failed exit %d: %s %s", code, stdout, stderr)
	}
}

func TestReflectWorkerDryRunMakesNoCallAndNoWrite(t *testing.T) {
	cfgPath, dataDir, stub := workerFixture(t, validWorkerAnswer)
	before := readOnlySession(t, dataDir)

	code, stdout, stderr := runForTest(t, "reflect", "worker", "--dry-run", "--json", "--config", cfgPath)

	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	var plan struct {
		DryRun     bool `json:"dry_run"`
		Candidates []struct {
			SessionID string `json:"session_id"`
			Harness   string `json:"harness"`
			ToolCalls int    `json:"tool_calls"`
		} `json:"candidates"`
	}
	if err := decodeWorkerData(stdout, &plan); err != nil || !plan.DryRun || len(plan.Candidates) != 1 ||
		plan.Candidates[0].Harness != "claude" || plan.Candidates[0].ToolCalls != 2 {
		t.Fatalf("plan = %s (%v)", stdout, err)
	}
	if stub.count() != 0 || len(takeawayFiles(t, dataDir)) != 0 || readOnlySession(t, dataDir) != before {
		t.Errorf("dry run called %d times or wrote", stub.count())
	}
	if _, err := os.Stat(filepath.Join(dataDir, "agent", "reflection.json")); err == nil {
		t.Error("dry run wrote the state file")
	}
}

func TestReflectWorkerIsDisabledOutsideWorkerMode(t *testing.T) {
	cfgPath, _, _ := sessionEventFixture(t, "excerpt")

	code, _, stderr := runForTest(t, "reflect", "worker", "--config", cfgPath)

	if code != 2 || !strings.Contains(stderr, "reflection worker is disabled") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if code, _, _ := runForTest(t, "reflect", "worker", "--limit", "0", "--config", cfgPath); code != 2 {
		t.Errorf("--limit 0 exit %d, want 2", code)
	}
}

func TestReflectWorkerReportsAlreadyRunning(t *testing.T) {
	cfgPath, dataDir, stub := workerFixture(t, validWorkerAnswer)
	stateDir, err := daemon.StateDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	release, err := daemon.TryLock(filepath.Join(stateDir, reflectionLockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release() }()

	code, stdout, stderr := runForTest(t, "reflect", "worker", "--config", cfgPath)

	if code != 1 || !strings.Contains(stderr, "already running") || stub.count() != 0 || !strings.Contains(stdout, "stopped: already_running") {
		t.Fatalf("exit %d calls %d: %s %s", code, stub.count(), stdout, stderr)
	}
}

func TestReflectionRunnerForFollowsTheMode(t *testing.T) {
	cfgPath, _, stub := workerFixture(t, validWorkerAnswer)
	cfg, err := loadRequiredConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := bootstrap.Build(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = runtime.Close() }()

	runner, notStarted := reflectionRunnerFor(cfg, runtime.App, runtime.Secrets, io.Discard)
	agentMode := cfg
	agentMode.Reflection.Mode = config.ReflectionModeAgent
	off, offCode := reflectionRunnerFor(agentMode, runtime.App, runtime.Secrets, io.Discard)
	broken := cfg
	broken.DataDir = filepath.Join(t.TempDir(), "missing")
	var warning strings.Builder
	none, brokenCode := reflectionRunnerFor(broken, runtime.App, runtime.Secrets, &warning)

	if runner == nil || notStarted != "" || off != nil || offCode != "" {
		t.Fatalf("runner %v (%q), agent mode %v (%q)", runner, notStarted, off, offCode)
	}
	if none != nil || brokenCode != "state_dir" || !strings.Contains(warning.String(), "reflection worker not started") {
		t.Fatalf("a setup failure: runner %v code %q warning %q", none, brokenCode, warning.String())
	}
	report, err := runner.RunReflection(context.Background())
	if err != nil || report.Reflected != 1 || len(report.SessionIDs) != 1 || stub.count() != 1 {
		t.Fatalf("report %+v err %v", report, err)
	}
}

func TestSessionEventRejectsTheWorkerMarker(t *testing.T) {
	cfgPath, _, _ := sessionEventFixture(t, "")

	code, _, _ := runWithInputForTest(t, "{}", "session", "event", "--hook", "claude", "--event", "reflection_failed", "--config", cfgPath)

	if code != 2 {
		t.Errorf("--event reflection_failed exit %d, want 2", code)
	}
	if _, ok := resolveSessionEvent("claude", "reflection_failed", ""); ok {
		t.Error("resolveSessionEvent accepted reflection_failed")
	}
}

// decodeWorkerData reads the data object of a --json envelope.
func decodeWorkerData(stdout string, into any) error {
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
		return err
	}
	return json.Unmarshal(envelope.Data, into)
}
