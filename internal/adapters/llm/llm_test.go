package llm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/secrets"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const testKey = "KEY-MARKER-7f3a"

func wantKind(t *testing.T, err error, want ports.GeneratorErrorKind) *ports.GeneratorError {
	t.Helper()
	var genErr *ports.GeneratorError
	if !errors.As(err, &genErr) {
		t.Fatalf("error = %v (%T), want *ports.GeneratorError of kind %q", err, err, want)
	}
	if genErr.Kind != want {
		t.Fatalf("kind = %q (%v), want %q", genErr.Kind, err, want)
	}
	return genErr
}

func TestNewRefusesInvalidConfig(t *testing.T) {
	valid := Config{Kind: KindOpenAICompatible, BaseURL: "http://127.0.0.1:11434/v1", Model: "m"}
	cases := []struct {
		name   string
		mutate func(*Config)
		want   ports.GeneratorErrorKind
	}{
		{"unknown kind", func(c *Config) { c.Kind = "gemini" }, ports.GeneratorBlocked},
		{"empty kind", func(c *Config) { c.Kind = "" }, ports.GeneratorBlocked},
		{"empty model", func(c *Config) { c.Model = "  " }, ports.GeneratorBlocked},
		{"negative timeout", func(c *Config) { c.Timeout = -1 }, ports.GeneratorBlocked},
		{"relative url", func(c *Config) { c.BaseURL = "/v1" }, ports.GeneratorBlocked},
		{"empty url", func(c *Config) { c.BaseURL = "" }, ports.GeneratorBlocked},
		{"ftp scheme", func(c *Config) { c.BaseURL = "ftp://127.0.0.1/v1" }, ports.GeneratorBlocked},
		{"no host", func(c *Config) { c.BaseURL = "http:///v1" }, ports.GeneratorBlocked},
		{"userinfo", func(c *Config) { c.BaseURL = "http://u:p@127.0.0.1/v1" }, ports.GeneratorBlocked},
		{"query", func(c *Config) { c.BaseURL = "http://127.0.0.1/v1?k=v" }, ports.GeneratorBlocked},
		{"empty query", func(c *Config) { c.BaseURL = "http://127.0.0.1/v1?" }, ports.GeneratorBlocked},
		{"fragment", func(c *Config) { c.BaseURL = "http://127.0.0.1/v1#f" }, ports.GeneratorBlocked},
		{"remote without allow", func(c *Config) { c.BaseURL = "https://llm.example.com/v1"; c.APIKey = testKey }, ports.GeneratorBlocked},
		{"remote http with allow", func(c *Config) {
			c.BaseURL, c.AllowRemote, c.APIKey = "http://llm.example.com/v1", true, testKey
		}, ports.GeneratorBlocked},
		{"lan ip without allow", func(c *Config) { c.BaseURL = "http://192.0.2.10:11434/v1" }, ports.GeneratorBlocked},
		{"remote without key", func(c *Config) { c.BaseURL, c.AllowRemote = "https://llm.example.com/v1", true }, ports.GeneratorUnauthorized},
		{"anthropic without key", func(c *Config) { c.Kind = KindAnthropic }, ports.GeneratorUnauthorized},
		{"key with newline", func(c *Config) { c.APIKey = "abc\r\nX-Injected: 1" }, ports.GeneratorUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.mutate(&cfg)
			gen, err := New(cfg)
			if gen != nil {
				t.Fatalf("New returned an adapter for an invalid config")
			}
			wantKind(t, err, tc.want)
		})
	}
}

func TestNewAcceptsValidConfig(t *testing.T) {
	cases := []Config{
		{Kind: KindOpenAICompatible, BaseURL: "http://127.0.0.1:11434/v1", Model: "m"},
		{Kind: KindOpenAICompatible, BaseURL: "http://LOCALHOST:8080/v1/", Model: "m"},
		{Kind: KindOpenAICompatible, BaseURL: "http://[::1]:8080/v1", Model: "m"},
		{Kind: KindOpenAICompatible, BaseURL: "HTTPS://llm.example.com/v1", Model: "m", APIKey: testKey, AllowRemote: true},
		{Kind: KindAnthropic, BaseURL: "https://api.example.com", Model: "m", APIKey: testKey, AllowRemote: true},
		{Kind: KindAnthropic, BaseURL: "http://127.0.0.1:9000", Model: "m", APIKey: testKey},
	}
	for _, cfg := range cases {
		if _, err := New(cfg); err != nil {
			t.Errorf("New(%s %s) = %v", cfg.Kind, cfg.BaseURL, err)
		}
	}
}

