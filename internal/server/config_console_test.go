package server

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func consoleEnv(values map[string]string) func(string) string {
	return func(key string) string {
		if key == "BRAIN_JWT_SECRET" {
			return strings.Repeat("x", 32)
		}
		return values[key]
	}
}

func TestLoadConfigConsoleSwitch(t *testing.T) {
	cases := []struct {
		value    string
		disabled bool
		fails    bool
	}{
		{"", false, false},
		{"on", false, false},
		{"ON", false, false},
		{"1", false, false},
		{"off", true, false},
		{"false", true, false},
		{"0", true, false},
		{"maybe", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			// Act
			cfg, err := LoadConfig(nil, consoleEnv(map[string]string{"BRAIN_CONSOLE": tc.value}))
			// Assert
			if tc.fails {
				if err == nil || !strings.Contains(err.Error(), "BRAIN_CONSOLE") {
					t.Fatalf("err = %v, want a BRAIN_CONSOLE error", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.ConsoleDisabled != tc.disabled {
				t.Fatalf("ConsoleDisabled = %v, want %v", cfg.ConsoleDisabled, tc.disabled)
			}
		})
	}
}

func TestLoadConfigInsecureConsoleCookies(t *testing.T) {
	cases := []struct {
		name      string
		insecure  string
		publicURL string
		wantErr   string
	}{
		{"off by default", "", "https://brain.example.test", ""},
		{"empty public url is refused", "1", "", "BRAIN_PUBLIC_URL"},
		{"localhost", "1", "http://localhost:8080", ""},
		{"loopback address", "true", "http://127.0.0.1:8080", ""},
		{"other loopback address", "1", "http://127.10.0.1:8080", ""},
		{"ipv6 loopback", "1", "http://[::1]:8080", ""},
		{"https loopback uses real cookies", "1", "https://localhost:8443", "https"},
		{"https ipv6 loopback", "1", "https://[::1]:8443", "https"},
		{"non-loopback host", "1", "http://brain.example.test", "loopback"},
		{"localhost lookalike", "1", "http://localhost.example.test:8080", "loopback"},
		{"localhost subdomain", "1", "http://brain.localhost:8080", "loopback"},
		{"LAN address", "1", "http://192.168.1.20:8080", "loopback"},
		{"private address", "1", "http://10.0.0.5:8080", "loopback"},
		{"unspecified address", "1", "http://0.0.0.0:8080", "loopback"},
		{"other scheme", "1", "ftp://localhost", "http"},
		{"not a boolean", "sometimes", "", "BRAIN_CONSOLE_INSECURE_COOKIES"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			cfg, err := LoadConfig(nil, consoleEnv(map[string]string{
				"BRAIN_CONSOLE_INSECURE_COOKIES": tc.insecure,
				"BRAIN_PUBLIC_URL":               tc.publicURL,
			}))
			// Assert
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want one mentioning %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if want := tc.insecure != ""; cfg.ConsoleInsecureCookies != want {
				t.Fatalf("ConsoleInsecureCookies = %v, want %v", cfg.ConsoleInsecureCookies, want)
			}
		})
	}
}

func TestServerServesTheEmbeddedConsole(t *testing.T) {
	cases := []struct {
		name     string
		disabled bool
	}{
		{"default on", false},
		{"BRAIN_CONSOLE=off", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			cfg := DefaultConfig()
			cfg.ConsoleDisabled = tc.disabled
			srv, err := New(context.Background(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = srv.Close() })
			handler := srv.Handler()
			// Act
			root := httptest.NewRecorder()
			handler.ServeHTTP(root, httptest.NewRequest(http.MethodGet, "/", nil))
			health := httptest.NewRecorder()
			handler.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/health", nil))
			unknown := httptest.NewRecorder()
			handler.ServeHTTP(unknown, httptest.NewRequest(http.MethodGet, "/v1/unknown", nil))
			// Assert
			if health.Code != http.StatusOK || unknown.Code != http.StatusNotFound ||
				!strings.HasPrefix(unknown.Header().Get("Content-Type"), "application/json") {
				t.Fatalf("API changed: /health %d, /v1/unknown %d %q", health.Code, unknown.Code, unknown.Header().Get("Content-Type"))
			}
			if tc.disabled {
				if root.Code != http.StatusNotFound || !strings.Contains(root.Body.String(), `"not_found"`) {
					t.Fatalf("/ with the console off = %d %s, want the JSON 404", root.Code, root.Body.String())
				}
				return
			}
			// The repository build has no dist/index.html, so the placeholder
			// (or a local console build) answers with the console headers.
			if root.Code != http.StatusOK || !strings.HasPrefix(root.Header().Get("Content-Type"), "text/html") {
				t.Fatalf("/ = %d %q, want an HTML page", root.Code, root.Header().Get("Content-Type"))
			}
			if csp := root.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
				t.Fatalf("CSP = %q", csp)
			}
			if got := root.Header().Values("X-Content-Type-Options"); len(got) != 1 {
				t.Fatalf("X-Content-Type-Options = %v, want one value", got)
			}
		})
	}
}

func TestInsecureConsoleCookiesLogAWarning(t *testing.T) {
	// Arrange
	cfg := DefaultConfig()
	cfg.ConsoleInsecureCookies = true
	cfg.PublicURL = "http://localhost:8080"
	var logs bytes.Buffer
	// Act
	srv, err := New(context.Background(), cfg, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	// Assert
	if got := strings.Count(logs.String(), "BRAIN_CONSOLE_INSECURE_COOKIES"); got != 1 || !strings.Contains(logs.String(), "level=WARN") {
		t.Fatalf("want one warning about the insecure cookies, got %d:\n%s", got, logs.String())
	}
}
