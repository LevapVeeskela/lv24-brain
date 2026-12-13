package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Server settings, the client policy and the capture hook (S4 §7). Synthetic
// users and values only.

// faultStore is the memory store with switchable failures of the settings
// and access-audit tables.
type faultStore struct {
	*MemoryStore
	failAudit    atomic.Bool
	failSettings atomic.Bool
	// failSecurity fails RecordSecurityEvent (the general audit sink).
	failSecurity atomic.Bool
	// beforePromote, when set, runs before PromoteProposal: between the
	// promotion route's precheck and its transaction.
	beforePromote atomic.Pointer[func(ctx context.Context, ownerID, id string)]
}

func (s *faultStore) RecordAccessAudit(ctx context.Context, entries []AccessAuditEntry) error {
	if s.failAudit.Load() {
		return errors.New("access audit sink down")
	}
	return s.MemoryStore.RecordAccessAudit(ctx, entries)
}

func (s *faultStore) RecordSecurityEvent(ctx context.Context, event SecurityEvent) error {
	if s.failSecurity.Load() {
		return errors.New("audit sink down")
	}
	return s.MemoryStore.RecordSecurityEvent(ctx, event)
}

func (s *faultStore) ListSettings(ctx context.Context) ([]StoredSetting, error) {
	if s.failSettings.Load() {
		return nil, errors.New("settings table down")
	}
	return s.MemoryStore.ListSettings(ctx)
}

// wp6Fixture is the ACL fixture (admin login session; alice, bob and carol
// members, vera viewer; projects open and secret) plus sam, a superadmin,
// over a faultStore.
type wp6Fixture struct {
	aclFixture
	faults *faultStore
	super  string
	// api runs dataset jobs in tests (handlers_datasets_test.go).
	api *API
}

func newWP6Fixture(t *testing.T, mutate func(*Config)) wp6Fixture {
	t.Helper()
	cfg := testConfig()
	if mutate != nil {
		mutate(&cfg)
	}
	store := &faultStore{MemoryStore: NewMemoryStore()}
	hash, err := auth.HashPassword(adminPassword, fastArgon)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateUser(context.Background(), domain.User{Login: adminLogin, Role: domain.RoleAdmin, AuthSource: "local"}, hash); err != nil {
		t.Fatal(err)
	}
	api, err := New(cfg, store)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(func() {
		ts.Close()
		api.Close()
	})
	f := wp6Fixture{
		aclFixture: aclFixture{
			url: ts.URL, store: store.MemoryStore,
			admin:  loginAs(t, ts.URL, adminLogin, adminPassword).AccessToken,
			tokens: map[string]string{}, users: map[string]UserRecord{},
		},
		faults: store,
		api:    api,
	}
	for login, role := range map[string]domain.Role{
		"alice": domain.RoleMember, "bob": domain.RoleMember, "carol": domain.RoleMember,
		"vera": domain.RoleViewer, "sam": domain.RoleSuperadmin,
	} {
		record, _, err := store.CreateUser(context.Background(), domain.User{Login: login, Role: role, AuthSource: "local"}, "")
		if err != nil {
			t.Fatalf("create %s: %v", login, err)
		}
		f.users[login] = record
		f.tokens[login] = createAPIToken(t, store.MemoryStore, record.ID, role)
	}
	f.super = f.tokens["sam"]
	for _, id := range []string{"open", "secret"} {
		f.do(t, http.MethodPost, "/v1/projects", map[string]any{"id": id, "name": id}, f.admin, http.StatusCreated)
	}
	for login, role := range map[string]string{"alice": "maintainer", "bob": "member", "vera": "member"} {
		f.do(t, http.MethodPut, "/v1/projects/secret/members/"+login, map[string]any{"role": role}, f.admin, http.StatusCreated)
	}
	return f
}