func TestNewErrorsNeverEchoURLOrKey(t *testing.T) {
	cfgs := []Config{
		{Kind: KindOpenAICompatible, BaseURL: "https://user:PW-MARKER@llm.example.com/v1", Model: "m", APIKey: testKey, AllowRemote: true},
		{Kind: KindOpenAICompatible, BaseURL: "https://llm.example.com/v1?key=Q-MARKER", Model: "m", APIKey: testKey, AllowRemote: true},
		{Kind: KindOpenAICompatible, BaseURL: "https://llm.example.com/v1", Model: "m", APIKey: testKey},
		{Kind: KindOpenAICompatible, BaseURL: "http://127.0.0.1/v1", Model: "m", APIKey: testKey + "\n"},
	}
	for _, cfg := range cfgs {
		_, err := New(cfg)
		if err == nil {
			t.Fatalf("New(%q) succeeded", cfg.BaseURL)
		}
		for _, marker := range []string{"PW-MARKER", "Q-MARKER", testKey, "example.com"} {
			if strings.Contains(err.Error(), marker) {
				t.Errorf("error %q contains %q", err, marker)
			}
		}
	}
}

func TestNewDoesNotMutateSuppliedClient(t *testing.T) {
	supplied := &http.Client{}
	_, err := New(Config{Kind: KindOpenAICompatible, BaseURL: "http://127.0.0.1:1/v1", Model: "m", HTTPClient: supplied})
	if err != nil {
		t.Fatal(err)
	}
	if supplied.CheckRedirect != nil || supplied.Timeout != 0 || supplied.Transport != nil {
		t.Fatalf("supplied client was modified: %+v", supplied)
	}
}

