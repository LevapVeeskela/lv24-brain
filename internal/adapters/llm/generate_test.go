package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	promptMarker   = "PROMPT-MARKER-91c2"
	systemMarker   = "SYSTEM-MARKER-44de"
	responseMarker = "RESPONSE-MARKER-0b7e"
)

// captured is one request a fake provider received.
type captured struct {
	method, path string
	header       http.Header
	body         map[string]any
}

// fakeProvider answers every request with status and body and records it.
type fakeProvider struct {
	srv   *httptest.Server
	mu    sync.Mutex
	reqs  []captured
	count atomic.Int32
}

func (f *fakeProvider) request(i int) captured {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[i]
}

func newFakeProvider(t *testing.T, status int, body string) *fakeProvider {
	t.Helper()
	fake := &fakeProvider{}
	fake.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fake.count.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		_ = json.Unmarshal(raw, &decoded)
		fake.mu.Lock()
		fake.reqs = append(fake.reqs, captured{method: r.Method, path: r.URL.Path, header: r.Header.Clone(), body: decoded})
		fake.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(fake.srv.Close)
	return fake
}

func newGen(t *testing.T, kind, baseURL, key string) ports.TextGenerator {
	t.Helper()
	gen, err := New(Config{Kind: kind, BaseURL: baseURL, Model: "configured-model", APIKey: key, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return gen
}

func request() ports.TextRequest {
	return ports.TextRequest{System: systemMarker, Prompt: promptMarker}
}

const openAIOK = `{"model":"reported-model","choices":[{"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":3}}`

const anthropicOK = `{"type":"message","model":"reported-model","content":[{"type":"thinking","thinking":""},{"type":"text","text":"hel"},{"type":"text","text":"lo"}],"stop_reason":"end_turn","usage":{"input_tokens":11,"output_tokens":3}}`

func TestOpenAIRequestShape(t *testing.T) {
	fake := newFakeProvider(t, 200, openAIOK)
	gen := newGen(t, KindOpenAICompatible, fake.srv.URL+"/v1/", testKey)

	resp, err := gen.Generate(context.Background(), ports.TextRequest{System: systemMarker, Prompt: promptMarker, JSON: true, MaxOutputTokens: 321})
	if err != nil {
		t.Fatal(err)
	}
	if resp != (ports.TextResponse{Text: "hello", Model: "reported-model", InputTokens: 11, OutputTokens: 3}) {
		t.Fatalf("response = %+v", resp)
	}
	got := fake.request(0)
	if got.method != http.MethodPost || got.path != "/v1/chat/completions" {
		t.Fatalf("request = %s %s", got.method, got.path)
	}
	if auth := got.header.Get("Authorization"); auth != "Bearer "+testKey {
		t.Fatalf("Authorization = %q", auth)
	}
	if ct := got.header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q", ct)
	}
	want := map[string]any{
		"model": "configured-model",
		"messages": []any{
			map[string]any{"role": "system", "content": systemMarker},
			map[string]any{"role": "user", "content": promptMarker},
		},
		"max_tokens":      float64(321),
		"response_format": map[string]any{"type": "json_object"},
	}
	assertJSONEqual(t, got.body, want)
}

func TestOpenAIOmitsEmptySystemAndJSONMode(t *testing.T) {
	fake := newFakeProvider(t, 200, openAIOK)
	gen := newGen(t, KindOpenAICompatible, fake.srv.URL+"/v1", "")

	if _, err := gen.Generate(context.Background(), ports.TextRequest{Prompt: promptMarker}); err != nil {
		t.Fatal(err)
	}
	got := fake.request(0)
	if _, ok := got.header["Authorization"]; ok {
		t.Fatal("keyless loopback endpoint sent an Authorization header")
	}
	want := map[string]any{
		"model":      "configured-model",
		"messages":   []any{map[string]any{"role": "user", "content": promptMarker}},
		"max_tokens": float64(defaultMaxOutputTokens),
	}
	assertJSONEqual(t, got.body, want)
}

func TestOpenAIResponseMapping(t *testing.T) {
	cases := []struct {
		name string
		body string
		want ports.TextResponse
	}{
		{"truncated", `{"choices":[{"message":{"content":"par"},"finish_reason":"length"}]}`,
			ports.TextResponse{Text: "par", Model: "configured-model", Truncated: true}},
		{"null content", `{"model":"x","choices":[{"message":{"content":null},"finish_reason":"stop"}]}`,
			ports.TextResponse{Model: "x"}},
		{"empty text", `{"choices":[{"message":{"content":""},"finish_reason":"stop"}],"usage":{"prompt_tokens":5}}`,
			ports.TextResponse{Model: "configured-model", InputTokens: 5}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeProvider(t, 200, tc.body)
			resp, err := newGen(t, KindOpenAICompatible, fake.srv.URL, "").Generate(context.Background(), request())
			if err != nil {
				t.Fatal(err)
			}
			if resp != tc.want {
				t.Fatalf("response = %+v, want %+v", resp, tc.want)
			}
		})
	}
}

