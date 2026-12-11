package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/httpclient"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/machineid"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// `brain session event` in server mode (S4 §6.2): the per-tool hook uploads
// the event with the stored credential and, when the server answers 401,
// queues it in the outbox and prints the login hint on stderr only.

// seedServerSessionPointer leaves the pointer a session start writes, in the
// per-user directory of the server-mode CLI.
func seedServerSessionPointer(t *testing.T, cli outboxCLI, native string) string {
	t.Helper()
	id, err := domain.NewSessionID("claude", native, "01jd0000000000000000000001", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	log := fsstore.NewSessionLog(cli.machineDir)
	if err := log.WriteSessionPointer(context.Background(), "claude", native, ports.SessionPointer{SessionID: id, ProjectID: "demo"}); err != nil {
		t.Fatal(err)
	}
	return id
}

func toolHookInput(t *testing.T, native string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"session_id": native, "hook_event_name": "PostToolUse", "tool_name": "Bash",
		"tool_input": map[string]any{"command": "go test ./..."}, "tool_response": map[string]any{"ok": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func outboxKinds(t *testing.T, cli outboxCLI) []string {
	t.Helper()
	var kinds []string
	for _, file := range cli.entries(t) {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var entry struct {
			Kind string `json:"kind"`
			Path string `json:"path"`
		}
		if err := json.Unmarshal(raw, &entry); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, entry.Kind+" "+entry.Path)
	}
	return kinds
}

func TestSessionEventInServerModeQueuesOn401(t *testing.T) {
	// Arrange
	server := newOutboxServer(t)
	cli := newOutboxCLI(t, server)
	id := seedServerSessionPointer(t, cli, "s-ev1")
	server.fail(0, false, true)
	// Act
	code, stdout, stderr := runWithInputForTest(t, toolHookInput(t, "s-ev1"), "session", "event", "--hook", "claude", "--config", cli.cfgPath)
	// Assert
	if code != 0 || stdout != "" {
		t.Fatalf("session event: %d stdout %q stderr %q", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "login required") {
		t.Fatalf("stderr = %q, want the login hint", stderr)
	}
	kinds := outboxKinds(t, cli)
	if len(kinds) != 1 || kinds[0] != "events /v1/sessions/"+id+"/events" {
		t.Fatalf("outbox = %v", kinds)
	}
	raw, err := os.ReadFile(cli.entries(t)[0])
	if err != nil || strings.Contains(string(raw), "go test") {
		t.Fatalf("the queued event carries more than metadata: %s %v", raw, err)
	}
	// The event is kept in the local log too.
	events, err := fsstore.NewSessionLog(cli.machineDir).ReadSessionEvents(context.Background(), id, 0)
	if err != nil || len(events) != 1 || events[0].Kind != domain.SessionEventTool {
		t.Fatalf("local log = %+v, %v", events, err)
	}
}

func TestSessionEventInServerModeDoesNotQueueAForbiddenUpload(t *testing.T) {
	// Arrange: BRAIN_TOKEN is a plain API token, not bound to a machine.
	server := newOutboxServer(t)
	cli := newOutboxCLI(t, server)
	seedServerSessionPointer(t, cli, "s-ev2")
	// Act
	code, stdout, stderr := runWithInputForTest(t, toolHookInput(t, "s-ev2"), "session", "event", "--hook", "claude", "--config", cli.cfgPath)
	// Assert
	if code != 0 || stdout != "" || strings.Contains(stderr, "login required") {
		t.Fatalf("session event: %d stdout %q stderr %q", code, stdout, stderr)
	}
	if kinds := outboxKinds(t, cli); len(kinds) != 0 {
		t.Fatalf("a 403 was queued: %v", kinds)
	}
	logged, err := os.ReadFile(filepath.Join(cli.machineDir, "index", "hooks.log"))
	if err != nil || !strings.Contains(string(logged), "access denied") {
		t.Fatalf("hooks.log = %s, %v", logged, err)
	}
}

func TestSessionHookLogDirUsesMachineDirInServerMode(t *testing.T) {
	machineDir := t.TempDir()
	previous := sessionMachineDir
	sessionMachineDir = func() (string, error) { return machineDir, nil }
	t.Cleanup(func() { sessionMachineDir = previous })

	ignoredData := filepath.Join(t.TempDir(), "should-not-use")
	got := sessionHookLogDir(config.BrainConfig{Mode: config.ModeServer, DataDir: ignoredData})
	if got != machineDir {
		t.Fatalf("sessionHookLogDir(ModeServer) = %q, want %q", got, machineDir)
	}
	localDir := t.TempDir()
	if got := sessionHookLogDir(config.BrainConfig{Mode: config.ModeLocal, DataDir: localDir}); got != localDir {
		t.Fatalf("sessionHookLogDir(ModeLocal) = %q, want %q", got, localDir)
	}
}

func enrollOutboxCLI(t *testing.T, server *outboxServer) outboxCLI {
	t.Helper()
	return enrollOutboxCLIAt(t, server, server.url)
}

// enrollOutboxCLIAt enrols through baseURL (the server or a proxy in front of
// it); the stored credential is bound to that URL.
func enrollOutboxCLIAt(t *testing.T, server *outboxServer, baseURL string) outboxCLI {
	t.Helper()
	t.Setenv("BRAIN_CONFIG", "")
	t.Setenv("BRAIN_HOOK_OFF", "")
	t.Setenv("BRAIN_TOKEN", "")
	t.Setenv("BRAIN_SECRET_SERVER_TOKEN", "")

	machineDir := t.TempDir()
	previousDir := sessionMachineDir
	sessionMachineDir = func() (string, error) { return machineDir, nil }
	t.Cleanup(func() { sessionMachineDir = previousDir })

	secrets := newCLISecretStore()
	useSecretStore(t, secrets)
	previousSecrets := sessionSecrets
	sessionSecrets = func() ports.SecretStore { return secrets }
	t.Cleanup(func() { sessionSecrets = previousSecrets })

	checkout := filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	server.call(http.MethodPost, "/v1/projects", map[string]any{"id": "demo", "name": "Demo", "paths": []string{checkout}}, nil)

	machine, err := machineid.New(machineDir).Machine("testbox")
	if err != nil {
		t.Fatal(err)
	}
	client, err := httpclient.New(httpclient.Config{BaseURL: baseURL})
	if err != nil {
		t.Fatal(err)
	}
	authClient, err := httpclient.NewAuth(client, secrets)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authClient.EnrollWithPassword(context.Background(),
		ports.Credentials{Login: outboxTestLogin, Password: outboxTestPassword},
		ports.MachineEnrollment{Machine: domain.EnrolledMachine{ID: machine.ID, Name: "testbox", OS: "linux", Arch: "amd64"}},
	); err != nil {
		t.Fatalf("enroll: %v", err)
	}
	return outboxCLI{cfgPath: writeServerConfig(t, baseURL), machineDir: machineDir, checkout: checkout}
}

func TestSessionEventSameMicrosecondAcrossCLIInvocations(t *testing.T) {
	server := newOutboxServer(t)
	cli := enrollOutboxCLI(t, server)
	fixedAt := time.Date(2026, 12, 8, 12, 0, 0, 123456000, time.UTC)
	prevNow := sessionEventNow
	sessionEventNow = func() time.Time { return fixedAt }
	t.Cleanup(func() { sessionEventNow = prevNow })

	startInput, _ := json.Marshal(map[string]any{
		"session_id": "s-seq", "hook_event_name": "SessionStart", "source": "startup", "cwd": cli.checkout,
	})
	code, _, stderr := runWithInputForTest(t, string(startInput), "session", "event", "--hook", "claude", "--config", cli.cfgPath)
	if code != 0 || stderr != "" {
		t.Fatalf("start: %d %q", code, stderr)
	}
	for i := range 2 {
		promptInput, _ := json.Marshal(map[string]any{
			"session_id": "s-seq", "hook_event_name": "UserPromptSubmit", "prompt": "msg-" + string(rune('a'+i)), "cwd": cli.checkout,
		})
		code, stdout, stderr := runWithInputForTest(t, string(promptInput), "session", "event", "--hook", "claude", "--config", cli.cfgPath)
		if code != 0 || stdout != "" || stderr != "" {
			t.Fatalf("prompt %d: %d stdout=%q stderr=%q", i, code, stdout, stderr)
		}
	}
	ptr, ok := readServerSessionPointer(cli.machineDir, "claude", "s-seq")
	if !ok || ptr.LastSeq != fixedAt.UnixMicro()+2 {
		t.Fatalf("pointer = %+v %v, want LastSeq=%d", ptr, ok, fixedAt.UnixMicro()+2)
	}
	var listed struct {
		Items []ports.WorkSessionEvent `json:"items"`
	}
	server.call(http.MethodGet, "/v1/sessions/"+ptr.SessionID+"/events", nil, &listed)
	if len(listed.Items) != 3 {
		t.Fatalf("server events = %+v, want 3", listed.Items)
	}
	for i := range 3 {
		if want := fixedAt.UnixMicro() + int64(i); listed.Items[i].Seq != want {
			t.Fatalf("event %d seq = %d, want %d", i, listed.Items[i].Seq, want)
		}
	}
}

func TestSessionOfflineStartPromptEndReplaysToServer(t *testing.T) {
	server := newOutboxServer(t)
	cli := enrollOutboxCLI(t, server)

	// Warm up online once so projects.json caches checkout -> demo.
	warmInput, _ := json.Marshal(map[string]any{
		"session_id": "s-warm", "hook_event_name": "SessionStart", "source": "startup", "cwd": cli.checkout,
	})
	if code, _, stderr := runWithInputForTest(t, string(warmInput), "session", "event", "--hook", "claude", "--config", cli.cfgPath); code != 0 {
		t.Fatalf("warmup start: %d %q", code, stderr)
	}

	// Go offline: start -> prompt -> end.
	server.set(true, 0)
	startInput, _ := json.Marshal(map[string]any{
		"session_id": "s-offline", "hook_event_name": "SessionStart", "source": "startup", "cwd": cli.checkout,
	})
	code, _, stderr := runWithInputForTest(t, string(startInput), "session", "event", "--hook", "claude", "--config", cli.cfgPath)
	if code != 0 || !strings.Contains(stderr, "queued") {
		t.Fatalf("offline start: %d %q", code, stderr)
	}
	ptr, ok := readServerSessionPointer(cli.machineDir, "claude", "s-offline")
	if !ok || !domain.IsSessionID(ptr.SessionID) {
		t.Fatalf("pointer not written offline: %+v %v", ptr, ok)
	}

	promptInput, _ := json.Marshal(map[string]any{
		"session_id": "s-offline", "hook_event_name": "UserPromptSubmit", "prompt": "offline prompt", "cwd": cli.checkout,
	})
	if code, stdout, stderr := runWithInputForTest(t, string(promptInput), "session", "event", "--hook", "claude", "--config", cli.cfgPath); code != 0 || stdout != "" {
		t.Fatalf("offline prompt: %d stdout=%q stderr=%q", code, stdout, stderr)
	}

	endInput, _ := json.Marshal(map[string]any{
		"session_id": "s-offline", "hook_event_name": "SessionEnd", "reason": "exit",
		"last_assistant_message": "Finished offline.\nDecision: Queue session PUTs", "cwd": cli.checkout,
	})
	if code, _, stderr := runWithInputForTest(t, string(endInput), "session", "event", "--hook", "claude", "--config", cli.cfgPath); code != 0 || !strings.Contains(stderr, "queued") {
		t.Fatalf("offline end: %d %q", code, stderr)
	}

	kinds := outboxKinds(t, cli)
	if len(kinds) < 6 || kinds[0] != "session_put /v1/sessions/"+ptr.SessionID || kinds[1] != "events /v1/sessions/"+ptr.SessionID+"/events" {
		t.Fatalf("outbox order = %v, want session_put before events", kinds)
	}

	// Come back online and replay the outbox.
	server.set(false, 0)
	code, stdout, stderr := runForTest(t, "sync", "--outbox", "--json", "--config", cli.cfgPath)
	report := decodeSyncOutbox(t, stdout)
	if code != 0 || !report.Outbox || report.Left != 0 || report.Rejected != 0 || report.Sent != len(kinds) {
		t.Fatalf("sync --outbox: code=%d report=%+v stdout=%q stderr=%q", code, report, stdout, stderr)
	}
	if rejected, _ := filepath.Glob(filepath.Join(cli.machineDir, "outbox", "rejected", "*.json")); len(rejected) != 0 {
		t.Fatalf("rejected entries = %v, want empty", rejected)
	}

	var storedSession ports.WorkSession
	server.call(http.MethodGet, "/v1/sessions/"+ptr.SessionID, nil, &storedSession)
	if storedSession.Status != domain.SessionClosed || !strings.Contains(storedSession.Summary, "Finished offline") {
		t.Fatalf("replayed session = %+v", storedSession)
	}
	var eventsResp struct {
		Items []ports.WorkSessionEvent `json:"items"`
	}
	server.call(http.MethodGet, "/v1/sessions/"+ptr.SessionID+"/events", nil, &eventsResp)
	if len(eventsResp.Items) != 3 ||
		eventsResp.Items[0].Kind != domain.SessionEventStart ||
		eventsResp.Items[1].Kind != domain.SessionEventPrompt ||
		eventsResp.Items[2].Kind != domain.SessionEventEnd {
		t.Fatalf("replayed events = %+v", eventsResp.Items)
	}
}

func TestSessionStartCommandOfflineCreatesPointerAndReplays(t *testing.T) {
	server := newOutboxServer(t)
	cli := enrollOutboxCLI(t, server)

	// Warm up online once so projects.json caches checkout -> demo.
	warmInput, _ := json.Marshal(map[string]any{
		"session_id": "s-cmd-warm", "source": "startup", "cwd": cli.checkout,
	})
	if code, _, stderr := runWithInputForTest(t, string(warmInput), "session", "start", "--hook", "claude", "--config", cli.cfgPath); code != 0 {
		t.Fatalf("warmup session start: %d %q", code, stderr)
	}

	// Take the server offline and invoke `brain session start --hook claude` directly
	// (the exact command installed by claudeHookSpecs/codexHookSpecs).
	server.set(true, 0)
	startInput, _ := json.Marshal(map[string]any{
		"session_id": "s-cmd-off", "source": "startup", "cwd": cli.checkout,
	})
	code, stdout, stderr := runWithInputForTest(t, string(startInput), "session", "start", "--hook", "claude", "--config", cli.cfgPath)
	if code != 0 || !strings.Contains(stderr, "queued") || !strings.Contains(stdout, "s-cmd-off") {
		t.Fatalf("offline session start: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	ptr, ok := readServerSessionPointer(cli.machineDir, "claude", "s-cmd-off")
	if !ok || !domain.IsSessionID(ptr.SessionID) {
		t.Fatalf("pointer not created by session start: %+v %v", ptr, ok)
	}

	promptInput, _ := json.Marshal(map[string]any{
		"session_id": "s-cmd-off", "hook_event_name": "UserPromptSubmit", "prompt": "prompt offline", "cwd": cli.checkout,
	})
	if code, _, stderr := runWithInputForTest(t, string(promptInput), "session", "event", "--hook", "claude", "--config", cli.cfgPath); code != 0 {
		t.Fatalf("offline prompt: %d %q", code, stderr)
	}
	endInput, _ := json.Marshal(map[string]any{
		"session_id": "s-cmd-off", "reason": "exit", "last_assistant_message": "Done offline.", "cwd": cli.checkout,
	})
	if code, _, stderr := runWithInputForTest(t, string(endInput), "session", "end", "--hook", "claude", "--config", cli.cfgPath); code != 0 {
		t.Fatalf("offline end: %d %q", code, stderr)
	}

	kinds := outboxKinds(t, cli)
	if len(kinds) < 5 || kinds[0] != "session_put /v1/sessions/"+ptr.SessionID || kinds[1] != "events /v1/sessions/"+ptr.SessionID+"/events" {
		t.Fatalf("outbox order = %v, want session_put before events", kinds)
	}

	// Bring the server online and replay.
	server.set(false, 0)
	code, stdout, stderr = runForTest(t, "sync", "--outbox", "--json", "--config", cli.cfgPath)
	report := decodeSyncOutbox(t, stdout)
	if code != 0 || !report.Outbox || report.Left != 0 || report.Rejected != 0 || report.Sent != len(kinds) {
		t.Fatalf("sync --outbox: code=%d report=%+v stdout=%q stderr=%q", code, report, stdout, stderr)
	}
	var storedSession ports.WorkSession
	server.call(http.MethodGet, "/v1/sessions/"+ptr.SessionID, nil, &storedSession)
	if storedSession.Status != domain.SessionClosed {
		t.Fatalf("replayed session status = %s, want closed", storedSession.Status)
	}
	var eventsResp struct {
		Items []ports.WorkSessionEvent `json:"items"`
	}
	server.call(http.MethodGet, "/v1/sessions/"+ptr.SessionID+"/events", nil, &eventsResp)
	if len(eventsResp.Items) != 3 {
		t.Fatalf("replayed events = %+v, want 3", eventsResp.Items)
	}
}

func TestCloseSessionRecordDoesNotDuplicateEndEventWhenMutateFails(t *testing.T) {
	server := newOutboxServer(t)
	t.Setenv("BRAIN_CONFIG", "")
	t.Setenv("BRAIN_HOOK_OFF", "")
	t.Setenv("BRAIN_TOKEN", "")
	t.Setenv("BRAIN_SECRET_SERVER_TOKEN", "")

	machineDir := t.TempDir()
	previousDir := sessionMachineDir
	sessionMachineDir = func() (string, error) { return machineDir, nil }
	t.Cleanup(func() { sessionMachineDir = previousDir })

	secrets := newCLISecretStore()
	useSecretStore(t, secrets)
	previousSecrets := sessionSecrets
	sessionSecrets = func() ports.SecretStore { return secrets }
	t.Cleanup(func() { sessionSecrets = previousSecrets })

	checkout := filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	server.call(http.MethodPost, "/v1/projects", map[string]any{"id": "demo", "name": "Demo", "paths": []string{checkout}}, nil)

	// Proxy allows the first GET /v1/sessions/{id} (locate) and POST /events
	// (recording SessionEventEnd), then fails the second GET /v1/sessions/{id}
	// (inside MutateSession) with 503.
	var sessionGets atomic.Int32
	var targetSessionID string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && targetSessionID != "" && r.URL.Path == "/v1/sessions/"+targetSessionID {
			if sessionGets.Add(1) >= 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		server.handler.ServeHTTP(w, r)
	}))
	defer proxy.Close()

	machine, err := machineid.New(machineDir).Machine("testbox")
	if err != nil {
		t.Fatal(err)
	}
	client, err := httpclient.New(httpclient.Config{BaseURL: proxy.URL})
	if err != nil {
		t.Fatal(err)
	}
	authClient, err := httpclient.NewAuth(client, secrets)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authClient.EnrollWithPassword(context.Background(),
		ports.Credentials{Login: outboxTestLogin, Password: outboxTestPassword},
		ports.MachineEnrollment{Machine: domain.EnrolledMachine{ID: machine.ID, Name: "testbox", OS: "linux", Arch: "amd64"}},
	); err != nil {
		t.Fatal(err)
	}
	cli := outboxCLI{cfgPath: writeServerConfig(t, proxy.URL), machineDir: machineDir, checkout: checkout}

	startInput, _ := json.Marshal(map[string]any{
		"session_id": "s-nodup", "source": "startup", "cwd": cli.checkout,
	})
	if code, _, stderr := runWithInputForTest(t, string(startInput), "session", "start", "--hook", "claude", "--config", cli.cfgPath); code != 0 {
		t.Fatalf("proxy start: %d %q", code, stderr)
	}
	ptr, ok := readServerSessionPointer(cli.machineDir, "claude", "s-nodup")
	if !ok {
		t.Fatal("missing proxy session pointer")
	}
	targetSessionID = ptr.SessionID
	sessionGets.Store(0)

	endInput, _ := json.Marshal(map[string]any{
		"session_id": "s-nodup", "reason": "exit", "last_assistant_message": "Done.", "cwd": cli.checkout,
	})
	if code, _, stderr := runWithInputForTest(t, string(endInput), "session", "end", "--hook", "claude", "--config", cli.cfgPath); code != 0 {
		t.Fatalf("session end: %d %q", code, stderr)
	}

	// Local log must have exactly one start and one end event (no duplicate end).
	localEvents, err := fsstore.NewSessionLog(cli.machineDir).ReadSessionEvents(context.Background(), ptr.SessionID, 0)
	if err != nil {
		t.Fatal(err)
	}
	endCount := 0
	for _, ev := range localEvents {
		if ev.Kind == domain.SessionEventEnd {
			endCount++
		}
	}
	if endCount != 1 {
		t.Fatalf("local end events = %d, want 1 (%+v)", endCount, localEvents)
	}
	// Outbox must contain only the closing session_put, not a duplicate end event.
	kinds := outboxKinds(t, cli)
	if len(kinds) != 1 || kinds[0] != "session_put /v1/sessions/"+ptr.SessionID {
		t.Fatalf("outbox = %v, want single session_put", kinds)
	}

	// Replay succeeds and server has exactly 2 events (start + single end) and closed status.
	sessionGets.Store(-100)
	code, stdout, stderr := runForTest(t, "sync", "--outbox", "--json", "--config", cli.cfgPath)
	report := decodeSyncOutbox(t, stdout)
	if code != 0 || report.Left != 0 || report.Rejected != 0 || report.Sent != 1 {
		t.Fatalf("sync --outbox: code=%d report=%+v stdout=%q stderr=%q", code, report, stdout, stderr)
	}
	var eventsResp struct {
		Items []ports.WorkSessionEvent `json:"items"`
	}
	server.call(http.MethodGet, "/v1/sessions/"+ptr.SessionID+"/events", nil, &eventsResp)
	if len(eventsResp.Items) != 2 || eventsResp.Items[0].Kind != domain.SessionEventStart || eventsResp.Items[1].Kind != domain.SessionEventEnd {
		t.Fatalf("server events = %+v, want [start end]", eventsResp.Items)
	}
}

func TestCloseSessionOfflineSanitizesSummary(t *testing.T) {
	server := newOutboxServer(t)
	cli := enrollOutboxCLI(t, server)

	startInput, _ := json.Marshal(map[string]any{
		"session_id": "s-sanitize", "source": "startup", "cwd": cli.checkout,
	})
	if code, _, stderr := runWithInputForTest(t, string(startInput), "session", "start", "--hook", "claude", "--config", cli.cfgPath); code != 0 {
		t.Fatalf("session start: %d %q", code, stderr)
	}
	ptr, ok := readServerSessionPointer(cli.machineDir, "claude", "s-sanitize")
	if !ok {
		t.Fatal("missing pointer")
	}

	cfg, err := loadRequiredConfig(cli.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	opts := sessionOptions{
		hook:    "claude",
		cwd:     cli.checkout,
		cfgPath: cli.cfgPath,
		input:   hookInput{SessionID: "s-sanitize", Reason: "exit"},
		outbox:  &outboxTally{},
	}
	runtime, err := bootstrap.BuildWithOptions(cfg, sessionBuildOptions(opts))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = runtime.Close() }()

	server.set(true, 0)
	dirty := "first\x00part\xff\n<<<<<<< HEAD\nconflict\n=======\n>>>>>>> main\nlast line"
	cause := &ports.DeliveryError{Retry: true, Class: ports.OutboxClassUnreachable}
	if err := closeSessionOffline(context.Background(), runtime.App, cfg, app.Resolved{Project: domain.Project{ID: "demo"}, Path: cli.checkout}, opts, dirty, cause, false); err != nil {
		t.Fatalf("closeSessionOffline: %v", err)
	}

	// Replay queued entries and verify sanitized summary on the server.
	server.set(false, 0)
	code, stdout, stderr := runForTest(t, "sync", "--outbox", "--json", "--config", cli.cfgPath)
	report := decodeSyncOutbox(t, stdout)
	if code != 0 || report.Left != 0 || report.Rejected != 0 {
		t.Fatalf("sync --outbox: code=%d report=%+v stdout=%q stderr=%q", code, report, stdout, stderr)
	}
	var stored ports.WorkSession
	server.call(http.MethodGet, "/v1/sessions/"+ptr.SessionID, nil, &stored)
	want := "firstpart\nconflict\nlast line"
	if stored.Summary != want {
		t.Fatalf("sanitized summary = %q, want %q", stored.Summary, want)
	}
}