func TestNewAppliesDefaultTimeout(t *testing.T) {
	gen, err := New(Config{Kind: KindOpenAICompatible, BaseURL: "http://127.0.0.1:1/v1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if got := gen.(*openAICompatible).sender.client.Timeout; got != DefaultTimeout {
		t.Fatalf("timeout = %v, want %v", got, DefaultTimeout)
	}
}

type fakeSecrets struct {
	values map[string]string
	err    error
	asked  []string
}

func (f *fakeSecrets) Get(_ context.Context, key string) (string, error) {
	f.asked = append(f.asked, key)
	if f.err != nil {
		return "", f.err
	}
	value, ok := f.values[key]
	if !ok {
		return "", domain.ErrNotFound
	}
	return value, nil
}

func (f *fakeSecrets) Set(context.Context, string, string) error { return errors.New("read-only") }
func (f *fakeSecrets) Delete(context.Context, string) error      { return errors.New("read-only") }
func (f *fakeSecrets) Names(context.Context) ([]string, error)   { return nil, nil }

func TestResolveAPIKey(t *testing.T) {
	ctx := context.Background()
	store := &fakeSecrets{values: map[string]string{APIKeySecret: testKey}}

	got, err := ResolveAPIKey(ctx, store, "")
	if err != nil || got != "" || len(store.asked) != 0 {
		t.Fatalf("empty reference = %q, %v (asked %v)", got, err, store.asked)
	}
	got, err = ResolveAPIKey(ctx, store, KeychainReference)
	if err != nil || got != testKey {
		t.Fatalf("keychain reference = %q, %v", got, err)
	}
	if store.asked[0] != APIKeySecret {
		t.Fatalf("asked for %q, want %q", store.asked[0], APIKeySecret)
	}
}

func TestResolveAPIKeyMissing(t *testing.T) {
	ctx := context.Background()
	stores := map[string]ports.SecretStore{
		"nil store":   nil,
		"not found":   &fakeSecrets{values: map[string]string{}},
		"empty value": &fakeSecrets{values: map[string]string{APIKeySecret: ""}},
		"store error": &fakeSecrets{err: errors.New("backend unavailable")},
	}
	for name, store := range stores {
		t.Run(name, func(t *testing.T) {
			_, err := ResolveAPIKey(ctx, store, KeychainReference)
			genErr := wantKind(t, err, ports.GeneratorUnauthorized)
			for _, want := range []string{APIKeySecret, apiKeyEnv} {
				if !strings.Contains(genErr.Message, want) {
					t.Errorf("message %q does not name %q", genErr.Message, want)
				}
			}
		})
	}
}

func TestResolveAPIKeyRefusesLiteralWithoutEcho(t *testing.T) {
	store := &fakeSecrets{values: map[string]string{APIKeySecret: "x"}}
	_, err := ResolveAPIKey(context.Background(), store, "sk-"+testKey)
	if err == nil {
		t.Fatal("literal key accepted")
	}
	if strings.Contains(err.Error(), testKey) {
		t.Fatalf("error echoes the reference: %v", err)
	}
	if len(store.asked) != 0 {
		t.Fatalf("store consulted for a literal reference")
	}
}

func TestAPIKeyEnvMatchesSecretStoreNaming(t *testing.T) {
	canonical, err := secrets.NormalizeKey(APIKeySecret)
	if err != nil {
		t.Fatal(err)
	}
	if want := secrets.DefaultEnvPrefix + canonical; apiKeyEnv != want {
		t.Fatalf("apiKeyEnv = %q, want %q", apiKeyEnv, want)
	}
}

func TestLoopbackOnlyControl(t *testing.T) {
	for _, address := range []string{"127.0.0.1:80", "127.8.9.10:1", "[::1]:443"} {
		if err := loopbackOnly("tcp", address, nil); err != nil {
			t.Errorf("loopbackOnly(%q) = %v", address, err)
		}
	}
	for _, address := range []string{"192.0.2.1:80", "[2001:db8::1]:443", "10.0.0.1:1", "garbage"} {
		if err := loopbackOnly("tcp", address, nil); !errors.Is(err, errNonLoopbackDial) {
			t.Errorf("loopbackOnly(%q) = %v, want errNonLoopbackDial", address, err)
		}
	}
}

func TestLoopbackTransportRefusesRemoteDial(t *testing.T) {
	transport, ok := guardedTransport(nil, true).(*http.Transport)
	if !ok {
		t.Fatal("guarded transport is not an *http.Transport")
	}
	if transport.Proxy != nil {
		t.Fatal("loopback transport keeps a proxy")
	}
	// Control runs after the address is resolved and before connect, so no
	// packet leaves for this reserved documentation address.
	conn, err := transport.DialContext(context.Background(), "tcp", "192.0.2.1:9")
	if conn != nil {
		conn.Close()
	}
	if !errors.Is(err, errNonLoopbackDial) {
		t.Fatalf("dial = %v, want errNonLoopbackDial", err)
	}
}

func TestLoopbackGuardAppliedToSuppliedTransport(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	gen, err := New(Config{Kind: KindOpenAICompatible, BaseURL: srv.URL, Model: "m", HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	transport := gen.(*openAICompatible).sender.client.Transport.(*http.Transport)
	if transport == srv.Client().Transport {
		t.Fatal("supplied transport was not cloned")
	}
	_, err = transport.DialContext(context.Background(), "tcp", "192.0.2.1:9")
	if !errors.Is(err, errNonLoopbackDial) {
		t.Fatalf("dial = %v, want errNonLoopbackDial", err)
	}
}

// recordingTransport stands in for a replaced http.DefaultTransport.
type recordingTransport struct{ calls atomic.Int32 }

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.calls.Add(1)
	return nil, errors.New("default transport must not be used")
}

func TestGuardDoesNotDependOnDefaultTransport(t *testing.T) {
	original := http.DefaultTransport
	replaced := &recordingTransport{}
	http.DefaultTransport = replaced
	t.Cleanup(func() { http.DefaultTransport = original })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	t.Cleanup(srv.Close)
	gen, err := New(Config{Kind: KindOpenAICompatible, BaseURL: srv.URL, Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	transport, ok := gen.(*openAICompatible).sender.client.Transport.(*http.Transport)
	if !ok {
		t.Fatal("adapter does not own an *http.Transport")
	}
	if transport.Proxy != nil || !transport.ForceAttemptHTTP2 || transport.TLSHandshakeTimeout == 0 || transport.IdleConnTimeout == 0 {
		t.Fatalf("transport defaults missing: %+v", transport)
	}
	if _, err := transport.DialContext(context.Background(), "tcp", "192.0.2.1:9"); !errors.Is(err, errNonLoopbackDial) {
		t.Fatalf("dial = %v, want errNonLoopbackDial", err)
	}
	if _, err := gen.Generate(context.Background(), ports.TextRequest{Prompt: "p"}); err != nil {
		t.Fatal(err)
	}
	if replaced.calls.Load() != 0 {
		t.Fatal("http.DefaultTransport was used")
	}
}

func TestRemoteTransportIsNotGuarded(t *testing.T) {
	transport := guardedTransport(nil, false).(*http.Transport)
	if transport.Proxy == nil {
		t.Fatal("remote transport lost the environment proxy")
	}
}

func TestTransportErrorMapsGuardToBlocked(t *testing.T) {
	err := transportError(context.Background(), &netOpError{err: errNonLoopbackDial})
	wantKind(t, err, ports.GeneratorBlocked)
}

type netOpError struct{ err error }

func (e *netOpError) Error() string { return "dial: " + e.err.Error() }
func (e *netOpError) Unwrap() error { return e.err }

func TestAnthropicPath(t *testing.T) {
	cases := map[string]string{
		"https://api.example.com":          "https://api.example.com/v1/messages",
		"https://api.example.com/":         "https://api.example.com/v1/messages",
		"https://api.example.com/v1":       "https://api.example.com/v1/messages",
		"https://api.example.com/v1/":      "https://api.example.com/v1/messages",
		"https://gw.example.com/anthropic": "https://gw.example.com/anthropic/v1/messages",
	}
	for base, want := range cases {
		ep, err := parseEndpoint(base, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := anthropicPath(ep); got != want {
			t.Errorf("anthropicPath(%q) = %q, want %q", base, got, want)
		}
	}
}
