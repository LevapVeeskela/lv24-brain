package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The credential paths a disable must close that the both-store walk in
// serverstore does not cover: the console cookie, OIDC sign-in, a device
// code approved before the disable and an open event stream. Synthetic
// identities only.

// TestDisableEndsTheConsoleCookieAndTheOpenStream: the console's refresh
// cookie answers 401 after a disable, and an event stream the user had open
// ends with the change of the account.
func TestDisableEndsTheConsoleCookieAndTheOpenStream(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	cookie, _ := webLogin(t, f.ts.URL, memberLogin, memberPassword)
	minted := f.do(t, http.MethodPost, "/v1/tokens", map[string]any{"name": "stream"}, f.sessions["member"].AccessToken, http.StatusCreated)
	token := strings.Split(strings.Split(string(minted), `"token":"`)[1], `"`)[0]
	stream := openSSE(t, f.ts.URL, token, "")
	defer stream.Close()
	if frame, ok := stream.NextFrame(5 * time.Second); !ok || !strings.HasPrefix(frame, "retry:") {
		t.Fatalf("first frame = %q, %v", frame, ok)
	}
	// Act
	f.do(t, http.MethodPost, "/v1/users/"+f.users["member"].ID+"/disable", nil, f.sessions["admin"].AccessToken, http.StatusOK)
	// Assert
	resp, payload := cookieRefresh(t, f.ts.URL, cookie)
	requireStatus(t, resp, payload, http.StatusUnauthorized)
	deadline := time.After(5 * time.Second)
	for {
		select {
		case _, open := <-stream.frames:
			if !open {
				return
			}
		case <-deadline:
			t.Fatal("the event stream of a disabled account stayed open")
		}
	}
}

// TestDisabledAccountCannotSignInWithOIDC: an OIDC sign-in of a disabled
// account answers like a provider refusal (401 oidc_rejected) and is
// audited with the reason; the cookie of the earlier sign-in refuses too.
func TestDisabledAccountCannotSignInWithOIDC(t *testing.T) {
	// Arrange: the first OIDC sign-in creates the account.
	provider := &fakeOIDCProvider{claims: auth.OIDCClaims{
		Issuer: "https://idp.example", Subject: "subject-disable", Login: "oidc-disable@example.test", Role: domain.RoleMember,
	}}
	ts, _, store := newTestServer(t, func(cfg *Config) {
		cfg.OIDC = provider
		cfg.OIDCAllowSignup = true
	})
	_, stateCookie, state := startWebOIDC(t, ts.URL, "?client=web")
	resp, payload := oidcCallback(t, ts.URL, stateCookie, state, "")
	requireStatus(t, resp, payload, http.StatusSeeOther)
	first := responseCookie(resp, RefreshCookieName)
	user, err := store.GetUserByLogin(context.Background(), "oidc-disable@example.test")
	if err != nil {
		t.Fatal(err)
	}
	admin := loginAs(t, ts.URL, adminLogin, adminPassword).AccessToken
	resp, payload = jsonRequest(t, http.MethodPost, ts.URL+"/v1/users/"+user.ID+"/disable", nil, admin)
	requireStatus(t, resp, payload, http.StatusOK)
	// Act
	_, stateCookie, state = startWebOIDC(t, ts.URL, "?client=web")
	resp, payload = oidcCallback(t, ts.URL, stateCookie, state, "")
	// Assert
	requireStatus(t, resp, payload, http.StatusUnauthorized)
	if !strings.Contains(string(payload), `"oidc_rejected"`) || responseCookie(resp, RefreshCookieName) != nil {
		t.Fatalf("callback = %s, cookies %v", payload, resp.Header.Values("Set-Cookie"))
	}
	resp, payload = cookieRefresh(t, ts.URL, &http.Cookie{Name: RefreshCookieName, Value: first.Value})
	requireStatus(t, resp, payload, http.StatusUnauthorized)
	events := listAuditForTest(t, ts.URL, admin, "?action="+AuditOIDCRefused)
	if len(events) != 1 || events[0].Detail["reason"] != "account_disabled" {
		t.Fatalf("refusal audit = %+v", events)
	}
}

// TestDeviceCodeApprovedBeforeADisableIsNotRedeemed: a code the user
// approved cannot mint a machine token after the account is disabled.
func TestDeviceCodeApprovedBeforeADisableIsNotRedeemed(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	started := f.startDevice(t, machineA)
	f.do(t, http.MethodPost, "/v1/auth/device/approve", map[string]any{"userCode": started.UserCode}, f.sessions["member"].AccessToken, http.StatusOK)
	f.do(t, http.MethodPost, "/v1/users/"+f.users["member"].ID+"/disable", nil, f.sessions["admin"].AccessToken, http.StatusOK)
	f.clock.Advance(6 * time.Second)
	// Act
	status, payload := f.pollDevice(t, started.DeviceCode)
	// Assert
	requireDeviceError(t, status, payload, deviceErrDenied)
	machines, err := f.store.ListMachines(context.Background(), MachineFilter{UserID: f.users["member"].ID})
	if err != nil || len(machines) != 0 {
		t.Fatalf("machines = %+v, %v", machines, err)
	}
}

