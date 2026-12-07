package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const (
	outboxTestLogin    = "outbox-admin"
	outboxTestPassword = "outbox-test-password-1"
)

// outboxServer is a real brain API on a memory store behind a switch: down
// drops every connection without an answer, lose drops the answer of the
// next n handoff creates after the server committed them.
type outboxServer struct {
	t       *testing.T
	url     string
	token   string
	handler http.Handler
	mu      sync.Mutex
	down    bool
	lose    int
	// readStatus, when set, answers every read of a project collection
	// (records, state) with this status; dropCreates drops the connection of
	// every record create before the handler runs; unauthorized answers 401
	// to every authenticated request.
	readStatus   int
	dropCreates  bool
	unauthorized bool
}

var outboxCollectionRead = regexp.MustCompile(`^/v1/projects/[^/]+/[^/]+$`)

func (s *outboxServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	readStatus, dropCreates, unauthorized := s.readStatus, s.dropCreates, s.unauthorized
	s.mu.Unlock()
	switch {
	case unauthorized && r.Header.Get("Authorization") != "":
		w.WriteHeader(http.StatusUnauthorized)
		return
	case readStatus != 0 && r.Method == http.MethodGet && outboxCollectionRead.MatchString(r.URL.Path):
		w.WriteHeader(readStatus)
		return
	case dropCreates && r.Method == http.MethodPost && outboxCollectionRead.MatchString(r.URL.Path):
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
		return
	}
	s.mu.Lock()
	down := s.down
	lose := r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/handoffs") && s.lose > 0
	if lose {
		s.lose--
	}
	s.mu.Unlock()
	if !down && !lose {
		s.handler.ServeHTTP(w, r)
		return
	}
	if lose {
		s.handler.ServeHTTP(httptest.NewRecorder(), r)
	}
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		s.t.Errorf("hijack: %v", err)
		return
	}
	_ = conn.Close()
}

func (s *outboxServer) set(down bool, lose int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down, s.lose = down, lose
}

func (s *outboxServer) fail(readStatus int, dropCreates, unauthorized bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readStatus, s.dropCreates, s.unauthorized = readStatus, dropCreates, unauthorized
}

func newOutboxServer(t *testing.T) *outboxServer {
	t.Helper()
	store := httpapi.NewMemoryStore()
	params := auth.Argon2Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1}
	hash, err := auth.HashPassword(outboxTestPassword, params)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateUser(context.Background(), domain.User{
		Login: outboxTestLogin, DisplayName: "Admin", Role: domain.RoleAdmin, AuthSource: "local",
	}, hash); err != nil {
		t.Fatal(err)
	}
	api, err := httpapi.New(httpapi.Config{
		Secret: []byte(strings.Repeat("k", 32)), AccessTTL: 10 * time.Minute, RefreshTTL: time.Hour,
		PasswordParams: params, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	server := &outboxServer{t: t, handler: api.Handler()}
	ts := httptest.NewServer(server)
	t.Cleanup(func() {
		ts.Close()
		api.Close()
	})
	server.url = ts.URL
	var session struct {
		AccessToken string `json:"accessToken"`
	}
	server.call(http.MethodPost, "/v1/auth/login", map[string]string{"login": outboxTestLogin, "password": outboxTestPassword}, &session)
	if session.AccessToken == "" {
		t.Fatal("login returned no access token")
	}
	server.token = session.AccessToken
	return server
}

func (s *outboxServer) call(method, path string, body, out any) {
	s.t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, s.url+path, reader)
	req.Header.Set("Content-Type", "application/json")
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		s.t.Fatalf("%s %s: status %d", method, path, resp.StatusCode)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			s.t.Fatalf("decode %s: %v", path, err)
		}
	}
}

// count returns how many records of kind (handoffs, decisions) project holds.
func (s *outboxServer) count(project, kind string) int {
	s.t.Helper()
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	s.call(http.MethodGet, "/v1/projects/"+project+"/"+kind, nil, &list)
	return len(list.Items)
}

// outboxCLI is a server-mode brain config whose per-user directory, and so
// its outbox, is a temp dir.
type outboxCLI struct {
	cfgPath    string
	machineDir string
	checkout   string
}

func newOutboxCLI(t *testing.T, server *outboxServer) outboxCLI {
	t.Helper()
	t.Setenv("BRAIN_CONFIG", "")
	t.Setenv("BRAIN_HOOK_OFF", "")
	t.Setenv("BRAIN_TOKEN", server.token)
	machineDir := t.TempDir()
	previous := sessionMachineDir
	sessionMachineDir = func() (string, error) { return machineDir, nil }
	t.Cleanup(func() { sessionMachineDir = previous })
	checkout := filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	server.call(http.MethodPost, "/v1/projects", map[string]any{"id": "demo", "name": "Demo", "paths": []string{checkout}}, nil)
	return outboxCLI{cfgPath: writeServerConfig(t, server.url), machineDir: machineDir, checkout: checkout}
}

