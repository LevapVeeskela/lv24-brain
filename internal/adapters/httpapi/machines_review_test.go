package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Review fixes of S4 WP3: what a machine token may do, idle expiry,
// reactivation, device-flow lookup, redeem re-check, per-address cap and the
// verification link. Synthetic ids, logins and documentation addresses
// (RFC 5737, RFC 3849) only.

// headerRequest sends a JSON request with extra headers.
func headerRequest(t *testing.T, method, target string, body any, token string, headers map[string]string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, target, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, payload
}

func requireCode(t *testing.T, payload []byte, code string) {
	t.Helper()
	if !strings.Contains(string(payload), `"code":"`+code+`"`) {
		t.Fatalf("payload = %s, want code %s", payload, code)
	}
}

// enrollWith enrols with explicit scopes and returns status and payload.
func (f *machineFixture) enrollWith(t *testing.T, key, id string, scopes []string) (int, []byte) {
	t.Helper()
	body := machineBody(id, "devbox-"+key)
	if scopes != nil {
		body["scopes"] = scopes
	}
	resp, payload := jsonRequest(t, http.MethodPost, f.ts.URL+"/v1/machines", body, f.sessions[key].AccessToken)
	return resp.StatusCode, payload
}

func (f *machineFixture) approve(t *testing.T, key, userCode string, want int) []byte {
	t.Helper()
	return f.do(t, http.MethodPost, "/v1/auth/device/approve", map[string]any{"userCode": userCode}, f.sessions[key].AccessToken, want)
}

func tokenScopeStrings(scopes []domain.TokenScope) []string {
	out := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		out = append(out, string(scope))
	}
	return out
}

// TestMachineTokenCannotMintCredentials is finding 1: a machine-bound token
// cannot create tokens, revoke other tokens or create accounts; it may revoke
// itself; and after the machine is revoked nothing minted through it is
// valid.
func TestMachineTokenCannotMintCredentials(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	status, payload := f.enrollWith(t, "admin", machineA, []string{"admin"})
	if status != http.StatusCreated {
		t.Fatalf("enrol = %d %s", status, payload)
	}
	var adminMachine enrollMachineResponse
	if err := json.Unmarshal(payload, &adminMachine); err != nil {
		t.Fatal(err)
	}
	other := f.do(t, http.MethodPost, "/v1/tokens", map[string]any{"name": "ci"}, f.sessions["admin"].AccessToken, http.StatusCreated)
	var otherToken struct {
		APIToken APITokenRecord `json:"apiToken"`
	}
	if err := json.Unmarshal(other, &otherToken); err != nil || otherToken.APIToken.ID == "" {
		t.Fatalf("session token = %s", other)
	}
	// Act + Assert: every escape is refused with one stable code.
	escapes := []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/v1/tokens", map[string]any{"name": "escape"}},
		{http.MethodPost, "/v1/tokens", map[string]any{"name": "escape", "userId": f.users["member"].ID}},
		{http.MethodDelete, "/v1/tokens/" + otherToken.APIToken.ID, nil},
		{http.MethodPost, "/v1/users", map[string]any{"login": "new@example.test", "password": "new-password-1"}},
	}
	for _, escape := range escapes {
		refused := f.do(t, escape.method, escape.path, escape.body, adminMachine.Token, http.StatusForbidden)
		requireCode(t, refused, machineTokenForbiddenCode)
	}
	tokens, _ := f.store.ListAPITokens(context.Background(), f.users["admin"].ID)
	if len(tokens) != 2 {
		t.Fatalf("tokens after refused escapes = %d, want 2", len(tokens))
	}
	// An event-stream ticket minted with the machine token dies with it.
	ticketPayload := f.do(t, http.MethodPost, "/v1/events/ticket", nil, adminMachine.Token, http.StatusCreated)
	var ticket struct {
		Ticket string `json:"ticket"`
	}
	if err := json.Unmarshal(ticketPayload, &ticket); err != nil || ticket.Ticket == "" {
		t.Fatalf("ticket = %s", ticketPayload)
	}
	f.do(t, http.MethodPost, "/v1/machines/"+machineA+"/revoke", nil, f.sessions["admin"].AccessToken, http.StatusOK)
	resp, body := jsonRequest(t, http.MethodGet, f.ts.URL+"/v1/events?ticket="+ticket.Ticket, nil, "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ticket after machine revoke = %d %s", resp.StatusCode, body)
	}
	f.do(t, http.MethodGet, "/v1/projects", nil, adminMachine.Token, http.StatusUnauthorized)
	// The session-made token is untouched.
	f.do(t, http.MethodGet, "/v1/tokens", nil, f.sessions["admin"].AccessToken, http.StatusOK)
}

