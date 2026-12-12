package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Cookie mode of the browser console (S5 §4.1).

// consoleCall is one request as the console's fetch would send it.
type consoleCall struct {
	method, target string
	body           any
	cookie         *http.Cookie
	bearer         string
	// headers default to the console header and the test server's origin;
	// a key with an empty value removes that header.
	headers map[string]string
	origin  string
}

func doConsole(t *testing.T, call consoleCall) (*http.Response, []byte) {
	t.Helper()
	var reader io.Reader
	if call.body != nil {
		raw, err := json.Marshal(call.body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(call.method, call.target, reader)
	if err != nil {
		t.Fatal(err)
	}
	if call.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set(ConsoleHeader, "1")
	req.Header.Set("Origin", call.origin)
	for name, value := range call.headers {
		if value == "" {
			req.Header.Del(name)
			continue
		}
		req.Header.Set(name, value)
	}
	if call.cookie != nil {
		req.AddCookie(call.cookie)
	}
	if call.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+call.bearer)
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

// responseCookie returns the cookie named name that resp sets, or nil.
func responseCookie(resp *http.Response, name string) *http.Cookie {
	for _, cookie := range resp.Cookies() {
		if cookie.Name == name {
			return cookie
		}
	}
	return nil
}

// webLogin signs in as the console and returns the refresh cookie.
func webLogin(t *testing.T, baseURL, login, password string) (*http.Cookie, webSessionResponse) {
	t.Helper()
	resp, payload := doConsole(t, consoleCall{
		method: http.MethodPost, target: baseURL + "/v1/auth/login", origin: baseURL,
		body: map[string]string{"login": login, "password": password, "client": "web"},
	})
	requireStatus(t, resp, payload, http.StatusOK)
	cookie := responseCookie(resp, RefreshCookieName)
	if cookie == nil || cookie.Value == "" {
		t.Fatalf("login set no refresh cookie: %v", resp.Header.Values("Set-Cookie"))
	}
	var session webSessionResponse
	if err := json.Unmarshal(payload, &session); err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: cookie.Name, Value: cookie.Value}, session
}

func cookieRefresh(t *testing.T, baseURL string, cookie *http.Cookie) (*http.Response, []byte) {
	t.Helper()
	return doConsole(t, consoleCall{method: http.MethodPost, target: baseURL + "/v1/auth/refresh", origin: baseURL, cookie: cookie})
}

func TestWebLoginSetsTheRefreshCookieAndOmitsItFromTheBody(t *testing.T) {
	// Arrange
	ts, _, _ := newTestServer(t, nil)
	// Act
	resp, payload := doConsole(t, consoleCall{
		method: http.MethodPost, target: ts.URL + "/v1/auth/login", origin: ts.URL,
		body: map[string]string{"login": adminLogin, "password": adminPassword, "client": "web"},
	})
	// Assert
	requireStatus(t, resp, payload, http.StatusOK)
	cookie := responseCookie(resp, RefreshCookieName)
	if cookie == nil {
		t.Fatalf("no %s cookie: %v", RefreshCookieName, resp.Header.Values("Set-Cookie"))
	}
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" || cookie.Domain != "" {
		t.Fatalf("cookie attributes = %+v", cookie)
	}
	if want := int(testConfig().RefreshTTL.Seconds()); cookie.MaxAge != want {
		t.Fatalf("Max-Age = %d, want the refresh lifetime %d", cookie.MaxAge, want)
	}
	var body map[string]any
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["refreshToken"]; ok {
		t.Fatalf("body carries the refresh token: %s", payload)
	}
	if strings.Contains(string(payload), cookie.Value) {
		t.Fatal("body carries the cookie value")
	}
	access, _ := body["accessToken"].(string)
	if meStatus(t, ts.URL, access) != http.StatusOK {
		t.Fatal("the access token of a web login does not authenticate")
	}
}

