package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Review round 1 of the console cookie mode (S5 §4.1). Synthetic data only.

// recordingSessionStore fails ConsumeRefresh on demand and records the
// security events it is given.
type recordingSessionStore struct {
	*MemoryStore
	failConsume atomic.Bool
	mu          sync.Mutex
	events      []SecurityEvent
}

func (s *recordingSessionStore) ConsumeRefresh(ctx context.Context, tokenHash string, now time.Time) (auth.RefreshRecord, error) {
	if s.failConsume.Load() {
		return auth.RefreshRecord{}, errors.New("session store unavailable")
	}
	return s.MemoryStore.ConsumeRefresh(ctx, tokenHash, now)
}

func (s *recordingSessionStore) RecordSecurityEvent(ctx context.Context, event SecurityEvent) error {
	s.mu.Lock()
	s.events = append(s.events, event)
	s.mu.Unlock()
	return s.MemoryStore.RecordSecurityEvent(ctx, event)
}

func (s *recordingSessionStore) eventsWith(action string) []SecurityEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []SecurityEvent
	for _, event := range s.events {
		if event.Action == action {
			out = append(out, event)
		}
	}
	return out
}

func newRecordingServer(t *testing.T, logs io.Writer) (string, *recordingSessionStore) {
	t.Helper()
	store := &recordingSessionStore{MemoryStore: NewMemoryStore()}
	seedAdmin(t, store)
	var logger *slog.Logger
	if logs != nil {
		logger = slog.New(slog.NewTextHandler(logs, nil))
	}
	return newServerWithStore(t, store, logger).URL, store
}

// requireCookieCleared checks that resp expires the refresh cookie.
func requireCookieCleared(t *testing.T, resp *http.Response, name string) {
	t.Helper()
	cleared := responseCookie(resp, name)
	if cleared == nil || cleared.MaxAge >= 0 || cleared.Value != "" {
		t.Fatalf("cookie %s not cleared: %v", name, resp.Header.Values("Set-Cookie"))
	}
}

// requireNoRefreshCookie checks that resp neither sets nor clears a refresh cookie.
func requireNoRefreshCookie(t *testing.T, resp *http.Response) {
	t.Helper()
	for _, name := range []string{RefreshCookieName, InsecureRefreshCookieName} {
		if responseCookie(resp, name) != nil {
			t.Fatalf("response touches %s: %v", name, resp.Header.Values("Set-Cookie"))
		}
	}
}

// refreshResult is one cookie refresh run off the test goroutine.
type refreshResult struct {
	status int
	code   string
	next   *http.Cookie
	err    error
}

// concurrentRefresh is cookieRefresh without t: it runs in a goroutine.
func concurrentRefresh(baseURL string, cookie *http.Cookie) refreshResult {
	req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/auth/refresh", nil)
	if err != nil {
		return refreshResult{err: err}
	}
	req.Header.Set(ConsoleHeader, "1")
	req.Header.Set("Origin", baseURL)
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return refreshResult{err: err}
	}
	defer resp.Body.Close()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return refreshResult{status: resp.StatusCode, code: body.Error.Code, next: responseCookie(resp, RefreshCookieName)}
}

func TestConcurrentCookieRefreshesRevokeTheFamily(t *testing.T) {
	// Arrange: two tabs hold the same cookie and refresh at once. The server
	// is strict: the second use of a rotated token is a replay (F2).
	ts, _, _ := newTestServer(t, nil)
	cookie, _ := webLogin(t, ts.URL, adminLogin, adminPassword)
	results := make([]refreshResult, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i] = concurrentRefresh(ts.URL, cookie)
		}()
	}
	// Act
	close(start)
	wg.Wait()
	for _, got := range results {
		if got.err != nil {
			t.Fatal(got.err)
		}
	}
	// Assert: at most one request gets a new cookie. If the loser revokes the
	// family between the winner's consume and its new token, the winner
	// fails too; both outcomes are correct.
	winners, losers := 0, 0
	var fresh []*http.Cookie
	for _, got := range results {
		switch got.status {
		case http.StatusOK:
			winners++
			if got.next == nil || got.next.Value == "" {
				t.Fatalf("winner cookie = %+v, want a rotated cookie", got.next)
			}
			fresh = append(fresh, got.next)
		case http.StatusUnauthorized:
			losers++
			if got.code != "invalid_refresh" {
				t.Fatalf("loser code = %q, want invalid_refresh", got.code)
			}
			if got.next == nil || got.next.MaxAge >= 0 {
				t.Fatalf("loser cookie = %+v, want it cleared", got.next)
			}
		default:
			t.Fatalf("result = %+v, want 200 or 401", got)
		}
	}
	if winners > 1 || losers < 1 {
		t.Fatalf("results = %+v, want at most one 200 and at least one 401", results)
	}
	// The whole family is revoked: no cookie from the race refreshes.
	for _, cookie := range append(fresh, cookie) {
		resp, payload := cookieRefresh(t, ts.URL, &http.Cookie{Name: RefreshCookieName, Value: cookie.Value})
		requireStatus(t, resp, payload, http.StatusUnauthorized)
	}
}