// TestMachineTokenRevokesItself keeps brain logout working.
func TestMachineTokenRevokesItself(t *testing.T) {
	f := newMachineFixture(t)
	enrolled := f.enroll(t, "member", machineA)
	f.do(t, http.MethodDelete, "/v1/tokens/"+enrolled.APIToken.ID, nil, enrolled.Token, http.StatusNoContent)
	f.do(t, http.MethodGet, "/v1/projects", nil, enrolled.Token, http.StatusUnauthorized)
}

// TestSSETicketOfRevokedTokenIsRefused: a ticket issued for an API token is
// re-checked at redeem.
func TestSSETicketOfRevokedTokenIsRefused(t *testing.T) {
	f := newMachineFixture(t)
	enrolled := f.enroll(t, "member", machineA)
	ticketPayload := f.do(t, http.MethodPost, "/v1/events/ticket", nil, enrolled.Token, http.StatusCreated)
	var ticket struct {
		Ticket string `json:"ticket"`
	}
	_ = json.Unmarshal(ticketPayload, &ticket)
	f.do(t, http.MethodDelete, "/v1/tokens/"+enrolled.APIToken.ID, nil, enrolled.Token, http.StatusNoContent)
	resp, body := jsonRequest(t, http.MethodGet, f.ts.URL+"/v1/events?ticket="+ticket.Ticket, nil, "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("ticket of a revoked token = %d %s", resp.StatusCode, body)
	}
}

// TestMachineTokenScopes is item 2: read and write by default, admin only
// when asked and allowed by the role, never superadmin.
func TestMachineTokenScopes(t *testing.T) {
	f := newMachineFixture(t)
	viewer, _, err := f.store.CreateUser(context.Background(), domain.User{Login: "viewer@example.test", Role: domain.RoleViewer, AuthSource: "local"}, mustHash(t, "viewer-password-1"))
	if err != nil {
		t.Fatal(err)
	}
	f.users["viewer"] = viewer
	f.sessions["viewer"] = loginAs(t, f.ts.URL, "viewer@example.test", "viewer-password-1")
	cases := []struct {
		name, key, id string
		scopes        []string
		status        int
		want          []string
	}{
		{"member default", "member", "01jd00000000000000000000a1", nil, http.StatusCreated, []string{"read", "write"}},
		{"member asks admin", "member", "01jd00000000000000000000a2", []string{"admin"}, http.StatusBadRequest, nil},
		{"admin asks admin", "admin", "01jd00000000000000000000a3", []string{"admin"}, http.StatusCreated, []string{"read", "write", "admin"}},
		{"admin default", "admin", "01jd00000000000000000000a4", nil, http.StatusCreated, []string{"read", "write"}},
		{"superadmin default", "super", "01jd00000000000000000000a5", nil, http.StatusCreated, []string{"read", "write"}},
		{"superadmin asks superadmin", "super", "01jd00000000000000000000a6", []string{"superadmin"}, http.StatusBadRequest, nil},
		{"superadmin asks admin", "super", "01jd00000000000000000000a7", []string{"admin"}, http.StatusCreated, []string{"read", "write", "admin"}},
		{"viewer default", "viewer", "01jd00000000000000000000a8", nil, http.StatusCreated, []string{"read", "write"}},
		{"viewer asks admin", "viewer", "01jd00000000000000000000a9", []string{"admin"}, http.StatusBadRequest, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, payload := f.enrollWith(t, tc.key, tc.id, tc.scopes)
			if status != tc.status {
				t.Fatalf("status = %d %s", status, payload)
			}
			if tc.want == nil {
				return
			}
			var enrolled enrollMachineResponse
			if err := json.Unmarshal(payload, &enrolled); err != nil {
				t.Fatal(err)
			}
			if got := tokenScopeStrings(enrolled.APIToken.Scopes); !slices.Equal(got, tc.want) {
				t.Fatalf("scopes = %v, want %v", got, tc.want)
			}
		})
	}
	// A superadmin's machine token cannot reach superadmin routes.
	_, superPayload := f.enrollWith(t, "super", "01jd00000000000000000000b1", []string{"admin"})
	var superMachine enrollMachineResponse
	_ = json.Unmarshal(superPayload, &superMachine)
	f.do(t, http.MethodPatch, "/v1/users/"+f.users["member"].ID, map[string]any{"role": "admin"}, superMachine.Token, http.StatusForbidden)
	// A viewer's write scope grants no write: the role still decides.
	_, viewerPayload := f.enrollWith(t, "viewer", "01jd00000000000000000000b2", nil)
	var viewerMachine enrollMachineResponse
	_ = json.Unmarshal(viewerPayload, &viewerMachine)
	f.do(t, http.MethodPost, "/v1/projects", map[string]any{"name": "x", "kind": "code"}, viewerMachine.Token, http.StatusForbidden)
}