// putSetting sets key to value (nil clears) as token.
func (f wp6Fixture) putSetting(t *testing.T, token, key string, value any, want int) []byte {
	t.Helper()
	return f.do(t, http.MethodPut, "/v1/settings/"+key, map[string]any{"value": value}, token, want)
}

func decodeSettingItem(t *testing.T, payload []byte) settingItem {
	t.Helper()
	var item settingItem
	if err := json.Unmarshal(payload, &item); err != nil {
		t.Fatalf("decode setting: %v; %s", err, payload)
	}
	return item
}

func requireErrorCode(t *testing.T, payload []byte, code string) {
	t.Helper()
	if !strings.Contains(string(payload), `"code":"`+code+`"`) {
		t.Fatalf("body %s, want code %s", payload, code)
	}
}

func TestSettingsRoleMatrix(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	cases := []struct {
		name            string
		token           string
		readWant, wrote int
	}{
		{"viewer", f.tokens["vera"], http.StatusForbidden, http.StatusForbidden},
		{"member", f.tokens["bob"], http.StatusForbidden, http.StatusForbidden},
		{"admin", f.admin, http.StatusOK, http.StatusForbidden},
		{"superadmin", f.super, http.StatusOK, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act + Assert
			f.do(t, http.MethodGet, "/v1/settings", nil, tc.token, tc.readWant)
			f.do(t, http.MethodGet, "/v1/settings/capture.level", nil, tc.token, tc.readWant)
			f.putSetting(t, tc.token, domain.SettingCaptureLevel, "prompts", tc.wrote)
		})
	}
}

