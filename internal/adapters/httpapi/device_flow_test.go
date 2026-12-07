package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/auth"
)

// Device authorization grant (RFC 8628, S4 §6.1). Synthetic identities only.

func (f *machineFixture) startDevice(t *testing.T, id string) deviceStartResponse {
	t.Helper()
	payload := f.do(t, http.MethodPost, "/v1/auth/device", map[string]any{
		"machine":       map[string]any{"id": id, "name": "devbox", "os": "linux", "arch": "amd64"},
		"engineVersion": machineAgent,
	}, "", http.StatusOK)
	var started deviceStartResponse
	if err := json.Unmarshal(payload, &started); err != nil {
		t.Fatalf("decode start: %v", err)
	}
	return started
}

// pollDevice polls once and returns the status and body.
func (f *machineFixture) pollDevice(t *testing.T, deviceCode string) (int, []byte) {
	t.Helper()
	resp, payload := jsonRequest(t, http.MethodPost, f.ts.URL+"/v1/auth/device/token", map[string]any{"deviceCode": deviceCode}, "")
	return resp.StatusCode, payload
}

func requireDeviceError(t *testing.T, status int, payload []byte, code string) {
	t.Helper()
	if status != http.StatusBadRequest || !strings.Contains(string(payload), `"code":"`+code+`"`) {
		t.Fatalf("poll = %d %s, want 400 %s", status, payload, code)
	}
}

func TestDeviceFlowHappyPath(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	started := f.startDevice(t, machineA)
	if len(started.DeviceCode) != 43 || auth.NormalizeUserCode(started.UserCode) == "" ||
		started.Interval != 5 || started.ExpiresIn != 600 ||
		!strings.HasSuffix(started.VerificationURI, "/device") ||
		started.VerificationURIComplete != started.VerificationURI+"?user_code="+started.UserCode {
		t.Fatalf("start = %+v", started)
	}
	// Act: pending, then approval, then redemption after the interval.
	status, payload := f.pollDevice(t, started.DeviceCode)
	requireDeviceError(t, status, payload, deviceErrPending)
	approved := f.do(t, http.MethodPost, "/v1/auth/device/approve", map[string]any{"userCode": strings.ToLower(started.UserCode)}, f.sessions["member"].AccessToken, http.StatusOK)
	f.clock.Advance(6 * time.Second)
	status, payload = f.pollDevice(t, started.DeviceCode)
	// Assert
	if !strings.Contains(string(approved), `"status":"approved"`) || !strings.Contains(string(approved), machineA) {
		t.Fatalf("approve = %s", approved)
	}
	if status != http.StatusOK {
		t.Fatalf("redeem = %d %s", status, payload)
	}
	var enrolled enrollMachineResponse
	if err := json.Unmarshal(payload, &enrolled); err != nil {
		t.Fatal(err)
	}
	if enrolled.Machine.UserID != f.users["member"].ID || enrolled.APIToken.MachineID != machineA {
		t.Fatalf("redeemed = %s", payload)
	}
	f.do(t, http.MethodGet, "/v1/projects", nil, enrolled.Token, http.StatusOK)
	// Reused code is invalid_grant.
	f.clock.Advance(6 * time.Second)
	status, payload = f.pollDevice(t, started.DeviceCode)
	requireDeviceError(t, status, payload, deviceErrBadGrant)
	events := listAuditForTest(t, f.ts.URL, f.sessions["admin"].AccessToken, "?action="+AuditMachineEnrolled)
	if len(events) != 1 || events[0].Detail["method"] != "device" {
		t.Fatalf("audit = %+v", events)
	}
}

func TestDeviceFlowSlowDown(t *testing.T) {
	f := newMachineFixture(t)
	started := f.startDevice(t, machineA)
	status, payload := f.pollDevice(t, started.DeviceCode)
	requireDeviceError(t, status, payload, deviceErrPending)
	// Act: a second poll inside the interval.
	status, payload = f.pollDevice(t, started.DeviceCode)
	requireDeviceError(t, status, payload, deviceErrSlowDown)
	// The interval grew to 10 s: 6 s later is still too fast.
	f.clock.Advance(6 * time.Second)
	status, payload = f.pollDevice(t, started.DeviceCode)
	requireDeviceError(t, status, payload, deviceErrSlowDown)
	f.clock.Advance(16 * time.Second)
	status, payload = f.pollDevice(t, started.DeviceCode)
	requireDeviceError(t, status, payload, deviceErrPending)
}

func TestDeviceFlowExpires(t *testing.T) {
	f := newMachineFixture(t)
	started := f.startDevice(t, machineA)
	f.clock.Advance(deviceFlowTTL)
	// The access token expired with the clock too; sign in again.
	session := loginAs(t, f.ts.URL, memberLogin, memberPassword)
	// Approval of an expired code is unknown; polling is expired_token once.
	f.do(t, http.MethodPost, "/v1/auth/device/approve", map[string]any{"userCode": started.UserCode}, session.AccessToken, http.StatusNotFound)
	status, payload := f.pollDevice(t, started.DeviceCode)
	requireDeviceError(t, status, payload, deviceErrExpired)
	status, payload = f.pollDevice(t, started.DeviceCode)
	requireDeviceError(t, status, payload, deviceErrBadGrant)
}

