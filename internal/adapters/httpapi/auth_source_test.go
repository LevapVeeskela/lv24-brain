package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// meSources reads GET /v1/auth/me: the account source (user.authSource) and
// how the caller authenticated (authSource).
func meSources(t *testing.T, baseURL, token string) (account, method string) {
	t.Helper()
	resp, payload := jsonRequest(t, http.MethodGet, baseURL+"/v1/auth/me", nil, token)
	requireStatus(t, resp, payload, http.StatusOK)
	var me struct {
		User       domain.User `json:"user"`
		AuthSource string      `json:"authSource"`
	}
	if err := json.Unmarshal(payload, &me); err != nil {
		t.Fatal(err)
	}
	return me.User.AuthSource, me.AuthSource
}

func cookieAccessToken(t *testing.T, baseURL string, cookie *http.Cookie) string {
	t.Helper()
	resp, payload := cookieRefresh(t, baseURL, cookie)
	requireStatus(t, resp, payload, http.StatusOK)
	var session webSessionResponse
	if err := json.Unmarshal(payload, &session); err != nil || session.AccessToken == "" {
		t.Fatalf("refresh answer %s (%v)", payload, err)
	}
	return session.AccessToken
}

// TestMeReportsTheAccountSourceOnEveryPath: user.authSource is the stored
// account source (local or oidc) whether the caller holds a console cookie
// session, a bearer JWT or an API token; authSource stays the method.
func TestMeReportsTheAccountSourceOnEveryPath(t *testing.T) {
	// Arrange: a local member, and an OIDC account created by the web flow.
	provider := &fakeOIDCProvider{claims: auth.OIDCClaims{
		Issuer: "https://idp.example", Subject: "subject-source", Login: "sso-source@example.test", Role: domain.RoleMember,
	}}
	ts, api, store := newTestServer(t, func(cfg *Config) {
		cfg.OIDC = provider
		cfg.OIDCAllowSignup = true
	})
	local := seedMember(t, store)
	localCookie, localLogin := webLogin(t, ts.URL, memberLogin, memberPassword)
	_, stateCookie, state := startWebOIDC(t, ts.URL, "?client=web")
	resp, payload := oidcCallback(t, ts.URL, stateCookie, state, "")
	requireStatus(t, resp, payload, http.StatusSeeOther)
	oidcCookie := &http.Cookie{Name: RefreshCookieName, Value: responseCookie(resp, RefreshCookieName).Value}
	users, err := store.ListUsers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var sso UserRecord
	for _, user := range users {
		if user.Login == "sso-source@example.test" {
			sso = user
		}
	}
	if sso.AuthSource != "oidc" {
		t.Fatalf("OIDC account = %+v", sso.User)
	}
	ssoBearer, err := api.auth.IssueSessionForUser(context.Background(), sso.User)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, token, account, method string
	}{
		{"local, console cookie session", cookieAccessToken(t, ts.URL, localCookie), "local", "jwt"},
		{"local, bearer JWT", localLogin.AccessToken, "local", "jwt"},
		{"local, API token", createAPIToken(t, store, local.ID, domain.RoleMember), "local", "api_token"},
		{"oidc, console cookie session", cookieAccessToken(t, ts.URL, oidcCookie), "oidc", "jwt"},
		{"oidc, bearer JWT", ssoBearer.AccessToken, "oidc", "jwt"},
		{"oidc, API token", createAPIToken(t, store, sso.ID, domain.RoleMember), "oidc", "api_token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			account, method := meSources(t, ts.URL, tc.token)
			// Assert
			if account != tc.account || method != tc.method {
				t.Fatalf("user.authSource = %q, authSource = %q; want %q, %q", account, method, tc.account, tc.method)
			}
		})
	}
}