func TestWebLoginRequiresTheConsoleHeaders(t *testing.T) {
	// Arrange
	ts, _, _ := newTestServer(t, nil)
	cases := []struct {
		name    string
		headers map[string]string
		origin  string
		client  string
		status  int
		code    string
	}{
		{"no console header", map[string]string{ConsoleHeader: ""}, ts.URL, "web", http.StatusForbidden, consoleCheckFailedCode},
		{"foreign origin", nil, "https://evil.example", "web", http.StatusForbidden, consoleCheckFailedCode},
		{"unknown client", nil, ts.URL, "desktop", http.StatusBadRequest, "invalid_argument"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			resp, payload := doConsole(t, consoleCall{
				method: http.MethodPost, target: ts.URL + "/v1/auth/login", origin: tc.origin, headers: tc.headers,
				body: map[string]string{"login": adminLogin, "password": adminPassword, "client": tc.client},
			})
			// Assert
			requireStatus(t, resp, payload, tc.status)
			if code := errorCode(t, payload); code != tc.code {
				t.Fatalf("code = %q, want %q", code, tc.code)
			}
			if len(resp.Cookies()) != 0 {
				t.Fatalf("refused login set cookies: %v", resp.Cookies())
			}
		})
	}
}

func TestWebLoginSharesTheRateLimit(t *testing.T) {
	// Arrange: two attempts per minute per address and per account.
	ts, _, _ := newTestServer(t, func(cfg *Config) { cfg.LoginRateLimit = 2 })
	attempt := func(client string) int {
		body := map[string]string{"login": adminLogin, "password": "wrong-password-1"}
		if client != "" {
			body["client"] = client
		}
		resp, _ := doConsole(t, consoleCall{method: http.MethodPost, target: ts.URL + "/v1/auth/login", origin: ts.URL, body: body})
		return resp.StatusCode
	}
	// Act: one token-mode and one cookie-mode failure use up the budget.
	first, second, third := attempt(""), attempt("web"), attempt("web")
	// Assert
	if first != http.StatusUnauthorized || second != http.StatusUnauthorized || third != http.StatusTooManyRequests {
		t.Fatalf("statuses = %d, %d, %d; want 401, 401, 429", first, second, third)
	}
}

func TestCookieRefreshRotatesAndReturnsOnlyTheAccessToken(t *testing.T) {
	// Arrange
	ts, _, _ := newTestServer(t, nil)
	cookie, _ := webLogin(t, ts.URL, adminLogin, adminPassword)
	// Act: no body at all, the cookie is the credential.
	resp, payload := cookieRefresh(t, ts.URL, cookie)
	// Assert
	requireStatus(t, resp, payload, http.StatusOK)
	rotated := responseCookie(resp, RefreshCookieName)
	if rotated == nil || rotated.Value == "" || rotated.Value == cookie.Value || !rotated.HttpOnly || !rotated.Secure {
		t.Fatalf("rotated cookie = %+v", rotated)
	}
	var body map[string]any
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["refreshToken"]; ok {
		t.Fatalf("body carries the refresh token: %s", payload)
	}
	access, _ := body["accessToken"].(string)
	if meStatus(t, ts.URL, access) != http.StatusOK {
		t.Fatal("refreshed access token does not authenticate")
	}
	// An empty JSON object is accepted as well.
	resp, payload = doConsole(t, consoleCall{method: http.MethodPost, target: ts.URL + "/v1/auth/refresh", origin: ts.URL,
		cookie: &http.Cookie{Name: RefreshCookieName, Value: rotated.Value}, body: map[string]any{}})
	requireStatus(t, resp, payload, http.StatusOK)
}

