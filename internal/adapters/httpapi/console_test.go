package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Console dispatch (S5 §4): every API and probe route keeps precedence, the
// API namespace never reaches the console, and unknown routes answer the
// JSON 404 envelope.

const stubConsoleBody = "console page"

func stubConsole() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, stubConsoleBody)
	})
}

func plainRequest(t *testing.T, method, target string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, payload
}

func requireJSONNotFound(t *testing.T, resp *http.Response, payload []byte) {
	t.Helper()
	requireStatus(t, resp, payload, http.StatusNotFound)
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("Content-Type = %q, want JSON", resp.Header.Get("Content-Type"))
	}
	if code := errorCode(t, payload); code != "not_found" {
		t.Fatalf("code = %q, want not_found", code)
	}
}

func TestConsoleKeepsAPIAndProbePrecedence(t *testing.T) {
	// Arrange
	ts, _, _ := newTestServer(t, func(cfg *Config) { cfg.Console = stubConsole() })
	// Act and assert: probes and the API answer as before.
	for _, path := range []string{"/health", "/ready", "/version", "/openapi.json"} {
		resp, payload := plainRequest(t, http.MethodGet, ts.URL+path)
		requireStatus(t, resp, payload, http.StatusOK)
		if strings.Contains(string(payload), stubConsoleBody) {
			t.Fatalf("%s served the console", path)
		}
	}
	resp, payload := plainRequest(t, http.MethodGet, ts.URL+"/v1/auth/me")
	requireStatus(t, resp, payload, http.StatusUnauthorized)
	resp, payload = plainRequest(t, http.MethodGet, ts.URL+"/v1/auth/methods")
	requireStatus(t, resp, payload, http.StatusOK)
	// Unknown API paths stay JSON 404, never the console.
	for _, path := range []string{"/v1", "/v1/", "/v1/unknown", "/v1/projects/p/unknown/deeper", "/v1/assets/app.js"} {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
			resp, payload := plainRequest(t, method, ts.URL+path)
			requireJSONNotFound(t, resp, payload)
		}
	}
	// A known path with another method still answers 405.
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/health"},
		{http.MethodGet, "/v1/auth/login"},
		{http.MethodPut, "/v1/auth/me"},
	} {
		resp, payload := plainRequest(t, tc.method, ts.URL+tc.path)
		requireStatus(t, resp, payload, http.StatusMethodNotAllowed)
	}
	// Everything else outside /v1/ goes to the console.
	for _, path := range []string{"/", "/sessions", "/admin/users/u-1?tab=machines", "/assets/app.js", "/favicon.svg"} {
		resp, payload := plainRequest(t, http.MethodGet, ts.URL+path)
		requireStatus(t, resp, payload, http.StatusOK)
		if string(payload) != stubConsoleBody {
			t.Fatalf("%s body = %q, want the console", path, payload)
		}
	}
}

func TestConsoleRequestsAreLoggedWithAFixedRoute(t *testing.T) {
	// Arrange
	var logs bytes.Buffer
	ts, _, _ := newTestServer(t, func(cfg *Config) {
		cfg.Console = stubConsole()
		cfg.RequestLogger = slog.New(slog.NewJSONHandler(&logs, nil))
	})
	// Act
	resp, payload := plainRequest(t, http.MethodGet, ts.URL+"/knowledge/note/n-secret-path?q=private-query")
	// Assert
	requireStatus(t, resp, payload, http.StatusOK)
	var record map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &record); err != nil {
		t.Fatalf("request log %q: %v", logs.String(), err)
	}
	if record["route"] != consoleRoute {
		t.Fatalf("route = %v, want %q", record["route"], consoleRoute)
	}
	if strings.Contains(logs.String(), "n-secret-path") || strings.Contains(logs.String(), "private-query") {
		t.Fatalf("request log carries the raw path: %s", logs.String())
	}
}

