package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpclient"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// scriptedServer answers each request with the status its script returns
// for the request number (1-based) and records the summaries it received.
type scriptedServer struct {
	mu        sync.Mutex
	script    func(n int) int
	delay     time.Duration
	summaries []string
	keys      []string
}

func (s *scriptedServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body struct {
		Summary string `json:"summary"`
		Title   string `json:"title"`
	}
	_ = json.Unmarshal(raw, &body)
	if s.delay > 0 {
		time.Sleep(s.delay)
	}
	s.mu.Lock()
	s.summaries = append(s.summaries, body.Summary+body.Title)
	s.keys = append(s.keys, r.Header.Get("Idempotency-Key"))
	n := len(s.summaries)
	s.mu.Unlock()
	status := http.StatusCreated
	if s.script != nil {
		status = s.script(n)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"id":"x","projectId":"p","revision":1}`))
}

func (s *scriptedServer) received() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.summaries...)
}

type outboxFixture struct {
	app    *app.App
	client *httpclient.Client
	outbox *httpclient.FileOutbox
	server *scriptedServer
}

func newOutboxFixture(t *testing.T, server *scriptedServer) outboxFixture {
	t.Helper()
	ts := httptest.NewServer(server)
	t.Cleanup(ts.Close)
	client, err := httpclient.New(httpclient.Config{BaseURL: ts.URL, Token: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	outbox := httpclient.NewFileOutbox(t.TempDir())
	client.SetOutbox(outbox, true)
	a := app.New(config.BrainConfig{Mode: config.ModeServer, ServerURL: ts.URL}, app.Dependencies{
		Store:  client,
		Outbox: app.OutboxDependencies{Queue: outbox, Projects: outbox, Sender: client, Records: client},
	})
	return outboxFixture{app: a, client: client, outbox: outbox, server: server}
}

func (f outboxFixture) queue(t *testing.T, summaries ...string) {
	t.Helper()
	for _, summary := range summaries {
		if _, err := f.client.QueueHandoff(domain.Handoff{ProjectID: "p", Summary: summary}); err != nil {
			t.Fatal(err)
		}
	}
}

func (f outboxFixture) left(t *testing.T) []ports.OutboxEntry {
	t.Helper()
	entries, _, err := f.outbox.List()
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestReplayOutboxSendsInOrderAndDeletesAfter2xx(t *testing.T) {
	f := newOutboxFixture(t, &scriptedServer{})
	f.queue(t, "s1", "s2", "s3")

	result, err := f.app.ReplayOutbox(context.Background(), app.OutboxReplayOptions{})

	if err != nil || result.Sent != 3 || result.Left != 0 || result.StoppedBy != "" {
		t.Fatalf("ReplayOutbox = %+v, %v", result, err)
	}
	if got := strings.Join(f.server.received(), ","); got != "s1,s2,s3" {
		t.Fatalf("order = %s", got)
	}
	if len(f.left(t)) != 0 {
		t.Fatal("sent entries stay queued")
	}
	again, err := f.app.ReplayOutbox(context.Background(), app.OutboxReplayOptions{})
	if err != nil || again.Sent != 0 || len(f.server.received()) != 3 {
		t.Fatalf("second replay = %+v, %v", again, err)
	}
	if _, err := os.Stat(filepath.Join(f.outbox.Dir(), ".replay.lock")); !os.IsNotExist(err) {
		t.Fatalf("replay left its lock behind: %v", err)
	}
}

func TestReplayOutboxStopsAtFirstFailure(t *testing.T) {
	f := newOutboxFixture(t, &scriptedServer{script: func(n int) int {
		if n == 2 {
			return http.StatusServiceUnavailable
		}
		return http.StatusCreated
	}})
	f.queue(t, "s1", "s2", "s3")

	result, err := f.app.ReplayOutbox(context.Background(), app.OutboxReplayOptions{})

	if err != nil || result.Sent != 1 || result.Left != 2 || result.StoppedBy != "http_503" {
		t.Fatalf("ReplayOutbox = %+v, %v", result, err)
	}
	if got := strings.Join(f.server.received(), ","); got != "s1,s2" {
		t.Fatalf("requests = %s; the third entry must wait", got)
	}
	left := f.left(t)
	if len(left) != 2 || left[0].Attempts != 1 || left[0].LastError != "http_503" || left[1].Attempts != 0 {
		t.Fatalf("left = %+v", left)
	}
	// The next replay resumes with the same entry and the same key.
	firstKey := f.server.keys[1]
	if _, err := f.app.ReplayOutbox(context.Background(), app.OutboxReplayOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.server.received(), ","); got != "s1,s2,s2,s3" || f.server.keys[2] != firstKey {
		t.Fatalf("resume = %s, keys %v", got, f.server.keys)
	}
}

func TestReplayOutboxMovesRejectedEntriesAside(t *testing.T) {
	f := newOutboxFixture(t, &scriptedServer{script: func(n int) int {
		if n == 2 {
			return http.StatusBadRequest
		}
		return http.StatusCreated
	}})
	f.queue(t, "s1", "s2", "s3")

	result, err := f.app.ReplayOutbox(context.Background(), app.OutboxReplayOptions{})

	if err != nil || result.Sent != 2 || len(result.Rejected) != 1 || result.Left != 0 {
		t.Fatalf("ReplayOutbox = %+v, %v", result, err)
	}
	if result.Rejected[0].Class != "invalid" || result.Rejected[0].Kind != ports.OutboxHandoff {
		t.Fatalf("rejected = %+v", result.Rejected)
	}
	moved, _ := filepath.Glob(filepath.Join(f.outbox.Dir(), "rejected", "*.json"))
	if len(moved) != 1 || len(f.left(t)) != 0 {
		t.Fatalf("rejected files = %v, left %d", moved, len(f.left(t)))
	}
}

func TestReplayOutboxLeavesOtherServersAndCorruptFiles(t *testing.T) {
	f := newOutboxFixture(t, &scriptedServer{})
	f.queue(t, "mine")
	if _, err := f.outbox.Enqueue(ports.OutboxEntry{
		Server: "sha256:another-server", Method: "POST", Path: "/v1/projects/p/handoffs",
		Body: []byte(`{"summary":"theirs"}`), IdempotencyKey: "k-other", Kind: ports.OutboxHandoff,
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.outbox.Dir(), "01zzzzzzzzzzzzzzzzzzzzzzzz.json"), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := f.app.ReplayOutbox(context.Background(), app.OutboxReplayOptions{})

	if err != nil || result.Sent != 1 || result.OtherServer != 1 || len(result.Problems) != 1 {
		t.Fatalf("ReplayOutbox = %+v, %v", result, err)
	}
	if got := strings.Join(f.server.received(), ","); got != "mine" {
		t.Fatalf("sent = %s", got)
	}
	left := f.left(t)
	if len(left) != 1 || left[0].IdempotencyKey != "k-other" {
		t.Fatalf("left = %+v", left)
	}
	if _, err := os.Stat(filepath.Join(f.outbox.Dir(), "01zzzzzzzzzzzzzzzzzzzzzzzz.json")); err != nil {
		t.Fatalf("a corrupt file must stay for inspection: %v", err)
	}
}

func TestConcurrentReplaysSendEachEntryOnce(t *testing.T) {
	f := newOutboxFixture(t, &scriptedServer{delay: 20 * time.Millisecond})
	f.queue(t, "a", "b", "c", "d", "e")

	var wg sync.WaitGroup
	results := make([]app.OutboxReplayResult, 4)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			result, err := f.app.ReplayOutbox(context.Background(), app.OutboxReplayOptions{})
			if err != nil {
				t.Error(err)
			}
			results[i] = result
		}(i)
	}
	wg.Wait()

	sent := 0
	for _, result := range results {
		sent += result.Sent
	}
	keys := map[string]bool{}
	for _, key := range f.server.keys {
		keys[key] = true
	}
	if sent != 5 || len(f.server.keys) != 5 || len(keys) != 5 || len(f.left(t)) != 0 {
		t.Fatalf("sent %d, requests %d, distinct keys %d, left %d", sent, len(f.server.keys), len(keys), len(f.left(t)))
	}
}

func TestReplayOutboxRespectsItsBudgetWhenTheServerHangs(t *testing.T) {
	release := make(chan struct{})
	hanging := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		hanging.Close()
	})
	client, err := httpclient.New(httpclient.Config{BaseURL: hanging.URL, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	outbox := httpclient.NewFileOutbox(t.TempDir())
	client.SetOutbox(outbox, true)
	a := app.New(config.BrainConfig{Mode: config.ModeServer}, app.Dependencies{
		Outbox: app.OutboxDependencies{Queue: outbox, Projects: outbox, Sender: client, Records: client},
	})
	for _, summary := range []string{"a", "b"} {
		if _, err := client.QueueHandoff(domain.Handoff{ProjectID: "p", Summary: summary}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	started := time.Now()
	result, err := a.ReplayOutbox(ctx, app.OutboxReplayOptions{RequestTimeout: 1500 * time.Millisecond})
	elapsed := time.Since(started)

	if err != nil || result.Sent != 0 || result.Left != 2 || result.StoppedBy != "timeout" {
		t.Fatalf("ReplayOutbox = %+v, %v", result, err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("replay took %s, budget 3s", elapsed)
	}
	entries, _, _ := outbox.List()
	if len(entries) != 2 {
		t.Fatalf("left = %d", len(entries))
	}
}

func TestOutboxIsUnsupportedOutsideServerMode(t *testing.T) {
	a := app.New(config.BrainConfig{Mode: config.ModeLocal}, app.Dependencies{})
	if _, err := a.ReplayOutbox(context.Background(), app.OutboxReplayOptions{}); !errors.Is(err, domain.ErrUnsupported) {
		t.Fatalf("ReplayOutbox = %v", err)
	}
	if a.OutboxEnabled() {
		t.Fatal("OutboxEnabled in local mode")
	}
	if retry, _ := a.OutboxRetryable(errors.New("x")); retry {
		t.Fatal("OutboxRetryable in local mode")
	}
}

func TestQueueOfflineRedactsAndValidates(t *testing.T) {
	f := newOutboxFixture(t, &scriptedServer{})
	secret := "ghp_" + strings.Repeat("A1b2C3d4", 5)
	result, err := f.app.QueueOffline([]app.DecisionInput{{
		ProjectID: "p", Title: "Use the token " + secret, Status: domain.DecisionProposed,
	}}, &app.HandoffInput{ProjectID: "p", Summary: "[auto] done with " + secret})
	if err != nil || result.Queued != 2 {
		t.Fatalf("QueueOffline = %+v, %v", result, err)
	}
	for _, entry := range f.left(t) {
		if strings.Contains(string(entry.Body), secret) {
			t.Fatalf("queued body carries the secret: %s", entry.Body)
		}
	}
	if len(f.server.received()) != 0 {
		t.Fatal("QueueOffline must not send")
	}
	if _, err := f.app.QueueOffline([]app.DecisionInput{{ProjectID: "p", Title: ""}}, nil); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("invalid decision = %v", err)
	}
	if len(f.left(t)) != 2 {
		t.Fatal("an invalid batch must queue nothing")
	}
}

func TestOfflineProjectUsesTheLongestRememberedCheckout(t *testing.T) {
	f := newOutboxFixture(t, &scriptedServer{})
	root := t.TempDir()
	outer := filepath.Join(root, "work")
	inner := filepath.Join(outer, "inner")
	for _, item := range []struct{ path, id string }{{outer, "outer"}, {inner, "inner"}} {
		if err := f.app.RememberProjectPath(app.Resolved{Project: domain.Project{ID: item.id}, Path: item.path}); err != nil {
			t.Fatal(err)
		}
	}
	for dir, want := range map[string]string{
		filepath.Join(inner, "pkg"): "inner",
		filepath.Join(outer, "doc"): "outer",
	} {
		target, ok := f.app.OfflineProject(dir)
		if !ok || target.Project.ID != want {
			t.Fatalf("OfflineProject(%s) = %+v, %v; want %s", dir, target, ok, want)
		}
	}
	if _, ok := f.app.OfflineProject(filepath.Join(root, "elsewhere")); ok {
		t.Fatal("an unknown checkout resolved offline")
	}
}

// plantEntryFile writes a queue file directly, as a tampered or old entry.
func plantEntryFile(t *testing.T, f outboxFixture, created time.Time, fields map[string]any) string {
	t.Helper()
	id, err := domain.NewULID(created)
	if err != nil {
		t.Fatal(err)
	}
	file := map[string]any{
		"version": 1, "id": id, "created_at": created.UTC(), "server": f.client.OutboxServer(),
		"method": "POST", "path": "/v1/projects/p/handoffs", "body": map[string]string{"summary": "planted"},
		"idempotency_key": "k-" + strings.ToLower(id), "kind": "handoff", "attempts": 0,
	}
	for key, value := range fields {
		file[key] = value
	}
	raw, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.outbox.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.outbox.Dir(), id+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestReplayOutboxRejectsTamperedEntriesWithoutSending(t *testing.T) {
	f := newOutboxFixture(t, &scriptedServer{})
	base := time.Now().Add(-time.Minute)
	tampered := map[string]map[string]any{
		"method":  {"method": "DELETE"},
		"path":    {"path": "/v1/users"},
		"kind":    {"kind": "decision"},
		"dotdot":  {"path": "/v1/projects/../handoffs"},
		"encoded": {"path": "/v1/projects/a%2Fb/handoffs"},
		"events":  {"kind": "events"},
		"unknown": {"kind": "tool"},
	}
	i := 0
	for _, fields := range tampered {
		plantEntryFile(t, f, base.Add(time.Duration(i)*time.Millisecond), fields)
		i++
	}
	f.queue(t, "honest")

	result, err := f.app.ReplayOutbox(context.Background(), app.OutboxReplayOptions{})

	if err != nil || result.Sent != 1 || len(result.Rejected) != len(tampered) {
		t.Fatalf("ReplayOutbox = %+v, %v", result, err)
	}
	for _, rejected := range result.Rejected {
		if rejected.Class != ports.OutboxClassNotAllowed {
			t.Fatalf("rejected = %+v, want not_allowed", rejected)
		}
	}
	if got := strings.Join(f.server.received(), ","); got != "honest" {
		t.Fatalf("sent %q; a tampered entry reached the server", got)
	}
	moved, _ := filepath.Glob(filepath.Join(f.outbox.Dir(), "rejected", "*.json"))
	if len(moved) != len(tampered) || len(f.left(t)) != 0 {
		t.Fatalf("rejected files %d, left %d", len(moved), len(f.left(t)))
	}
}

func TestReplayOutboxStopsOnAuthAndKeepsTheRest(t *testing.T) {
	f := newOutboxFixture(t, &scriptedServer{script: func(int) int { return http.StatusUnauthorized }})
	f.queue(t, "s1", "s2", "s3")

	result, err := f.app.ReplayOutbox(context.Background(), app.OutboxReplayOptions{})

	if err != nil || result.Sent != 0 || result.Left != 3 || result.StoppedBy != ports.OutboxClassAuth {
		t.Fatalf("ReplayOutbox = %+v, %v", result, err)
	}
	if got := app.OutboxFailureReason(result.StoppedBy); got != "login required" {
		t.Fatalf("reason = %q", got)
	}
	if len(f.server.received()) != 1 {
		t.Fatalf("requests = %d; the replay must stop at the head", len(f.server.received()))
	}
	left := f.left(t)
	if len(left) != 3 || left[0].LastError != ports.OutboxClassAuth || left[1].Attempts != 0 {
		t.Fatalf("left = %+v", left)
	}
	status, err := f.app.OutboxStatus()
	if err != nil || status.Pending != 3 || status.HeadError != ports.OutboxClassAuth {
		t.Fatalf("OutboxStatus = %+v, %v", status, err)
	}
	if check := outboxDoctorCheck(t, f); check.Status != "warn" || check.Code != "outbox-auth" || strings.Contains(check.Message, f.outbox.Dir()) {
		t.Fatalf("doctor outbox = %+v", check)
	}
}

func TestDoctorOutboxWarnsOnOldEntries(t *testing.T) {
	f := newOutboxFixture(t, &scriptedServer{})
	if check := outboxDoctorCheck(t, f); check.Status != "ok" || check.Message != "empty" {
		t.Fatalf("empty outbox = %+v", check)
	}
	plantEntryFile(t, f, time.Now().Add(-30*time.Hour), nil)
	if check := outboxDoctorCheck(t, f); check.Status != "warn" || check.Code != "outbox-stale" || !strings.Contains(check.Message, "1 queued writes") {
		t.Fatalf("old entry = %+v", check)
	}
}

func outboxDoctorCheck(t *testing.T, f outboxFixture) app.DoctorCheck {
	t.Helper()
	report, err := f.app.Doctor(context.Background(), app.DoctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range report.Checks {
		if check.Name == "outbox" {
			return check
		}
	}
	t.Fatal("doctor has no outbox check")
	return app.DoctorCheck{}
}