func TestCookieRequestsFailingTheCheckLeaveTheCookieValid(t *testing.T) {
	// Arrange
	ts, _, _ := newTestServer(t, nil)
	cookie, _ := webLogin(t, ts.URL, adminLogin, adminPassword)
	port := ts.URL[strings.LastIndex(ts.URL, ":")+1:]
	cases := []struct {
		name    string
		headers map[string]string
		origin  string
	}{
		{"missing console header", map[string]string{ConsoleHeader: ""}, ts.URL},
		{"console header not 1", map[string]string{ConsoleHeader: "true"}, ts.URL},
		{"missing origin", map[string]string{"Origin": ""}, ""},
		{"foreign origin", nil, "https://evil.example"},
		{"null origin", nil, "null"},
		{"other port", nil, "http://127.0.0.1:1"},
		{"other scheme", nil, "https://127.0.0.1:" + port},
		{"origin with path", nil, ts.URL + "/v1"},
	}
	for _, tc := range cases {
		for _, path := range []string{"/v1/auth/refresh", "/v1/auth/logout"} {
			t.Run(tc.name+" "+path, func(t *testing.T) {
				// Act
				resp, payload := doConsole(t, consoleCall{method: http.MethodPost, target: ts.URL + path, origin: tc.origin, headers: tc.headers, cookie: cookie})
				// Assert
				requireStatus(t, resp, payload, http.StatusForbidden)
				if code := errorCode(t, payload); code != consoleCheckFailedCode {
					t.Fatalf("code = %q, want %s", code, consoleCheckFailedCode)
				}
				if len(resp.Cookies()) != 0 {
					t.Fatalf("refused request touched cookies: %v", resp.Cookies())
				}
			})
		}
	}
	// The cookie was never consumed: it still refreshes.
	resp, payload := cookieRefresh(t, ts.URL, cookie)
	requireStatus(t, resp, payload, http.StatusOK)
}

func TestReplayedCookieRevokesTheFamily(t *testing.T) {
	// Arrange
	ts, _, _ := newTestServer(t, nil)
	first, _ := webLogin(t, ts.URL, adminLogin, adminPassword)
	resp, payload := cookieRefresh(t, ts.URL, first)
	requireStatus(t, resp, payload, http.StatusOK)
	second := responseCookie(resp, RefreshCookieName)
	var rotated webSessionResponse
	if err := json.Unmarshal(payload, &rotated); err != nil {
		t.Fatal(err)
	}
	// Act: the rotated-away cookie comes back.
	resp, payload = cookieRefresh(t, ts.URL, first)
	// Assert: refused like a replayed body token, the cookie cleared, and the
	// whole family (the newest cookie and its access token) revoked.
	requireStatus(t, resp, payload, http.StatusUnauthorized)
	if code := errorCode(t, payload); code != "invalid_refresh" {
		t.Fatalf("code = %q, want invalid_refresh", code)
	}
	if cleared := responseCookie(resp, RefreshCookieName); cleared == nil || cleared.MaxAge >= 0 || cleared.Value != "" {
		t.Fatalf("replayed cookie not cleared: %+v", cleared)
	}
	resp, payload = cookieRefresh(t, ts.URL, &http.Cookie{Name: RefreshCookieName, Value: second.Value})
	requireStatus(t, resp, payload, http.StatusUnauthorized)
	if meStatus(t, ts.URL, rotated.AccessToken) != http.StatusUnauthorized {
		t.Fatal("access token of the revoked family still works")
	}
}

func TestBodyRefreshTokenWinsOverTheCookie(t *testing.T) {
	// Arrange: a CLI session and a console session of the same user.
	ts, _, _ := newTestServer(t, nil)
	cli := loginAs(t, ts.URL, adminLogin, adminPassword)
	cookie, _ := webLogin(t, ts.URL, adminLogin, adminPassword)
	// Act: the body token, with the cookie and no console header at all.
	resp, payload := doConsole(t, consoleCall{method: http.MethodPost, target: ts.URL + "/v1/auth/refresh", origin: "https://evil.example",
		headers: map[string]string{ConsoleHeader: ""}, cookie: cookie, body: map[string]string{"refreshToken": cli.RefreshToken}})
	// Assert: token mode exactly as before, the cookie ignored and untouched.
	requireStatus(t, resp, payload, http.StatusOK)
	decodeSession(t, payload)
	if len(resp.Cookies()) != 0 {
		t.Fatalf("token-mode refresh set cookies: %v", resp.Cookies())
	}
	resp, payload = cookieRefresh(t, ts.URL, cookie)
	requireStatus(t, resp, payload, http.StatusOK)
	// Without a cookie, an empty body is still a 400 and a bad token a 401.
	resp, payload = jsonRequest(t, http.MethodPost, ts.URL+"/v1/auth/refresh", nil, "")
	requireStatus(t, resp, payload, http.StatusBadRequest)
	if refreshWith(t, ts.URL, "not-a-token") != http.StatusUnauthorized {
		t.Fatal("bad body token not refused")
	}
}

