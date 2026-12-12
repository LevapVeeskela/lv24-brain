package webconsole

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

const testIndex = `<!doctype html><title>console</title><script type="module" src="/assets/app-1a2b.js"></script>`

func builtFiles() fstest.MapFS {
	return fstest.MapFS{
		".keep":                 {Data: []byte{}},
		"index.html":            {Data: []byte(testIndex)},
		"favicon.svg":           {Data: []byte("<svg/>")},
		"manifest.json":         {Data: []byte("{}")},
		"assets/app-1a2b.js":    {Data: []byte("console.log(1)")},
		"assets/app-1a2b.css":   {Data: []byte("body{}")},
		"assets/app-1a2b.map":   {Data: []byte("{}")},
		"assets/font.woff2":     {Data: []byte("wOF2")},
		"assets/.hidden.js":     {Data: []byte("secret")},
		".well-known/x.txt":     {Data: []byte("dot directory")},
		"assets/nested/img.svg": {Data: []byte("<svg/>")},
	}
}

func newHandler(t *testing.T, files fstest.MapFS) *Handler {
	t.Helper()
	opts := Options{NotFound: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found"}}`))
	})}
	if files != nil {
		opts.Files = files
	}
	h, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return h
}

func get(h http.Handler, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func TestServesFilesWithTypesAndCacheHeaders(t *testing.T) {
	// Arrange
	h := newHandler(t, builtFiles())
	cases := []struct {
		target, contentType, cache, body string
	}{
		{"/", "text/html; charset=utf-8", cacheRevalidate, testIndex},
		{"/index.html", "text/html; charset=utf-8", cacheRevalidate, testIndex},
		{"/favicon.svg", "image/svg+xml", cacheRevalidate, "<svg/>"},
		{"/manifest.json", "application/json", cacheRevalidate, "{}"},
		{"/assets/app-1a2b.js", "text/javascript; charset=utf-8", cacheImmutable, "console.log(1)"},
		{"/assets/app-1a2b.css", "text/css; charset=utf-8", cacheImmutable, "body{}"},
		{"/assets/app-1a2b.map", "application/json", cacheImmutable, "{}"},
		{"/assets/font.woff2", "font/woff2", cacheImmutable, "wOF2"},
		{"/assets/nested/img.svg", "image/svg+xml", cacheImmutable, "<svg/>"},
	}
	for _, tc := range cases {
		t.Run(tc.target, func(t *testing.T) {
			// Act
			rec := get(h, http.MethodGet, tc.target)
			// Assert
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != tc.contentType {
				t.Errorf("Content-Type = %q, want %q", got, tc.contentType)
			}
			if got := rec.Header().Get("Cache-Control"); got != tc.cache {
				t.Errorf("Cache-Control = %q, want %q", got, tc.cache)
			}
			if rec.Body.String() != tc.body {
				t.Errorf("body = %q, want %q", rec.Body.String(), tc.body)
			}
			assertSecurityHeaders(t, rec)
		})
	}
}

func TestFallsBackToIndexOnlyForExtensionlessClientRoutes(t *testing.T) {
	// Arrange
	h := newHandler(t, builtFiles())
	cases := []struct {
		target string
		index  bool
	}{
		{"/sessions", true},
		{"/sessions/", true},
		{"/knowledge/note/n-1", true},
		{"/admin/users/u-1?tab=machines", true},
		{"/missing.js", false},
		{"/assets/missing.js", false},
		{"/assets/missing", false},
		{"/assets", false},
		{"/assets/", false},
		{"/deep/missing.png", false},
		{"/route.js/", false},
	}
	for _, tc := range cases {
		t.Run(tc.target, func(t *testing.T) {
			// Act
			rec := get(h, http.MethodGet, tc.target)
			// Assert
			if tc.index {
				if rec.Code != http.StatusOK || rec.Body.String() != testIndex {
					t.Fatalf("status = %d body = %q, want the index", rec.Code, rec.Body.String())
				}
				if got := rec.Header().Get("Cache-Control"); got != cacheRevalidate {
					t.Errorf("Cache-Control = %q, want %q", got, cacheRevalidate)
				}
				return
			}
			if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "<!doctype") {
				t.Fatalf("status = %d body = %q, want the not-found handler", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestRefusesTraversalDotfilesAndAPIPaths(t *testing.T) {
	// Arrange
	h := newHandler(t, builtFiles())
	targets := []string{
		"/.keep",
		"/assets/.hidden.js",
		"/.well-known/x.txt",
		"/..%2fgo.mod",
		"/%2e%2e/go.mod",
		"/assets%2fapp-1a2b.js",
		"/assets/..%2f..%2fgo.mod",
		"/a\\b",
		"/assets\\app-1a2b.js",
		"/v1",
		"/v1/",
		"/v1/unknown",
		"/v1/auth/me",
	}
	for _, target := range targets {
		t.Run(target, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, target, nil)
			rec := httptest.NewRecorder()
			// Act
			h.ServeHTTP(rec, req)
			// Assert
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d body = %q, want 404", rec.Code, rec.Body.String())
			}
			if body := rec.Body.String(); strings.Contains(body, "secret") || strings.Contains(body, "dot directory") || strings.Contains(body, "<!doctype") {
				t.Fatalf("body leaked content: %q", body)
			}
		})
	}
}

func TestHeadServesAndOtherMethodsGetNotFound(t *testing.T) {
	// Arrange
	h := newHandler(t, builtFiles())
	// Act
	head := get(h, http.MethodHead, "/assets/app-1a2b.js")
	// Assert
	if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("Cache-Control") != cacheImmutable {
		t.Fatalf("HEAD = %d, body %d bytes, cache %q", head.Code, head.Body.Len(), head.Header().Get("Cache-Control"))
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions} {
		for _, target := range []string{"/", "/sessions", "/assets/app-1a2b.js"} {
			// Act
			rec := get(h, method, target)
			// Assert: the JSON not-found answer, never 405 or the index.
			if rec.Code != http.StatusNotFound || rec.Header().Get("Allow") != "" || !strings.Contains(rec.Body.String(), "not_found") {
				t.Fatalf("%s %s = %d Allow %q body %q, want the not-found handler", method, target, rec.Code, rec.Header().Get("Allow"), rec.Body.String())
			}
			assertSecurityHeaders(t, rec)
		}
	}
}

func TestReservedPathsNeverFallBackToTheIndex(t *testing.T) {
	// Arrange
	h := newHandler(t, builtFiles())
	for _, target := range reservedPathTable(true) {
		t.Run(target, func(t *testing.T) {
			// Act
			rec := get(h, http.MethodGet, target)
			// Assert
			if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "<!doctype") {
				t.Fatalf("status = %d body = %q, want the not-found handler", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestReservedPath(t *testing.T) {
	for _, target := range reservedPathTable(true) {
		if !ReservedPath(target) {
			t.Errorf("ReservedPath(%q) = false, want true", target)
		}
	}
	for _, target := range reservedPathTable(false) {
		if ReservedPath(target) {
			t.Errorf("ReservedPath(%q) = true, want false", target)
		}
	}
}

// reservedPathTable lists reserved paths (true) or console paths (false).
func reservedPathTable(reserved bool) []string {
	if reserved {
		return []string{
			"/v1", "/v1/", "/v1/auth/me", "/V1/unknown",
			"/health", "/health/", "/health/live", "/Health",
			"/ready", "/ready/db", "/version", "/version/x",
			"/openapi.json", "/openapi.yaml", "/openapi", "/openapi/v3",
			"/healthz", "/healthz/", "/readyz", "/livez", "/metrics", "/status", "/ping", "/PING",
			"/api", "/api/", "/api/v1/users",
			"/.well-known", "/.well-known/openid-configuration",
		}
	}
	return []string{
		"/", "/sessions", "/sessions/s-1", "/admin/health", "/admin/settings",
		"/healthy", "/readiness", "/versions", "/apis", "/api-keys", "/statuses",
		"/pings", "/metrics-board", "/v1x", "/v2/x", "/assets/app-1a2b.js", "/knowledge/note/n1",
	}
}

func TestPlaceholderWhenTheBuildIsAbsent(t *testing.T) {
	cases := map[string]fstest.MapFS{
		"nil files":      nil,
		"only keep file": {".keep": {Data: []byte{}}},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			// Arrange
			h := newHandler(t, files)
			// Act
			root := get(h, http.MethodGet, "/")
			route := get(h, http.MethodGet, "/sessions/s-1")
			keep := get(h, http.MethodGet, "/.keep")
			// Assert
			if h.Built() {
				t.Fatal("Built() = true without index.html")
			}
			for _, rec := range []*httptest.ResponseRecorder{root, route} {
				if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "The console is not built into this binary") {
					t.Fatalf("status = %d body = %q, want the placeholder", rec.Code, rec.Body.String())
				}
				if rec.Header().Get("Content-Type") != "text/html; charset=utf-8" || rec.Header().Get("Cache-Control") != cacheRevalidate {
					t.Fatalf("headers = %v", rec.Header())
				}
				assertSecurityHeaders(t, rec)
			}
			if keep.Code != http.StatusNotFound {
				t.Fatalf("/.keep status = %d, want 404", keep.Code)
			}
		})
	}
}

func TestPlaceholderIsStaticHTML(t *testing.T) {
	// Arrange
	page := strings.ToLower(string(Placeholder()))
	// Assert: the CSP forbids inline code, so the page has none.
	for _, forbidden := range []string{"<script", "<style", "style=", "onload", "javascript:"} {
		if strings.Contains(page, forbidden) {
			t.Errorf("placeholder contains %q", forbidden)
		}
	}
	if !strings.Contains(page, "npm ci &amp;&amp; npm run build") || !strings.Contains(page, "web/console") {
		t.Error("placeholder does not say how to build the console")
	}
}

func TestEmbeddedBuildNeverServesTheKeepFile(t *testing.T) {
	// Arrange
	h, err := New(Options{Files: Embedded()})
	if err != nil {
		t.Fatal(err)
	}
	// Act
	rec := get(h, http.MethodGet, "/.keep")
	// Assert
	if rec.Code != http.StatusNotFound {
		t.Fatalf("/.keep status = %d, want 404", rec.Code)
	}
}

func assertSecurityHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	want := map[string]string{
		"Content-Security-Policy": ContentSecurityPolicy,
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
	}
	for name, value := range want {
		if got := rec.Header().Values(name); len(got) != 1 || got[0] != value {
			t.Errorf("%s = %q, want exactly %q", name, got, value)
		}
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("console response enables CORS")
	}
}