func TestAnthropicRequestShape(t *testing.T) {
	for _, suffix := range []string{"", "/", "/v1", "/v1/"} {
		t.Run("base"+suffix, func(t *testing.T) {
			fake := newFakeProvider(t, 200, anthropicOK)
			gen := newGen(t, KindAnthropic, fake.srv.URL+suffix, testKey)

			resp, err := gen.Generate(context.Background(), ports.TextRequest{System: systemMarker, Prompt: promptMarker, JSON: true})
			if err != nil {
				t.Fatal(err)
			}
			if resp != (ports.TextResponse{Text: "hello", Model: "reported-model", InputTokens: 11, OutputTokens: 3}) {
				t.Fatalf("response = %+v", resp)
			}
			got := fake.request(0)
			if got.method != http.MethodPost || got.path != "/v1/messages" {
				t.Fatalf("request = %s %s", got.method, got.path)
			}
			if got.header.Get("x-api-key") != testKey || got.header.Get("anthropic-version") != anthropicVersion {
				t.Fatalf("headers = %v", got.header)
			}
			if _, ok := got.header["Authorization"]; ok {
				t.Fatal("anthropic request carries an Authorization header")
			}
			want := map[string]any{
				"model":      "configured-model",
				"max_tokens": float64(defaultMaxOutputTokens),
				"system":     systemMarker,
				"messages":   []any{map[string]any{"role": "user", "content": promptMarker}},
			}
			assertJSONEqual(t, got.body, want)
		})
	}
}

func TestAnthropicOmitsEmptySystem(t *testing.T) {
	fake := newFakeProvider(t, 200, anthropicOK)
	if _, err := newGen(t, KindAnthropic, fake.srv.URL, testKey).Generate(context.Background(), ports.TextRequest{Prompt: promptMarker}); err != nil {
		t.Fatal(err)
	}
	if _, ok := fake.request(0).body["system"]; ok {
		t.Fatal("empty system was sent")
	}
}

func TestAnthropicResponseMapping(t *testing.T) {
	cases := []struct {
		name string
		body string
		want ports.TextResponse
	}{
		{"max tokens", `{"content":[{"type":"text","text":"par"}],"stop_reason":"max_tokens","usage":{"input_tokens":2,"output_tokens":9}}`,
			ports.TextResponse{Text: "par", Model: "configured-model", InputTokens: 2, OutputTokens: 9, Truncated: true}},
		{"context window", `{"model":"x","content":[],"stop_reason":"model_context_window_exceeded"}`,
			ports.TextResponse{Model: "x", Truncated: true}},
		{"empty content", `{"model":"x","content":[],"stop_reason":"end_turn"}`, ports.TextResponse{Model: "x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFakeProvider(t, 200, tc.body)
			resp, err := newGen(t, KindAnthropic, fake.srv.URL, testKey).Generate(context.Background(), request())
			if err != nil {
				t.Fatal(err)
			}
			if resp != tc.want {
				t.Fatalf("response = %+v, want %+v", resp, tc.want)
			}
		})
	}
}

func TestFilteredAnswersAreRefused(t *testing.T) {
	cases := map[string]string{
		KindOpenAICompatible: `{"choices":[{"message":{"content":"` + responseMarker + `"},"finish_reason":"content_filter"}]}`,
		KindAnthropic:        `{"content":[{"type":"text","text":"` + responseMarker + `"}],"stop_reason":"refusal"}`,
	}
	for kind, body := range cases {
		fake := newFakeProvider(t, 200, body)
		_, err := newGen(t, kind, fake.srv.URL, testKey).Generate(context.Background(), request())
		wantKind(t, err, ports.GeneratorRefused)
		assertNoLeak(t, err)
	}
}