func TestCookieLogoutClearsAndRevokes(t *testing.T) {
	// Arrange
	ts, _, _ := newTestServer(t, nil)
	cookie, session := webLogin(t, ts.URL, adminLogin, adminPassword)
	// Act: no bearer token, only the cookie.
	resp, payload := doConsole(t, consoleCall{method: http.MethodPost, target: ts.URL + "/v1/auth/logout", origin: ts.URL, cookie: cookie})
	// Assert
	requireStatus(t, resp, payload, http.StatusNoContent)
	cleared := responseCookie(resp, RefreshCookieName)
	if cleared == nil || cleared.MaxAge >= 0 || !cleared.HttpOnly || !cleared.Secure || cleared.Path != "/" || cleared.SameSite != http.SameSiteStrictMode {
		t.Fatalf("logout cookie = %+v", cleared)
	}
	resp, payload = cookieRefresh(t, ts.URL, cookie)
	requireStatus(t, resp, payload, http.StatusUnauthorized)
	if meStatus(t, ts.URL, session.AccessToken) != http.StatusUnauthorized {
		t.Fatal("access token survives the cookie logout")
	}
	// A second logout with the dead cookie still clears it.
	resp, payload = doConsole(t, consoleCall{method: http.MethodPost, target: ts.URL + "/v1/auth/logout", origin: ts.URL, cookie: cookie})
	requireStatus(t, resp, payload, http.StatusNoContent)
}

func TestBearerLogoutEndsTheConsoleCookieOnlyWithTheHeaders(t *testing.T) {
	cases := []struct {
		name        string
		headers     map[string]string
		cookieAlive bool
	}{
		{"console headers", nil, false},
		{"no console header", map[string]string{ConsoleHeader: ""}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the cookie belongs to a second console session.
			ts, _, _ := newTestServer(t, nil)
			cli := loginAs(t, ts.URL, adminLogin, adminPassword)
			cookie, _ := webLogin(t, ts.URL, adminLogin, adminPassword)
			// Act
			resp, payload := doConsole(t, consoleCall{method: http.MethodPost, target: ts.URL + "/v1/auth/logout", origin: ts.URL,
				headers: tc.headers, cookie: cookie, bearer: cli.AccessToken})
			// Assert: the bearer family ends as before.
			requireStatus(t, resp, payload, http.StatusNoContent)
			if meStatus(t, ts.URL, cli.AccessToken) != http.StatusUnauthorized {
				t.Fatal("bearer session survives logout")
			}
			resp, payload = cookieRefresh(t, ts.URL, cookie)
			alive := resp.StatusCode == http.StatusOK
			if alive != tc.cookieAlive {
				t.Fatalf("cookie alive = %v, want %v (status %d, %s)", alive, tc.cookieAlive, resp.StatusCode, payload)
			}
		})
	}
}

func TestTheCookieAuthenticatesNoOtherRoute(t *testing.T) {
	// Arrange
	ts, api, _ := newTestServer(t, nil)
	cookie, _ := webLogin(t, ts.URL, adminLogin, adminPassword)
	// Act and assert: every authenticated route refuses a cookie-only call.
	for _, pattern := range api.Routes() {
		method, path, _ := strings.Cut(pattern, " ")
		if pattern == "POST /v1/auth/logout" {
			continue
		}
		path = strings.NewReplacer("{id}", "x", "{key}", "x", "{user}", "x", "{project}", "x", "{kind}", "note").Replace(path)
		resp, payload := doConsole(t, consoleCall{method: method, target: ts.URL + path, origin: ts.URL, cookie: cookie})
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s with only the cookie = %d, want 401; body %s", pattern, resp.StatusCode, payload)
		}
	}
}