func TestBearerLogoutAuditsAndClearsTheCookieWhenItsRevocationFails(t *testing.T) {
	// Arrange (F6)
	var logs bytes.Buffer
	base, store := newRecordingServer(t, &logs)
	cookie, session := webLogin(t, base, adminLogin, adminPassword)
	store.failConsume.Store(true)
	// Act
	resp, payload := doConsole(t, consoleCall{
		method: http.MethodPost, target: base + "/v1/auth/logout", origin: base,
		bearer: session.AccessToken, cookie: cookie,
	})
	// Assert
	requireStatus(t, resp, payload, http.StatusNoContent)
	requireCookieCleared(t, resp, RefreshCookieName)
	logouts := store.eventsWith(AuditLogout)
	if len(logouts) != 1 || logouts[0].EntityID != session.User.ID {
		t.Fatalf("logout audit = %+v, want one row for %s", logouts, session.User.ID)
	}
	if !strings.Contains(logs.String(), "revoking the console cookie during logout failed") {
		t.Fatalf("the cookie revocation failure is not logged:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), cookie.Value) || strings.Contains(logs.String(), session.AccessToken) {
		t.Fatal("the log carries a token")
	}
}

func TestCookieLogoutOfAReplayedCookieAuditsItsUser(t *testing.T) {
	// Arrange (F8): the cookie was rotated, the old value is replayed.
	base, store := newRecordingServer(t, nil)
	cookie, session := webLogin(t, base, adminLogin, adminPassword)
	resp, payload := cookieRefresh(t, base, cookie)
	requireStatus(t, resp, payload, http.StatusOK)
	// Act
	resp, payload = doConsole(t, consoleCall{method: http.MethodPost, target: base + "/v1/auth/logout", origin: base, cookie: cookie})
	// Assert
	requireStatus(t, resp, payload, http.StatusNoContent)
	reused := store.eventsWith(AuditRefreshReused)
	if len(reused) != 1 || reused[0].EntityID != session.User.ID {
		t.Fatalf("reuse audit = %+v, want one row for %s", reused, session.User.ID)
	}
}

func TestWebLoginRetiresTheIncomingCookie(t *testing.T) {
	// Arrange (F7): a browser that still holds a live cookie signs in again.
	ts, _, _ := newTestServer(t, nil)
	old, _ := webLogin(t, ts.URL, adminLogin, adminPassword)
	// Act
	resp, payload := doConsole(t, consoleCall{
		method: http.MethodPost, target: ts.URL + "/v1/auth/login", origin: ts.URL, cookie: old,
		body: map[string]string{"login": adminLogin, "password": adminPassword, "client": "web"},
	})
	// Assert
	requireStatus(t, resp, payload, http.StatusOK)
	fresh := responseCookie(resp, RefreshCookieName)
	if fresh == nil || fresh.Value == "" || fresh.Value == old.Value {
		t.Fatalf("new cookie = %+v", fresh)
	}
	resp, payload = cookieRefresh(t, ts.URL, old)
	requireStatus(t, resp, payload, http.StatusUnauthorized)
	resp, payload = cookieRefresh(t, ts.URL, &http.Cookie{Name: RefreshCookieName, Value: fresh.Value})
	requireStatus(t, resp, payload, http.StatusOK)
}

func TestWebLoginWithADeadCookieStillSignsIn(t *testing.T) {
	// Arrange
	ts, _, _ := newTestServer(t, nil)
	// Act
	resp, payload := doConsole(t, consoleCall{
		method: http.MethodPost, target: ts.URL + "/v1/auth/login", origin: ts.URL,
		cookie: &http.Cookie{Name: RefreshCookieName, Value: "not-a-live-token"},
		body:   map[string]string{"login": adminLogin, "password": adminPassword, "client": "web"},
	})
	// Assert
	requireStatus(t, resp, payload, http.StatusOK)
	if fresh := responseCookie(resp, RefreshCookieName); fresh == nil || fresh.Value == "" {
		t.Fatalf("no new cookie: %v", resp.Header.Values("Set-Cookie"))
	}
}

// oidcCallbackWith runs the callback with the state cookie and more cookies.
func oidcCallbackWith(t *testing.T, baseURL string, cookies []*http.Cookie, state, extra string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+"/v1/auth/oidc/callback?code=good-code&state="+url.QueryEscape(state)+extra, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, cookie := range cookies {
		req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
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

// startWebOIDCWith starts an OIDC flow as the console's same-site navigation,
// which carries the browser's refresh cookie when it has one.
func startWebOIDCWith(t *testing.T, baseURL, query string, cookie *http.Cookie) (*http.Cookie, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+"/v1/auth/oidc/login"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("start status = %d", resp.StatusCode)
	}
	if responseCookie(resp, RefreshCookieName) != nil {
		t.Fatal("the start touched the refresh cookie")
	}
	location, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if cookie != nil && strings.Contains(resp.Header.Get("Location")+strings.Join(resp.Header.Values("Set-Cookie"), ";"), cookie.Value) {
		t.Fatal("the start leaks the refresh token into the URL or a cookie")
	}
	return responseCookie(resp, oidcStateCookieName), location.Query().Get("state")
}

func TestOIDCWebFlowRetiresTheCookieSeenAtTheStart(t *testing.T) {
	// Arrange (F7, R3): the cookie reaches the same-site start; the callback,
	// a cross-site navigation from the provider, carries no Strict cookie.
	base := newOIDCServer(t)
	old, _ := webLogin(t, base, adminLogin, adminPassword)
	stateCookie, state := startWebOIDCWith(t, base, "?client=web", old)
	// Act
	resp, payload := oidcCallbackWith(t, base, []*http.Cookie{stateCookie}, state, "")
	// Assert
	requireStatus(t, resp, payload, http.StatusSeeOther)
	fresh := responseCookie(resp, RefreshCookieName)
	if fresh == nil || fresh.Value == "" {
		t.Fatalf("no new cookie: %v", resp.Header.Values("Set-Cookie"))
	}
	resp, payload = cookieRefresh(t, base, old)
	requireStatus(t, resp, payload, http.StatusUnauthorized)
	resp, payload = cookieRefresh(t, base, &http.Cookie{Name: RefreshCookieName, Value: fresh.Value})
	requireStatus(t, resp, payload, http.StatusOK)
}

func TestOIDCWebFlowStartedWithoutTheCookieRetiresNothing(t *testing.T) {
	// Arrange: a cross-site page navigates the victim to the start, which
	// sends no Strict cookie. Even a cookie on the callback is not read.
	base := newOIDCServer(t)
	old, _ := webLogin(t, base, adminLogin, adminPassword)
	stateCookie, state := startWebOIDCWith(t, base, "?client=web", nil)
	// Act
	resp, payload := oidcCallbackWith(t, base, []*http.Cookie{stateCookie, old}, state, "")
	// Assert
	requireStatus(t, resp, payload, http.StatusSeeOther)
	resp, payload = cookieRefresh(t, base, old)
	requireStatus(t, resp, payload, http.StatusOK)
}

func TestOIDCTokenFlowStoresNoCookieToRetire(t *testing.T) {
	// Arrange: a token-mode start never retires the browser's cookie.
	base := newOIDCServer(t)
	old, _ := webLogin(t, base, adminLogin, adminPassword)
	stateCookie, state := startWebOIDCWith(t, base, "", old)
	// Act
	resp, payload := oidcCallbackWith(t, base, []*http.Cookie{stateCookie}, state, "")
	// Assert
	requireStatus(t, resp, payload, http.StatusOK)
	resp, payload = cookieRefresh(t, base, old)
	requireStatus(t, resp, payload, http.StatusOK)
}

func TestOIDCWebCallbackErrorsSetNoCookie(t *testing.T) {
	cases := []struct {
		name        string
		signup      bool
		extra       string
		wrongCookie bool
	}{
		{name: "provider error", signup: true, extra: "&error=access_denied"},
		{name: "state mismatch", signup: true, wrongCookie: true},
		{name: "unknown user with signup off", signup: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			provider := &fakeOIDCProvider{claims: auth.OIDCClaims{
				Issuer: "https://idp.example", Subject: "subject-unknown", Login: "unknown@example.test", Role: domain.RoleMember,
			}}
			ts, _, _ := newTestServer(t, func(cfg *Config) {
				cfg.OIDC = provider
				cfg.OIDCAllowSignup = tc.signup
			})
			old, _ := webLogin(t, ts.URL, adminLogin, adminPassword)
			stateCookie, state := startWebOIDCWith(t, ts.URL, "?client=web", old)
			if tc.wrongCookie {
				stateCookie = &http.Cookie{Name: stateCookie.Name, Value: "another-browser-state"}
			}
			// Act
			resp, payload := oidcCallbackWith(t, ts.URL, []*http.Cookie{stateCookie}, state, tc.extra)
			// Assert
			if resp.StatusCode < 400 {
				t.Fatalf("status = %d, want an error; body %s", resp.StatusCode, payload)
			}
			requireNoRefreshCookie(t, resp)
			// The browser's existing session is left alone.
			resp, payload = cookieRefresh(t, ts.URL, old)
			requireStatus(t, resp, payload, http.StatusOK)
		})
	}
}

func TestDuplicatedOriginFailsTheConsoleCheck(t *testing.T) {
	for _, path := range []string{"/v1/auth/refresh", "/v1/auth/logout"} {
		t.Run(path, func(t *testing.T) {
			// Arrange
			ts, _, _ := newTestServer(t, nil)
			cookie, _ := webLogin(t, ts.URL, adminLogin, adminPassword)
			req, err := http.NewRequest(http.MethodPost, ts.URL+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set(ConsoleHeader, "1")
			req.Header.Add("Origin", ts.URL)
			req.Header.Add("Origin", ts.URL)
			req.AddCookie(cookie)
			// Act
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			payload, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			// Assert
			requireStatus(t, resp, payload, http.StatusForbidden)
			if code := errorCode(t, payload); code != consoleCheckFailedCode {
				t.Fatalf("code = %q", code)
			}
			requireNoRefreshCookie(t, resp)
			resp, payload = cookieRefresh(t, ts.URL, cookie)
			requireStatus(t, resp, payload, http.StatusOK)
		})
	}
}

func TestOnlyTheConfiguredCookieNameCounts(t *testing.T) {
	cases := []struct {
		name       string
		insecure   bool
		configured string
		other      string
	}{
		{"secure cookies", false, RefreshCookieName, InsecureRefreshCookieName},
		{"insecure cookies", true, InsecureRefreshCookieName, RefreshCookieName},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			ts, _, _ := newTestServer(t, func(cfg *Config) { cfg.ConsoleInsecureCookies = tc.insecure })
			resp, payload := doConsole(t, consoleCall{
				method: http.MethodPost, target: ts.URL + "/v1/auth/login", origin: ts.URL,
				body: map[string]string{"login": adminLogin, "password": adminPassword, "client": "web"},
			})
			requireStatus(t, resp, payload, http.StatusOK)
			live := responseCookie(resp, tc.configured)
			if live == nil {
				t.Fatalf("no %s cookie", tc.configured)
			}
			// Act 1: both names at once; the other one carries junk.
			req, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/auth/refresh", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set(ConsoleHeader, "1")
			req.Header.Set("Origin", ts.URL)
			req.AddCookie(&http.Cookie{Name: tc.other, Value: "junk-value"})
			req.AddCookie(&http.Cookie{Name: tc.configured, Value: live.Value})
			both, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			bothPayload, _ := io.ReadAll(both.Body)
			_ = both.Body.Close()
			// Assert 1: the configured cookie is used; the other is ignored, not cleared.
			requireStatus(t, both, bothPayload, http.StatusOK)
			if responseCookie(both, tc.other) != nil {
				t.Fatalf("the other cookie name was touched: %v", both.Header.Values("Set-Cookie"))
			}
			rotated := responseCookie(both, tc.configured)
			if rotated == nil || rotated.Value == "" {
				t.Fatal("the configured cookie was not rotated")
			}
			// Act 2: the live token under the other name only.
			resp, payload = doConsole(t, consoleCall{
				method: http.MethodPost, target: ts.URL + "/v1/auth/refresh", origin: ts.URL,
				cookie: &http.Cookie{Name: tc.other, Value: rotated.Value},
			})
			// Assert 2: it is no credential, and the token stays unconsumed.
			if resp.StatusCode == http.StatusOK {
				t.Fatalf("the other cookie name authenticated a refresh: %s", payload)
			}
			requireNoRefreshCookie(t, resp)
			resp, payload = doConsole(t, consoleCall{
				method: http.MethodPost, target: ts.URL + "/v1/auth/refresh", origin: ts.URL,
				cookie: &http.Cookie{Name: tc.configured, Value: rotated.Value},
			})
			requireStatus(t, resp, payload, http.StatusOK)
		})
	}
}

