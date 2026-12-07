package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// brain login --device end to end against a scripted fake server: the poll
// answers are fixed in advance, so every RFC 8628 branch is exercised
// without a clock. Synthetic identities and codes only.

const (
	fakeDeviceCode = "fake-device-code-not-a-secret"
	fakeUserCode   = "BCDF-GHJK"
)

type fakeDeviceServer struct {
	*httptest.Server
	mu sync.Mutex
	// polls are the answers to successive token polls: an RFC 8628 error
	// code, or "" for the approved enrolment.
	polls []string
	// verification overrides the verification URI ("" = this server).
	verification string
	machineID    string
	pollCount    int
	scopes       []string
}

func newFakeDeviceServer(t *testing.T, polls ...string) *fakeDeviceServer {
	t.Helper()
	f := &fakeDeviceServer{polls: polls}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeDeviceServer) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	body, _ := io.ReadAll(r.Body)
	switch r.URL.Path {
	case "/v1/auth/device":
		var start struct {
			Machine struct {
				ID string `json:"id"`
			} `json:"machine"`
			Scopes []string `json:"scopes"`
		}
		_ = json.Unmarshal(body, &start)
		f.machineID, f.scopes = start.Machine.ID, start.Scopes
		verification := f.verification
		if verification == "" {
			verification = f.URL + "/device"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"deviceCode": fakeDeviceCode, "userCode": fakeUserCode,
			"verificationUri": verification, "verificationUriComplete": verification + "?user_code=" + fakeUserCode,
			"expiresIn": 600, "interval": 5,
		})
	case "/v1/auth/device/token":
		answer := "expired_token"
		if f.pollCount < len(f.polls) {
			answer = f.polls[f.pollCount]
		}
		f.pollCount++
		if answer != "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": answer, "message": answer}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":    "brain_fake-machine-token",
			"apiToken": map[string]any{"id": "token_fake", "machineId": f.machineID},
			"machine":  map[string]any{"id": f.machineID, "name": "devbox", "status": "active"},
			"user":     map[string]any{"id": "user_fake", "login": machineLoginUser, "role": "member"},
		})
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"not found"}}`))
	}
}

// recordSleeps replaces deviceSleep and records the requested waits. stop,
// when set, ends the wait with that error at the given call.
func recordSleeps(t *testing.T, stopAt int, stop error) *[]time.Duration {
	t.Helper()
	previous := deviceSleep
	t.Cleanup(func() { deviceSleep = previous })
	var waits []time.Duration
	deviceSleep = func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		if stop != nil && len(waits) == stopAt {
			return stop
		}
		return ctx.Err()
	}
	return &waits
}

func runDeviceLogin(t *testing.T, cfgPath string, extra ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr strings.Builder
	args := append([]string{"login", "--config", cfgPath, "--device"}, extra...)
	code := runWithInput(args, strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestLoginDevicePendingSlowDownApproved(t *testing.T) {
	// Arrange
	server := newFakeDeviceServer(t, "authorization_pending", "slow_down", "authorization_pending", "")
	store := prepareMachineLogin(t)
	cfgPath := writeServerConfig(t, server.URL)
	waits := recordSleeps(t, 0, nil)
	// Act
	code, stdout, stderr := runDeviceLogin(t, cfgPath, "--scope", "admin")
	// Assert
	if code != 0 || !strings.Contains(stdout, "logged in as "+machineLoginUser) {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	want := []time.Duration{5 * time.Second, 5 * time.Second, 10 * time.Second, 10 * time.Second}
	if !slices.Equal(*waits, want) {
		t.Fatalf("waits = %v, want %v (slow_down adds 5s)", *waits, want)
	}
	for _, line := range []string{"Code: " + fakeUserCode, server.URL + "/device", "If that page does not exist", "/v1/auth/device/approve"} {
		if !strings.Contains(stdout, line) {
			t.Fatalf("prompt lacks %q: %s", line, stdout)
		}
	}
	if !slices.Equal(server.scopes, []string{"admin"}) {
		t.Fatalf("scopes sent = %v", server.scopes)
	}
	session, ok := storedMachineSession(t, store)
	if !ok || session.TokenID != "token_fake" || session.MachineID != server.machineID {
		t.Fatalf("session = %+v", session)
	}
	if strings.Contains(stdout+stderr, fakeDeviceCode) || strings.Contains(stdout+stderr, "brain_fake-machine-token") {
		t.Fatal("output leaked the device code or the token")
	}
}

func TestLoginDeviceExpired(t *testing.T) {
	server := newFakeDeviceServer(t, "authorization_pending", "expired_token")
	store := prepareMachineLogin(t)
	cfgPath := writeServerConfig(t, server.URL)
	recordSleeps(t, 0, nil)
	code, _, stderr := runDeviceLogin(t, cfgPath)
	if code != 1 || !strings.Contains(stderr, "expired before it was approved") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if _, ok := storedMachineSession(t, store); ok {
		t.Fatal("an expired flow stored a session")
	}
}

func TestLoginDeviceDenied(t *testing.T) {
	server := newFakeDeviceServer(t, "access_denied")
	prepareMachineLogin(t)
	cfgPath := writeServerConfig(t, server.URL)
	recordSleeps(t, 0, nil)
	code, _, stderr := runDeviceLogin(t, cfgPath)
	if code != 1 || !strings.Contains(stderr, "denied") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

func TestLoginDeviceCancelled(t *testing.T) {
	// Ctrl+C cancels the signal context; the wait returns its error.
	server := newFakeDeviceServer(t, "authorization_pending", "authorization_pending", "")
	store := prepareMachineLogin(t)
	cfgPath := writeServerConfig(t, server.URL)
	recordSleeps(t, 2, context.Canceled)
	code, _, stderr := runDeviceLogin(t, cfgPath)
	if code != 1 || !strings.Contains(stderr, "cancelled") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if server.pollCount != 1 {
		t.Fatalf("polls after cancel = %d, want 1", server.pollCount)
	}
	if _, ok := storedMachineSession(t, store); ok {
		t.Fatal("a cancelled flow stored a session")
	}
}

func TestLoginDeviceRefusesForeignVerificationLink(t *testing.T) {
	server := newFakeDeviceServer(t, "")
	prepareMachineLogin(t)
	cfgPath := writeServerConfig(t, server.URL)
	recordSleeps(t, 0, nil)
	server.verification = strings.Replace(server.URL, "http://", "https://", 1) + "/device"
	code, stdout, stderr := runDeviceLogin(t, cfgPath)
	if code == 0 || !strings.Contains(stderr, "does not match") || strings.Contains(stdout, fakeUserCode) {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if server.pollCount != 0 {
		t.Fatal("the client polled after a foreign verification link")
	}
}

func TestLoginServerScopeChecks(t *testing.T) {
	prepareMachineLogin(t)
	cfgPath := writeServerConfig(t, "https://brain.example.test")
	code, _, stderr := runForTest(t, "login", "--config", cfgPath, "--device", "--scope", "superadmin")
	if code != 2 || !strings.Contains(stderr, "superadmin") {
		t.Fatalf("superadmin scope: exit %d, stderr %q", code, stderr)
	}
	code, _, stderr = runForTest(t, "login", "--config", cfgPath, "--login", machineLoginUser, "--scope", "admin")
	if code != 2 || !strings.Contains(stderr, "--server or --device") {
		t.Fatalf("plain login scope: exit %d, stderr %q", code, stderr)
	}
}

// TestPlainLoginRevokesPreviousMachineToken is item 11: brain login after
// brain login --server revokes the machine token it replaces.
func TestPlainLoginRevokesPreviousMachineToken(t *testing.T) {
	// Arrange
	server, serverStore := newMachineLoginServer(t)
	store := prepareMachineLogin(t)
	cfgPath := writeServerConfig(t, server.URL)
	code, _, stderr := runWithInputForTest(t, machineLoginSecret+"\n", "login", "--config", cfgPath,
		"--server", server.URL, "--login", machineLoginUser, "--password-stdin")
	if code != 0 {
		t.Fatalf("machine login: %d %s", code, stderr)
	}
	machineSession, _ := storedMachineSession(t, store)
	// Act
	code, _, stderr = runWithInputForTest(t, machineLoginSecret+"\n", "login", "--config", cfgPath,
		"--login", machineLoginUser, "--password-stdin")
	// Assert
	if code != 0 || strings.Contains(stderr, "warning") {
		t.Fatalf("plain login: %d %s", code, stderr)
	}
	token, _ := serverStore.GetAPIToken(context.Background(), machineSession.TokenID)
	if token.RevokedAt == nil {
		t.Fatal("the replaced machine token is still live")
	}
	session, _ := storedMachineSession(t, store)
	if session.TokenID != "" || session.RefreshToken == "" {
		t.Fatalf("session = %+v", session)
	}
}

// TestMachineLoginLogsOutPreviousSession is item 11: brain login --server
// after a plain login ends the replaced login session.
func TestMachineLoginLogsOutPreviousSession(t *testing.T) {
	// Arrange
	server, _ := newMachineLoginServer(t)
	store := prepareMachineLogin(t)
	cfgPath := writeServerConfig(t, server.URL)
	code, _, stderr := runWithInputForTest(t, machineLoginSecret+"\n", "login", "--config", cfgPath,
		"--login", machineLoginUser, "--password-stdin")
	if code != 0 {
		t.Fatalf("plain login: %d %s", code, stderr)
	}
	plain, _ := storedMachineSession(t, store)
	// Act
	code, _, stderr = runWithInputForTest(t, machineLoginSecret+"\n", "login", "--config", cfgPath,
		"--server", server.URL, "--login", machineLoginUser, "--password-stdin")
	// Assert
	if code != 0 || strings.Contains(stderr, "warning") {
		t.Fatalf("machine login: %d %s", code, stderr)
	}
	resp, err := http.Post(server.URL+"/v1/auth/refresh", "application/json", strings.NewReader(`{"refreshToken":"`+plain.RefreshToken+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("refresh of the replaced session = %d, want 401", resp.StatusCode)
	}
}