func TestInsecureCookiesSwitch(t *testing.T) {
	// Arrange
	ts, _, _ := newTestServer(t, func(cfg *Config) { cfg.ConsoleInsecureCookies = true })
	// Act
	resp, payload := doConsole(t, consoleCall{
		method: http.MethodPost, target: ts.URL + "/v1/auth/login", origin: ts.URL,
		body: map[string]string{"login": adminLogin, "password": adminPassword, "client": "web"},
	})
	// Assert
	requireStatus(t, resp, payload, http.StatusOK)
	if responseCookie(resp, RefreshCookieName) != nil {
		t.Fatal("insecure mode set the __Host- cookie")
	}
	cookie := responseCookie(resp, InsecureRefreshCookieName)
	if cookie == nil || cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" {
		t.Fatalf("insecure cookie = %+v", cookie)
	}
	// The secure name is not read in this mode, the insecure one is.
	wrongName := &http.Cookie{Name: RefreshCookieName, Value: cookie.Value}
	resp, payload = cookieRefresh(t, ts.URL, wrongName)
	requireStatus(t, resp, payload, http.StatusBadRequest)
	resp, payload = cookieRefresh(t, ts.URL, &http.Cookie{Name: InsecureRefreshCookieName, Value: cookie.Value})
	requireStatus(t, resp, payload, http.StatusOK)
}

func TestConsoleOriginUsesThePublicURL(t *testing.T) {
	// Arrange: behind a proxy the browser's origin is the public URL.
	ts, _, _ := newTestServer(t, func(cfg *Config) { cfg.PublicURL = "https://brain.example.test" })
	login := func(origin string) int {
		resp, _ := doConsole(t, consoleCall{
			method: http.MethodPost, target: ts.URL + "/v1/auth/login", origin: origin,
			body: map[string]string{"login": adminLogin, "password": adminPassword, "client": "web"},
		})
		return resp.StatusCode
	}
	// Act and assert
	if got := login(ts.URL); got != http.StatusForbidden {
		t.Fatalf("request origin with a public URL = %d, want 403", got)
	}
	if got := login("https://brain.example.test"); got != http.StatusOK {
		t.Fatalf("public origin = %d, want 200", got)
	}
	if got := login("https://BRAIN.example.test:443"); got != http.StatusOK {
		t.Fatalf("public origin with the default port = %d, want 200", got)
	}
}

// startWebOIDC starts an OIDC flow with the given query and returns the
// state cookie and state.
func startWebOIDC(t *testing.T, baseURL, query string) (*http.Response, *http.Cookie, string) {
	t.Helper()
	resp, payload := plainRequest(t, http.MethodGet, baseURL+"/v1/auth/oidc/login"+query)
	if resp.StatusCode != http.StatusFound {
		return resp, nil, string(payload)
	}
	location, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return resp, responseCookie(resp, oidcStateCookieName), location.Query().Get("state")
}

func oidcCallback(t *testing.T, baseURL string, stateCookie *http.Cookie, state, extra string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+"/v1/auth/oidc/callback?code=good-code&state="+url.QueryEscape(state)+extra, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: stateCookie.Name, Value: stateCookie.Value})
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

func newOIDCServer(t *testing.T) string {
	t.Helper()
	provider := &fakeOIDCProvider{claims: auth.OIDCClaims{
		Issuer: "https://idp.example", Subject: "subject-web", Login: "web@example.test", Role: domain.RoleMember,
	}}
	ts, _, _ := newTestServer(t, func(cfg *Config) {
		cfg.OIDC = provider
		cfg.OIDCAllowSignup = true
	})
	return ts.URL
}

func TestOIDCWebFlowSetsTheCookieAndRedirects(t *testing.T) {
	cases := []struct {
		name, query, location string
	}{
		{"default return path", "?client=web", "/"},
		{"return path with query", "?client=web&return_to=" + url.QueryEscape("/sessions/s-1?tab=events"), "/sessions/s-1?tab=events"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			base := newOIDCServer(t)
			_, stateCookie, state := startWebOIDC(t, base, tc.query)
			if stateCookie == nil || state == "" {
				t.Fatalf("start failed: %s", state)
			}
			// Act
			resp, payload := oidcCallback(t, base, stateCookie, state, "")
			// Assert
			requireStatus(t, resp, payload, http.StatusSeeOther)
			if got := resp.Header.Get("Location"); got != tc.location {
				t.Fatalf("Location = %q, want %q", got, tc.location)
			}
			cookie := responseCookie(resp, RefreshCookieName)
			if cookie == nil || cookie.Value == "" || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode {
				t.Fatalf("callback cookie = %+v", cookie)
			}
			if strings.Contains(resp.Header.Get("Location"), cookie.Value) || strings.Contains(string(payload), cookie.Value) || strings.Contains(string(payload), "accessToken") {
				t.Fatal("the callback leaks a token outside the cookie")
			}
			resp, payload = cookieRefresh(t, base, &http.Cookie{Name: RefreshCookieName, Value: cookie.Value})
			requireStatus(t, resp, payload, http.StatusOK)
		})
	}
}