func TestConsoleDisabledAnswersJSON404(t *testing.T) {
	// Arrange: Console nil is BRAIN_CONSOLE=off.
	ts, _, _ := newTestServer(t, nil)
	// Act and assert
	for _, path := range []string{"/", "/sessions", "/assets/app.js", "/v1/unknown"} {
		resp, payload := plainRequest(t, http.MethodGet, ts.URL+path)
		requireJSONNotFound(t, resp, payload)
	}
	resp, payload := plainRequest(t, http.MethodGet, ts.URL+"/health")
	requireStatus(t, resp, payload, http.StatusOK)
	session := loginAs(t, ts.URL, adminLogin, adminPassword)
	resp, payload = jsonRequest(t, http.MethodGet, ts.URL+"/v1/auth/me", nil, session.AccessToken)
	requireStatus(t, resp, payload, http.StatusOK)
}

func TestSignInMethods(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"password only", nil, `{"password":true}`},
		{"oidc default name", func(cfg *Config) { cfg.OIDC = &fakeOIDCProvider{} },
			`{"password":true,"oidc":{"displayName":"Single sign-on","loginPath":"/v1/auth/oidc/login"}}`},
		{"oidc named", func(cfg *Config) { cfg.OIDC = &fakeOIDCProvider{}; cfg.OIDCDisplayName = "Example SSO" },
			`{"password":true,"oidc":{"displayName":"Example SSO","loginPath":"/v1/auth/oidc/login"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			ts, _, _ := newTestServer(t, tc.mutate)
			// Act
			resp, payload := plainRequest(t, http.MethodGet, ts.URL+"/v1/auth/methods")
			// Assert
			requireStatus(t, resp, payload, http.StatusOK)
			if got := strings.TrimSpace(string(payload)); got != tc.want {
				t.Fatalf("body = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestMeListsEffectiveCapabilities(t *testing.T) {
	// Arrange
	ts, _, _ := newTestServer(t, nil)
	session := loginAs(t, ts.URL, adminLogin, adminPassword)
	resp, payload := jsonRequest(t, http.MethodPost, ts.URL+"/v1/tokens", map[string]any{"name": "read only", "scopes": []string{"read"}}, session.AccessToken)
	requireStatus(t, resp, payload, http.StatusCreated)
	var minted createTokenResponse
	if err := json.Unmarshal(payload, &minted); err != nil {
		t.Fatal(err)
	}
	readCapabilities := []domain.Capability{}
	for _, capability := range domain.RoleAdmin.Capabilities() {
		if capability.Scope() == domain.TokenScopeRead {
			readCapabilities = append(readCapabilities, capability)
		}
	}
	cases := []struct {
		name  string
		token string
		want  []domain.Capability
	}{
		{"login session gets the role table", session.AccessToken, domain.RoleAdmin.Capabilities()},
		{"read-scoped token is narrowed", minted.Token, readCapabilities},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			resp, payload := jsonRequest(t, http.MethodGet, ts.URL+"/v1/auth/me", nil, tc.token)
			// Assert
			requireStatus(t, resp, payload, http.StatusOK)
			var me meResponse
			if err := json.Unmarshal(payload, &me); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(me.Capabilities, tc.want) {
				t.Fatalf("capabilities = %v, want %v", me.Capabilities, tc.want)
			}
			if me.User.Role != domain.RoleAdmin || me.User.ID == "" || me.User.Login != adminLogin {
				t.Fatalf("user = %+v", me.User)
			}
		})
	}
}

func TestOpenAPICapabilityEnumMatchesTheRoleTable(t *testing.T) {
	// Arrange
	document := loadOpenAPIDocument(t)
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	enum := schemas["Capability"].(map[string]any)["enum"].([]any)
	// Act
	documented := make([]domain.Capability, 0, len(enum))
	for _, value := range enum {
		documented = append(documented, domain.Capability(value.(string)))
	}
	// Assert
	if !slices.Equal(documented, domain.AllCapabilities()) {
		t.Fatalf("openapi Capability enum = %v, want %v", documented, domain.AllCapabilities())
	}
}
