package embedhttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/secrets"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const testKey = "EMBED-KEY-MARKER-91c2"

func wantKind(t *testing.T, err error, want ports.EmbedderErrorKind) *ports.EmbedderError {
	t.Helper()
	var embedErr *ports.EmbedderError
	if !errors.As(err, &embedErr) {
		t.Fatalf("error = %v (%T), want *ports.EmbedderError of kind %q", err, err, want)
	}
	if embedErr.Kind != want {
		t.Fatalf("kind = %q (%v), want %q", embedErr.Kind, err, want)
	}
	if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "SECRET TEXT") {
		t.Fatalf("error leaks the credential or a text: %v", err)
	}
	return embedErr
}

// provider is a fake OpenAI-compatible embeddings endpoint.
type provider struct {
	calls  atomic.Int32
	dim    int
	reply  func(req embedRequest) (int, string)
	authOK atomic.Bool
}

func (p *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.calls.Add(1)
	if r.URL.Path != "/v1/embeddings" || r.Method != http.MethodPost {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if r.Header.Get("Authorization") == "Bearer "+testKey {
		p.authOK.Store(true)
	}
	var req embedRequest
	data, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(data, &req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(data, &raw)
	if _, ok := raw["dimensions"]; ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if _, ok := raw["encoding_format"]; ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if p.reply != nil {
		status, body := p.reply(req)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
		return
	}
	_, _ = io.WriteString(w, vectorsJSON(len(req.Input), p.dim, false))
}

// vectorsJSON answers n vectors of dim; vector i is (i+1, 1, 0, ...). When
// reversed the data array lists the last index first.
func vectorsJSON(n, dim int, reversed bool) string {
	var buf bytes.Buffer
	buf.WriteString(`{"object":"list","data":[`)
	for k := 0; k < n; k++ {
		i := k
		if reversed {
			i = n - 1 - k
		}
		if k > 0 {
			buf.WriteByte(',')
		}
		values := make([]float64, dim)
		values[0] = float64(i + 1)
		if dim > 1 {
			values[1] = 1
		}
		encoded, _ := json.Marshal(values)
		fmt.Fprintf(&buf, `{"object":"embedding","index":%d,"embedding":%s}`, i, encoded)
	}
	buf.WriteString(`],"model":"m"}`)
	return buf.String()
}

func newEmbedder(t *testing.T, srv *httptest.Server, dim int) *Embedder {
	t.Helper()
	e, err := New(Config{BaseURL: srv.URL + "/v1", Model: "m", APIKey: testKey, Dim: dim, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestEmbedHappyPathNormalisedAndOrdered(t *testing.T) {
	p := &provider{dim: 3}
	p.reply = func(req embedRequest) (int, string) { return 200, vectorsJSON(len(req.Input), 3, true) }
	srv := httptest.NewServer(p)
	defer srv.Close()
	e := newEmbedder(t, srv, 3)

	got, err := e.Embed(context.Background(), []string{"a", "b", "c"})

	if err != nil {
		t.Fatal(err)
	}
	for i, vector := range got {
		var norm float64
		for _, v := range vector {
			norm += float64(v) * float64(v)
		}
		if math.Abs(norm-1) > 1e-6 {
			t.Fatalf("vector %d norm = %v", i, norm)
		}
		want := float64(i+1) / math.Sqrt(float64((i+1)*(i+1)+1))
		if math.Abs(float64(vector[0])-want) > 1e-6 {
			t.Fatalf("vector %d out of order: %v", i, vector)
		}
	}
	if p.calls.Load() != 1 || !p.authOK.Load() {
		t.Fatalf("calls = %d, auth = %v", p.calls.Load(), p.authOK.Load())
	}
	space, _ := e.Space(context.Background())
	if want := (domain.VectorSpace{Model: "m", Dim: 3, Metric: domain.VectorMetricCosine, Normalised: true}); space != want {
		t.Fatalf("space = %+v", space)
	}
}

func TestEmbedRejectsBadAnswers(t *testing.T) {
	cases := map[string]struct {
		body string
		kind ports.EmbedderErrorKind
	}{
		"count":     {vectorsJSON(1, 3, false), ports.EmbedderBadResponse},
		"dimension": {`{"data":[{"index":0,"embedding":[1,0]},{"index":1,"embedding":[1,0]}]}`, ports.EmbedderMisconfigured},
		"zero":      {`{"data":[{"index":0,"embedding":[0,0,0]},{"index":1,"embedding":[1,0,0]}]}`, ports.EmbedderBadResponse},
		"index":     {`{"data":[{"index":0,"embedding":[1,0,0]},{"index":0,"embedding":[1,0,0]}]}`, ports.EmbedderBadResponse},
		"not json":  {`SECRET TEXT`, ports.EmbedderBadResponse},
		"huge":      {`{"data":[{"index":0,"embedding":[1e400,0,0]},{"index":1,"embedding":[1,0,0]}]}`, ports.EmbedderBadResponse},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := &provider{reply: func(embedRequest) (int, string) { return 200, tc.body }}
			srv := httptest.NewServer(p)
			defer srv.Close()
			_, err := newEmbedder(t, srv, 3).Embed(context.Background(), []string{"x", "y"})
			wantKind(t, err, tc.kind)
		})
	}
}

func TestNormaliseRejectsNaN(t *testing.T) {
	if _, err := normalise([]float64{math.NaN(), 1}); err == nil {
		t.Fatal("NaN accepted")
	}
	if _, err := normalise([]float64{math.Inf(1)}); err == nil {
		t.Fatal("Inf accepted")
	}
}

func TestStatusKinds(t *testing.T) {
	cases := map[int]ports.EmbedderErrorKind{
		401: ports.EmbedderUnauthorized, 403: ports.EmbedderUnauthorized, 402: ports.EmbedderMisconfigured,
		404: ports.EmbedderMisconfigured, 400: ports.EmbedderRefused, 413: ports.EmbedderRefused,
		408: ports.EmbedderUnavailable, 429: ports.EmbedderUnavailable, 500: ports.EmbedderUnavailable,
		503: ports.EmbedderUnavailable, 302: ports.EmbedderBlocked,
	}
	for status, kind := range cases {
		p := &provider{reply: func(req embedRequest) (int, string) {
			return status, `{"error":{"code":"SECRET TEXT ` + req.Input[0] + `"}}`
		}}
		srv := httptest.NewServer(p)
		_, err := newEmbedder(t, srv, 3).Embed(context.Background(), []string{"SECRET TEXT"})
		wantKind(t, err, kind)
		srv.Close()
	}
}

func TestProviderTokenNamedUnlessEchoed(t *testing.T) {
	p := &provider{reply: func(embedRequest) (int, string) { return 400, `{"error":{"code":"context_length_exceeded"}}` }}
	srv := httptest.NewServer(p)
	defer srv.Close()
	e := newEmbedder(t, srv, 3)
	_, err := e.Embed(context.Background(), []string{"x"})
	if got := wantKind(t, err, ports.EmbedderRefused); !strings.Contains(got.Message, "context_length_exceeded") {
		t.Fatalf("message = %q", got.Message)
	}
	_, err = e.Embed(context.Background(), []string{"about context_length_exceeded"})
	if got := wantKind(t, err, ports.EmbedderRefused); strings.Contains(got.Message, "context_length_exceeded") {
		t.Fatalf("echoed token kept: %q", got.Message)
	}
}

func TestRedirectRefused(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("redirect followed")
	}))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	_, err := newEmbedder(t, srv, 3).Embed(context.Background(), []string{"x"})
	wantKind(t, err, ports.EmbedderBlocked)
}

