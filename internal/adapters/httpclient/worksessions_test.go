package httpclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Work sessions from the client (S4 §6.2) against the real HTTP API over the
// memory store, enrolled as a machine. Synthetic identities only.

type sessionClientFixture struct {
	server machineServer
	client *Client
	auth   *Auth
}

func newSessionClientFixture(t *testing.T, baseURL func(machineServer) string) sessionClientFixture {
	t.Helper()
	server := newMachineServer(t)
	if _, _, err := server.store.CreateProject(context.Background(), domain.Project{ID: "demo", Name: "Demo", Kind: domain.ProjectKindApp}); err != nil {
		t.Fatal(err)
	}
	// Enrol against the real server, then talk through baseURL (a proxy).
	_, enroller := newMachineAuth(t, server.url, newFakeSecrets())
	if _, err := enroller.EnrollWithPassword(context.Background(), ports.Credentials{Login: storeTestLogin, Password: storeTestPassword}, testEnrollment()); err != nil {
		t.Fatal(err)
	}
	client, err := New(Config{BaseURL: baseURL(server), Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	token, err := enroller.Token(context.Background())
	if err != nil || token == "" {
		t.Fatalf("machine token: %v", err)
	}
	client.token = token
	return sessionClientFixture{server: server, client: client, auth: enroller}
}

func directURL(server machineServer) string { return server.url }

func newClientSession(t *testing.T, native string) domain.Session {
	t.Helper()
	return domain.Session{
		ProjectID: "demo", Harness: "claude", NativeID: native, Machine: "devbox", MachineID: testMachineID,
		StartedAt: time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC), Capture: domain.CaptureMetadata,
	}
}

func TestSessionStoreOverHTTP(t *testing.T) {
	// Arrange
	f := newSessionClientFixture(t, directURL)
	ctx := context.Background()
	// Act
	created, isNew, err := f.client.CreateSession(ctx, newClientSession(t, "native-1"))
	again, isNewAgain, againErr := f.client.CreateSession(ctx, newClientSession(t, "native-1"))
	// Assert
	if err != nil || !isNew || created.ID == "" || created.Status != domain.SessionOpen {
		t.Fatalf("create = %+v %v %v", created, isNew, err)
	}
	if againErr != nil || isNewAgain || again.ID != created.ID {
		t.Fatalf("repeated start = %+v %v %v", again, isNewAgain, againErr)
	}
	if machine := f.auth.EnrolledMachineID(ctx); machine != testMachineID {
		t.Fatalf("EnrolledMachineID = %q", machine)
	}
	found, err := f.client.FindSession(ctx, "demo", "claude", domain.SessionKey("claude", "native-1", testMachineID))
	if err != nil || found.ID != created.ID {
		t.Fatalf("find = %+v %v", found, err)
	}
	if _, err := f.client.FindSession(ctx, "demo", "claude", domain.SessionKey("claude", "native-x", testMachineID)); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("find missing = %v", err)
	}
	if _, err := f.client.GetSession(ctx, "elsewhere", created.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get in another project = %v", err)
	}
	closed, err := f.client.MutateSession(ctx, "demo", created.ID, created.UpdatedAt, func(s *domain.Session) error {
		s.Status, s.EndReason, s.EndedAt, s.Summary = domain.SessionClosed, domain.SessionEndExit, s.StartedAt.Add(time.Hour), "done"
		return nil
	})
	if err != nil || closed.Status != domain.SessionClosed || closed.Summary != "done" {
		t.Fatalf("close = %+v %v", closed, err)
	}
	_, err = f.client.MutateSession(ctx, "demo", created.ID, created.UpdatedAt, func(*domain.Session) error { return nil })
	var conflict *domain.RevisionConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("stale mutate = %v, want revision conflict", err)
	}
	if _, err := f.client.MutateSession(ctx, "demo", created.ID, time.Time{}, func(s *domain.Session) error {
		s.Status = domain.SessionOpen
		return nil
	}); !errors.Is(err, domain.ErrValidation) && !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("reopen = %v", err)
	}
	if _, err := f.client.MutateSession(ctx, "demo", created.ID, time.Time{}, func(s *domain.Session) error {
		s.ProjectID = "other"
		return nil
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("identity change = %v", err)
	}
	if _, _, err := f.client.CreateSession(ctx, newClientSession(t, "native-2")); err != nil {
		t.Fatal(err)
	}
	listed, problems, err := f.client.ListSessions(ctx, ports.SessionFilter{ProjectID: "demo", Status: domain.SessionOpen})
	if err != nil || len(problems) != 0 || len(listed) != 1 || listed[0].NativeID != "native-2" {
		t.Fatalf("list = %+v %v %v", listed, problems, err)
	}
	limited, _, err := f.client.ListSessions(ctx, ports.SessionFilter{Limit: 1})
	if err != nil || len(limited) != 1 {
		t.Fatalf("limited list = %+v %v", limited, err)
	}
}