func TestSettingsListShowsEveryKeyWithDefaults(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, func(cfg *Config) {
		cfg.SettingDefaults = map[string]any{domain.SettingRetentionAuditDays: 30}
	})
	f.putSetting(t, f.super, domain.SettingVisibilityKnowledge, "private", http.StatusOK)
	// Act
	payload := f.do(t, http.MethodGet, "/v1/settings", nil, f.admin, http.StatusOK)
	// Assert
	var body struct {
		Items []settingItem `json:"items"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Items) != len(domain.SettingDefs()) {
		t.Fatalf("items = %d, want %d", len(body.Items), len(domain.SettingDefs()))
	}
	byKey := map[string]settingItem{}
	for _, item := range body.Items {
		byKey[item.Key] = item
	}
	knowledge := byKey[domain.SettingVisibilityKnowledge]
	if !knowledge.Set || knowledge.Value != "private" || knowledge.Default != "project" || knowledge.UpdatedBy != f.users["sam"].ID {
		t.Fatalf("visibility.knowledge = %+v", knowledge)
	}
	audit := byKey[domain.SettingRetentionAuditDays]
	if audit.Set || audit.Value != float64(30) || audit.Default != float64(30) {
		t.Fatalf("retention.audit_days = %+v, want the configured default 30", audit)
	}
}

func TestSettingsValidation(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	// Act + Assert
	f.do(t, http.MethodGet, "/v1/settings/no.such.key", nil, f.admin, http.StatusNotFound)
	f.putSetting(t, f.super, "no.such.key", true, http.StatusBadRequest)
	f.putSetting(t, f.super, domain.SettingCaptureLevel, 5, http.StatusBadRequest)
	f.putSetting(t, f.super, domain.SettingCaptureLevel, "everything", http.StatusBadRequest)
	f.putSetting(t, f.super, domain.SettingCaptureEnforce, "yes", http.StatusBadRequest)
	f.putSetting(t, f.super, domain.SettingRetentionAuditDays, 0, http.StatusBadRequest)
	f.putSetting(t, f.super, domain.SettingRetentionAuditDays, 1.5, http.StatusBadRequest)
	f.putSetting(t, f.super, domain.SettingVisibilitySessions, "org", http.StatusBadRequest)
	f.do(t, http.MethodPut, "/v1/settings/"+domain.SettingCaptureLevel, map[string]any{}, f.super, http.StatusBadRequest)
	f.do(t, http.MethodPut, "/v1/settings/"+domain.SettingCaptureLevel, map[string]any{"value": "full", "extra": 1}, f.super, http.StatusBadRequest)

	set := decodeSettingItem(t, f.putSetting(t, f.super, domain.SettingRetentionAuditDays, 365, http.StatusOK))
	if !set.Set || set.Value != float64(365) {
		t.Fatalf("set = %+v", set)
	}
	cleared := decodeSettingItem(t, f.putSetting(t, f.super, domain.SettingRetentionAuditDays, nil, http.StatusOK))
	if cleared.Set || cleared.Value != float64(180) {
		t.Fatalf("cleared = %+v, want the default 180", cleared)
	}
}

func TestSettingsChangeIsAuditedAndSuperadminOnly(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	// Act: an admin cannot turn the audit of reads off; a superadmin can.
	f.putSetting(t, f.admin, domain.SettingAuditAdminReads, false, http.StatusForbidden)
	before := settingAudits(t, f, domain.SettingAuditAdminReads)
	f.putSetting(t, f.super, domain.SettingAuditAdminReads, false, http.StatusOK)
	f.putSetting(t, f.super, domain.SettingAuditAdminReads, nil, http.StatusOK)
	// Assert
	if len(before) != 0 {
		t.Fatalf("refused change was audited: %+v", before)
	}
	events := settingAudits(t, f, domain.SettingAuditAdminReads)
	if len(events) != 2 {
		t.Fatalf("audit events = %+v, want 2", events)
	}
	// Newest first: the clear, then the change to false.
	clear, change := events[0], events[1]
	if change.Actor != "sam" || change.Detail["from"] != nil || change.Detail["to"] != false || change.Detail["cleared"] != false {
		t.Fatalf("change = %+v", change)
	}
	if clear.Detail["from"] != false || clear.Detail["to"] != nil || clear.Detail["cleared"] != true {
		t.Fatalf("clear = %+v", clear)
	}
}

func settingAudits(t *testing.T, f wp6Fixture, key string) []AuditEvent {
	t.Helper()
	var out []AuditEvent
	for _, event := range listAuditForTest(t, f.url, f.admin, "?action="+AuditSettingChanged+"&limit=100") {
		if event.EntityKind == "setting" && event.EntityID == key {
			out = append(out, event)
		}
	}
	return out
}

func TestSettingsVisibilityDefaults(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	f.putSetting(t, f.super, domain.SettingVisibilityKnowledge, "private", http.StatusOK)
	// Act
	payload := f.do(t, http.MethodPost, "/v1/projects/secret/notes", map[string]any{"title": "t", "body": "b"}, f.tokens["bob"], http.StatusCreated)
	// Assert
	if got := createdVisibility(t, payload); got != "private" {
		t.Fatalf("visibility = %q, want the setting private", got)
	}
}

func TestPolicyForEveryCaller(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	f.do(t, http.MethodPut, "/v1/settings/"+domain.SettingReflectionMode, map[string]any{"value": "both"}, f.sessions["super"].AccessToken, http.StatusOK)
	callers := map[string]string{
		"admin": f.sessions["admin"].AccessToken, "member": f.sessions["member"].AccessToken,
		"superadmin": f.sessions["super"].AccessToken, "machine token": f.tokens["member-a"],
	}
	for name, token := range callers {
		t.Run(name, func(t *testing.T) {
			// Act
			payload := f.do(t, http.MethodGet, "/v1/policy", nil, token, http.StatusOK)
			// Assert: the four client values, nothing else.
			var body map[string]map[string]any
			if err := json.Unmarshal(payload, &body); err != nil {
				t.Fatal(err)
			}
			if len(body) != 2 || len(body["capture"]) != 3 || len(body["reflection"]) != 1 {
				t.Fatalf("policy = %s", payload)
			}
			if body["capture"]["level"] != "metadata" || body["capture"]["enforce"] != true ||
				body["capture"]["transcriptUpload"] != false || body["reflection"]["mode"] != "both" {
				t.Fatalf("policy = %s", payload)
			}
		})
	}
	f.do(t, http.MethodGet, "/v1/policy", nil, "", http.StatusUnauthorized)
}

func TestPolicyViewerAndUnavailableSettings(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	// Act + Assert: an unreadable settings table is 503 (nothing is cached
	// yet); once readable, a viewer gets the policy.
	f.faults.failSettings.Store(true)
	payload := f.do(t, http.MethodGet, "/v1/policy", nil, f.tokens["vera"], http.StatusServiceUnavailable)
	requireErrorCode(t, payload, settingsUnavailableCode)
	f.faults.failSettings.Store(false)
	f.do(t, http.MethodGet, "/v1/policy", nil, f.tokens["vera"], http.StatusOK)
}

func TestCapturePolicyFromSettingsEndToEnd(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	f := newSessionFixture(t, func(cfg *Config) { cfg.TranscriptDir = dir })
	super := f.sessions["super"].AccessToken
	set := func(key string, value any) {
		f.do(t, http.MethodPut, "/v1/settings/"+key, map[string]any{"value": value}, super, http.StatusOK)
	}
	session := sessionRecord(t, sessionNativeOne, machineA)
	session.Capture = domain.CaptureFull
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	prompt := func(seq int64) []byte {
		return eventBatch(t, ports.WorkSessionEvent{Seq: seq, SessionEvent: domain.SessionEvent{
			At: sessionStart, Kind: domain.SessionEventPrompt, Text: "a prompt", Chars: 8,
		}})
	}
	transcript := func() (int, []byte) {
		status, payload, _ := f.raw(t, http.MethodPost, "/v1/sessions/"+session.ID+"/transcript", f.tokens["member-a"],
			map[string]string{"Content-Type": "application/gzip"}, gzipBytes(t, []byte(`{"role":"user","text":"one"}`+"\n")))
		return status, payload
	}

	// Act + Assert: the default (metadata, enforced) refuses prompts and transcripts.
	status, payload, _ := f.postEvents(t, f.tokens["member-a"], session.ID, "k-1", prompt(1))
	requireSessionCode(t, status, payload, http.StatusBadRequest, captureLevelExceededCode)
	status, payload = transcript()
	requireSessionCode(t, status, payload, http.StatusForbidden, transcriptDisabledCode)

	set(domain.SettingCaptureLevel, "prompts")
	if status, payload, _ := f.postEvents(t, f.tokens["member-a"], session.ID, "k-2", prompt(2)); status != http.StatusOK {
		t.Fatalf("prompt at level prompts = %d %s", status, payload)
	}
	set(domain.SettingCaptureLevel, "metadata")
	set(domain.SettingCaptureEnforce, false)
	if status, payload, _ := f.postEvents(t, f.tokens["member-a"], session.ID, "k-3", prompt(3)); status != http.StatusOK {
		t.Fatalf("prompt with enforce off = %d %s", status, payload)
	}
	// A transcript needs transcript_upload and level full.
	set(domain.SettingCaptureTranscript, true)
	status, payload = transcript()
	requireSessionCode(t, status, payload, http.StatusForbidden, transcriptDisabledCode)
	set(domain.SettingCaptureLevel, "full")
	if status, payload := transcript(); status != http.StatusCreated {
		t.Fatalf("transcript at level full = %d %s", status, payload)
	}
}

func TestSettingDefaultsAreValidated(t *testing.T) {
	cfg := testConfig()
	cfg.SettingDefaults = map[string]any{domain.SettingRetentionAuditDays: 0}
	if _, err := New(cfg, NewMemoryStore()); err == nil {
		t.Fatal("New accepted an invalid setting default")
	}
	cfg.SettingDefaults = map[string]any{"no.such.key": 1}
	if _, err := New(cfg, NewMemoryStore()); err == nil {
		t.Fatal("New accepted an unknown setting default")
	}
}