// TestIdleMachineTokenAnswersMachineExpired is item 2's idle expiry.
func TestIdleMachineTokenAnswersMachineExpired(t *testing.T) {
	// Arrange
	f := newMachineFixtureWith(t, func(cfg *Config) { cfg.MachineIdleExpiry = 90 * 24 * time.Hour })
	enrolled := f.enroll(t, "member", machineA)
	touchesAfterEnrol := f.store.touches.Load()
	// Act + Assert: use within the limit keeps the machine alive.
	f.clock.Advance(89 * 24 * time.Hour)
	f.do(t, http.MethodGet, "/v1/projects", nil, enrolled.Token, http.StatusOK)
	f.clock.Advance(89 * 24 * time.Hour)
	f.do(t, http.MethodGet, "/v1/projects", nil, enrolled.Token, http.StatusOK)
	if f.store.touches.Load()-touchesAfterEnrol != 2 {
		t.Fatalf("touches = %d, want one per request after the throttle interval", f.store.touches.Load()-touchesAfterEnrol)
	}
	f.clock.Advance(91 * 24 * time.Hour)
	before := f.store.touches.Load()
	payload := f.do(t, http.MethodGet, "/v1/projects", nil, enrolled.Token, http.StatusUnauthorized)
	requireCode(t, payload, machineExpiredCode)
	if !strings.Contains(string(payload), "brain login --server") {
		t.Fatalf("payload = %s", payload)
	}
	if f.store.touches.Load() != before {
		t.Fatal("an idle token refreshed last_seen")
	}
}

func TestIdleExpiryZeroDisablesTheCheck(t *testing.T) {
	f := newMachineFixture(t)
	enrolled := f.enroll(t, "member", machineA)
	f.clock.Advance(400 * 24 * time.Hour)
	f.do(t, http.MethodGet, "/v1/projects", nil, enrolled.Token, http.StatusOK)
}

