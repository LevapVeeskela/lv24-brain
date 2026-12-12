package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Machines and machine-bound tokens (S4 §6.1). Synthetic ids and logins
// only.

const (
	machineA     = "01jd0000000000000000000001"
	machineB     = "01jd0000000000000000000002"
	otherLogin   = "other@example.test"
	otherPass    = "other-password-1"
	superLogin   = "super@example.test"
	superPass    = "super-password-1"
	machineAgent = "0.33.0-test"
)

// lockedBuffer collects log output from concurrent handlers.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// touchCountingStore counts TouchMachine calls that reach the store.
type touchCountingStore struct {
	*MemoryStore
	touches atomic.Int64
	// failSettings makes ListSettings fail (a settings outage).
	failSettings atomic.Bool
	// failUsers makes GetUser fail (a user-table outage).
	failUsers atomic.Bool
	// countMine counts CountMine calls.
	countMine atomic.Int64
}

func (s *touchCountingStore) CountMine(ctx context.Context, filter MyStatsFilter) (MyStats, error) {
	s.countMine.Add(1)
	return s.MemoryStore.CountMine(ctx, filter)
}

func (s *touchCountingStore) GetUser(ctx context.Context, id string) (UserRecord, error) {
	if s.failUsers.Load() {
		return UserRecord{}, errors.New("users unavailable")
	}
	return s.MemoryStore.GetUser(ctx, id)
}

func (s *touchCountingStore) ListSettings(ctx context.Context) ([]StoredSetting, error) {
	if s.failSettings.Load() {
		return nil, errors.New("settings unavailable")
	}
	return s.MemoryStore.ListSettings(ctx)
}

func (s *touchCountingStore) TouchMachine(ctx context.Context, id, version string, now time.Time) error {
	s.touches.Add(1)
	return s.MemoryStore.TouchMachine(ctx, id, version, now)
}

type machineFixture struct {
	ts    *httptest.Server
	store *touchCountingStore
	clock *manualClock
	logs  *lockedBuffer
	// sessions: admin, member, other (member), super (superadmin).
	sessions map[string]sessionResponse
	users    map[string]UserRecord
}

func newMachineFixture(t *testing.T) *machineFixture {
	t.Helper()
	return newMachineFixtureWith(t, nil)
}

// newMachineFixtureWith applies mutate to the API config before start.
func newMachineFixtureWith(t *testing.T, mutate func(*Config)) *machineFixture {
	t.Helper()
	return newMachineFixtureAt(t, time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC), mutate)
}

func newMachineFixtureAt(t *testing.T, start time.Time, mutate func(*Config)) *machineFixture {
	t.Helper()
	clock := &manualClock{now: start}
	logs := &lockedBuffer{}
	store := &touchCountingStore{MemoryStore: NewMemoryStore()}
	store.now = clock.Now
	f := &machineFixture{store: store, clock: clock, logs: logs, sessions: map[string]sessionResponse{}, users: map[string]UserRecord{}}
	accounts := []struct {
		key, login, password string
		role                 domain.Role
	}{
		{"admin", adminLogin, adminPassword, domain.RoleAdmin},
		{"member", memberLogin, memberPassword, domain.RoleMember},
		{"other", otherLogin, otherPass, domain.RoleMember},
		{"super", superLogin, superPass, domain.RoleSuperadmin},
	}
	for _, account := range accounts {
		record, _, err := store.CreateUser(context.Background(), domain.User{Login: account.login, Role: account.role, AuthSource: "local"}, mustHash(t, account.password))
		if err != nil {
			t.Fatalf("create %s: %v", account.key, err)
		}
		f.users[account.key] = record
	}
	cfg := testConfig()
	cfg.Now = clock.Now
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cfg.Logger = logger
	cfg.RequestLogger = logger
	if mutate != nil {
		mutate(&cfg)
	}
	api, err := New(cfg, store)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	f.ts = httptest.NewServer(api.Handler())
	t.Cleanup(func() {
		f.ts.Close()
		api.Close()
	})
	for _, account := range accounts {
		f.sessions[account.key] = loginAs(t, f.ts.URL, account.login, account.password)
	}
	return f
}

