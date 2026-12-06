package httpclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// keyRecorder is a fake server that answers record creates with a fixed
// status and remembers the Idempotency-Key of every request.
type keyRecorder struct {
	mu     sync.Mutex
	status int
	keys   []string
}

func (k *keyRecorder) handler(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	k.keys = append(k.keys, r.Header.Get(idempotencyKeyHeader))
	status := k.status
	k.mu.Unlock()
	if status == 0 {
		status = http.StatusCreated
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"id":"handoff_1","projectId":"p","revision":7}`))
}

func newOutboxClient(t *testing.T, url string, queue bool) (*Client, *FileOutbox) {
	t.Helper()
	client, err := New(Config{BaseURL: url, Token: "secret-token-value"})
	if err != nil {
		t.Fatal(err)
	}
	outbox := NewFileOutbox(t.TempDir())
	client.SetOutbox(outbox, queue)
	return client, outbox
}

func TestCreateQueuesRetryableFailures(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			recorder := &keyRecorder{status: status}
			server := httptest.NewServer(http.HandlerFunc(recorder.handler))
			defer server.Close()
			client, outbox := newOutboxClient(t, server.URL, true)

			_, err := client.AppendHandoff(context.Background(), domain.Handoff{ProjectID: "p", Summary: "s"})

			var queued *ports.QueuedError
			if !errors.As(err, &queued) || !errors.Is(err, ports.ErrQueued) || queued.Kind != ports.OutboxHandoff {
				t.Fatalf("AppendHandoff = %v, want a queued handoff", err)
			}
			entries, _, _ := outbox.List()
			if len(entries) != 1 || len(recorder.keys) != 1 {
				t.Fatalf("entries = %d, requests = %d", len(entries), len(recorder.keys))
			}
			if recorder.keys[0] == "" || entries[0].IdempotencyKey != recorder.keys[0] {
				t.Fatalf("first attempt key %q, queued key %q", recorder.keys[0], entries[0].IdempotencyKey)
			}
			if entries[0].Attempts != 1 || entries[0].LastError == "" || entries[0].Server != client.OutboxServer() {
				t.Fatalf("entry = %+v", entries[0])
			}
		})
	}
}

func TestCreateDoesNotQueueRejections(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity, http.StatusRequestEntityTooLarge} {
		recorder := &keyRecorder{status: status}
		server := httptest.NewServer(http.HandlerFunc(recorder.handler))
		client, outbox := newOutboxClient(t, server.URL, true)
		_, err := client.AppendDecision(context.Background(), domain.Decision{ProjectID: "p", Title: "a decision"})
		server.Close()
		if err == nil || errors.Is(err, ports.ErrQueued) {
			t.Fatalf("status %d: err = %v, want a plain rejection", status, err)
		}
		if entries, _, _ := outbox.List(); len(entries) != 0 {
			t.Fatalf("status %d queued %d entries", status, len(entries))
		}
	}
}

func TestCreateQueuesNetworkFailure(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close()
	client, outbox := newOutboxClient(t, url, true)
	_, err := client.AppendHandoff(context.Background(), domain.Handoff{ProjectID: "p", Summary: "s"})
	var queued *ports.QueuedError
	if !errors.As(err, &queued) || queued.Class != ports.OutboxClassUnreachable {
		t.Fatalf("AppendHandoff = %v, want queued after network", err)
	}
	entries, _, _ := outbox.List()
	if len(entries) != 1 || strings.Contains(string(entries[0].Body), "secret-token-value") {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestCreateWithoutQueueingIsUnchanged(t *testing.T) {
	recorder := &keyRecorder{status: http.StatusServiceUnavailable}
	server := httptest.NewServer(http.HandlerFunc(recorder.handler))
	defer server.Close()
	client, outbox := newOutboxClient(t, server.URL, false)
	_, err := client.AppendHandoff(context.Background(), domain.Handoff{ProjectID: "p", Summary: "s"})
	if err == nil || errors.Is(err, ports.ErrQueued) {
		t.Fatalf("err = %v", err)
	}
	if recorder.keys[0] != "" {
		t.Fatalf("an interactive create sent key %q", recorder.keys[0])
	}
	if entries, _, _ := outbox.List(); len(entries) != 0 {
		t.Fatal("an interactive create was queued")
	}
}

func TestSendOutboxUsesTheQueuedKey(t *testing.T) {
	recorder := &keyRecorder{}
	server := httptest.NewServer(http.HandlerFunc(recorder.handler))
	defer server.Close()
	client, outbox := newOutboxClient(t, server.URL, true)
	if _, err := client.QueueHandoff(domain.Handoff{ProjectID: "p", Summary: "s"}); err != nil {
		t.Fatal(err)
	}
	entries, _, _ := outbox.List()
	if len(recorder.keys) != 0 || entries[0].Attempts != 0 {
		t.Fatal("QueueHandoff must not send")
	}
	if err := client.SendOutbox(context.Background(), entries[0]); err != nil {
		t.Fatal(err)
	}
	if recorder.keys[0] != entries[0].IdempotencyKey {
		t.Fatalf("sent key %q, queued %q", recorder.keys[0], entries[0].IdempotencyKey)
	}
	other := entries[0]
	other.Server = "sha256:another"
	var delivery *ports.DeliveryError
	if err := client.SendOutbox(context.Background(), other); !errors.As(err, &delivery) || !delivery.Retry || len(recorder.keys) != 1 {
		t.Fatalf("SendOutbox to another server = %v (requests %d)", err, len(recorder.keys))
	}
}

func TestOutboxServerHidesTheHost(t *testing.T) {
	client, err := New(Config{BaseURL: "https://brain.example.test/base/"})
	if err != nil {
		t.Fatal(err)
	}
	same, _ := New(Config{BaseURL: "https://brain.example.test/base"})
	if server := client.OutboxServer(); strings.Contains(server, "example") || server != same.OutboxServer() {
		t.Fatalf("server = %q / %q", server, same.OutboxServer())
	}
}

func TestIdempotencyKeyStaysOnTheCreateRequest(t *testing.T) {
	type seen struct{ method, path, key string }
	var mu sync.Mutex
	var requests []seen
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, seen{r.Method, r.URL.Path, r.Header.Get(idempotencyKeyHeader)})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/auth/refresh":
			_, _ = w.Write([]byte(`{"accessToken":"fresh-token"}`))
		case r.Header.Get("Authorization") != "Bearer fresh-token":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"items":[]}`))
		default:
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"handoff_1","projectId":"p","revision":1}`))
		}
	}))
	defer server.Close()
	client, _ := newOutboxClient(t, server.URL, true)
	client.SetRefresher(func(ctx context.Context) (string, error) {
		var out struct {
			AccessToken string `json:"accessToken"`
		}
		err := client.doAnonymous(ctx, http.MethodPost, "/v1/auth/refresh", nil, map[string]string{"refreshToken": "r"}, &out)
		client.SetTokenProvider(staticProvider{token: out.AccessToken})
		return out.AccessToken, err
	})

	if _, err := client.AppendHandoff(context.Background(), domain.Handoff{ProjectID: "p", Summary: "s"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ListHandoffs(context.Background(), "p"); err != nil {
		t.Fatal(err)
	}

	var createKeys []string
	for _, request := range requests {
		isCreate := request.method == http.MethodPost && strings.HasSuffix(request.path, "/handoffs")
		if isCreate {
			createKeys = append(createKeys, request.key)
		} else if request.key != "" {
			t.Fatalf("%s %s carried Idempotency-Key %q", request.method, request.path, request.key)
		}
	}
	if len(createKeys) != 2 || createKeys[0] == "" || createKeys[0] != createKeys[1] {
		t.Fatalf("create keys = %v, want the same key on the first try and the retry after refresh", createKeys)
	}
}
