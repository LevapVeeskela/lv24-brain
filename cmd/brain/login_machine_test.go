package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/adapters/httpclient"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// brain login --server / --device against the real HTTP API over the memory
// store, with the fake secret store. Synthetic identities only.

const (
	machineLoginUser   = "carol@example.test"
	machineLoginSecret = "carol-password-1"
)

func newMachineLoginServer(t *testing.T) (*httptest.Server, *httpapi.MemoryStore) {
	t.Helper()
	store := httpapi.NewMemoryStore()
	params := auth.Argon2Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1}
	hash, err := auth.HashPassword(machineLoginSecret, params)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateUser(context.Background(), domain.User{Login: machineLoginUser, Role: domain.RoleMember, AuthSource: "local"}, hash); err != nil {
		t.Fatal(err)
	}
	api, err := httpapi.New(httpapi.Config{
		Secret: []byte(strings.Repeat("k", 32)), Issuer: "test-issuer", Audience: "test-audience",
		AccessTTL: 5 * time.Minute, RefreshTTL: time.Hour, TokenPrefix: "brain_", MaxBodyBytes: 1 << 20,
		PasswordParams: params, Now: time.Now,
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler())
	t.Cleanup(func() {
		server.Close()
		api.Close()
	})
	return server, store
}

func prepareMachineLogin(t *testing.T) *cliSecretStore {
	t.Helper()
	t.Setenv("BRAIN_TOKEN", "")
	t.Setenv("BRAIN_SECRET_SERVER_TOKEN", "")
	t.Setenv("BRAIN_LOGIN", "")
	t.Setenv("BRAIN_PASSWORD", "")
	machineDir := t.TempDir()
	previous := sessionMachineDir
	sessionMachineDir = func() (string, error) { return machineDir, nil }
	t.Cleanup(func() { sessionMachineDir = previous })
	store := newCLISecretStore()
	useSecretStore(t, store)
	return store
}

type machineSession struct {
	ServerURL    string `json:"serverUrl"`
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	MachineID    string `json:"machineId"`
	TokenID      string `json:"tokenId"`
}

func storedMachineSession(t *testing.T, store *cliSecretStore) (machineSession, bool) {
	t.Helper()
	raw, ok := store.lookup(httpclient.SecretSession)
	if !ok {
		return machineSession{}, false
	}
	var session machineSession
	if err := json.Unmarshal([]byte(raw), &session); err != nil {
		t.Fatal(err)
	}
	return session, true
}

func TestLoginServerEnrolsMachineWithPassword(t *testing.T) {
	// Arrange
	server, serverStore := newMachineLoginServer(t)
	store := prepareMachineLogin(t)
	cfgPath := writeServerConfig(t, server.URL)
	// Act
	code, stdout, stderr := runWithInputForTest(t, machineLoginSecret+"\n", "login", "--config", cfgPath,
		"--server", server.URL+"/", "--login", machineLoginUser, "--password-stdin")
	// Assert
	if code != 0 || !strings.Contains(stdout, "logged in as "+machineLoginUser) || !strings.Contains(stdout, "enrolled") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	session, ok := storedMachineSession(t, store)
	if !ok || session.MachineID == "" || session.TokenID == "" || session.RefreshToken != "" || session.ServerURL != server.URL {
		t.Fatalf("session = %+v", session)
	}
	machines, _ := serverStore.ListMachines(context.Background(), httpapi.MachineFilter{})
	if len(machines) != 1 || machines[0].ID != session.MachineID {
		t.Fatalf("server machines = %+v", machines)
	}
	if combined := stdout + stderr; strings.Contains(combined, machineLoginSecret) || strings.Contains(combined, session.AccessToken) {
		t.Fatal("login output leaked a credential")
	}
	// Logout revokes the machine token.
	code, _, stderr = runForTest(t, "logout", "--config", cfgPath)
	token, _ := serverStore.GetAPIToken(context.Background(), session.TokenID)
	if code != 0 || token.RevokedAt == nil {
		t.Fatalf("logout exit %d (stderr %q), token = %+v", code, stderr, token)
	}
}

func TestLoginDeviceFlowPrintsCodeAndEnrols(t *testing.T) {
	// Arrange
	server, _ := newMachineLoginServer(t)
	store := prepareMachineLogin(t)
	cfgPath := writeServerConfig(t, server.URL)
	previousSleep := deviceSleep
	t.Cleanup(func() { deviceSleep = previousSleep })
	stdout := &strings.Builder{}
	userCode := regexp.MustCompile(`Code: ([A-Z]{4}-[A-Z]{4})`)
	approved := false
	// The first wait approves the printed code as the user would in the
	// browser; the first poll after it is not too fast for the server.
	deviceSleep = func(_ context.Context, _ time.Duration) error {
		if approved {
			return nil
		}
		match := userCode.FindStringSubmatch(stdout.String())
		if match == nil {
			t.Error("no user code printed before polling")
			return context.Canceled
		}
		approveDeviceCode(t, server.URL, match[1])
		approved = true
		return nil
	}
	// Act
	var stderr strings.Builder
	code := runWithInput([]string{"login", "--config", cfgPath, "--device"}, strings.NewReader(""), stdout, &stderr)
	// Assert
	if code != 0 || !strings.Contains(stdout.String(), "/device") || !strings.Contains(stdout.String(), "logged in as "+machineLoginUser) {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	if session, ok := storedMachineSession(t, store); !ok || session.TokenID == "" {
		t.Fatalf("session = %+v", session)
	}
}

func TestLoginServerFlagChecks(t *testing.T) {
	prepareMachineLogin(t)
	cfgPath := writeServerConfig(t, "https://brain.example.test")
	code, _, stderr := runForTest(t, "login", "--config", cfgPath, "--server", "https://other.example.test", "--device")
	if code != 2 || !strings.Contains(stderr, "does not match server_url") {
		t.Fatalf("mismatch: exit %d, stderr %q", code, stderr)
	}
	code, _, stderr = runForTest(t, "login", "--config", cfgPath, "--server", "https://brain.example.test")
	if code != 2 || !strings.Contains(stderr, "--device") {
		t.Fatalf("no login: exit %d, stderr %q", code, stderr)
	}
}

func approveDeviceCode(t *testing.T, baseURL, userCode string) {
	t.Helper()
	login, _ := json.Marshal(map[string]string{"login": machineLoginUser, "password": machineLoginSecret})
	resp, err := http.Post(baseURL+"/v1/auth/login", "application/json", strings.NewReader(string(login)))
	if err != nil {
		t.Fatal(err)
	}
	var session struct {
		AccessToken string `json:"accessToken"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&session)
	_ = resp.Body.Close()
	body, _ := json.Marshal(map[string]string{"userCode": userCode})
	req, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/auth/device/approve", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+session.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	approved, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = approved.Body.Close()
	if approved.StatusCode != http.StatusOK {
		t.Fatalf("approve status = %d", approved.StatusCode)
	}
}