func TestNewRefusesRemoteAndBadConfig(t *testing.T) {
	_, err := New(Config{BaseURL: "https://api.example.com/v1", Model: "m", APIKey: testKey})
	wantKind(t, err, ports.EmbedderBlocked)
	_, err = New(Config{BaseURL: "https://api.example.com/v1", Model: "m", AllowRemote: true})
	wantKind(t, err, ports.EmbedderUnauthorized)
	_, err = New(Config{BaseURL: "http://api.example.com/v1", Model: "m", APIKey: testKey, AllowRemote: true})
	wantKind(t, err, ports.EmbedderBlocked)
	if _, err := New(Config{BaseURL: "https://api.example.com/v1", Model: "m", APIKey: testKey, AllowRemote: true}); err != nil {
		t.Fatal(err)
	}
	_, err = New(Config{BaseURL: "http://127.0.0.1:1/v1", Model: ""})
	wantKind(t, err, ports.EmbedderBlocked)
	_, err = New(Config{BaseURL: "http://127.0.0.1:1/v1", Model: "m", Dim: 9000})
	wantKind(t, err, ports.EmbedderBlocked)
	_, err = New(Config{BaseURL: "http://127.0.0.1:1/v1", Model: "m", APIKey: "a b"})
	wantKind(t, err, ports.EmbedderUnauthorized)
}

