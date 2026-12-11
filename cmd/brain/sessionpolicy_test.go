package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpclient"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The server policy in the session hooks (S4 §7): session start caches the
// policy in the per-user config directory and later events upload at its
// level; without a policy the client falls back to metadata. Synthetic
// server, users and prompts only.

// policyProxy fronts the test server: it answers GET /v1/policy itself (or
// 404 for an older server) and records the event uploads.
type policyProxy struct {
	mu     sync.Mutex
	policy string // "" answers 404
	bodies []string
}

func (p *policyProxy) setPolicy(policy string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.policy = policy
}

func (p *policyProxy) uploaded() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.bodies, "\n")
}

func newPolicyProxy(t *testing.T, server *outboxServer) (*policyProxy, string) {
	t.Helper()
	proxy := &policyProxy{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/policy":
			proxy.mu.Lock()
			policy := proxy.policy
			proxy.mu.Unlock()
			if policy == "" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, policy)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/events"):
			raw, _ := io.ReadAll(r.Body)
			proxy.mu.Lock()
			proxy.bodies = append(proxy.bodies, string(raw))
			proxy.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"inserted":1,"duplicates":0}`)
		default:
			server.handler.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return proxy, ts.URL
}

func sessionHookInput(t *testing.T, native, event string, extra map[string]any) string {
	t.Helper()
	body := map[string]any{"session_id": native, "hook_event_name": event}
	for key, value := range extra {
		body[key] = value
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

const promptsPolicyJSON = `{"capture":{"level":"prompts","enforce":true,"transcriptUpload":false},"reflection":{"mode":"agent"}}`

func TestSessionHooksApplyTheCachedServerPolicy(t *testing.T) {
	// Arrange
	server := newOutboxServer(t)
	proxy, proxyURL := newPolicyProxy(t, server)
	cli := enrollOutboxCLIAt(t, server, proxyURL)
	proxy.setPolicy(promptsPolicyJSON)
	run := func(native, event string, extra map[string]any) string {
		t.Helper()
		extra["cwd"] = cli.checkout
		code, stdout, stderr := runWithInputForTest(t, sessionHookInput(t, native, event, extra), "session", "event", "--hook", "claude", "--config", cli.cfgPath)
		if code != 0 || strings.Contains(stdout, "policy") || strings.Contains(stderr, "policy") {
			t.Fatalf("%s %s: %d stdout %q stderr %q", native, event, code, stdout, stderr)
		}
		return stdout
	}

	// Act: session start fetches and caches the policy; the prompt uploads at
	// its level.
	run("s-pol", "SessionStart", map[string]any{"source": "startup"})
	run("s-pol", "UserPromptSubmit", map[string]any{"prompt": "synthetic prompt words"})

	// Assert
	cachePath := filepath.Join(cli.machineDir, httpclient.PolicyCacheFile)
	raw, err := os.ReadFile(cachePath)
	if err != nil || !strings.Contains(string(raw), proxyURL) || strings.Contains(strings.ToLower(string(raw)), "token") {
		t.Fatalf("policy cache = %s, %v", raw, err)
	}
	if !strings.Contains(proxy.uploaded(), "synthetic prompt words") {
		t.Fatalf("uploads at the cached level prompts lack the prompt: %s", proxy.uploaded())
	}

	// Act: an older server without /v1/policy drops the cache at the next
	// session start; the client falls back to metadata.
	proxy.setPolicy("")
	run("s-old", "SessionStart", map[string]any{"source": "startup"})
	run("s-old", "UserPromptSubmit", map[string]any{"prompt": "second synthetic words"})

	// Assert
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Fatalf("policy cache after a 404 = %v, want removed", err)
	}
	if strings.Contains(proxy.uploaded(), "second synthetic words") {
		t.Fatalf("metadata fallback uploaded the prompt: %s", proxy.uploaded())
	}
}

func TestSessionPolicyOfflineKeepsMetadataAndPrintsNothing(t *testing.T) {
	// Arrange: no cached policy and the server is down.
	server := newOutboxServer(t)
	cli := enrollOutboxCLI(t, server)
	server.set(true, 0)
	// Act
	code, stdout, stderr := runWithInputForTest(t, sessionHookInput(t, "s-off", "SessionStart", map[string]any{"source": "startup", "cwd": cli.checkout}),
		"session", "event", "--hook", "claude", "--config", cli.cfgPath)
	// Assert
	if code != 0 || strings.Contains(stdout, "policy") || strings.Contains(stderr, "policy") {
		t.Fatalf("offline start: %d stdout %q stderr %q", code, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(cli.machineDir, httpclient.PolicyCacheFile)); !os.IsNotExist(err) {
		t.Fatalf("policy cache written offline: %v", err)
	}
	cfg, err := config.Load(cli.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := sessionCapture(cfg, sessionOptions{cfgPath: cli.cfgPath}).Level; got != "metadata" {
		t.Fatalf("offline capture level = %s, want metadata", got)
	}
}

func TestSessionPolicyIsServerModeOnly(t *testing.T) {
	// Arrange
	machineDir := t.TempDir()
	previous := sessionMachineDir
	sessionMachineDir = func() (string, error) { return machineDir, nil }
	t.Cleanup(func() { sessionMachineDir = previous })
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = t.TempDir()
	// Act
	refreshSessionPolicy(context.Background(), cfg, sessionOptions{})
	capture := sessionCapture(cfg, sessionOptions{})
	// Assert
	if !reflect.DeepEqual(capture, cfg.EffectiveCapture()) {
		t.Fatalf("local capture = %+v, want the brain.yaml block %+v", capture, cfg.EffectiveCapture())
	}
	if entries, _ := os.ReadDir(machineDir); len(entries) != 0 {
		t.Fatalf("local mode wrote into the config directory: %v", entries)
	}
}

func TestSessionPolicyNeverRecordsAboveTheLocalLevelWithoutAPolicy(t *testing.T) {
	cases := []struct {
		name   string
		local  string
		policy string // "" = older server without a policy (404)
		want   string
		prompt bool // the prompt text is uploaded
	}{
		{"local off, no policy", "off", "", "off", false},
		{"local full, no policy", "full", "", "metadata", false},
		{"local off, enforced policy", "off", promptsPolicyJSON, "prompts", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			server := newOutboxServer(t)
			proxy, proxyURL := newPolicyProxy(t, server)
			cli := enrollOutboxCLIAt(t, server, proxyURL)
			cfg, err := config.Load(cli.cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Capture.Level = domain.CaptureLevel(tc.local)
			if err := config.Save(cli.cfgPath, cfg); err != nil {
				t.Fatal(err)
			}
			proxy.setPolicy(tc.policy)
			// Act
			for _, step := range []struct {
				event string
				extra map[string]any
			}{
				{"SessionStart", map[string]any{"source": "startup"}},
				{"UserPromptSubmit", map[string]any{"prompt": "synthetic local level words"}},
			} {
				step.extra["cwd"] = cli.checkout
				if code, stdout, stderr := runWithInputForTest(t, sessionHookInput(t, "s-lvl", step.event, step.extra),
					"session", "event", "--hook", "claude", "--config", cli.cfgPath); code != 0 {
					t.Fatalf("%s: %d stdout %q stderr %q", step.event, code, stdout, stderr)
				}
			}
			// Assert
			if got := sessionCapture(cfg, sessionOptions{cfgPath: cli.cfgPath}).Level; string(got) != tc.want {
				t.Fatalf("capture level = %s, want %s", got, tc.want)
			}
			uploaded := proxy.uploaded()
			if strings.Contains(uploaded, "synthetic local level words") != tc.prompt {
				t.Fatalf("prompt uploaded = %v, want %v: %s", !tc.prompt, tc.prompt, uploaded)
			}
			if tc.want == "off" && uploaded != "" {
				t.Fatalf("capture off uploaded events: %s", uploaded)
			}
		})
	}
}