// TestLogoutWithUnreachableServerSaysHowToRevoke is item 11's logout rule:
// local credentials stay for a retry and the message names the token.
func TestLogoutWithUnreachableServerSaysHowToRevoke(t *testing.T) {
	// Arrange
	server, _ := newMachineLoginServer(t)
	store := prepareMachineLogin(t)
	cfgPath := writeServerConfig(t, server.URL)
	code, _, stderr := runWithInputForTest(t, machineLoginSecret+"\n", "login", "--config", cfgPath,
		"--server", server.URL, "--login", machineLoginUser, "--password-stdin")
	if code != 0 {
		t.Fatalf("machine login: %d %s", code, stderr)
	}
	session, _ := storedMachineSession(t, store)
	server.Close()
	// Act
	code, _, stderr = runForTest(t, "logout", "--config", cfgPath)
	// Assert
	if code == 0 || !strings.Contains(stderr, "could not be revoked") || !strings.Contains(stderr, "brain token revoke "+session.TokenID) {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if _, ok := storedMachineSession(t, store); !ok {
		t.Fatal("logout cleared credentials it could not revoke")
	}
}

// TestMachineLoginErrorMessages is items 6 and 12.
func TestMachineLoginErrorMessages(t *testing.T) {
	for code, want := range map[string]string{
		"machine_owned":   "give this machine its own identity: remove its machine.json",
		"machine_revoked": "give it a new identity: remove its machine.json",
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/v1/auth/login" {
				_, _ = w.Write([]byte(`{"accessToken":"a","refreshToken":"r","user":{"login":"carol@example.test"}}`))
				return
			}
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":{"code":"` + code + `","message":"refused"}}`))
		}))
		prepareMachineLogin(t)
		cfgPath := writeServerConfig(t, server.URL)
		exit, _, stderr := runWithInputForTest(t, machineLoginSecret+"\n", "login", "--config", cfgPath,
			"--server", server.URL, "--login", machineLoginUser, "--password-stdin")
		server.Close()
		if exit != 1 || !strings.Contains(stderr, want) || strings.Contains(stderr, "ask an admin") {
			t.Fatalf("%s: exit %d, stderr %q", code, exit, stderr)
		}
	}
}