func TestDeviceFlowDenied(t *testing.T) {
	f := newMachineFixture(t)
	started := f.startDevice(t, machineA)
	payload := f.do(t, http.MethodPost, "/v1/auth/device/approve", map[string]any{"userCode": started.UserCode, "deny": true}, f.sessions["member"].AccessToken, http.StatusOK)
	if !strings.Contains(string(payload), `"status":"denied"`) {
		t.Fatalf("deny = %s", payload)
	}
	status, body := f.pollDevice(t, started.DeviceCode)
	requireDeviceError(t, status, body, deviceErrDenied)
	if _, err := f.store.GetMachine(t.Context(), machineA); err == nil {
		t.Fatal("denied flow enrolled the machine")
	}
	events := listAuditForTest(t, f.ts.URL, f.sessions["admin"].AccessToken, "?action="+AuditDeviceDenied)
	if len(events) != 1 {
		t.Fatalf("audit = %+v", events)
	}
}

// TestDeviceFlowBindsToFirstApprover: a code approved by user A cannot be
// approved again (the same 404 as an unknown code) or redeemed for user B.
func TestDeviceFlowBindsToFirstApprover(t *testing.T) {
	f := newMachineFixture(t)
	started := f.startDevice(t, machineA)
	f.do(t, http.MethodPost, "/v1/auth/device/approve", map[string]any{"userCode": started.UserCode}, f.sessions["member"].AccessToken, http.StatusOK)
	// Act
	payload := f.do(t, http.MethodPost, "/v1/auth/device/approve", map[string]any{"userCode": started.UserCode}, f.sessions["other"].AccessToken, http.StatusNotFound)
	status, body := f.pollDevice(t, started.DeviceCode)
	// Assert
	if !strings.Contains(string(payload), `"not_found"`) || status != http.StatusOK {
		t.Fatalf("second approve = %s; redeem = %d %s", payload, status, body)
	}
	var enrolled enrollMachineResponse
	if err := json.Unmarshal(body, &enrolled); err != nil || enrolled.Machine.UserID != f.users["member"].ID {
		t.Fatalf("redeemed for %+v (%v)", enrolled.Machine, err)
	}
}

func TestDeviceFlowApproveNeedsLoginSession(t *testing.T) {
	f := newMachineFixture(t)
	enrolled := f.enroll(t, "member", machineB)
	started := f.startDevice(t, machineA)
	f.do(t, http.MethodPost, "/v1/auth/device/approve", map[string]any{"userCode": started.UserCode}, enrolled.Token, http.StatusForbidden)
	f.do(t, http.MethodPost, "/v1/auth/device/approve", map[string]any{"userCode": started.UserCode}, "", http.StatusUnauthorized)
	f.do(t, http.MethodPost, "/v1/auth/device/approve", map[string]any{"userCode": "BCDF-GHJK"}, f.sessions["member"].AccessToken, http.StatusNotFound)
}

// TestDeviceFlowOwnedMachineIsRefusedAtRedeem: a device flow for a machine
// id that another user enrolled ends in machine_owned, not a takeover.
func TestDeviceFlowOwnedMachineIsRefusedAtRedeem(t *testing.T) {
	f := newMachineFixture(t)
	f.enroll(t, "member", machineA)
	started := f.startDevice(t, machineA)
	f.do(t, http.MethodPost, "/v1/auth/device/approve", map[string]any{"userCode": started.UserCode}, f.sessions["other"].AccessToken, http.StatusOK)
	status, body := f.pollDevice(t, started.DeviceCode)
	if status != http.StatusConflict || !strings.Contains(string(body), "machine_owned") {
		t.Fatalf("redeem = %d %s", status, body)
	}
}

// TestDeviceAndPasswordSecretsStayOutOfLogsAndAudit covers the rule that
// passwords, device codes, user codes and tokens never reach logs, error
// bodies or audit events.
func TestDeviceAndPasswordSecretsStayOutOfLogsAndAudit(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	resp, failed := jsonRequest(t, http.MethodPost, f.ts.URL+"/v1/auth/login", map[string]any{"login": memberLogin, "password": "wrong-" + memberPassword}, "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad login = %d", resp.StatusCode)
	}
	started := f.startDevice(t, machineA)
	f.do(t, http.MethodPost, "/v1/auth/device/approve", map[string]any{"userCode": started.UserCode}, f.sessions["member"].AccessToken, http.StatusOK)
	_, redeemed := f.pollDevice(t, started.DeviceCode)
	var enrolled enrollMachineResponse
	if err := json.Unmarshal(redeemed, &enrolled); err != nil {
		t.Fatal(err)
	}
	// Act
	audit := f.do(t, http.MethodGet, "/v1/audit?limit=500", nil, f.sessions["admin"].AccessToken, http.StatusOK)
	logs := f.logs.String()
	// Assert
	secrets := map[string]string{
		"password":     memberPassword,
		"device code":  started.DeviceCode,
		"user code":    auth.NormalizeUserCode(started.UserCode),
		"user code ui": started.UserCode,
		"token":        enrolled.Token,
	}
	for name, secret := range secrets {
		for where, text := range map[string]string{"logs": logs, "audit": string(audit), "error body": string(failed)} {
			if strings.Contains(text, secret) {
				t.Errorf("%s leaked into %s", name, where)
			}
		}
	}
}
