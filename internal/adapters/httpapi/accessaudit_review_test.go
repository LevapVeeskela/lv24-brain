package httpapi

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Review follow-ups of the audit of reads (S4 WP6): the event stream ends
// instead of skipping, updates are audited, scopes, the memo, and the
// remaining read routes. Synthetic users and records only.

// noteWithRevision creates a note and returns its id and revision.
func (f wp6Fixture) noteWithRevision(t *testing.T, owner, title, visibility string) (string, int64) {
	t.Helper()
	payload := f.do(t, http.MethodPost, "/v1/projects/secret/notes",
		map[string]any{"title": title, "body": "b", "visibility": visibility}, f.tokens[owner], http.StatusCreated)
	var body struct {
		ID       string `json:"id"`
		Revision int64  `json:"revision"`
	}
	if err := json.Unmarshal(payload, &body); err != nil || body.ID == "" || body.Revision == 0 {
		t.Fatalf("decode note: %v; %s", err, payload)
	}
	return body.ID, body.Revision
}

// drainUntilClosed reads frames until the server ends the stream; it fails
// the test if the stream is still open after the deadline.
func drainUntilClosed(t *testing.T, stream *sseStream) []string {
	t.Helper()
	var frames []string
	deadline := time.After(5 * time.Second)
	for {
		select {
		case frame, ok := <-stream.frames:
			if !ok {
				return frames
			}
			frames = append(frames, frame)
		case <-deadline:
			t.Fatalf("stream still open; frames = %v", frames)
			return nil
		}
	}
}

func lastFrameID(frames []string) int64 {
	var last int64
	for _, frame := range frames {
		if id := frameRevision(frame); id > last {
			last = id
		}
	}
	return last
}

func (f wp6Fixture) streamRows(t *testing.T, id string) int {
	t.Helper()
	n := 0
	for _, row := range f.allAccessAudit(t, "?entityKind=note&limit=500") {
		if row.Action == "stream" && row.EntityID == id {
			n++
		}
	}
	return n
}

func TestAccessAuditReplayEndsAndResumesWhenTheAuditFails(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	f.note(t, "bob", "shared before", "project")
	private, privateRevision := f.noteWithRevision(t, "bob", "private", "private")
	f.note(t, "bob", "shared after", "project")
	f.faults.failAudit.Store(true)

	// Act: the replay stops before the unaudited record and ends.
	first := openSSE(t, f.url, f.admin, "0")
	frames := drainUntilClosed(t, first)
	first.Close()

	// Assert
	last := lastFrameID(frames)
	if containsFrame(frames, private) || last >= privateRevision {
		t.Fatalf("last id %d, private revision %d; frames = %v", last, privateRevision, frames)
	}
	// Once the audit works, a reconnect from the last id gets the record.
	f.faults.failAudit.Store(false)
	second := openSSE(t, f.url, f.admin, strconv.FormatInt(last, 10))
	defer second.Close()
	framesUntil(t, second, private)
	if n := f.streamRows(t, private); n != 1 {
		t.Fatalf("stream rows for the replayed record = %d, want 1", n)
	}
}

func TestAccessAuditLiveStreamEndsAndResumesWhenTheAuditFails(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	_, start := f.noteWithRevision(t, "bob", "baseline", "project")
	live := openSSE(t, f.url, f.admin, strconv.FormatInt(start, 10))
	defer live.Close()
	f.faults.failAudit.Store(true)

	// Act: a live private record that cannot be audited ends the stream.
	private, privateRevision := f.noteWithRevision(t, "bob", "private", "private")
	frames := drainUntilClosed(t, live)

	// Assert
	if containsFrame(frames, private) {
		t.Fatalf("unaudited live record sent: %v", frames)
	}
	last := max(lastFrameID(frames), start)
	if last >= privateRevision {
		t.Fatalf("last id %d >= private revision %d", last, privateRevision)
	}
	f.faults.failAudit.Store(false)
	again := openSSE(t, f.url, f.admin, strconv.FormatInt(last, 10))
	defer again.Close()
	framesUntil(t, again, private)
	if n := f.streamRows(t, private); n != 1 {
		t.Fatalf("stream rows = %d, want 1", n)
	}
}

func TestAccessAuditStreamRowAndMemoFromReplayToLive(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	private, _ := f.noteWithRevision(t, "bob", "private", "private")
	stream := openSSE(t, f.url, f.admin, "0")
	defer stream.Close()
	framesUntil(t, stream, private)
	// Act: the owner updates it; the admin's stream gets the live event.
	f.do(t, http.MethodPatch, "/v1/notes/"+private, map[string]any{"title": "private 2", "body": "b2"}, f.tokens["bob"], http.StatusOK)
	frames := framesUntil(t, stream, private)
	// Assert: one stream row for the replay; the live event of the same
	// record on the same stream adds none.
	if len(frames) == 0 {
		t.Fatal("no live frame")
	}
	if n := f.streamRows(t, private); n != 1 {
		t.Fatalf("stream rows = %d, want 1 (memo)", n)
	}
}