func TestStatusMapping(t *testing.T) {
	cases := map[int]ports.GeneratorErrorKind{
		400: ports.GeneratorRefused,
		401: ports.GeneratorUnauthorized,
		402: ports.GeneratorMisconfigured,
		403: ports.GeneratorUnauthorized,
		404: ports.GeneratorMisconfigured,
		408: ports.GeneratorUnavailable,
		413: ports.GeneratorRefused,
		422: ports.GeneratorRefused,
		429: ports.GeneratorUnavailable,
		500: ports.GeneratorUnavailable,
		503: ports.GeneratorUnavailable,
		529: ports.GeneratorUnavailable,
	}
	for _, kind := range []string{KindOpenAICompatible, KindAnthropic} {
		for status, want := range cases {
			fake := newFakeProvider(t, status, `{"error":{"message":"`+responseMarker+`"}}`)
			_, err := newGen(t, kind, fake.srv.URL, testKey).Generate(context.Background(), request())
			genErr := wantKind(t, err, want)
			if genErr.Status != status {
				t.Errorf("%s %d: status = %d", kind, status, genErr.Status)
			}
			if fake.count.Load() != 1 {
				t.Errorf("%s %d: %d requests, want exactly 1", kind, status, fake.count.Load())
			}
			assertNoLeak(t, err)
		}
	}
}

func TestProviderTokenSurfacedOnlyWhenSafe(t *testing.T) {
	cases := []struct {
		kind, body, want, absent string
	}{
		{KindAnthropic, `{"type":"error","error":{"type":"invalid_request_error","message":"` + responseMarker + `"}}`, "(invalid_request_error)", ""},
		{KindOpenAICompatible, `{"error":{"type":"invalid_request_error","code":"model_not_found","message":"` + responseMarker + `"}}`, "(model_not_found)", ""},
		{KindOpenAICompatible, `{"error":{"type":"invalid_request_error","code":400}}`, "(invalid_request_error)", ""},
		{KindOpenAICompatible, `{"error":{"code":"Bad Code ` + responseMarker + `"}}`, "", "Bad Code"},
		{KindAnthropic, `{"error":{"type":"` + strings.Repeat("a", 65) + `"}}`, "", strings.Repeat("a", 65)},
		{KindAnthropic, `not json ` + responseMarker, "", "not json"},
	}
	for _, tc := range cases {
		fake := newFakeProvider(t, 400, tc.body)
		_, err := newGen(t, tc.kind, fake.srv.URL, testKey).Generate(context.Background(), request())
		genErr := wantKind(t, err, ports.GeneratorRefused)
		if tc.want != "" && !strings.HasSuffix(genErr.Message, tc.want) {
			t.Errorf("message %q lacks %q", genErr.Message, tc.want)
		}
		if tc.absent != "" && strings.Contains(genErr.Message, tc.absent) {
			t.Errorf("message %q contains %q", genErr.Message, tc.absent)
		}
		if tc.want == "" && strings.Contains(genErr.Message, "(") {
			t.Errorf("message %q names a token", genErr.Message)
		}
		assertNoLeak(t, err)
	}
}

func TestRedirectIsBlockedAndNotFollowed(t *testing.T) {
	for _, kind := range []string{KindOpenAICompatible, KindAnthropic} {
		second := newFakeProvider(t, 200, openAIOK)
		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, second.srv.URL+r.URL.Path+"?leak="+responseMarker, http.StatusTemporaryRedirect)
		}))
		t.Cleanup(first.Close)

		_, err := newGen(t, kind, first.URL, testKey).Generate(context.Background(), request())
		genErr := wantKind(t, err, ports.GeneratorBlocked)
		if genErr.Status != http.StatusTemporaryRedirect {
			t.Errorf("status = %d", genErr.Status)
		}
		if strings.Contains(err.Error(), second.srv.URL) || strings.Contains(err.Error(), "leak") {
			t.Errorf("error names the redirect target: %v", err)
		}
		if n := second.count.Load(); n != 0 {
			t.Fatalf("%s: redirect target received %d requests", kind, n)
		}
	}
}

func TestRedirectBlockedWithSuppliedClient(t *testing.T) {
	second := newFakeProvider(t, 200, openAIOK)
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, second.srv.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(first.Close)
	follow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return nil }}

	gen, err := New(Config{Kind: KindOpenAICompatible, BaseURL: first.URL, Model: "m", HTTPClient: follow})
	if err != nil {
		t.Fatal(err)
	}
	_, err = gen.Generate(context.Background(), request())
	wantKind(t, err, ports.GeneratorBlocked)
	if second.count.Load() != 0 {
		t.Fatal("supplied client's redirect policy was used")
	}
}