// TestMachineReactivationRules is item 6.
func TestMachineReactivationRules(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	f.enroll(t, "member", machineA)
	f.do(t, http.MethodPost, "/v1/machines/"+machineA+"/revoke", nil, f.sessions["member"].AccessToken, http.StatusOK)
	// Act: the owner revoked it, so the owner re-enrols.
	again := f.enroll(t, "member", machineA)
	if !again.Reactivated {
		t.Fatalf("re-enrolment = %+v", again)
	}
	f.do(t, http.MethodPost, "/v1/machines/"+machineA+"/revoke", nil, f.sessions["admin"].AccessToken, http.StatusOK)
	stored, _ := f.store.GetMachine(context.Background(), machineA)
	refused := f.do(t, http.MethodPost, "/v1/machines", machineBody(machineA, "devbox"), f.sessions["member"].AccessToken, http.StatusConflict)
	// Assert
	if stored.RevokedBy != f.users["admin"].ID {
		t.Fatalf("revokedBy = %q", stored.RevokedBy)
	}
	requireCode(t, refused, "machine_revoked")
	if !strings.Contains(string(refused), "new machine identity") {
		t.Fatalf("message = %s", refused)
	}
	events := listAuditForTest(t, f.ts.URL, f.sessions["admin"].AccessToken, "?action="+AuditMachineRevokedRefuse)
	if len(events) != 1 || events[0].EntityID != machineA {
		t.Fatalf("audit = %+v", events)
	}
	tokens, _ := f.store.ListAPITokens(context.Background(), f.users["member"].ID)
	for _, token := range tokens {
		if token.RevokedAt == nil {
			t.Fatalf("a refused re-enrolment left a live token: %+v", token)
		}
	}
}

// TestMachineNamesRefuseFormatCharacters is item 8.
func TestMachineNamesRefuseFormatCharacters(t *testing.T) {
	f := newMachineFixture(t)
	rlo, zwsp, lri := string(rune(0x202E)), string(rune(0x200B)), string(rune(0x2066))
	for _, name := range []string{"box" + rlo + "exe.txt", "box" + zwsp + "name", "box" + lri + "x"} {
		f.do(t, http.MethodPost, "/v1/machines", machineBody(machineA, name), f.sessions["member"].AccessToken, http.StatusBadRequest)
	}
	markup := "<img src=x onerror=alert(1)>"
	escaped, _ := json.Marshal(markup) // encoding/json escapes <, > and & by default
	payload := f.do(t, http.MethodPost, "/v1/machines", machineBody(machineA, markup), f.sessions["member"].AccessToken, http.StatusCreated)
	if strings.Contains(string(payload), markup) || !strings.Contains(string(payload), string(escaped)) {
		t.Fatalf("name is not JSON-escaped: %s", payload)
	}
	stored, _ := f.store.GetMachine(context.Background(), machineA)
	if stored.Name != markup {
		t.Fatalf("stored name = %q", stored.Name)
	}
	f.do(t, http.MethodPatch, "/v1/machines/"+machineA, map[string]any{"name": "a" + rlo + "b"}, f.sessions["member"].AccessToken, http.StatusBadRequest)
}