func TestAccessAuditMemoPastItsCap(t *testing.T) {
	// The memo only suppresses rows already written; past the cap it forgets
	// and audits again (duplicates allowed), never the other way round.
	memo := &accessAuditMemo{seen: map[[2]string]bool{}}
	var reads []privateRead
	for i := range maxAccessAuditMemo {
		reads = append(reads, privateRead{Kind: "note", ID: "n" + strconv.Itoa(i), OwnerID: "u"})
	}
	memo.add(privateReadStream, reads)
	if got := memo.unseen(privateReadStream, reads[:1]); len(got) != 0 {
		t.Fatalf("seen entity reported again: %v", got)
	}
	memo.add(privateReadStream, []privateRead{{Kind: "note", ID: "overflow", OwnerID: "u"}})
	if got := memo.unseen(privateReadStream, reads[:1]); len(got) != 1 {
		t.Fatalf("after the cap the memo must audit again: %v", got)
	}
	fresh := []privateRead{{Kind: "note", ID: "never-audited", OwnerID: "u"}}
	if got := memo.unseen(privateReadStream, fresh); len(got) != 1 {
		t.Fatal("an entity never audited was suppressed")
	}
}

func TestAccessAuditAdminUpdateOfPrivateRecord(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	id, revision := f.noteWithRevision(t, "bob", "private", "private")
	// Act: a stale update (409 with the current revision) and a good one.
	f.do(t, http.MethodPatch, "/v1/notes/"+id, map[string]any{"title": "x", "body": "y", "revision": revision + 100}, f.admin, http.StatusConflict)
	f.do(t, http.MethodPatch, "/v1/notes/"+id, map[string]any{"title": "x", "body": "y"}, f.admin, http.StatusOK)
	// Assert
	var writes int
	for _, row := range f.allAccessAudit(t, "?entityKind=note") {
		if row.Action == "write" && row.EntityID == id && row.SubjectUserID == f.users["bob"].ID {
			writes++
		}
	}
	if writes != 2 {
		t.Fatalf("write rows = %d, want 2", writes)
	}
	// An unaudited update changes nothing.
	f.faults.failAudit.Store(true)
	f.do(t, http.MethodPatch, "/v1/notes/"+id, map[string]any{"title": "z", "body": "z"}, f.admin, http.StatusServiceUnavailable)
	f.faults.failAudit.Store(false)
	if got := f.do(t, http.MethodGet, "/v1/notes/"+id, nil, f.tokens["bob"], http.StatusOK); strings.Contains(string(got), `"title":"z"`) {
		t.Fatalf("unaudited update was applied: %s", got)
	}
	// The owner's own update writes no row.
	before := len(f.allAccessAudit(t, ""))
	f.do(t, http.MethodPatch, "/v1/notes/"+id, map[string]any{"title": "own", "body": "own"}, f.tokens["bob"], http.StatusOK)
	if after := len(f.allAccessAudit(t, "")); after != before {
		t.Fatalf("owner update audited: %d -> %d", before, after)
	}
}

