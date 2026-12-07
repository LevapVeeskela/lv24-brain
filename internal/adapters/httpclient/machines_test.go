package httpclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Machine enrolment from the client (S4 §6.1) against the real HTTP API over
// the memory store. Synthetic identities only.

const testMachineID = "01jd0000000000000000000001"

type stepClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *stepClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type machineServer struct {
	url   string
	store *httpapi.MemoryStore
	clock *stepClock
}

func newMachineServer(t *testing.T) machineServer {
	t.Helper()
	store := httpapi.NewMemoryStore()
	hash, err := auth.HashPassword(storeTestPassword, storeTestArgon)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateUser(context.Background(), domain.User{Login: storeTestLogin, Role: domain.RoleMember, AuthSource: "local"}, hash); err != nil {
		t.Fatal(err)
	}
	clock := &stepClock{now: time.Now().UTC()}
	api, err := httpapi.New(httpapi.Config{
		Secret: []byte(strings.Repeat("k", 32)), Issuer: "test-issuer", Audience: "test-audience",
		AccessTTL: 5 * time.Minute, RefreshTTL: time.Hour, TokenPrefix: "brain_", MaxBodyBytes: 1 << 20,
		PasswordParams: storeTestArgon, Now: clock.Now,
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler())
	t.Cleanup(func() {
		server.Close()
		api.Close()
	})
	return machineServer{url: server.URL, store: store, clock: clock}
}

func newMachineAuth(t *testing.T, baseURL string, secrets ports.SecretStore) (*Client, *Auth) {
	t.Helper()
	client, err := New(Config{BaseURL: baseURL, Timeout: 5 * time.Second, EngineVersion: "0.33.0-test"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewAuth(client, secrets)
	if err != nil {
		t.Fatal(err)
	}
	a.lockPath = t.TempDir() + "/" + refreshLockFileName
	client.SetTokenProvider(a)
	return client, a
}

func testEnrollment() ports.MachineEnrollment {
	return ports.MachineEnrollment{Machine: domain.EnrolledMachine{ID: testMachineID, Name: "devbox", OS: "linux", Arch: "amd64", EngineVersion: "0.33.0-test"}}
}

func TestEnrollWithPasswordStoresMachineBundle(t *testing.T) {
	// Arrange
	server := newMachineServer(t)
	secrets := newFakeSecrets()
	client, a := newMachineAuth(t, server.url, secrets)
	ctx := context.Background()
	// Act
	credential, err := a.EnrollWithPassword(ctx, ports.Credentials{Login: storeTestLogin, Password: storeTestPassword}, testEnrollment())
	// Assert
	if err != nil {
		t.Fatalf("EnrollWithPassword: %v", err)
	}
	bundle, ok := lookupBundle(t, secrets)
	if !ok || bundle.MachineID != testMachineID || bundle.TokenID != credential.TokenID || bundle.RefreshToken != "" || bundle.ServerURL != server.url {
		t.Fatalf("bundle = %+v", bundle)
	}
	for key, value := range secrets.values {
		if strings.Contains(value, storeTestPassword) {
			t.Fatalf("password stored under %s", key)
		}
	}
	if credential.Machine.ID != testMachineID || credential.User.Login != storeTestLogin {
		t.Fatalf("credential = %+v", credential)
	}
	// The stored machine token authenticates and is bound to the machine.
	user, err := a.Principal(ctx, "")
	if err != nil || user.Login != storeTestLogin {
		t.Fatalf("Principal = %+v, %v", user, err)
	}
	if _, err := client.ListProjects(ctx); err != nil {
		t.Fatalf("request with machine token: %v", err)
	}
}

func TestReEnrolmentRevokesPreviousTokenAndLogoutRevokesCurrent(t *testing.T) {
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
	// Act
	second, err := a.EnrollWithPassword(ctx, creds, testEnrollment())
	if err != nil {
		t.Fatal(err)
	}
	// Assert: the first token is revoked, the second is live.
	old, _ := server.store.GetAPIToken(ctx, first.TokenID)
	current, _ := server.store.GetAPIToken(ctx, second.TokenID)
	if old.RevokedAt == nil || current.RevokedAt != nil {
		t.Fatalf("old = %+v, current = %+v", old, current)
	}
	// Act: logout revokes the machine token and clears the bundle.
	if err := a.Logout(ctx, ""); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	current, _ = server.store.GetAPIToken(ctx, second.TokenID)
	if current.RevokedAt == nil {
		t.Fatal("logout left the machine token live")
	}
	if _, ok := lookupBundle(t, secrets); ok {
		t.Fatal("logout kept the bundle")
	}
}

func TestEnrollWithPasswordReportsMachineOwned(t *testing.T) {
	server := newMachineServer(t)
	ctx := context.Background()
	hash, _ := auth.HashPassword("other-password-1", storeTestArgon)
	other, _, err := server.store.CreateUser(ctx, domain.User{Login: "other@example.test", Role: domain.RoleMember, AuthSource: "local"}, hash)
	if err != nil {
		t.Fatal(err)
	}
	machine := testEnrollment().Machine
	machine.UserID = other.ID
	if _, _, _, err := server.store.EnrollMachine(ctx, machine, httpapi.APITokenRecord{UserID: other.ID, Name: "machine", Role: domain.RoleMember, TokenHash: "h"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	secrets := newFakeSecrets()
	_, a := newMachineAuth(t, server.url, secrets)
	_, err = a.EnrollWithPassword(ctx, ports.Credentials{Login: storeTestLogin, Password: storeTestPassword}, testEnrollment())
	if ErrorCode(err) != "machine_owned" || !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("err = %v (code %q)", err, ErrorCode(err))
	}
	if _, ok := lookupBundle(t, secrets); ok {
		t.Fatal("refused enrolment stored a bundle")
	}
	if strings.Contains(err.Error(), storeTestPassword) {
		t.Fatal("password in error")
	}
}

func TestDeviceEnrollmentPollsUntilApproved(t *testing.T) {
	// Arrange
	server := newMachineServer(t)
	secrets := newFakeSecrets()
	_, a := newMachineAuth(t, server.url, secrets)
	ctx := context.Background()
	started, err := a.StartDeviceEnrollment(ctx, testEnrollment())
	if err != nil {
		t.Fatalf("StartDeviceEnrollment: %v", err)
	}
	if started.Interval != 5*time.Second || started.ExpiresIn != 10*time.Minute || !strings.HasPrefix(started.VerificationURI, server.url) {
		t.Fatalf("started = %+v", started)
	}
	// Act + Assert: pending, slow_down, approval, success.
	if _, err := a.PollDeviceEnrollment(ctx, started.DeviceCode); !errors.Is(err, ports.ErrDevicePending) {
		t.Fatalf("first poll = %v", err)
	}
	if _, err := a.PollDeviceEnrollment(ctx, started.DeviceCode); !errors.Is(err, ports.ErrDeviceSlowDown) {
		t.Fatalf("fast poll = %v", err)
	}
	approve(t, server.url, started.UserCode, false)
	server.clock.Advance(11 * time.Second)
	credential, err := a.PollDeviceEnrollment(ctx, started.DeviceCode)
	if err != nil || credential.Machine.ID != testMachineID {
		t.Fatalf("approved poll = %+v, %v", credential, err)
	}
	if bundle, ok := lookupBundle(t, secrets); !ok || bundle.TokenID != credential.TokenID {
		t.Fatalf("bundle = %+v", bundle)
	}
	server.clock.Advance(11 * time.Second)
	if _, err := a.PollDeviceEnrollment(ctx, started.DeviceCode); !errors.Is(err, ports.ErrDeviceExpired) {
		t.Fatalf("reused code = %v", err)
	}
}

func TestDeviceEnrollmentDenied(t *testing.T) {
	server := newMachineServer(t)
	_, a := newMachineAuth(t, server.url, newFakeSecrets())
	started, err := a.StartDeviceEnrollment(context.Background(), testEnrollment())
	if err != nil {
		t.Fatal(err)
	}
	approve(t, server.url, started.UserCode, true)
	if _, err := a.PollDeviceEnrollment(context.Background(), started.DeviceCode); !errors.Is(err, ports.ErrDeviceDenied) {
		t.Fatalf("denied poll = %v", err)
	}
}

func approve(t *testing.T, baseURL, userCode string, deny bool) {
	t.Helper()
	access := loginAccessToken(t, baseURL)
	client, err := New(Config{BaseURL: baseURL, Token: access, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.do(context.Background(), http.MethodPost, "/v1/auth/device/approve", nil, map[string]any{"userCode": userCode, "deny": deny}, nil); err != nil {
		t.Fatalf("approve: %v", err)
	}
}

func TestDeviceEnrollmentRefusesForeignVerificationHost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"deviceCode":"d","userCode":"BCDF-GHJK","verificationUri":"https://phish.example.test/device","expiresIn":600,"interval":5}`))
	}))
	defer server.Close()
	_, a := newMachineAuth(t, server.URL, newFakeSecrets())
	if _, err := a.StartDeviceEnrollment(context.Background(), testEnrollment()); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("err = %v", err)
	}
}

func TestClientSendsEngineVersionHeader(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get(EngineVersionHeader)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer server.Close()
	client, err := New(Config{BaseURL: server.URL, Token: "t", EngineVersion: " 0.33.0 "})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = client.ListProjects(context.Background())
	if got != "0.33.0" {
		t.Fatalf("header = %q", got)
	}
}

func TestErrorCodeKeepsTextAndSentinel(t *testing.T) {
	client, _ := New(Config{BaseURL: "https://brain.example.test"})
	err := client.responseError("POST", "/x", http.StatusBadRequest, []byte(`{"error":{"code":"slow_down","message":"m"}}`), "")
	if ErrorCode(err) != "slow_down" || !errors.Is(err, domain.ErrValidation) || !strings.HasSuffix(err.Error(), ": m") {
		t.Fatalf("err = %v code %q", err, ErrorCode(err))
	}
	forbidden := client.responseError("GET", "/y", http.StatusForbidden, []byte(`{"error":{"code":"insufficient_scope","message":"m"}}`), "")
	if ErrorCode(forbidden) != "insufficient_scope" || !errors.Is(forbidden, ErrForbidden) {
		t.Fatalf("forbidden = %v", forbidden)
	}
	if ErrorCode(errors.New("plain")) != "" {
		t.Fatal("plain error has a code")
	}
}
