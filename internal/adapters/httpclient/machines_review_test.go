package httpclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Review fixes of S4 WP3 on the client: the verification link check and
// the cleanup of credentials a login replaces. Synthetic identities only.

func TestCheckVerificationURIComparesOrigin(t *testing.T) {
	_, a := newMachineAuth(t, "https://brain.example.test", newFakeSecrets())
	cases := []struct {
		uri string
		ok  bool
	}{
		{"https://brain.example.test/device", true},
		{"https://BRAIN.example.test:443/device", true},
		{"http://brain.example.test/device", false},
		{"https://brain.example.test:8443/device", false},
		{"https://brain.example.test.evil.example/device", false},
		{"https://phish.example.test/device", false},
		{"/device", false},
		{"", false},
	}
	for _, tc := range cases {
		if err := a.checkVerificationURI(tc.uri); (err == nil) != tc.ok {
			t.Errorf("%q: err = %v, want ok=%v", tc.uri, err, tc.ok)
		}
	}
	_, plain := newMachineAuth(t, "http://127.0.0.1:8080", newFakeSecrets())
	if err := plain.checkVerificationURI("http://127.0.0.1:8080/device"); err != nil {
		t.Fatalf("same origin refused: %v", err)
	}
	if err := plain.checkVerificationURI("http://127.0.0.1/device"); err == nil {
		t.Fatal("another port accepted")
	}
}

// failingRevokeProxy forwards to the real server but answers 503 to token
// revocation while fail is set.
func failingRevokeProxy(t *testing.T, target string, fail *atomic.Bool) string {
	t.Helper()
	upstream, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() && r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/tokens/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"code":"unavailable","message":"try later"}}`))
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestLoginReportsAMachineTokenItCouldNotRevoke(t *testing.T) {
	// Arrange
	server := newMachineServer(t)
	var fail atomic.Bool
	proxyURL := failingRevokeProxy(t, server.url, &fail)
	secrets := newFakeSecrets()
	_, a := newMachineAuth(t, proxyURL, secrets)
	ctx := context.Background()
	enrolled, err := a.EnrollWithPassword(ctx, ports.Credentials{Login: storeTestLogin, Password: storeTestPassword}, testEnrollment())
	if err != nil {
		t.Fatal(err)
	}
	fail.Store(true)
	// Act
	session, err := a.Login(ctx, ports.Credentials{Login: storeTestLogin, Password: storeTestPassword})
	// Assert
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if len(session.Notices) != 1 || !strings.Contains(session.Notices[0], "brain token revoke "+enrolled.TokenID) {
		t.Fatalf("notices = %q", session.Notices)
	}
	token, _ := server.store.GetAPIToken(ctx, enrolled.TokenID)
	if token.RevokedAt != nil {
		t.Fatal("the proxy should have kept the token live")
	}
	if bundle, ok := lookupBundle(t, secrets); !ok || bundle.TokenID != "" || bundle.RefreshToken == "" {
		t.Fatalf("bundle = %+v", bundle)
	}
}

func TestEnrolmentRevokesTokenOfAnotherMachineIdentity(t *testing.T) {
	// Arrange
	server := newMachineServer(t)
	secrets := newFakeSecrets()
	_, a := newMachineAuth(t, server.url, secrets)
	ctx := context.Background()
	creds := ports.Credentials{Login: storeTestLogin, Password: storeTestPassword}
	first, err := a.EnrollWithPassword(ctx, creds, testEnrollment())
	if err != nil {
		t.Fatal(err)
	}
	renamed := testEnrollment()
	renamed.Machine.ID = "01jd0000000000000000000009"
	// Act
	second, err := a.EnrollWithPassword(ctx, creds, renamed)
	// Assert
	if err != nil || len(second.Notices) != 0 {
		t.Fatalf("second enrolment = %+v, %v", second, err)
	}
	old, _ := server.store.GetAPIToken(ctx, first.TokenID)
	if old.RevokedAt == nil {
		t.Fatal("the token of the replaced machine identity is still live")
	}
}

func TestEnrolmentSendsScopes(t *testing.T) {
	server := newMachineServer(t)
	_, a := newMachineAuth(t, server.url, newFakeSecrets())
	enrollment := testEnrollment()
	enrollment.Scopes = []string{"admin"}
	// The test account is a member: the server refuses the admin scope.
	_, err := a.EnrollWithPassword(context.Background(), ports.Credentials{Login: storeTestLogin, Password: storeTestPassword}, enrollment)
	if err == nil || !strings.Contains(err.Error(), "admin scope") {
		t.Fatalf("err = %v", err)
	}
}

func TestLogoutMachineUnreachableSaysHowToRevoke(t *testing.T) {
	server := newMachineServer(t)
	var fail atomic.Bool
	proxyURL := failingRevokeProxy(t, server.url, &fail)
	secrets := newFakeSecrets()
	_, a := newMachineAuth(t, proxyURL, secrets)
	ctx := context.Background()
	enrolled, err := a.EnrollWithPassword(ctx, ports.Credentials{Login: storeTestLogin, Password: storeTestPassword}, testEnrollment())
	if err != nil {
		t.Fatal(err)
	}
	fail.Store(true)
	err = a.Logout(ctx, "")
	if err == nil || !strings.Contains(err.Error(), "could not be revoked") || !strings.Contains(err.Error(), "brain token revoke "+enrolled.TokenID) {
		t.Fatalf("err = %v", err)
	}
	if _, ok := lookupBundle(t, secrets); !ok {
		t.Fatal("logout cleared a bundle whose token is still live")
	}
}