func TestSessionStoreWithoutMachineToken(t *testing.T) {
	// Arrange: a login session, not a machine token.
	server := newMachineServer(t)
	client, a := newMachineAuth(t, server.url, newFakeSecrets())
	if _, err := a.Login(context.Background(), ports.Credentials{Login: storeTestLogin, Password: storeTestPassword}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := server.store.CreateProject(context.Background(), domain.Project{ID: "demo", Name: "Demo", Kind: domain.ProjectKindApp}); err != nil {
		t.Fatal(err)
	}
	// Act
	_, _, err := client.CreateSession(context.Background(), newClientSession(t, "native-1"))
	// Assert
	if !IsMachineTokenRequired(err) || a.EnrolledMachineID(context.Background()) != "" {
		t.Fatalf("create with a login session = %v", err)
	}
}

// memoryEventLog is a ports.SessionEventLog in memory.
type memoryEventLog struct {
	mu     sync.Mutex
	events map[string][]domain.SessionEvent
}

func newMemoryEventLog() *memoryEventLog {
	return &memoryEventLog{events: map[string][]domain.SessionEvent{}}
}

func (l *memoryEventLog) AppendSessionEvent(_ context.Context, id string, event domain.SessionEvent) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events[id] = append(l.events[id], event)
	return nil
}

func (l *memoryEventLog) ReadSessionEvents(_ context.Context, id string, _ int) ([]domain.SessionEvent, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]domain.SessionEvent{}, l.events[id]...), nil
}

func (l *memoryEventLog) SessionEventCounters(context.Context, string) (domain.SessionCounters, error) {
	return domain.SessionCounters{}, nil
}

func (l *memoryEventLog) PruneSessionLogs(context.Context, time.Time) (int, error) { return 0, nil }

func (l *memoryEventLog) DeleteSessionLog(context.Context, string) error { return nil }

// eventProxy forwards to the real server unless fail is set: then every event
// upload is answered with that status (or the connection is dropped for -1).
type eventProxy struct {
	mu    sync.Mutex
	fail  int
	code  string
	proxy *httputil.ReverseProxy
}

func (p *eventProxy) set(status int, code string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fail, p.code = status, code
}