// TestDeviceLookupShowsTheRequest is item 4.
func TestDeviceLookupShowsTheRequest(t *testing.T) {
	// Arrange
	f := newMachineFixtureWith(t, func(cfg *Config) {
		cfg.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")}
	})
	status, payload := headerRequest(t, http.MethodPost, f.ts.URL+"/v1/auth/device", map[string]any{
		"machine":       map[string]any{"id": machineA, "name": "devbox", "os": "linux", "arch": "amd64"},
		"engineVersion": machineAgent,
	}, "", map[string]string{"X-Forwarded-For": "203.0.113.7"})
	if status != http.StatusOK {
		t.Fatalf("start = %d %s", status, payload)
	}
	var started deviceStartResponse
	_ = json.Unmarshal(payload, &started)
	// Act
	looked := f.do(t, http.MethodPost, "/v1/auth/device/lookup", map[string]any{"userCode": started.UserCode}, f.sessions["member"].AccessToken, http.StatusOK)
	// Assert
	var view deviceLookupResponse
	if err := json.Unmarshal(looked, &view); err != nil {
		t.Fatal(err)
	}
	if view.Machine.ID != machineA || view.Machine.Name != "devbox" || view.Machine.OS != "linux" || view.Machine.Arch != "amd64" ||
		view.EngineVersion != machineAgent || view.RequesterAddress != "203.0.113.7" ||
		!view.StartedAt.Equal(f.clock.Now().UTC()) || !view.ExpiresAt.Equal(f.clock.Now().UTC().Add(deviceFlowTTL)) {
		t.Fatalf("lookup = %s", looked)
	}
	if strings.Contains(string(looked), started.DeviceCode) {
		t.Fatal("lookup leaked the device code")
	}
	// A machine token cannot look codes up.
	enrolled := f.enroll(t, "other", machineB)
	f.do(t, http.MethodPost, "/v1/auth/device/lookup", map[string]any{"userCode": started.UserCode}, enrolled.Token, http.StatusForbidden)
	// The approval audit carries the requester address, never a code.
	f.approve(t, "member", started.UserCode, http.StatusOK)
	events := listAuditForTest(t, f.ts.URL, f.sessions["admin"].AccessToken, "?action="+AuditDeviceApproved)
	if len(events) != 1 || events[0].Detail["requester_address"] != "203.0.113.7" {
		t.Fatalf("approve audit = %+v", events)
	}
	lookups := listAuditForTest(t, f.ts.URL, f.sessions["admin"].AccessToken, "?action="+AuditDeviceLookup)
	if len(lookups) != 1 || lookups[0].Detail["requester_address"] != "203.0.113.7" {
		t.Fatalf("lookup audit = %+v", lookups)
	}
	raw, _ := json.Marshal(append(events, lookups...))
	if strings.Contains(string(raw), started.UserCode) || strings.Contains(string(raw), started.DeviceCode) {
		t.Fatal("audit carries a code")
	}
}

// TestDeviceCodesAnswerOneNotFound is item 9: unknown, expired and decided
// codes answer the same 404 on lookup, approve and deny, each audited.
func TestDeviceCodesAnswerOneNotFound(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	// The expired flow is past its lifetime while the decided one is not
	// (a later start would prune the expired flow, which then reads as
	// unknown: the same answer).
	expired := f.startDevice(t, machineB)
	f.clock.Advance(deviceFlowTTL - time.Minute)
	f.sessions["member"] = loginAs(t, f.ts.URL, memberLogin, memberPassword)
	decided := f.startDevice(t, machineA)
	f.approve(t, "member", decided.UserCode, http.StatusOK)
	f.clock.Advance(2 * time.Minute)
	f.sessions["other"] = loginAs(t, f.ts.URL, otherLogin, otherPass)
	f.sessions["admin"] = loginAs(t, f.ts.URL, adminLogin, adminPassword)
	codes := map[string]string{"unknown": "BCDF-GHJK", "expired": expired.UserCode, "decided": decided.UserCode}
	var bodies []string
	// Act
	for _, code := range codes {
		for _, request := range []struct {
			path string
			body map[string]any
		}{
			{"/v1/auth/device/lookup", map[string]any{"userCode": code}},
			{"/v1/auth/device/approve", map[string]any{"userCode": code}},
			{"/v1/auth/device/approve", map[string]any{"userCode": code, "deny": true}},
		} {
			payload := f.do(t, http.MethodPost, request.path, request.body, f.sessions["other"].AccessToken, http.StatusNotFound)
			bodies = append(bodies, string(payload))
		}
	}
	// Assert
	for _, body := range bodies {
		if body != bodies[0] {
			t.Fatalf("answers differ: %q vs %q", body, bodies[0])
		}
	}
	events := listAuditForTest(t, f.ts.URL, f.sessions["admin"].AccessToken, "?action="+AuditDeviceUnknownCode)
	reasons := map[string]int{}
	for _, event := range events {
		reasons[event.Detail["reason"].(string)]++
	}
	if len(events) != 9 || reasons["unknown"] != 3 || reasons["expired"] != 3 || reasons["decided"] != 3 {
		t.Fatalf("audit reasons = %v (%d events)", reasons, len(events))
	}
}