func TestBatchBoundsSendNothing(t *testing.T) {
	p := &provider{dim: 3}
	srv := httptest.NewServer(p)
	defer srv.Close()
	e := newEmbedder(t, srv, 3)
	_, err := e.Embed(context.Background(), nil)
	wantKind(t, err, ports.EmbedderBlocked)
	_, err = e.Embed(context.Background(), make([]string, ports.MaxEmbedBatch+1))
	wantKind(t, err, ports.EmbedderBlocked)
	_, err = e.Embed(context.Background(), []string{"x", "  "})
	wantKind(t, err, ports.EmbedderBlocked)
	if p.calls.Load() != 0 {
		t.Fatalf("calls = %d", p.calls.Load())
	}
}

func TestProbeCachedOnceUnderConcurrency(t *testing.T) {
	p := &provider{dim: 5}
	srv := httptest.NewServer(p)
	defer srv.Close()
	e := newEmbedder(t, srv, 0)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			space, err := e.Space(context.Background())
			if err != nil || space.Dim != 5 {
				t.Errorf("space = %+v, %v", space, err)
			}
		}()
	}
	wg.Wait()
	if p.calls.Load() != 1 {
		t.Fatalf("probe calls = %d, want 1", p.calls.Load())
	}
	if _, err := e.Embed(context.Background(), []string{"x"}); err != nil {
		t.Fatal(err)
	}
	if p.calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", p.calls.Load())
	}
}

func TestConfiguredDimSkipsProbe(t *testing.T) {
	p := &provider{dim: 3}
	srv := httptest.NewServer(p)
	defer srv.Close()
	e := newEmbedder(t, srv, 3)
	if _, err := e.Space(context.Background()); err != nil || p.calls.Load() != 0 {
		t.Fatalf("Space made %d calls, err %v", p.calls.Load(), err)
	}
}

func TestOverCapBodyRejected(t *testing.T) {
	big := strings.Repeat(" ", int(domain.MaxVectorDim*bytesPerValue+responseOverhead)+10)
	p := &provider{reply: func(embedRequest) (int, string) { return 200, vectorsJSON(1, 3, false) + big }}
	srv := httptest.NewServer(p)
	defer srv.Close()
	_, err := newEmbedder(t, srv, 3).Embed(context.Background(), []string{"x"})
	wantKind(t, err, ports.EmbedderBadResponse)
}

func TestUnavailableWhenStopped(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	e := newEmbedder(t, srv, 3)
	srv.Close()
	_, err := e.Embed(context.Background(), []string{"x"})
	wantKind(t, err, ports.EmbedderUnavailable)
}

type fakeSecrets struct{ values map[string]string }

func (f fakeSecrets) Get(_ context.Context, key string) (string, error) {
	if v, ok := f.values[key]; ok {
		return v, nil
	}
	return "", errors.New("missing")
}
func (fakeSecrets) Set(context.Context, string, string) error { return nil }
func (fakeSecrets) Delete(context.Context, string) error      { return nil }
func (fakeSecrets) Names(context.Context) ([]string, error)   { return nil, nil }