func (p *eventProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	fail, code := p.fail, p.code
	p.mu.Unlock()
	if fail == 0 || !strings.HasSuffix(r.URL.Path, "/events") {
		p.proxy.ServeHTTP(w, r)
		return
	}
	if fail < 0 {
		hijacker, _ := w.(http.Hijacker)
		conn, _, _ := hijacker.Hijack()
		_ = conn.Close()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(fail)
	_, _ = w.Write([]byte(`{"error":{"code":"` + code + `","message":"synthetic"}}`))
}

func TestSessionEventUploaderSendsMetadataAndQueuesRetryableFailures(t *testing.T) {
	// Arrange
	proxy := &eventProxy{}
	f := newSessionClientFixture(t, func(server machineServer) string {
		target, _ := url.Parse(server.url)
		proxy.proxy = httputil.NewSingleHostReverseProxy(target)
		front := httptest.NewServer(proxy)
		t.Cleanup(front.Close)
		return front.URL
	})
	outbox := NewFileOutbox(t.TempDir())
	f.client.SetOutbox(outbox, false)
	local := newMemoryEventLog()
	uploader := NewSessionEventUploader(f.client, local, domain.CaptureMetadata)
	ctx := context.Background()
	session, _, err := f.client.CreateSession(ctx, newClientSession(t, "native-1"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 8, 9, 5, 0, 0, time.UTC)
	prompt := domain.SessionEvent{At: at, Kind: domain.SessionEventPrompt, Text: "secret-free prompt", Chars: 18, Hash: domain.SessionTextHash("secret-free prompt")}

	// Act: a successful upload carries metadata only.
	if err := uploader.AppendSessionEvent(ctx, session.ID, prompt); err != nil {
		t.Fatalf("append = %v", err)
	}
	if err := uploader.AppendSessionEvent(ctx, session.ID, domain.SessionEvent{At: at, Kind: domain.SessionEventReflectionAsked}); err != nil {
		t.Fatalf("marker = %v", err)
	}
	// Assert
	stored, err := f.server.store.ListWorkSessionEvents(ctx, session.ID, 0, 0)
	if err != nil || len(stored) != 1 || stored[0].Text != "" || stored[0].Chars != 18 || stored[0].Seq != at.UnixMicro() {
		t.Fatalf("server events = %+v %v", stored, err)
	}
	if kept, _ := local.ReadSessionEvents(ctx, session.ID, 0); len(kept) != 2 || kept[0].Text == "" {
		t.Fatalf("local log = %+v", kept)
	}

	// Act + Assert: retryable failures queue an events entry.
	for i, failure := range []struct {
		status int
		class  string
	}{{http.StatusInternalServerError, "http_500"}, {http.StatusTooManyRequests, "http_429"}, {http.StatusUnauthorized, ports.OutboxClassAuth}, {-1, ports.OutboxClassUnreachable}} {
		proxy.set(failure.status, "synthetic")
		event := domain.SessionEvent{At: at.Add(time.Duration(i+1) * time.Second), Kind: domain.SessionEventTool, Tool: "Bash"}
		err := uploader.AppendSessionEvent(ctx, session.ID, event)
		var queued *ports.QueuedError
		if !errors.As(err, &queued) || queued.Kind != ports.OutboxEvents || queued.Class != failure.class {
			t.Fatalf("status %d: err = %v", failure.status, err)
		}
	}
	entries, problems, err := outbox.List()
	if err != nil || len(problems) != 0 || len(entries) != 4 {
		t.Fatalf("outbox = %+v %v %v", entries, problems, err)
	}

	// A 403 machine_token_required is never queued.
	proxy.set(http.StatusForbidden, "machine_token_required")
	err = uploader.AppendSessionEvent(ctx, session.ID, domain.SessionEvent{At: at.Add(time.Minute), Kind: domain.SessionEventTool, Tool: "Bash"})
	if !IsMachineTokenRequired(err) || f.client.DeliveryFailure(err).Retry {
		t.Fatalf("403 = %v", err)
	}
	if entries, _, _ := outbox.List(); len(entries) != 4 {
		t.Fatalf("a 403 was queued: %d entries", len(entries))
	}

	// The replay delivers each queued batch once, with its original key.
	proxy.set(0, "")
	for _, entry := range entries {
		for range 2 {
			if err := f.client.SendOutbox(ctx, entry); err != nil {
				t.Fatalf("replay %s: %v", entry.ID, err)
			}
		}
	}
	stored, err = f.server.store.ListWorkSessionEvents(ctx, session.ID, 0, 0)
	if err != nil || len(stored) != 5 {
		t.Fatalf("server events after replay = %d %v", len(stored), err)
	}
}

func TestOutboxAcceptsOnlySessionEventUploads(t *testing.T) {
	outbox := NewFileOutbox(t.TempDir())
	id, err := domain.NewSessionID("claude", "native-1", testMachineID, time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	entry := func(path string, kind ports.OutboxKind) ports.OutboxEntry {
		return ports.OutboxEntry{Server: "sha256:test", Method: http.MethodPost, Path: path, Body: []byte(`{"events":[]}`),
			IdempotencyKey: "ob-1", Kind: kind}
	}
	if _, err := outbox.Enqueue(entry("/v1/sessions/"+id+"/events", ports.OutboxEvents)); err != nil {
		t.Fatalf("events entry refused: %v", err)
	}
	for name, bad := range map[string]ports.OutboxEntry{
		"not a session id": entry("/v1/sessions/../events", ports.OutboxEvents),
		"transcript":       entry("/v1/sessions/"+id+"/transcript", ports.OutboxEvents),
		"session put":      entry("/v1/sessions/"+id, ports.OutboxEvents),
		"wrong kind":       entry("/v1/sessions/"+id+"/events", ports.OutboxNote),
		"query":            entry("/v1/sessions/"+id+"/events?x=1", ports.OutboxEvents),
	} {
		if _, err := outbox.Enqueue(bad); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: Enqueue = %v, want validation error", name, err)
		}
	}
}

func TestSessionEventUploaderSameMicrosecondAssignsIncreasingSeq(t *testing.T) {
	f := newSessionClientFixture(t, directURL)
	local := newMemoryEventLog()
	uploader := NewSessionEventUploader(f.client, local, domain.CaptureMetadata)
	ctx := context.Background()
	session, _, err := f.client.CreateSession(ctx, newClientSession(t, "native-same-us"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 8, 9, 5, 0, 0, time.UTC)
	const count = 4
	for range count {
		if err := uploader.AppendSessionEvent(ctx, session.ID, domain.SessionEvent{At: at, Kind: domain.SessionEventTool, Tool: "Bash"}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	stored, err := f.server.store.ListWorkSessionEvents(ctx, session.ID, 0, 0)
	if err != nil || len(stored) != count {
		t.Fatalf("server events = %d (%v), want %d", len(stored), err, count)
	}
	for i := range count {
		if want := at.UnixMicro() + int64(i); stored[i].Seq != want {
			t.Fatalf("event %d seq = %d, want %d", i, stored[i].Seq, want)
		}
	}
}

func TestOutboxSessionPutValidationAndDropOrder(t *testing.T) {
	outbox := NewFileOutbox(t.TempDir())
	outbox.maxEntries = 2
	id, err := domain.NewSessionID("claude", "native-put", testMachineID, time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	putEntry := ports.OutboxEntry{
		Server: "sha256:test", Method: http.MethodPut, Path: "/v1/sessions/" + id,
		Body: []byte(`{"id":"` + id + `"}`), IdempotencyKey: "ob-put-1", Kind: ports.OutboxSessionPut,
	}
	if _, err := outbox.Enqueue(putEntry); err != nil {
		t.Fatalf("valid session_put refused: %v", err)
	}
	for name, bad := range map[string]ports.OutboxEntry{
		"wrong method": {Server: "sha256:test", Method: http.MethodPost, Path: "/v1/sessions/" + id, Body: []byte(`{}`), IdempotencyKey: "ob-1", Kind: ports.OutboxSessionPut},
		"bad id":       {Server: "sha256:test", Method: http.MethodPut, Path: "/v1/sessions/bad", Body: []byte(`{}`), IdempotencyKey: "ob-2", Kind: ports.OutboxSessionPut},
		"events path":  {Server: "sha256:test", Method: http.MethodPut, Path: "/v1/sessions/" + id + "/events", Body: []byte(`{}`), IdempotencyKey: "ob-3", Kind: ports.OutboxSessionPut},
	} {
		if _, err := outbox.Enqueue(bad); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: Enqueue = %v, want validation error", name, err)
		}
	}
	ev1 := ports.OutboxEntry{
		Server: "sha256:test", Method: http.MethodPost, Path: "/v1/sessions/" + id + "/events",
		Body: []byte(`{"events":[]}`), IdempotencyKey: "ob-ev-1", Kind: ports.OutboxEvents,
	}
	if _, err := outbox.Enqueue(ev1); err != nil {
		t.Fatal(err)
	}
	ev2 := ev1
	ev2.IdempotencyKey = "ob-ev-2"
	dropped, err := outbox.Enqueue(ev2)
	if err != nil || dropped != 1 {
		t.Fatalf("overflow enqueue = %d %v", dropped, err)
	}
	entries, _, err := outbox.List()
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries = %+v %v", entries, err)
	}
	if entries[0].Kind != ports.OutboxSessionPut || entries[1].IdempotencyKey != "ob-ev-2" {
		t.Fatalf("drop order did not preserve session_put: %+v", entries)
	}
}

func TestCreateSessionOfflineQueuesPutBeforeEvents(t *testing.T) {
	proxy := &eventProxy{}
	f := newSessionClientFixture(t, func(server machineServer) string {
		target, _ := url.Parse(server.url)
		proxy.proxy = httputil.NewSingleHostReverseProxy(target)
		front := httptest.NewServer(proxy)
		t.Cleanup(front.Close)
		return front.URL
	})
	// Fail every request (not only /events) when down.
	var failAll atomic.Bool
	targetURL, _ := url.Parse(f.server.url)
	allDown := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failAll.Load() {
			hijacker, _ := w.(http.Hijacker)
			conn, _, _ := hijacker.Hijack()
			_ = conn.Close()
			return
		}
		httputil.NewSingleHostReverseProxy(targetURL).ServeHTTP(w, r)
	}))
	t.Cleanup(allDown.Close)
	f.client.baseURL = allDown.URL
	outbox := NewFileOutbox(t.TempDir())
	f.client.SetOutbox(outbox, true)
	uploader := NewSessionEventUploader(f.client, newMemoryEventLog(), domain.CaptureMetadata)
	ctx := context.Background()

	failAll.Store(true)
	sess, created, err := f.client.CreateSession(ctx, newClientSession(t, "native-offline"))
	var queued *ports.QueuedError
	if !created || sess.ID == "" || !errors.As(err, &queued) || queued.Kind != ports.OutboxSessionPut {
		t.Fatalf("offline create = %+v %v %v", sess, created, err)
	}
	at := time.Date(2026, 12, 8, 9, 5, 0, 0, time.UTC)
	evErr := uploader.AppendSessionEvent(ctx, sess.ID, domain.SessionEvent{At: at, Kind: domain.SessionEventPrompt, Text: "hello"})
	if !errors.As(evErr, &queued) || queued.Kind != ports.OutboxEvents {
		t.Fatalf("offline event = %v", evErr)
	}
	entries, _, err := outbox.List()
	if err != nil || len(entries) != 2 || entries[0].Kind != ports.OutboxSessionPut || entries[1].Kind != ports.OutboxEvents {
		t.Fatalf("outbox = %+v %v", entries, err)
	}

	failAll.Store(false)
	for _, entry := range entries {
		if err := f.client.SendOutbox(ctx, entry); err != nil {
			t.Fatalf("replay %s (%s): %v", entry.ID, entry.Kind, err)
		}
	}
	got, err := f.client.GetSession(ctx, "demo", sess.ID)
	if err != nil || got.ID != sess.ID {
		t.Fatalf("server session = %+v %v", got, err)
	}
	events, err := f.server.store.ListWorkSessionEvents(ctx, sess.ID, 0, 0)
	if err != nil || len(events) != 1 || events[0].Kind != domain.SessionEventPrompt {
		t.Fatalf("server events = %+v %v", events, err)
	}
}