// TestDeviceDenyIsRateLimitedPerAccount is item 9's rate limit.
func TestDeviceDenyIsRateLimitedPerAccount(t *testing.T) {
	// Four fixture logins come from one address; the member account has
	// one login, so five more attempts fit in a budget of six.
	f := newMachineFixtureWith(t, func(cfg *Config) { cfg.LoginRateLimit = 6 })
	for range 5 {
		f.do(t, http.MethodPost, "/v1/auth/device/approve", map[string]any{"userCode": "BCDF-GHJK", "deny": true}, f.sessions["member"].AccessToken, http.StatusNotFound)
	}
	f.do(t, http.MethodPost, "/v1/auth/device/approve", map[string]any{"userCode": "BCDF-GHJK", "deny": true}, f.sessions["member"].AccessToken, http.StatusTooManyRequests)
	f.do(t, http.MethodPost, "/v1/auth/device/lookup", map[string]any{"userCode": "BCDF-GHJK"}, f.sessions["member"].AccessToken, http.StatusTooManyRequests)
	// Another account keeps its own budget.
	f.do(t, http.MethodPost, "/v1/auth/device/approve", map[string]any{"userCode": "BCDF-GHJK", "deny": true}, f.sessions["other"].AccessToken, http.StatusNotFound)
}

// TestDevicePendingFlowsAreCappedPerAddress is item 7.
func TestDevicePendingFlowsAreCappedPerAddress(t *testing.T) {
	f := newMachineFixtureWith(t, func(cfg *Config) {
		cfg.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")}
	})
	start := func(address string, index int) int {
		status, _ := headerRequest(t, http.MethodPost, f.ts.URL+"/v1/auth/device", map[string]any{
			"machine": map[string]any{"id": machineA, "name": fmt.Sprintf("box-%d", index), "os": "linux", "arch": "amd64"},
		}, "", map[string]string{"X-Forwarded-For": address})
		return status
	}
	for i := range maxDeviceFlowsPerAddress {
		if status := start("203.0.113.5", i); status != http.StatusOK {
			t.Fatalf("start %d = %d", i, status)
		}
	}
	if status := start("203.0.113.5", 9); status != http.StatusTooManyRequests {
		t.Fatalf("over the cap = %d", status)
	}
	if status := start("203.0.113.6", 10); status != http.StatusOK {
		t.Fatalf("another address = %d", status)
	}
	for i := range maxDeviceFlowsPerAddress {
		if status := start(fmt.Sprintf("2001:db8::%x", i+1), 11+i); status != http.StatusOK {
			t.Fatalf("ipv6 start %d = %d", i, status)
		}
	}
	if status := start("2001:db8::ff", 17); status != http.StatusTooManyRequests {
		t.Fatalf("same /64 over the cap = %d", status)
	}
	if status := start("2001:db8:0:1::1", 18); status != http.StatusOK {
		t.Fatalf("another /64 = %d", status)
	}
	// Flows expire and free the address.
	f.clock.Advance(deviceFlowTTL + time.Second)
	if status := start("203.0.113.5", 19); status != http.StatusOK {
		t.Fatalf("after expiry = %d", status)
	}
}