func TestResolveAPIKey(t *testing.T) {
	store := fakeSecrets{values: map[string]string{config.EmbeddingsAPIKeySecret: testKey}}
	got, err := ResolveAPIKey(context.Background(), store, "$keychain", config.EmbeddingsAPIKeySecret)
	if err != nil || got != testKey {
		t.Fatalf("resolve = %q, %v", got, err)
	}
	if got, err := ResolveAPIKey(context.Background(), store, "", config.EmbeddingsAPIKeySecret); err != nil || got != "" {
		t.Fatalf("empty = %q, %v", got, err)
	}
	_, err = ResolveAPIKey(context.Background(), store, testKey, config.EmbeddingsAPIKeySecret)
	wantKind(t, err, ports.EmbedderBlocked)
	_, err = ResolveAPIKey(context.Background(), fakeSecrets{}, "$keychain", config.EmbeddingsAPIKeySecret)
	wantKind(t, err, ports.EmbedderUnauthorized)
}

func TestAPIKeyEnvMatchesSecretStoreNaming(t *testing.T) {
	canonical, err := secrets.NormalizeKey(config.EmbeddingsAPIKeySecret)
	if err != nil {
		t.Fatal(err)
	}
	if want := secrets.DefaultEnvPrefix + canonical; APIKeyEnv != want {
		t.Fatalf("APIKeyEnv = %q, want %q", APIKeyEnv, want)
	}
}

func TestConfigBatchLimitMatchesPort(t *testing.T) {
	if config.MaxEmbeddingsBatch != ports.MaxEmbedBatch {
		t.Fatalf("config max batch %d != port %d", config.MaxEmbeddingsBatch, ports.MaxEmbedBatch)
	}
}

func TestEmbedLearnsDimensionWithOneRequest(t *testing.T) {
	p := &provider{dim: 6}
	srv := httptest.NewServer(p)
	defer srv.Close()
	e := newEmbedder(t, srv, 0)
	vectors, err := e.Embed(context.Background(), []string{"a", "b"})
	if err != nil || len(vectors) != 2 || len(vectors[0]) != 6 || p.calls.Load() != 1 {
		t.Fatalf("embed = %d vectors, calls %d, err %v", len(vectors), p.calls.Load(), err)
	}
	space, err := e.Space(context.Background())
	if err != nil || space.Dim != 6 || p.calls.Load() != 1 {
		t.Fatalf("space = %+v, calls %d, err %v", space, p.calls.Load(), err)
	}
	// A later answer of another dimension contradicts the learned space.
	p.dim = 7
	_, err = e.Embed(context.Background(), []string{"c"})
	wantKind(t, err, ports.EmbedderMisconfigured)
}

func TestBlockedProbeWaiterLeavesOthersWaiting(t *testing.T) {
	release := make(chan struct{})
	p := &provider{dim: 4}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		p.ServeHTTP(w, r)
	}))
	defer srv.Close()
	e := newEmbedder(t, srv, 0)
	waiting, cancel := context.WithCancel(context.Background())
	firstErr := make(chan error, 1)
	go func() {
		_, err := e.Space(waiting)
		firstErr <- err
	}()
	second := make(chan domain.VectorSpace, 1)
	go func() {
		space, err := e.Space(context.Background())
		if err != nil {
			t.Errorf("second waiter: %v", err)
		}
		second <- space
	}()
	cancel()
	embedErr := wantKind(t, <-firstErr, ports.EmbedderUnavailable)
	if !errors.Is(embedErr, context.Canceled) {
		t.Fatalf("first waiter err = %v", embedErr)
	}
	close(release)
	if space := <-second; space.Dim != 4 {
		t.Fatalf("second space = %+v", space)
	}
	if p.calls.Load() != 1 {
		t.Fatalf("probe requests = %d, want 1", p.calls.Load())
	}
}

func TestFailedProbeIsNotCached(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	p := &provider{dim: 3}
	p.reply = func(req embedRequest) (int, string) {
		if fail.Load() {
			return http.StatusServiceUnavailable, `{"error":{"type":"overloaded"}}`
		}
		return http.StatusOK, vectorsJSON(len(req.Input), 3, false)
	}
	srv := httptest.NewServer(p)
	defer srv.Close()
	e := newEmbedder(t, srv, 0)
	if _, err := e.Space(context.Background()); err == nil {
		t.Fatal("failed probe answered a space")
	}
	fail.Store(false)
	space, err := e.Space(context.Background())
	if err != nil || space.Dim != 3 || p.calls.Load() != 2 {
		t.Fatalf("space = %+v, calls %d, err %v", space, p.calls.Load(), err)
	}
}