func TestValidReturnToRefusesReservedPaths(t *testing.T) {
	refused := []string{
		"/v1", "/v1/auth/me", "/health", "/ready", "/version", "/openapi.json",
		"/healthz", "/metrics", "/api/x", "/.well-known/x", "/assets", "/assets/app.js", "/ASSETS/app.js",
		// Paths that clean to a reserved one, and unclean or encoded forms.
		"/./health", "/x/../v1/auth/me", "/%2e%2e/v1", "/%2E%2E/v1", "/sessions/..", "/sessions/.",
		"/a//b", "/sessions/", "/a%2fb", "/a%2Fb", "/a%5cb", "/%2e/health", "/x/%2e%2e/health",
	}
	for _, value := range refused {
		if validReturnTo(value) {
			t.Errorf("validReturnTo(%q) = true, want false", value)
		}
	}
	for _, value := range []string{"/", "/admin/health", "/sessions?tab=health", "/assets-library", "/sessions/s-1", "/a.b/c", "/sessions?next=..%2Fx"} {
		if !validReturnTo(value) {
			t.Errorf("validReturnTo(%q) = false, want true", value)
		}
	}
}

func TestRefreshReplayIsAuditedWithItsUser(t *testing.T) {
	cases := []struct {
		name string
		// replay refreshes once to rotate, then presents the old token again.
		replay func(t *testing.T, base string) (*http.Response, []byte, string)
	}{
		{"body token", func(t *testing.T, base string) (*http.Response, []byte, string) {
			resp, payload := jsonRequest(t, http.MethodPost, base+"/v1/auth/login",
				map[string]string{"login": adminLogin, "password": adminPassword}, "")
			requireStatus(t, resp, payload, http.StatusOK)
			session := decodeSession(t, payload)
			resp, payload = jsonRequest(t, http.MethodPost, base+"/v1/auth/refresh", map[string]string{"refreshToken": session.RefreshToken}, "")
			requireStatus(t, resp, payload, http.StatusOK)
			resp, payload = jsonRequest(t, http.MethodPost, base+"/v1/auth/refresh", map[string]string{"refreshToken": session.RefreshToken}, "")
			return resp, payload, session.User.ID
		}},
		{"cookie", func(t *testing.T, base string) (*http.Response, []byte, string) {
			cookie, session := webLogin(t, base, adminLogin, adminPassword)
			resp, payload := cookieRefresh(t, base, cookie)
			requireStatus(t, resp, payload, http.StatusOK)
			resp, payload = cookieRefresh(t, base, cookie)
			if resp.StatusCode == http.StatusUnauthorized {
				requireCookieCleared(t, resp, RefreshCookieName)
			}
			return resp, payload, session.User.ID
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			base, store := newRecordingServer(t, nil)
			// Act
			resp, payload, userID := tc.replay(t, base)
			// Assert: the answer is unchanged, and the replay is audited.
			requireStatus(t, resp, payload, http.StatusUnauthorized)
			if code := errorCode(t, payload); code != "invalid_refresh" {
				t.Fatalf("code = %q, want invalid_refresh", code)
			}
			reused := store.eventsWith(AuditRefreshReused)
			if len(reused) != 1 || reused[0].EntityID != userID {
				t.Fatalf("reuse audit = %+v, want one row for %s", reused, userID)
			}
		})
	}
}