func TestDeviceAddressKey(t *testing.T) {
	cases := map[string]string{
		"203.0.113.5":        "203.0.113.5",
		"::ffff:203.0.113.5": "203.0.113.5",
		"2001:db8::1":        "2001:db8::/64",
		"2001:db8::ffff:1":   "2001:db8::/64",
		"2001:db8:0:1::1":    "2001:db8:0:1::/64",
		"not-an-address":     "not-an-address",
	}
	for in, want := range cases {
		if got := deviceAddressKey(in); got != want {
			t.Errorf("deviceAddressKey(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestDeviceRedeemRechecksTheApprover is item 5.
func TestDeviceRedeemRechecksTheApprover(t *testing.T) {
	cases := []struct {
		name     string
		approver string
		after    func(t *testing.T, f *machineFixture)
		reason   string
	}{
		{"logout", "member", func(t *testing.T, f *machineFixture) {
			f.do(t, http.MethodPost, "/v1/auth/logout", nil, f.sessions["member"].AccessToken, http.StatusNoContent)
		}, "session_revoked"},
		{"revoke-all", "member", func(t *testing.T, f *machineFixture) {
			f.do(t, http.MethodPost, "/v1/auth/sessions/revoke-all", nil, f.sessions["member"].AccessToken, http.StatusNoContent)
		}, "session_revoked"},
		{"password change", "member", func(t *testing.T, f *machineFixture) {
			f.do(t, http.MethodPost, "/v1/auth/password", map[string]any{"current_password": memberPassword, "new_password": "member-password-2"}, f.sessions["member"].AccessToken, http.StatusNoContent)
		}, "account_changed"},
		{"account removed", "member", func(t *testing.T, f *machineFixture) {
			if _, err := f.store.DeleteUser(context.Background(), f.users["member"].ID, 0); err != nil {
				t.Fatal(err)
			}
		}, "account_removed"},
		{"role lowered", "admin", func(t *testing.T, f *machineFixture) {
			f.do(t, http.MethodPatch, "/v1/users/"+f.users["admin"].ID, map[string]any{"role": "member"}, f.sessions["super"].AccessToken, http.StatusOK)
		}, "account_changed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newMachineFixture(t)
			started := f.startDevice(t, machineA)
			f.approve(t, tc.approver, started.UserCode, http.StatusOK)
			tc.after(t, f)
			f.clock.Advance(6 * time.Second)
			// Act
			status, body := f.pollDevice(t, started.DeviceCode)
			// Assert
			requireDeviceError(t, status, body, deviceErrDenied)
			if _, err := f.store.GetMachine(context.Background(), machineA); err == nil {
				t.Fatal("a refused redeem enrolled the machine")
			}
			f.clock.Advance(6 * time.Second)
			status, body = f.pollDevice(t, started.DeviceCode)
			requireDeviceError(t, status, body, deviceErrBadGrant)
			events := listAuditForTest(t, f.ts.URL, f.sessions["super"].AccessToken, "?action="+AuditDeviceRedeemRefused)
			if len(events) != 1 || events[0].Detail["reason"] != tc.reason {
				t.Fatalf("audit = %+v", events)
			}
		})
	}
}

// TestDeviceAdminScopeIsCheckedAgainstTheApprover: a member approving a
// request for the admin scope gets no token.
func TestDeviceAdminScopeIsCheckedAgainstTheApprover(t *testing.T) {
	f := newMachineFixture(t)
	payload := f.do(t, http.MethodPost, "/v1/auth/device", map[string]any{
		"machine": map[string]any{"id": machineA, "name": "devbox", "os": "linux", "arch": "amd64"},
		"scopes":  []string{"superadmin"},
	}, "", http.StatusBadRequest)
	requireCode(t, payload, "invalid_argument")
	payload = f.do(t, http.MethodPost, "/v1/auth/device", map[string]any{
		"machine": map[string]any{"id": machineA, "name": "devbox", "os": "linux", "arch": "amd64"},
		"scopes":  []string{"admin"},
	}, "", http.StatusOK)
	var started deviceStartResponse
	_ = json.Unmarshal(payload, &started)
	f.approve(t, "member", started.UserCode, http.StatusOK)
	f.clock.Advance(6 * time.Second)
	status, body := f.pollDevice(t, started.DeviceCode)
	if status != http.StatusBadRequest || !strings.Contains(string(body), "admin scope") {
		t.Fatalf("redeem = %d %s", status, body)
	}
	if _, err := f.store.GetMachine(context.Background(), machineA); err == nil {
		t.Fatal("the machine was enrolled without the requested scope")
	}
}

// TestDeviceVerificationURI is item 10 on the server side.
func TestDeviceVerificationURI(t *testing.T) {
	spoofed := map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-Host": "evil.example"}
	start := func(t *testing.T, f *machineFixture) deviceStartResponse {
		t.Helper()
		status, payload := headerRequest(t, http.MethodPost, f.ts.URL+"/v1/auth/device", map[string]any{
			"machine": map[string]any{"id": machineA, "name": "devbox", "os": "linux", "arch": "amd64"},
		}, "", spoofed)
		if status != http.StatusOK {
			t.Fatalf("start = %d %s", status, payload)
		}
		var started deviceStartResponse
		_ = json.Unmarshal(payload, &started)
		return started
	}
	t.Run("configured public url wins", func(t *testing.T) {
		f := newMachineFixtureWith(t, func(cfg *Config) { cfg.PublicURL = "https://brain.example.test/" })
		if got := start(t, f).VerificationURI; got != "https://brain.example.test/device" {
			t.Fatalf("uri = %s", got)
		}
	})
	t.Run("forwarded headers from an untrusted peer are ignored", func(t *testing.T) {
		f := newMachineFixture(t)
		if got := start(t, f).VerificationURI; got != f.ts.URL+"/device" {
			t.Fatalf("uri = %s, want %s/device", got, f.ts.URL)
		}
	})
	t.Run("forwarded headers from a trusted proxy are used", func(t *testing.T) {
		f := newMachineFixtureWith(t, func(cfg *Config) {
			cfg.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")}
		})
		if got := start(t, f).VerificationURI; got != "https://evil.example/device" {
			t.Fatalf("uri = %s", got)
		}
	})
}

// TestUpdateRefusesNullVisibility is WP2 leftover B.
func TestUpdateRefusesNullVisibility(t *testing.T) {
	ts, _, _ := newTestServer(t, nil)
	admin := loginAs(t, ts.URL, adminLogin, adminPassword)
	resp, payload := jsonRequest(t, http.MethodPost, ts.URL+"/v1/projects", map[string]any{"id": "nullvis", "name": "nullvis", "kind": "app"}, admin.AccessToken)
	requireStatus(t, resp, payload, http.StatusCreated)
	resp, payload = jsonRequest(t, http.MethodPost, ts.URL+"/v1/projects/nullvis/notes", map[string]any{"body": "b", "visibility": nil}, admin.AccessToken)
	requireStatus(t, resp, payload, http.StatusCreated)
	var note NoteRecord
	if err := json.Unmarshal(payload, &note); err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{nil, "private", "nonsense"} {
		resp, payload = jsonRequest(t, http.MethodPatch, ts.URL+"/v1/notes/"+note.ID, map[string]any{"body": "c", "visibility": value}, admin.AccessToken)
		requireStatus(t, resp, payload, http.StatusBadRequest)
		if !strings.Contains(string(payload), "cannot be changed by an update") {
			t.Fatalf("visibility %v: %s", value, payload)
		}
	}
	resp, payload = jsonRequest(t, http.MethodPatch, ts.URL+"/v1/notes/"+note.ID, map[string]any{"body": "c"}, admin.AccessToken)
	requireStatus(t, resp, payload, http.StatusOK)
}

// TestDeviceRedeemRevokeAllWithPastClock checks PRE-1: store.now uses the
// fixture clock so revoke-all recheck passes even with a 2020-01-01 clock.
func TestDeviceRedeemRevokeAllWithPastClock(t *testing.T) {
	f := newMachineFixtureAt(t, time.Date(2020, 1, 1, 10, 0, 0, 0, time.UTC), nil)
	started := f.startDevice(t, machineA)
	f.approve(t, "member", started.UserCode, http.StatusOK)
	f.do(t, http.MethodPost, "/v1/auth/sessions/revoke-all", nil, f.sessions["member"].AccessToken, http.StatusNoContent)
	f.clock.Advance(6 * time.Second)
	status, body := f.pollDevice(t, started.DeviceCode)
	requireDeviceError(t, status, body, deviceErrDenied)
	if _, err := f.store.GetMachine(context.Background(), machineA); err == nil {
		t.Fatal("a refused redeem enrolled the machine")
	}
	events := listAuditForTest(t, f.ts.URL, f.sessions["super"].AccessToken, "?action="+AuditDeviceRedeemRefused)
	if len(events) != 1 || events[0].Detail["reason"] != "session_revoked" {
		t.Fatalf("audit = %+v", events)
	}
}