func TestAccessAuditRevisionsRoute(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	id := f.note(t, "bob", "private", "private")
	// Act
	f.do(t, http.MethodGet, "/v1/revisions?entityKind=note&entityId="+id, nil, f.admin, http.StatusOK)
	// Assert
	rows := f.allAccessAudit(t, "")
	if len(rows) != 1 || rows[0].Action != "list" || rows[0].EntityID != id || rows[0].Route != "GET /v1/revisions" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestAccessAuditEventWithoutVisibilityCountsAsPrivate(t *testing.T) {
	// Arrange: a live event of a knowledge record that carries no visibility.
	ev := event{EntityKind: "note", EntityID: "note-x", owner: "user-b"}
	admin := domain.RecordReader{UserID: "user-a", OwnPrivate: true, OthersPrivate: true}
	ctx := ports.WithRecordReader(t.Context(), admin)
	// Act
	reads := eventPrivateReads(ctx, ev)
	// Assert
	if len(reads) != 1 || reads[0].ID != "note-x" || reads[0].OwnerID != "user-b" {
		t.Fatalf("reads = %+v, want the event audited as private", reads)
	}
	if !visibleEvent(ctx, ev) {
		t.Fatal("admin does not see the event")
	}
}

func TestSettingsScopeChecks(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	superAdminScope, _ := mintToken(t, f.aclFixture, f.super, map[string]any{"scopes": []string{"read", "write", "admin"}}, http.StatusCreated)
	adminRead, _ := mintToken(t, f.aclFixture, f.admin, map[string]any{"scopes": []string{"read"}}, http.StatusCreated)
	// Act + Assert: settings.manage needs the superadmin scope.
	payload := f.putSetting(t, superAdminScope, domain.SettingCaptureLevel, "prompts", http.StatusForbidden)
	requireErrorCode(t, payload, "insufficient_scope")
	// settings.read needs the admin scope.
	f.do(t, http.MethodGet, "/v1/settings", nil, adminRead, http.StatusForbidden)
	f.do(t, http.MethodGet, "/v1/settings", nil, superAdminScope, http.StatusOK)
}

func TestSettingsAuditRetentionFloor(t *testing.T) {
	f := newWP6Fixture(t, nil)
	f.putSetting(t, f.super, domain.SettingRetentionAuditDays, 29, http.StatusBadRequest)
	f.putSetting(t, f.super, domain.SettingRetentionAuditDays, 30, http.StatusOK)
	// A lower environment value is still a valid default.
	cfg := testConfig()
	cfg.SettingDefaults = map[string]any{domain.SettingRetentionAuditDays: 7}
	if _, err := New(cfg, NewMemoryStore()); err != nil {
		t.Fatalf("environment default 7 refused: %v", err)
	}
}

func TestSettingsCacheRefusesAStaleGeneration(t *testing.T) {
	// Arrange
	ts, api, _ := newTestServer(t, nil)
	_ = ts
	stale, err := domain.ResolveSettings(map[string]any{domain.SettingCaptureLevel: "full"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	api.settings.mu.Lock()
	generation := api.settings.generation
	api.settings.mu.Unlock()
	// Act: a PUT invalidates between the read and the store.
	api.invalidateSettings()
	api.storeSettings(generation, stale, api.cfg.Now())
	// Assert
	values, err := api.settingValues(t.Context())
	if err != nil || values.String(domain.SettingCaptureLevel) != "metadata" {
		t.Fatalf("cached stale values: %v %v", values.String(domain.SettingCaptureLevel), err)
	}
}

func TestAccessReasonDropsFormatCharacters(t *testing.T) {
	r, err := http.NewRequest(http.MethodGet, "/", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set(AccessReasonHeader, " incident‮ 42​\t ")
	if got := accessReason(r); got != "incident 42" {
		t.Fatalf("reason = %q", got)
	}
}

func TestSessionUpdateSurvivesUnreadableSettings(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	// Past the 5-second settings cache, the settings table is unreadable.
	f.store.failSettings.Store(true)
	f.clock.Advance(time.Minute)
	// Act + Assert: an update (heartbeat) keeps working.
	session.Counters.Prompts = 3
	f.put(t, f.tokens["member-a"], session, nil, http.StatusOK)
	// A new session falls back to private.
	other := sessionRecord(t, "native-two", machineA)
	payload := f.put(t, f.tokens["member-a"], other, nil, http.StatusCreated)
	if !strings.Contains(string(payload), `"visibility":"private"`) {
		t.Fatalf("new session during an outage = %s", payload)
	}
}

func TestAccessAuditSessionDetailRoutes(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	f.do(t, http.MethodPost, "/v1/projects/"+sessionProject+"/notes", map[string]any{
		"title": "attributed", "body": "b", "visibility": "private",
		"provenance": map[string]any{"session": session.ID, "harness": "claude"},
	}, f.sessions["member"].AccessToken, http.StatusCreated)
	admin := f.sessions["admin"].AccessToken
	f.do(t, http.MethodPut, "/v1/settings/"+domain.SettingRequireReason, map[string]any{"value": true}, f.sessions["super"].AccessToken, http.StatusOK)
	routes := []string{"/v1/sessions/" + session.ID, "/v1/sessions/" + session.ID + "/events", "/v1/sessions/" + session.ID + "/records"}
	// Act + Assert: each detail route needs a reason.
	for _, path := range routes {
		status, payload := headerRequest(t, http.MethodGet, f.ts.URL+path, nil, admin, nil)
		if status != http.StatusBadRequest || !strings.Contains(string(payload), accessReasonRequiredCode) {
			t.Fatalf("%s without a reason = %d %s", path, status, payload)
		}
		if status, payload := headerRequest(t, http.MethodGet, f.ts.URL+path, nil, admin, map[string]string{AccessReasonHeader: "support case"}); status != http.StatusOK {
			t.Fatalf("%s with a reason = %d %s", path, status, payload)
		}
	}
	// The records route also audits the private note it lists.
	rows := decodeAccessAudit(t, f.do(t, http.MethodGet, "/v1/access-audit?entityKind=note", nil, admin, http.StatusOK))
	if len(rows) != 1 || rows[0].Route != "GET /v1/sessions/{id}/records" || rows[0].Reason != "support case" {
		t.Fatalf("note rows = %+v", rows)
	}
}