func TestEmptyPromptIsBlockedAndNothingSent(t *testing.T) {
	fake := newFakeProvider(t, 200, openAIOK)
	for _, kind := range []string{KindOpenAICompatible, KindAnthropic} {
		gen := newGen(t, kind, fake.srv.URL, testKey)
		for _, prompt := range []string{"", " \n\t "} {
			_, err := gen.Generate(context.Background(), ports.TextRequest{System: systemMarker, Prompt: prompt})
			wantKind(t, err, ports.GeneratorBlocked)
		}
		_, err := gen.Generate(context.Background(), ports.TextRequest{Prompt: promptMarker, MaxOutputTokens: -1})
		wantKind(t, err, ports.GeneratorBlocked)
	}
	if fake.count.Load() != 0 {
		t.Fatalf("%d requests sent", fake.count.Load())
	}
}

func TestTimeoutIsUnavailable(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	gen, err := New(Config{Kind: KindOpenAICompatible, BaseURL: srv.URL, Model: "m", Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	_, err = gen.Generate(context.Background(), request())
	genErr := wantKind(t, err, ports.GeneratorUnavailable)
	if !strings.Contains(genErr.Message, "timed out") {
		t.Errorf("message = %q", genErr.Message)
	}
	assertNoLeak(t, err)
}

func TestContextDeadlineIsUnavailable(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := newGen(t, KindAnthropic, srv.URL, testKey).Generate(ctx, request())
	wantKind(t, err, ports.GeneratorUnavailable)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("errors.Is(err, DeadlineExceeded) = false: %v", err)
	}
}

func TestCancelledContextIsUnavailableAndRecognisable(t *testing.T) {
	fake := newFakeProvider(t, 200, openAIOK)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := newGen(t, KindOpenAICompatible, fake.srv.URL, testKey).Generate(ctx, request())
	wantKind(t, err, ports.GeneratorUnavailable)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("errors.Is(err, context.Canceled) = false: %v", err)
	}
}

func TestOversizedBodyIsBadResponse(t *testing.T) {
	big := `{"choices":[{"message":{"content":"` + strings.Repeat("x", maxResponseBytes) + `"}}]}`
	for _, kind := range []string{KindOpenAICompatible, KindAnthropic} {
		fake := newFakeProvider(t, 200, big)
		_, err := newGen(t, kind, fake.srv.URL, testKey).Generate(context.Background(), request())
		wantKind(t, err, ports.GeneratorBadResponse)
	}
}

func TestGarbageSuccessIsBadResponse(t *testing.T) {
	bodies := []string{
		"<html>" + responseMarker + "</html>",
		`{"choices":[]}`,
		`{"choices":[{"message":{"content":[{"type":"text","text":"` + responseMarker + `"}]}}]}`,
		`{"content":null}`,
		`{"model":"` + responseMarker + `"}`,
	}
	for _, kind := range []string{KindOpenAICompatible, KindAnthropic} {
		for _, body := range bodies {
			fake := newFakeProvider(t, 200, body)
			_, err := newGen(t, kind, fake.srv.URL, testKey).Generate(context.Background(), request())
			wantKind(t, err, ports.GeneratorBadResponse)
			assertNoLeak(t, err)
		}
	}
}

func TestNetworkErrorIsUnavailable(t *testing.T) {
	// A listener that accepts and closes at once: a network error that does
	// not depend on a free port staying free.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	_, err = newGen(t, KindOpenAICompatible, "http://"+listener.Addr().String(), testKey).Generate(context.Background(), request())
	wantKind(t, err, ports.GeneratorUnavailable)
	assertNoLeak(t, err)
}

// partialBody answers 200 with a declared length it never finishes.
func partialBody(t *testing.T, afterFlush func(*http.Request)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "4096")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"`+responseMarker)
		w.(http.Flusher).Flush()
		afterFlush(r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestBodyReadErrorIsUnavailable(t *testing.T) {
	srv := partialBody(t, func(*http.Request) {}) // handler returns: body cut short
	_, err := newGen(t, KindOpenAICompatible, srv.URL, testKey).Generate(context.Background(), request())
	genErr := wantKind(t, err, ports.GeneratorUnavailable)
	if genErr.Status != http.StatusOK {
		t.Errorf("status = %d", genErr.Status)
	}
	assertNoLeak(t, err)
}

func TestBodyReadCancelledIsRecognisable(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := partialBody(t, func(r *http.Request) {
		time.Sleep(50 * time.Millisecond) // let the client start reading the body
		cancel()
		<-r.Context().Done()
	})
	_, err := newGen(t, KindAnthropic, srv.URL, testKey).Generate(ctx, request())
	wantKind(t, err, ports.GeneratorUnavailable)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("errors.Is(err, context.Canceled) = false: %v", err)
	}
	assertNoLeak(t, err)
}

