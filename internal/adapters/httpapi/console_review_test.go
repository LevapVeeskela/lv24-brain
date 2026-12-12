package httpapi

import (
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/levapveeskela/lv24-brain/internal/adapters/webconsole"
)

// Review round 1 of the console dispatch (S5 §4): the real console handler
// behind the HTTP API, other methods and reserved paths.

func newRealConsoleServer(t *testing.T) string {
	t.Helper()
	console, err := webconsole.New(webconsole.Options{
		Files: fstest.MapFS{
			"index.html":         {Data: []byte("<!doctype html><title>console</title>")},
			"assets/app-1a2b.js": {Data: []byte("console.log(1)")},
		},
		NotFound: NotFoundHandler(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts, _, _ := newTestServer(t, func(cfg *Config) { cfg.Console = console })
	return ts.URL
}

func TestConsoleAnswersOtherMethodsWithTheJSON404(t *testing.T) {
	// Arrange (F3)
	base := newRealConsoleServer(t)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		for _, path := range []string{"/", "/sessions", "/assets/app-1a2b.js", "/no-such-page"} {
			// Act
			resp, payload := plainRequest(t, method, base+path)
			// Assert
			requireJSONNotFound(t, resp, payload)
			if resp.Header.Get("Allow") != "" {
				t.Fatalf("%s %s sends Allow %q", method, path, resp.Header.Get("Allow"))
			}
		}
	}
	// A real route with a wrong method keeps its 405.
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/health"},
		{http.MethodDelete, "/openapi.json"},
		{http.MethodGet, "/v1/auth/logout"},
	} {
		resp, payload := plainRequest(t, tc.method, base+tc.path)
		requireStatus(t, resp, payload, http.StatusMethodNotAllowed)
	}
}

func TestReservedPathsNeverReachTheConsole(t *testing.T) {
	// Arrange (F4): a stub console would answer 200 to anything it is given.
	ts, _, _ := newTestServer(t, func(cfg *Config) { cfg.Console = stubConsole() })
	real := newRealConsoleServer(t)
	paths := []string{
		"/healthz", "/readyz", "/livez", "/metrics", "/status", "/ping", "/Health",
		"/health/live", "/ready/db", "/version/x", "/openapi.yaml", "/openapi/v3",
		"/api", "/api/v1/users", "/.well-known/openid-configuration",
	}
	for _, base := range []string{ts.URL, real} {
		for _, path := range paths {
			// Act
			resp, payload := plainRequest(t, http.MethodGet, base+path)
			// Assert
			requireJSONNotFound(t, resp, payload)
			if strings.Contains(string(payload), stubConsoleBody) || strings.Contains(string(payload), "<!doctype") {
				t.Fatalf("%s reached the console", path)
			}
		}
	}
	// Real probe routes still answer, and console paths still get the index.
	for _, path := range []string{"/health", "/ready", "/version", "/openapi.json"} {
		resp, payload := plainRequest(t, http.MethodGet, real+path)
		requireStatus(t, resp, payload, http.StatusOK)
	}
	for _, path := range []string{"/", "/admin/health", "/healthy", "/api-keys"} {
		resp, payload := plainRequest(t, http.MethodGet, real+path)
		requireStatus(t, resp, payload, http.StatusOK)
		if !strings.Contains(string(payload), "<!doctype") {
			t.Fatalf("%s body = %q, want the index", path, payload)
		}
	}
}