func TestOIDCWebFlowIsBoundToTheState(t *testing.T) {
	// Arrange: a token-mode flow.
	base := newOIDCServer(t)
	_, stateCookie, state := startWebOIDC(t, base, "")
	// Act: the callback's query tries to switch to cookie mode.
	resp, payload := oidcCallback(t, base, stateCookie, state, "&client=web&return_to=%2Fadmin")
	// Assert: the flow's own mode wins.
	requireStatus(t, resp, payload, http.StatusOK)
	decodeSession(t, payload)
	if responseCookie(resp, RefreshCookieName) != nil {
		t.Fatal("callback query switched the flow to cookie mode")
	}
}

func TestOIDCStartValidatesClientAndReturnTo(t *testing.T) {
	// Arrange
	base := newOIDCServer(t)
	refused := []string{
		"?client=web&return_to=" + url.QueryEscape("//evil.example/x"),
		"?client=web&return_to=" + url.QueryEscape("/\\evil.example"),
		"?client=web&return_to=" + url.QueryEscape("https://evil.example/"),
		"?client=web&return_to=" + url.QueryEscape("sessions"),
		"?client=web&return_to=" + url.QueryEscape("/a\tb"),
		"?client=web&return_to=" + url.QueryEscape("/a\nb"),
		"?client=web&return_to=" + url.QueryEscape("/"+strings.Repeat("a", maxReturnToLength)),
		"?return_to=" + url.QueryEscape("/sessions"),
		"?client=desktop",
	}
	for _, query := range refused {
		t.Run(query, func(t *testing.T) {
			// Act
			resp, _, body := startWebOIDC(t, base, query)
			// Assert
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", resp.StatusCode, body)
			}
		})
	}
}

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		got, want string
		same      bool
	}{
		{"https://brain.example.test", "https://brain.example.test", true},
		{"https://brain.example.test", "https://brain.example.test:443", true},
		{"https://BRAIN.example.test", "https://brain.example.test/", true},
		{"http://127.0.0.1:8080", "http://127.0.0.1:8080", true},
		{"http://brain.example.test", "https://brain.example.test", false},
		{"https://brain.example.test:8443", "https://brain.example.test", false},
		{"https://evil.example", "https://brain.example.test", false},
		{"null", "https://brain.example.test", false},
		{"", "https://brain.example.test", false},
		{"https://brain.example.test/path", "https://brain.example.test", false},
		{"https://user@brain.example.test", "https://brain.example.test", false},
		{"file://brain.example.test", "file://brain.example.test", false},
	}
	for _, tc := range cases {
		if got := sameOrigin(tc.got, tc.want); got != tc.same {
			t.Errorf("sameOrigin(%q, %q) = %v, want %v", tc.got, tc.want, got, tc.same)
		}
	}
}

func TestValidReturnTo(t *testing.T) {
	cases := map[string]bool{
		"/":                    true,
		"/sessions":            true,
		"/sessions/s-1?tab=x":  true,
		"/graph#node":          true,
		"":                     false,
		"sessions":             false,
		"//evil.example":       false,
		"/\\evil.example":      false,
		"https://evil.example": false,
		"/a\x00b":              false,
		"/a\x7fb":              false,
	}
	for value, want := range cases {
		if got := validReturnTo(value); got != want {
			t.Errorf("validReturnTo(%q) = %v, want %v", value, got, want)
		}
	}
}