func (f *machineFixture) do(t *testing.T, method, path string, body any, token string, want int) []byte {
	t.Helper()
	resp, payload := jsonRequest(t, method, f.ts.URL+path, body, token)
	requireStatus(t, resp, payload, want)
	return payload
}

func machineBody(id, name string) map[string]any {
	return map[string]any{"id": id, "name": name, "os": "linux", "arch": "amd64", "engineVersion": machineAgent}
}

// enroll enrolls a machine with the login session of key and returns the
// response.
func (f *machineFixture) enroll(t *testing.T, key, id string) enrollMachineResponse {
	t.Helper()
	payload := f.do(t, http.MethodPost, "/v1/machines", machineBody(id, "devbox-"+key), f.sessions[key].AccessToken, http.StatusCreated)
	var response enrollMachineResponse
	if err := json.Unmarshal(payload, &response); err != nil {
		t.Fatalf("decode enrolment: %v", err)
	}
	if response.Token == "" || response.APIToken.MachineID != id || response.Machine.UserID != f.users[key].ID {
		t.Fatalf("enrolment = %s", payload)
	}
	return response
}

func decodeMachines(t *testing.T, payload []byte) []domain.EnrolledMachine {
	t.Helper()
	var body struct {
		Items []domain.EnrolledMachine `json:"items"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("decode machines: %v; %s", err, payload)
	}
	return body.Items
}

func TestMachineEnrolmentIssuesBoundToken(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	// Act
	enrolled := f.enroll(t, "member", machineA)
	// Assert
	me := f.do(t, http.MethodGet, "/v1/auth/me", nil, enrolled.Token, http.StatusOK)
	if !strings.Contains(string(me), `"machineId":"`+machineA+`"`) || !strings.Contains(string(me), `"tokenId":"`+enrolled.APIToken.ID+`"`) {
		t.Fatalf("me = %s", me)
	}
	machines := decodeMachines(t, f.do(t, http.MethodGet, "/v1/machines", nil, enrolled.Token, http.StatusOK))
	if len(machines) != 1 || machines[0].ID != machineA || machines[0].Status != domain.MachineActive ||
		machines[0].EngineVersion != machineAgent || machines[0].LastSeen.IsZero() {
		t.Fatalf("machines = %+v", machines)
	}
	if enrolled.Machine.Name != "devbox-member" || enrolled.APIToken.Role != domain.RoleMember {
		t.Fatalf("enrolment = %+v", enrolled)
	}
}

func TestMachineEnrolmentNeedsLoginSession(t *testing.T) {
	f := newMachineFixture(t)
	enrolled := f.enroll(t, "member", machineA)
	// Act + Assert: an API token (here the machine token) cannot mint more.
	f.do(t, http.MethodPost, "/v1/machines", machineBody(machineB, "x"), enrolled.Token, http.StatusForbidden)
	// Invalid identity is a validation error.
	f.do(t, http.MethodPost, "/v1/machines", machineBody("NOT-A-ULID", "x"), f.sessions["member"].AccessToken, http.StatusBadRequest)
}

func TestMachineOwnedByAnotherUserIsRefused(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	f.enroll(t, "member", machineA)
	// Act
	payload := f.do(t, http.MethodPost, "/v1/machines", machineBody(machineA, "stolen"), f.sessions["other"].AccessToken, http.StatusConflict)
	// Assert
	if !strings.Contains(string(payload), `"machine_owned"`) {
		t.Fatalf("payload = %s", payload)
	}
	machine, err := f.store.GetMachine(context.Background(), machineA)
	if err != nil || machine.UserID != f.users["member"].ID || machine.Name != "devbox-member" {
		t.Fatalf("machine changed hands: %+v, %v", machine, err)
	}
	tokens, _ := f.store.ListAPITokens(context.Background(), f.users["other"].ID)
	if len(tokens) != 0 {
		t.Fatalf("refused enrolment stored a token: %+v", tokens)
	}
	events := listAuditForTest(t, f.ts.URL, f.sessions["admin"].AccessToken, "?action="+AuditMachineOwnedRefused)
	if len(events) != 1 || events[0].EntityID != machineA {
		t.Fatalf("audit = %+v", events)
	}
}

func TestRevokedMachineTokenAnswers401(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	enrolled := f.enroll(t, "member", machineA)
	second := f.enroll(t, "member", machineA)
	// Re-enrolment keeps one live credential per machine.
	f.do(t, http.MethodGet, "/v1/projects", nil, enrolled.Token, http.StatusUnauthorized)
	f.do(t, http.MethodGet, "/v1/projects", nil, second.Token, http.StatusOK)
	// Act
	payload := f.do(t, http.MethodPost, "/v1/machines/"+machineA+"/revoke", nil, f.sessions["member"].AccessToken, http.StatusOK)
	// Assert
	var machine domain.EnrolledMachine
	if err := json.Unmarshal(payload, &machine); err != nil || machine.Status != domain.MachineRevoked {
		t.Fatalf("revoke = %s", payload)
	}
	f.do(t, http.MethodGet, "/v1/projects", nil, enrolled.Token, http.StatusUnauthorized)
	f.do(t, http.MethodGet, "/v1/projects", nil, second.Token, http.StatusUnauthorized)
	events := listAuditForTest(t, f.ts.URL, f.sessions["admin"].AccessToken, "?action="+AuditMachineRevoked)
	if len(events) != 1 || events[0].Detail["tokens_revoked"] != float64(1) {
		t.Fatalf("audit = %+v", events)
	}
	// Re-enrolment by the owner reactivates the machine with a new token.
	again := f.enroll(t, "member", machineA)
	if !again.Reactivated || again.Machine.Status != domain.MachineActive {
		t.Fatalf("re-enrolment = %+v", again)
	}
	f.do(t, http.MethodGet, "/v1/projects", nil, again.Token, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/projects", nil, enrolled.Token, http.StatusUnauthorized)
}

func TestMachineLastSeenIsThrottled(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	enrolled := f.enroll(t, "member", machineA)
	request := func(version string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, f.ts.URL+"/v1/projects", nil)
		req.Header.Set("Authorization", "Bearer "+enrolled.Token)
		req.Header.Set(EngineVersionHeader, version)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	// Act: three requests within one minute.
	request("0.34.0")
	request("0.34.0")
	f.clock.Advance(30 * time.Second)
	request("0.34.0")
	// Assert: one store write, and the stored last_seen is the first one.
	if got := f.store.touches.Load(); got != 1 {
		t.Fatalf("touches within a minute = %d, want 1", got)
	}
	machine, _ := f.store.GetMachine(context.Background(), machineA)
	// The enrolment itself set last_seen at the same instant, so the store
	// bound skipped the first write too.
	if machine.EngineVersion != machineAgent {
		t.Fatalf("version = %q, want the enrolment version kept within the interval", machine.EngineVersion)
	}
	// Act: after the interval the next request writes once.
	f.clock.Advance(31 * time.Second)
	request("0.34.0")
	request("bad version")
	// Assert
	if got := f.store.touches.Load(); got != 2 {
		t.Fatalf("touches after the interval = %d, want 2", got)
	}
	machine, _ = f.store.GetMachine(context.Background(), machineA)
	if machine.EngineVersion != "0.34.0" || !machine.LastSeen.Equal(f.clock.Now()) {
		t.Fatalf("machine after touch = %+v", machine)
	}
}

func TestMachineOfAnotherUserLooksMissing(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	f.enroll(t, "member", machineA)
	other := f.sessions["other"].AccessToken
	// Act + Assert
	f.do(t, http.MethodPatch, "/v1/machines/"+machineA, map[string]any{"name": "mine"}, other, http.StatusNotFound)
	f.do(t, http.MethodPost, "/v1/machines/"+machineA+"/revoke", nil, other, http.StatusNotFound)
	f.do(t, http.MethodPost, "/v1/machines/01jd0000000000000000000009/revoke", nil, other, http.StatusNotFound)
	// A member's userId filter is ignored: always self.
	machines := decodeMachines(t, f.do(t, http.MethodGet, "/v1/machines?userId="+f.users["member"].ID, nil, other, http.StatusOK))
	if len(machines) != 0 {
		t.Fatalf("other member listed %+v", machines)
	}
}

func TestAdminListsAndFiltersMachines(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	f.enroll(t, "member", machineA)
	f.enroll(t, "other", machineB)
	admin := f.sessions["admin"].AccessToken
	// Act
	all := decodeMachines(t, f.do(t, http.MethodGet, "/v1/machines", nil, admin, http.StatusOK))
	filtered := decodeMachines(t, f.do(t, http.MethodGet, "/v1/machines?userId="+f.users["other"].ID, nil, admin, http.StatusOK))
	// Assert
	if len(all) != 2 {
		t.Fatalf("admin list = %+v", all)
	}
	if len(filtered) != 1 || filtered[0].ID != machineB {
		t.Fatalf("filtered = %+v", filtered)
	}
	// Admin revokes a member's machine; a superadmin's machine needs a superadmin.
	f.do(t, http.MethodPost, "/v1/machines/"+machineB+"/revoke", nil, admin, http.StatusOK)
	f.enroll(t, "super", "01jd0000000000000000000003")
	f.do(t, http.MethodPost, "/v1/machines/01jd0000000000000000000003/revoke", nil, admin, http.StatusForbidden)
	f.do(t, http.MethodPost, "/v1/machines/01jd0000000000000000000003/revoke", nil, f.sessions["super"].AccessToken, http.StatusOK)
}

func TestMachineRoutesRefuseNarrowTokenScopes(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	f.enroll(t, "member", machineA)
	f.enroll(t, "other", machineB)
	mint := func(key string, scopes ...string) string {
		t.Helper()
		payload := f.do(t, http.MethodPost, "/v1/tokens", map[string]any{"name": "scoped", "scopes": scopes}, f.sessions[key].AccessToken, http.StatusCreated)
		var created createTokenResponse
		if err := json.Unmarshal(payload, &created); err != nil {
			t.Fatal(err)
		}
		return created.Token
	}
	readOnly := mint("member", "read")
	adminWrite := mint("admin", "write")
	adminScoped := mint("admin", "admin")
	// Act + Assert
	f.do(t, http.MethodGet, "/v1/machines", nil, readOnly, http.StatusOK)
	payload := f.do(t, http.MethodPost, "/v1/machines/"+machineA+"/revoke", nil, readOnly, http.StatusForbidden)
	if !strings.Contains(string(payload), "insufficient_scope") {
		t.Fatalf("payload = %s", payload)
	}
	f.do(t, http.MethodPatch, "/v1/machines/"+machineA, map[string]any{"name": "x"}, readOnly, http.StatusForbidden)
	// An admin token without the admin scope cannot act on others' machines
	// and lists only its owner's.
	payload = f.do(t, http.MethodPost, "/v1/machines/"+machineB+"/revoke", nil, adminWrite, http.StatusForbidden)
	if !strings.Contains(string(payload), "insufficient_scope") {
		t.Fatalf("payload = %s", payload)
	}
	if got := decodeMachines(t, f.do(t, http.MethodGet, "/v1/machines", nil, adminWrite, http.StatusOK)); len(got) != 0 {
		t.Fatalf("write-scoped admin token listed %+v", got)
	}
	// With the admin scope it can.
	f.do(t, http.MethodPost, "/v1/machines/"+machineB+"/revoke", nil, adminScoped, http.StatusOK)
}

func TestMachineRenameUsesRevisions(t *testing.T) {
	// Arrange
	f := newMachineFixture(t)
	enrolled := f.enroll(t, "member", machineA)
	member := f.sessions["member"].AccessToken
	// Act
	payload := f.do(t, http.MethodPatch, "/v1/machines/"+machineA, map[string]any{"name": "laptop", "revision": enrolled.Machine.Revision}, member, http.StatusOK)
	// Assert
	var renamed domain.EnrolledMachine
	if err := json.Unmarshal(payload, &renamed); err != nil || renamed.Name != "laptop" || renamed.Revision != enrolled.Machine.Revision+1 {
		t.Fatalf("rename = %s", payload)
	}
	f.do(t, http.MethodPatch, "/v1/machines/"+machineA, map[string]any{"name": "again", "revision": enrolled.Machine.Revision}, member, http.StatusConflict)
	f.do(t, http.MethodPatch, "/v1/machines/"+machineA, map[string]any{"name": " "}, member, http.StatusBadRequest)
	f.do(t, http.MethodPost, "/v1/machines/"+machineA+"/revoke?revision=1", nil, member, http.StatusConflict)
	// Re-enrolment keeps the chosen name.
	again := f.enroll(t, "member", machineA)
	if again.Machine.Name != "laptop" {
		t.Fatalf("re-enrolment renamed the machine: %+v", again.Machine)
	}
}

// TestMachineRevokePinsOwnerRevision: an admin's revoke is pinned to the
// owner's account revision it was authorised on, so a promotion in between
// is a conflict instead of an admin revoking an admin's machine.
func TestMachineRevokePinsOwnerRevision(t *testing.T) {
	// Arrange
	store := NewMemoryStore()
	ctx := context.Background()
	owner, _, err := store.CreateUser(ctx, domain.User{Login: memberLogin, Role: domain.RoleMember, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	machine := domain.EnrolledMachine{ID: machineA, UserID: owner.ID, Name: "box", OS: "linux", Arch: "amd64"}
	if _, _, _, err := store.EnrollMachine(ctx, machine, APITokenRecord{UserID: owner.ID, Name: "machine box", Role: domain.RoleMember, TokenHash: "h1"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	promoted := owner.User
	promoted.Role = domain.RoleAdmin
	if _, _, err := store.UpdateUser(ctx, promoted, 0); err != nil {
		t.Fatal(err)
	}
	// Act
	_, _, err = store.RevokeMachine(ctx, machineA, 0, owner.Revision, "", time.Now())
	// Assert
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("revoke with stale owner revision = %v, want conflict", err)
	}
	current, _ := store.GetMachine(ctx, machineA)
	if current.Status != domain.MachineActive {
		t.Fatalf("machine = %+v", current)
	}
}

func TestDeletedUserLosesMachines(t *testing.T) {
	f := newMachineFixture(t)
	f.enroll(t, "member", machineA)
	if _, err := f.store.DeleteUser(context.Background(), f.users["member"].ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.GetMachine(context.Background(), machineA); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("machine after user delete: %v", err)
	}
}

func TestMachineTokenName(t *testing.T) {
	if got := machineTokenName("box"); got != "machine box" {
		t.Fatalf("name = %q", got)
	}
	long := machineTokenName(strings.Repeat("я", 200))
	if len(long) > maxMachineTokenNameLength || !strings.HasPrefix(long, "machine ") || !utf8Valid(long) {
		t.Fatalf("long name = %q (%d bytes)", long, len(long))
	}
}

func utf8Valid(s string) bool { return strings.ToValidUTF8(s, "?") == s }