// TestDisableIsIdempotentInTheMemoryStore pins the store contract: a change
// revokes the sessions and writes one audit row; the same state again is a
// no-op.
func TestDisableIsIdempotentInTheMemoryStore(t *testing.T) {
	// Arrange
	store := NewMemoryStore()
	ctx := context.Background()
	user, _, err := store.CreateUser(ctx, domain.User{Login: "idem@example.test", Role: domain.RoleMember, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	allow := func(domain.Role, bool) bool { return true }
	// Act
	first, err := store.SetUserDisabled(ctx, user.ID, true, 0, allow)
	if err != nil {
		t.Fatal(err)
	}
	again, err := store.SetUserDisabled(ctx, user.ID, true, first.User.Revision, allow)
	if err != nil {
		t.Fatal(err)
	}
	refused, refuseErr := store.SetUserDisabled(ctx, user.ID, false, 0, func(domain.Role, bool) bool { return false })
	// Assert
	if !first.Changed || first.User.DisabledAt == nil || again.Changed || again.User.Revision != first.User.Revision {
		t.Fatalf("first = %+v, again = %+v", first, again)
	}
	if refuseErr == nil || refused.Changed {
		t.Fatalf("a refused guard = %+v, %v", refused, refuseErr)
	}
	events, err := store.ListAuditEvents(ctx, AuditFilter{Action: AuditUserDisabled})
	if err != nil || len(events) != 1 || events[0].EntityID != user.ID {
		t.Fatalf("audit = %+v, %v", events, err)
	}
}

// TestOIDCLoginMatchingALocalAccountHidesItsDisabledState: an OIDC sign-in
// whose login equals an unlinked local account answers the same status and
// code whether that account is enabled or disabled; the audit row of the
// disabled case records account_disabled. Only a caller who proved the
// account's email learns that it is disabled.
func TestOIDCLoginMatchingALocalAccountHidesItsDisabledState(t *testing.T) {
	const login = "matched@example.test"
	cases := []struct {
		name     string
		role     domain.Role
		linked   bool
		verified bool
	}{
		{name: "linked to another identity", role: domain.RoleMember, linked: true, verified: true},
		{name: "unverified email", role: domain.RoleMember},
		{name: "admin account", role: domain.RoleAdmin, verified: true},
	}
	type answer struct {
		status int
		code   string
	}
	signIn := func(t *testing.T, role domain.Role, linked, verified, disabled bool) (answer, []AuditEvent) {
		t.Helper()
		claims := auth.OIDCClaims{Issuer: "https://idp.example", Subject: "subject-matched", Login: login, Role: domain.RoleMember}
		if verified {
			claims.Email, claims.EmailVerified = login, true
		}
		ts, _, store := newTestServer(t, func(cfg *Config) { cfg.OIDC = &fakeOIDCProvider{claims: claims} })
		record, _, err := store.CreateUser(context.Background(), domain.User{Login: login, Role: role, AuthSource: "local"}, mustHash(t, "matched-password"))
		if err != nil {
			t.Fatal(err)
		}
		if linked {
			if _, err := store.SetUserOIDC(context.Background(), record.ID, "https://other-idp.example", "other-subject"); err != nil {
				t.Fatal(err)
			}
		}
		if disabled {
			if _, err := store.SetUserDisabled(context.Background(), record.ID, true, 0, func(domain.Role, bool) bool { return true }); err != nil {
				t.Fatal(err)
			}
		}
		_, stateCookie, state := startWebOIDC(t, ts.URL, "?client=web")
		resp, payload := oidcCallback(t, ts.URL, stateCookie, state, "")
		admin := loginAs(t, ts.URL, adminLogin, adminPassword).AccessToken
		return answer{status: resp.StatusCode, code: errorCode(t, payload)}, listAuditForTest(t, ts.URL, admin, "?action="+AuditOIDCRefused)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange + Act
			enabled, _ := signIn(t, tc.role, tc.linked, tc.verified, false)
			disabled, audit := signIn(t, tc.role, tc.linked, tc.verified, true)
			// Assert
			if enabled != disabled || enabled.status < 400 {
				t.Fatalf("enabled answers %+v, disabled answers %+v", enabled, disabled)
			}
			if len(audit) != 1 || audit[0].Detail["reason"] != "account_disabled" {
				t.Fatalf("disabled refusal audit = %+v", audit)
			}
		})
	}
	t.Run("verified email of a disabled member", func(t *testing.T) {
		// Act
		got, audit := signIn(t, domain.RoleMember, false, true, true)
		// Assert
		if got.status != http.StatusUnauthorized || got.code != "oidc_rejected" {
			t.Fatalf("answer = %+v", got)
		}
		if len(audit) != 1 || audit[0].Detail["reason"] != "account_disabled" {
			t.Fatalf("audit = %+v", audit)
		}
	})
}