func TestProviderTokenEchoingRequestIsDropped(t *testing.T) {
	cases := []struct{ kind, body string }{
		{KindOpenAICompatible, `{"error":{"code":"marker-91c2","type":"invalid_request_error"}}`},
		{KindAnthropic, `{"error":{"type":"system-marker-44de"}}`},
	}
	for _, tc := range cases {
		fake := newFakeProvider(t, 400, tc.body)
		_, err := newGen(t, tc.kind, fake.srv.URL, testKey).Generate(context.Background(), request())
		genErr := wantKind(t, err, ports.GeneratorRefused)
		if strings.Contains(genErr.Message, "(") {
			t.Errorf("%s: message %q names an echoed token", tc.kind, genErr.Message)
		}
	}
}

func TestNonOKSuccessKeepsItsStatus(t *testing.T) {
	cases := []struct {
		kind   string
		status int
		body   string
		want   ports.GeneratorErrorKind
	}{
		{KindOpenAICompatible, http.StatusCreated, `garbage`, ports.GeneratorBadResponse},
		{KindAnthropic, http.StatusNoContent, ``, ports.GeneratorBadResponse},
		{KindOpenAICompatible, http.StatusNoContent, ``, ports.GeneratorBadResponse},
		{KindOpenAICompatible, http.StatusCreated, `{"choices":[{"message":{"content":null,"refusal":"no"},"finish_reason":"stop"}]}`, ports.GeneratorRefused},
		{KindAnthropic, http.StatusCreated, `{"content":[],"stop_reason":"refusal"}`, ports.GeneratorRefused},
	}
	for _, tc := range cases {
		fake := newFakeProvider(t, tc.status, tc.body)
		_, err := newGen(t, tc.kind, fake.srv.URL, testKey).Generate(context.Background(), request())
		genErr := wantKind(t, err, tc.want)
		if genErr.Status != tc.status {
			t.Errorf("%s %d: status = %d", tc.kind, tc.status, genErr.Status)
		}
	}
}

func TestOpenAIMessageRefusalIsRefused(t *testing.T) {
	fake := newFakeProvider(t, 200, `{"choices":[{"message":{"content":null,"refusal":"`+responseMarker+`"},"finish_reason":"stop"}]}`)
	_, err := newGen(t, KindOpenAICompatible, fake.srv.URL, testKey).Generate(context.Background(), request())
	genErr := wantKind(t, err, ports.GeneratorRefused)
	if genErr.Status != http.StatusOK {
		t.Errorf("status = %d", genErr.Status)
	}
	assertNoLeak(t, err)

	empty := newFakeProvider(t, 200, `{"choices":[{"message":{"content":"ok","refusal":null},"finish_reason":"stop"}]}`)
	resp, err := newGen(t, KindOpenAICompatible, empty.srv.URL, testKey).Generate(context.Background(), request())
	if err != nil || resp.Text != "ok" {
		t.Fatalf("null refusal: %+v, %v", resp, err)
	}
}

func TestCookiesAreNeverStoredOrSent(t *testing.T) {
	var sawCookie atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Cookies()) > 0 {
			sawCookie.Store(true)
		}
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "abc"})
		_, _ = io.WriteString(w, openAIOK)
	}))
	t.Cleanup(srv.Close)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	supplied := &http.Client{Jar: jar}
	gen, err := New(Config{Kind: KindOpenAICompatible, BaseURL: srv.URL, Model: "m", HTTPClient: supplied})
	if err != nil {
		t.Fatal(err)
	}
	if gen.(*openAICompatible).sender.client.Jar != nil {
		t.Fatal("client copy keeps the cookie jar")
	}
	for range 2 {
		if _, err := gen.Generate(context.Background(), request()); err != nil {
			t.Fatal(err)
		}
	}
	if sawCookie.Load() {
		t.Fatal("a cookie was sent")
	}
	if supplied.Jar != jar {
		t.Fatal("supplied client was modified")
	}
}

// assertNoLeak checks that neither the message nor the full error chain text
// carries the credential, the request text or the response body.
func assertNoLeak(t *testing.T, err error) {
	t.Helper()
	for e := err; e != nil; e = errors.Unwrap(e) {
		for _, marker := range []string{testKey, promptMarker, systemMarker, responseMarker} {
			if strings.Contains(e.Error(), marker) {
				t.Errorf("error %q contains %q", e.Error(), marker)
			}
		}
	}
}

func assertJSONEqual(t *testing.T, got map[string]any, want map[string]any) {
	t.Helper()
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("body = %s\nwant   %s", gotJSON, wantJSON)
	}
}