func (c outboxCLI) hook(t *testing.T, command string, fields map[string]string) (int, string) {
	t.Helper()
	fields["cwd"] = c.checkout
	raw, _ := json.Marshal(fields)
	code, _, stderr := runWithInputForTest(t, string(raw), "session", command, "--hook", "claude", "--config", c.cfgPath)
	return code, stderr
}

func (c outboxCLI) entries(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(c.machineDir, "outbox", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var queued []string
	for _, file := range files {
		if filepath.Base(file) != "projects.json" {
			queued = append(queued, file)
		}
	}
	return queued
}

func TestSessionEndQueuesWhileTheServerIsDownAndReplaysOnce(t *testing.T) {
	server := newOutboxServer(t)
	cli := newOutboxCLI(t, server)

	// A start while the server is reachable remembers the checkout.
	if code, stderr := cli.hook(t, "start", map[string]string{"session_id": "s-1", "source": "startup"}); code != 0 {
		t.Fatalf("session start: %d %s", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(cli.machineDir, "outbox", "projects.json")); err != nil {
		t.Fatalf("project hint not saved: %v", err)
	}

	server.set(true, 0)
	code, stderr := cli.hook(t, "end", map[string]string{
		"session_id":             "s-1",
		"last_assistant_message": "Done: shipped the parser.\nDecision: Keep the outbox per user",
	})
	if code != 0 || !strings.Contains(stderr, "server unreachable (unreachable); 2 writes queued") {
		t.Fatalf("session end while down: %d %q", code, stderr)
	}
	if queued := cli.entries(t); len(queued) != 2 {
		t.Fatalf("outbox = %v, want one decision and one handoff", queued)
	}
	for _, file := range cli.entries(t) {
		raw, _ := os.ReadFile(file)
		if strings.Contains(string(raw), server.token) || strings.Contains(string(raw), server.url) {
			t.Fatalf("outbox file %s carries the token or the server URL", file)
		}
	}
	hookLog, err := os.ReadFile(filepath.Join(cli.machineDir, "index", "hooks.log"))
	if err != nil || !strings.Contains(string(hookLog), "outbox.queued") {
		t.Fatalf("hooks.log = %q, %v", hookLog, err)
	}

	server.set(false, 0)
	code, stdout, stderr := runForTest(t, "sync", "--outbox", "--config", cli.cfgPath)
	if code != 0 || !strings.Contains(stdout, "outbox: sent 2, left 0, rejected 0") {
		t.Fatalf("sync --outbox: %d %q %q", code, stdout, stderr)
	}
	if handoffs, decisions := server.count("demo", "handoffs"), server.count("demo", "decisions"); handoffs != 1 || decisions != 1 {
		t.Fatalf("server holds %d handoffs and %d decisions, want 1 each", handoffs, decisions)
	}

	// A second replay changes nothing.
	code, stdout, _ = runForTest(t, "sync", "--outbox", "--json", "--config", cli.cfgPath)
	report := decodeSyncOutbox(t, stdout)
	if code != 0 || !report.Outbox || report.Sent != 0 || report.Left != 0 {
		t.Fatalf("second sync: %d %q", code, stdout)
	}
	if handoffs, decisions := server.count("demo", "handoffs"), server.count("demo", "decisions"); handoffs != 1 || decisions != 1 {
		t.Fatalf("second replay wrote again: %d handoffs, %d decisions", handoffs, decisions)
	}
}

func TestSessionEndLostAnswerCreatesOneRecord(t *testing.T) {
	server := newOutboxServer(t)
	cli := newOutboxCLI(t, server)

	// Every answer to a handoff create is lost after the commit, including the
	// one to net/http's own replay of the keyed request on a reused
	// connection, so the hook has to queue it.
	server.set(false, 100)
	code, stderr := cli.hook(t, "end", map[string]string{"session_id": "s-2", "last_assistant_message": "Done: fixed the cache."})
	if code != 0 || !strings.Contains(stderr, "1 write queued") {
		t.Fatalf("session end: %d %q", code, stderr)
	}
	if got, queued := server.count("demo", "handoffs"), cli.entries(t); got != 1 || len(queued) != 1 {
		t.Fatalf("after the lost answer: %d handoffs, outbox %v; want the committed one and one entry", got, queued)
	}
	server.set(false, 0)

	// The next session start replays whatever was queued; the key makes the
	// server answer with the stored handoff instead of a second one.
	if code, stderr := cli.hook(t, "start", map[string]string{"session_id": "s-3", "source": "startup"}); code != 0 {
		t.Fatalf("session start: %d %s", code, stderr)
	}
	if got := server.count("demo", "handoffs"); got != 1 {
		t.Fatalf("handoffs after replay = %d, want 1", got)
	}
	if queued := cli.entries(t); len(queued) != 0 {
		t.Fatalf("outbox not drained: %v", queued)
	}
}

func TestSessionEndSingleLostAnswerCreatesOneRecord(t *testing.T) {
	server := newOutboxServer(t)
	cli := newOutboxCLI(t, server)

	// One lost answer: whether net/http resends the keyed request or the hook
	// queues it, the server ends up with exactly one handoff.
	server.set(false, 1)
	if code, stderr := cli.hook(t, "end", map[string]string{"session_id": "s-6", "last_assistant_message": "Done: one loss."}); code != 0 {
		t.Fatalf("session end: %d %s", code, stderr)
	}
	if code, stderr := cli.hook(t, "start", map[string]string{"session_id": "s-7", "source": "startup"}); code != 0 {
		t.Fatalf("session start: %d %s", code, stderr)
	}
	if got, queued := server.count("demo", "handoffs"), cli.entries(t); got != 1 || len(queued) != 0 {
		t.Fatalf("%d handoffs, outbox %v; want 1 and empty", got, queued)
	}
}

func TestSessionEndWithoutAHintQueuesNothing(t *testing.T) {
	server := newOutboxServer(t)
	cli := newOutboxCLI(t, server)
	server.set(true, 0)

	code, stderr := cli.hook(t, "end", map[string]string{"session_id": "s-4", "last_assistant_message": "Done."})

	if code != 0 {
		t.Fatalf("a hook must not fail: %d %s", code, stderr)
	}
	if queued := cli.entries(t); len(queued) != 0 {
		t.Fatalf("queued without a resolved project: %v", queued)
	}
}

func TestSessionHookOffDoesNotQueue(t *testing.T) {
	server := newOutboxServer(t)
	cli := newOutboxCLI(t, server)
	if code, stderr := cli.hook(t, "start", map[string]string{"session_id": "s-5", "source": "startup"}); code != 0 {
		t.Fatalf("session start: %d %s", code, stderr)
	}
	t.Setenv("BRAIN_HOOK_OFF", "1")
	server.set(true, 0)

	cli.hook(t, "end", map[string]string{"session_id": "s-5", "last_assistant_message": "Done."})

	if queued := cli.entries(t); len(queued) != 0 {
		t.Fatalf("BRAIN_HOOK_OFF=1 queued %v", queued)
	}
}

func TestSyncOutboxOutsideServerMode(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	dataDir := filepath.Join(t.TempDir(), "brain")
	cfgPath := filepath.Join(dataDir, "brain.yaml")
	if code, _, stderr := runForTest(t, "init", "--mode", "local", "--data-dir", dataDir); code != 0 {
		t.Fatalf("init: %s", stderr)
	}

	code, stdout, _ := runForTest(t, "sync", "--outbox", "--config", cfgPath)
	var report jsonSyncOutbox
	if code != 0 || !strings.Contains(stdout, "no outbox in local mode") {
		t.Fatalf("sync --outbox in local mode: %d %q", code, stdout)
	}
	code, stdout, _ = runForTest(t, "sync", "--outbox", "--json", "--config", cfgPath)
	report = decodeSyncOutbox(t, stdout)
	if code != 0 || report.Outbox || report.Mode != "local" {
		t.Fatalf("sync --outbox --json in local mode: %d %q", code, stdout)
	}
	for _, conflict := range []string{"--status", "--push", "--watch"} {
		if code, _, _ := runForTest(t, "sync", "--outbox", conflict, "--config", cfgPath); code != 2 {
			t.Fatalf("sync --outbox %s exit %d, want 2", conflict, code)
		}
	}
}

func decodeSyncOutbox(t *testing.T, stdout string) jsonSyncOutbox {
	t.Helper()
	var envelope struct {
		Data jsonSyncOutbox `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
		t.Fatalf("decode %q: %v", stdout, err)
	}
	return envelope.Data
}

// requireReplayCreatesOnce replays the outbox with the server healthy and
// checks that each queued record exists exactly once.
func requireReplayCreatesOnce(t *testing.T, server *outboxServer, cli outboxCLI, handoffs, decisions int) {
	t.Helper()
	server.fail(0, false, false)
	server.set(false, 0)
	if code, stdout, stderr := runForTest(t, "sync", "--outbox", "--config", cli.cfgPath); code != 0 || !strings.Contains(stdout, "left 0") {
		t.Fatalf("sync --outbox: %d %q %q", code, stdout, stderr)
	}
	if gotH, gotD := server.count("demo", "handoffs"), server.count("demo", "decisions"); gotH != handoffs || gotD != decisions {
		t.Fatalf("server holds %d handoffs, %d decisions; want %d, %d", gotH, gotD, handoffs, decisions)
	}
}

func TestSessionEndQueuesWhenAReadBeforeTheCreateFails(t *testing.T) {
	server := newOutboxServer(t)
	cli := newOutboxCLI(t, server)
	server.fail(http.StatusServiceUnavailable, false, false)

	code, stderr := cli.hook(t, "end", map[string]string{
		"session_id": "s-r1", "last_assistant_message": "Done: reads failed.\nDecision: Queue records whose reads fail",
	})

	if code != 0 || !strings.Contains(stderr, "server answered 503 (http_503); 2 writes queued") {
		t.Fatalf("session end: %d %q", code, stderr)
	}
	if queued := cli.entries(t); len(queued) != 2 {
		t.Fatalf("outbox = %v, want the decision and the handoff once each", queued)
	}
	requireReplayCreatesOnce(t, server, cli, 1, 1)
}

func TestSessionEndQueuesWhenTheServerDiesBeforeTheCreate(t *testing.T) {
	server := newOutboxServer(t)
	cli := newOutboxCLI(t, server)
	server.fail(0, true, false)

	code, stderr := cli.hook(t, "end", map[string]string{
		"session_id": "s-r2", "last_assistant_message": "Done: died before the write.\nDecision: Queue records whose create fails",
	})

	if code != 0 || !strings.Contains(stderr, "2 writes queued") {
		t.Fatalf("session end: %d %q", code, stderr)
	}
	if queued := cli.entries(t); len(queued) != 2 {
		t.Fatalf("outbox = %v, want the decision and the handoff once each", queued)
	}
	requireReplayCreatesOnce(t, server, cli, 1, 1)
}

func TestSessionStartReportsALoginRequiredOutbox(t *testing.T) {
	server := newOutboxServer(t)
	cli := newOutboxCLI(t, server)
	if code, stderr := cli.hook(t, "start", map[string]string{"session_id": "s-a1", "source": "startup"}); code != 0 {
		t.Fatalf("session start: %d %s", code, stderr)
	}
	server.set(true, 0)
	if code, stderr := cli.hook(t, "end", map[string]string{"session_id": "s-a1", "last_assistant_message": "Done: auth later."}); code != 0 {
		t.Fatalf("session end: %d %s", code, stderr)
	}
	server.set(false, 0)
	server.fail(0, false, true)

	fields := map[string]string{"session_id": "s-a2", "source": "startup", "cwd": cli.checkout}
	raw, _ := json.Marshal(fields)
	code, stdout, stderr := runWithInputForTest(t, string(raw), "session", "start", "--hook", "claude", "--config", cli.cfgPath)

	if code != 0 || !strings.Contains(stderr, "1 write wait in the outbox; login required") || strings.Contains(stdout, "outbox") {
		t.Fatalf("session start: %d stdout %q stderr %q", code, stdout, stderr)
	}
	if queued := cli.entries(t); len(queued) != 1 {
		t.Fatalf("outbox = %v, want the handoff kept", queued)
	}
	code, stdout, _ = runForTest(t, "sync", "--outbox", "--config", cli.cfgPath)
	if code != 0 || !strings.Contains(stdout, "stopped by auth (login required)") || !strings.Contains(stdout, "run brain login") {
		t.Fatalf("sync --outbox: %d %q", code, stdout)
	}
}

func TestSessionEndReportsDroppedEntries(t *testing.T) {
	server := newOutboxServer(t)
	cli := newOutboxCLI(t, server)
	if code, stderr := cli.hook(t, "start", map[string]string{"session_id": "s-d1", "source": "startup"}); code != 0 {
		t.Fatalf("session start: %d %s", code, stderr)
	}
	// Fill the queue to its 500-entry limit with old files.
	queue := filepath.Join(cli.machineDir, "outbox")
	base := time.Now().Add(-time.Hour)
	for i := range 500 {
		id, err := domain.NewULID(base.Add(time.Duration(i) * time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(queue, id+".json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	server.set(true, 0)

	code, stderr := cli.hook(t, "end", map[string]string{"session_id": "s-d1", "last_assistant_message": "Done: full queue.\nDecision: Drop the oldest entries first"})

	if code != 0 || !strings.Contains(stderr, "2 writes queued") || !strings.Contains(stderr, "dropped 2 oldest queued entries") {
		t.Fatalf("session end: %d %q", code, stderr)
	}
}
