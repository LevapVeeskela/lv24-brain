package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The audit of reads (S4 §9) with the production hook over the memory store.
// Synthetic users and records only.

func decodeAccessAudit(t *testing.T, payload []byte) []AccessAuditEntry {
	t.Helper()
	var body struct {
		Items []AccessAuditEntry `json:"items"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("decode access audit: %v; %s", err, payload)
	}
	return body.Items
}

// allAccessAudit lists every row as an admin.
func (f wp6Fixture) allAccessAudit(t *testing.T, query string) []AccessAuditEntry {
	t.Helper()
	return decodeAccessAudit(t, f.do(t, http.MethodGet, "/v1/access-audit"+query, nil, f.admin, http.StatusOK))
}

func (f wp6Fixture) note(t *testing.T, owner, title, visibility string) string {
	t.Helper()
	return createdID(t, f.do(t, http.MethodPost, "/v1/projects/secret/notes",
		map[string]any{"title": title, "body": "b", "visibility": visibility}, f.tokens[owner], http.StatusCreated))
}

func TestAccessAuditAdminDetailReadIsOneRowTheOwnerSees(t *testing.T) {
	// Arrange: acceptance 2.
	f := newWP6Fixture(t, nil)
	id := f.note(t, "bob", "private one", "private")
	// Act
	f.do(t, http.MethodGet, "/v1/notes/"+id, nil, f.admin, http.StatusOK)
	// Assert
	rows := f.allAccessAudit(t, "")
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want 1", rows)
	}
	row := rows[0]
	adminID := adminUserID(t, f)
	if row.ActorID != adminID || row.SubjectUserID != f.users["bob"].ID || row.EntityKind != "note" ||
		row.EntityID != id || row.Action != "read" || row.Count != 1 || row.Route != "GET /v1/notes/{id}" {
		t.Fatalf("row = %+v", row)
	}
	mine := decodeAccessAudit(t, f.do(t, http.MethodGet, "/v1/access-audit/mine", nil, f.tokens["bob"], http.StatusOK))
	if len(mine) != 1 || mine[0].ID != row.ID {
		t.Fatalf("bob /mine = %+v", mine)
	}
	if other := decodeAccessAudit(t, f.do(t, http.MethodGet, "/v1/access-audit/mine", nil, f.tokens["alice"], http.StatusOK)); len(other) != 0 {
		t.Fatalf("alice /mine = %+v", other)
	}
	// Reading the audit is not itself audited.
	if again := f.allAccessAudit(t, ""); len(again) != 1 {
		t.Fatalf("rows after reading the audit = %+v", again)
	}
}

func adminUserID(t *testing.T, f wp6Fixture) string {
	t.Helper()
	user, err := f.store.GetUserByLogin(t.Context(), adminLogin)
	if err != nil {
		t.Fatal(err)
	}
	return user.ID
}

func TestAccessAuditListIsOneRowWithACount(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	for _, title := range []string{"one", "two", "three"} {
		f.note(t, "bob", title, "private")
	}
	f.note(t, "alice", "alice private", "private")
	f.note(t, "bob", "shared", "project")
	// Act
	f.do(t, http.MethodGet, "/v1/projects/secret/notes", nil, f.admin, http.StatusOK)
	// Assert: one row per subject user and kind.
	rows := f.allAccessAudit(t, "")
	counts := map[string]AccessAuditEntry{}
	for _, row := range rows {
		counts[row.SubjectUserID] = row
	}
	if len(rows) != 2 || counts[f.users["bob"].ID].Count != 3 || counts[f.users["alice"].ID].Count != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	if bob := counts[f.users["bob"].ID]; bob.EntityID != "" || bob.Action != "list" {
		t.Fatalf("bob row = %+v", bob)
	}
	if alice := counts[f.users["alice"].ID]; alice.EntityID == "" {
		t.Fatalf("a single-record row names the entity: %+v", alice)
	}
}

func TestAccessAuditSkipsOwnAndSharedReads(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	private := f.note(t, "bob", "mine", "private")
	shared := f.note(t, "bob", "shared", "project")
	// Act
	f.do(t, http.MethodGet, "/v1/notes/"+private, nil, f.tokens["bob"], http.StatusOK)
	f.do(t, http.MethodGet, "/v1/projects/secret/notes", nil, f.tokens["bob"], http.StatusOK)
	f.do(t, http.MethodGet, "/v1/notes/"+shared, nil, f.admin, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/notes/"+shared, nil, f.tokens["alice"], http.StatusOK)
	// Assert
	if rows := f.allAccessAudit(t, ""); len(rows) != 0 {
		t.Fatalf("rows = %+v, want none", rows)
	}
}

func TestAccessAuditFailsClosedOnInsertFailure(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	private := f.note(t, "bob", "private", "private")
	shared := f.note(t, "bob", "shared", "project")
	f.faults.failAudit.Store(true)
	// Act + Assert: the admin's reads of private data are refused.
	requireErrorCode(t, f.do(t, http.MethodGet, "/v1/notes/"+private, nil, f.admin, http.StatusServiceUnavailable), accessAuditUnavailableCode)
	requireErrorCode(t, f.do(t, http.MethodGet, "/v1/projects/secret/notes", nil, f.admin, http.StatusServiceUnavailable), accessAuditUnavailableCode)
	requireErrorCode(t, f.do(t, http.MethodGet, "/v1/search?q=private", nil, f.admin, http.StatusServiceUnavailable), accessAuditUnavailableCode)
	// Reads that need no row are unaffected: the owner's, and shared data.
	f.do(t, http.MethodGet, "/v1/notes/"+private, nil, f.tokens["bob"], http.StatusOK)
	f.do(t, http.MethodGet, "/v1/projects/secret/notes", nil, f.tokens["bob"], http.StatusOK)
	f.do(t, http.MethodGet, "/v1/notes/"+shared, nil, f.admin, http.StatusOK)
}

func TestAccessAuditFailsClosedWhenSettingsAreUnreadable(t *testing.T) {
	// Arrange: a fresh server, so no settings are cached.
	f := newWP6Fixture(t, nil)
	private := f.note(t, "bob", "private", "private")
	f.faults.failSettings.Store(true)
	// Act + Assert
	requireErrorCode(t, f.do(t, http.MethodGet, "/v1/notes/"+private, nil, f.admin, http.StatusServiceUnavailable), accessAuditUnavailableCode)
	f.do(t, http.MethodGet, "/v1/notes/"+private, nil, f.tokens["bob"], http.StatusOK)
}

func TestAccessAuditRecoversAPanickingHook(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, func(cfg *Config) {
		cfg.privateReadHook = func(*http.Request, privateReadAction, []privateRead) error { panic("audit sink exploded") }
	})
	id := f.note(t, "bob", "private", "private")
	// Act + Assert
	f.do(t, http.MethodGet, "/v1/notes/"+id, nil, f.admin, http.StatusServiceUnavailable)
	f.do(t, http.MethodGet, "/v1/notes/"+id, nil, f.tokens["bob"], http.StatusOK)
}

func TestAccessAuditSwitchOff(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	id := f.note(t, "bob", "private", "private")
	f.putSetting(t, f.super, domain.SettingAuditAdminReads, false, http.StatusOK)
	// Act
	f.do(t, http.MethodGet, "/v1/notes/"+id, nil, f.admin, http.StatusOK)
	// Assert
	if rows := f.allAccessAudit(t, ""); len(rows) != 0 {
		t.Fatalf("rows with the audit off = %+v", rows)
	}
}

func TestAccessAuditRequireReason(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	id := f.note(t, "bob", "private", "private")
	f.putSetting(t, f.super, domain.SettingRequireReason, true, http.StatusOK)
	target := f.url + "/v1/notes/" + id
	// Act + Assert: a detail read needs the header; the owner does not.
	status, payload := headerRequest(t, http.MethodGet, target, nil, f.admin, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("no reason = %d %s", status, payload)
	}
	requireErrorCode(t, payload, accessReasonRequiredCode)
	if status, payload := headerRequest(t, http.MethodGet, target, nil, f.admin, map[string]string{AccessReasonHeader: "   "}); status != http.StatusBadRequest {
		t.Fatalf("blank reason = %d %s", status, payload)
	}
	f.do(t, http.MethodGet, "/v1/notes/"+id, nil, f.tokens["bob"], http.StatusOK)
	long := "  incident review " + strings.Repeat("x", 400) + "  "
	if status, payload := headerRequest(t, http.MethodGet, target, nil, f.admin, map[string]string{AccessReasonHeader: long}); status != http.StatusOK {
		t.Fatalf("with reason = %d %s", status, payload)
	}
	// A list needs none.
	f.do(t, http.MethodGet, "/v1/projects/secret/notes", nil, f.admin, http.StatusOK)
	rows := f.allAccessAudit(t, "?entityKind=note")
	var reasoned []AccessAuditEntry
	for _, row := range rows {
		if row.Action == "read" {
			reasoned = append(reasoned, row)
		}
	}
	if len(reasoned) != 1 || !strings.HasPrefix(reasoned[0].Reason, "incident review x") ||
		len([]rune(reasoned[0].Reason)) != maxAccessReasonRunes {
		t.Fatalf("stored reason rows = %+v", reasoned)
	}
}

func TestAccessAuditAdminFilters(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	bobNote := f.note(t, "bob", "bob", "private")
	aliceNote := f.note(t, "alice", "alice", "private")
	f.do(t, http.MethodGet, "/v1/notes/"+bobNote, nil, f.admin, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/notes/"+aliceNote, nil, f.admin, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/notes/"+aliceNote, nil, f.super, http.StatusOK)
	// Act + Assert
	if rows := f.allAccessAudit(t, "?subject="+f.users["alice"].ID); len(rows) != 2 {
		t.Fatalf("subject filter = %+v", rows)
	}
	if rows := f.allAccessAudit(t, "?actor="+f.users["sam"].ID); len(rows) != 1 || rows[0].EntityID != aliceNote {
		t.Fatalf("actor filter = %+v", rows)
	}
	if rows := f.allAccessAudit(t, "?entityKind=session"); len(rows) != 0 {
		t.Fatalf("kind filter = %+v", rows)
	}
	if rows := f.allAccessAudit(t, "?limit=1"); len(rows) != 1 {
		t.Fatalf("limit = %+v", rows)
	}
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if rows := f.allAccessAudit(t, "?since="+future); len(rows) != 0 {
		t.Fatalf("since = %+v", rows)
	}
	if rows := f.allAccessAudit(t, "?until="+future); len(rows) != 3 {
		t.Fatalf("until = %+v", rows)
	}
	f.do(t, http.MethodGet, "/v1/access-audit?since=yesterday", nil, f.admin, http.StatusBadRequest)
	// Members read only their own rows; the full list is for admins.
	f.do(t, http.MethodGet, "/v1/access-audit", nil, f.tokens["bob"], http.StatusForbidden)
	if mine := decodeAccessAudit(t, f.do(t, http.MethodGet, "/v1/access-audit/mine?limit=500", nil, f.tokens["alice"], http.StatusOK)); len(mine) != 2 {
		t.Fatalf("alice /mine = %+v", mine)
	}
	if mine := decodeAccessAudit(t, f.do(t, http.MethodGet, "/v1/access-audit/mine", nil, f.tokens["vera"], http.StatusOK)); len(mine) != 0 {
		t.Fatalf("vera /mine = %+v", mine)
	}
}

func TestAccessAuditEntriesGroupAndDedupe(t *testing.T) {
	reads := []privateRead{
		{Kind: "note", ID: "n1", OwnerID: "u1"},
		{Kind: "note", ID: "n1", OwnerID: "u1"},
		{Kind: "note", ID: "n2", OwnerID: "u1"},
		{Kind: "decision", ID: "d1", OwnerID: "u1"},
		{Kind: "note", ID: "n3", OwnerID: "u2"},
		{Kind: "note", ID: "n4"},
	}
	list := accessAuditEntries("a", privateReadList, "GET /x", "", reads)
	if len(list) != 3 || list[0].Count != 2 || list[0].EntityID != "" || list[1].EntityID != "d1" || list[2].SubjectUserID != "u2" {
		t.Fatalf("list rows = %+v", list)
	}
	detail := accessAuditEntries("a", privateReadDetail, "GET /x", "why", reads)
	if len(detail) != 4 || detail[0].EntityID != "n1" || detail[0].Count != 1 || detail[0].Reason != "why" {
		t.Fatalf("detail rows = %+v", detail)
	}
}

func TestAccessAuditCoversSessionReadsAndShare(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	admin := f.sessions["admin"].AccessToken
	// Act
	f.do(t, http.MethodGet, "/v1/sessions", nil, admin, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/sessions/"+session.ID, nil, admin, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/sessions/"+session.ID+"/events", nil, admin, http.StatusOK)
	// Assert
	rows := decodeAccessAudit(t, f.do(t, http.MethodGet, "/v1/access-audit?entityKind=session", nil, admin, http.StatusOK))
	actions := map[string]int{}
	for _, row := range rows {
		if row.SubjectUserID != f.users["member"].ID || row.EntityID != session.ID {
			t.Fatalf("row = %+v", row)
		}
		actions[row.Action]++
	}
	if actions["list"] != 1 || actions["read"] != 2 {
		t.Fatalf("actions = %v; rows = %+v", actions, rows)
	}
	mine := decodeAccessAudit(t, f.do(t, http.MethodGet, "/v1/access-audit/mine", nil, f.sessions["member"].AccessToken, http.StatusOK))
	if len(mine) != len(rows) {
		t.Fatalf("member /mine = %+v", mine)
	}
}

func TestSessionShare(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	member := f.sessions["member"].AccessToken
	share := func(token, visibility string, want int) shareSessionResponse {
		t.Helper()
		payload := f.do(t, http.MethodPost, "/v1/sessions/"+session.ID+"/share", map[string]any{"visibility": visibility}, token, want)
		var out shareSessionResponse
		if want == http.StatusOK {
			if err := json.Unmarshal(payload, &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	// Act + Assert
	share(f.sessions["other"].AccessToken, "project", http.StatusNotFound)
	share(member, "org", http.StatusBadRequest)
	share(member, "public", http.StatusBadRequest)
	if got := share(member, "project", http.StatusOK); !got.Changed || got.Session.Visibility != domain.VisibilityProject {
		t.Fatalf("owner share = %+v", got)
	}
	if got := share(member, "project", http.StatusOK); got.Changed {
		t.Fatalf("repeat share changed: %+v", got)
	}
	// Another member now reads it but cannot change it.
	share(f.sessions["other"].AccessToken, "private", http.StatusForbidden)
	if got := share(f.sessions["admin"].AccessToken, "private", http.StatusOK); !got.Changed || got.Session.Visibility != domain.VisibilityPrivate {
		t.Fatalf("admin narrow = %+v", got)
	}
	// A stale expectedUpdatedAt is a conflict.
	f.do(t, http.MethodPost, "/v1/sessions/"+session.ID+"/share",
		map[string]any{"visibility": "project", "expectedUpdatedAt": sessionStart.Add(-time.Hour)}, member, http.StatusConflict)
	var changes int
	for _, event := range listAuditForTest(t, f.ts.URL, f.sessions["admin"].AccessToken, "?action="+AuditRecordVisibility+"&limit=100") {
		if event.EntityKind == privateReadKindSession && event.EntityID == session.ID {
			changes++
		}
	}
	if changes != 2 {
		t.Fatalf("visibility audit events = %d, want 2", changes)
	}
}

func TestSessionVisibilityDefaultSetting(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	f.do(t, http.MethodPut, "/v1/settings/"+domain.SettingVisibilitySessions, map[string]any{"value": "project"}, f.sessions["super"].AccessToken, http.StatusOK)
	session := sessionRecord(t, sessionNativeOne, machineA)
	// Act
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	// Assert: another member of the project reads it.
	payload := f.do(t, http.MethodGet, "/v1/sessions/"+session.ID, nil, f.sessions["other"].AccessToken, http.StatusOK)
	if !strings.Contains(string(payload), `"visibility":"project"`) {
		t.Fatalf("other member reads %s", payload)
	}
}
