package httpapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Work sessions on the server (S4 §6.2). Synthetic ids, logins and paths
// only.

const (
	sessionMachineC  = "01jd0000000000000000000003"
	sessionProject   = "demo"
	sessionNativeOne = "native-one"
)

var sessionStart = time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)

// sessionFixture: member enrolled machineA and machineB, other enrolled
// machineC; tokens holds the machine tokens by "member-a", "member-b",
// "other-c".
type sessionFixture struct {
	*machineFixture
	tokens map[string]string
}

func newSessionFixture(t *testing.T, mutate func(*Config)) *sessionFixture {
	t.Helper()
	f := &sessionFixture{machineFixture: newMachineFixtureWith(t, mutate), tokens: map[string]string{}}
	f.do(t, http.MethodPost, "/v1/projects", map[string]any{"id": sessionProject, "name": "Demo"}, f.sessions["admin"].AccessToken, http.StatusCreated)
	f.tokens["member-a"] = f.enroll(t, "member", machineA).Token
	f.tokens["member-b"] = f.enroll(t, "member", machineB).Token
	f.tokens["other-c"] = f.enroll(t, "other", sessionMachineC).Token
	return f
}

func newSessionID(t *testing.T, native, machine string) string {
	t.Helper()
	id, err := domain.NewSessionID("claude", native, machine, sessionStart)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func sessionRecord(t *testing.T, native, machine string) domain.Session {
	t.Helper()
	return domain.Session{
		ID: newSessionID(t, native, machine), ProjectID: sessionProject, SchemaVersion: 1, Harness: "claude",
		NativeID: native, Machine: "devbox", MachineID: machine, Status: domain.SessionOpen,
		StartedAt: sessionStart, Capture: domain.CaptureMetadata, UpdatedAt: sessionStart,
	}
}

// put sends PUT /v1/sessions/{id} with extra body fields.
func (f *sessionFixture) put(t *testing.T, token string, session domain.Session, extra map[string]any, want int) []byte {
	t.Helper()
	raw, err := json.Marshal(session)
	if err != nil {
		t.Fatal(err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	for key, value := range extra {
		body[key] = value
	}
	return f.do(t, http.MethodPut, "/v1/sessions/"+session.ID, body, token, want)
}

// raw sends a request with explicit headers and a raw body.
func (f *sessionFixture) raw(t *testing.T, method, path, token string, headers map[string]string, body []byte) (int, []byte, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, f.ts.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	payload, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, payload, resp.Header
}

func eventBatch(t *testing.T, events ...ports.WorkSessionEvent) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"events": events})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func toolEvent(seq int64) ports.WorkSessionEvent {
	ok := true
	return ports.WorkSessionEvent{Seq: seq, SessionEvent: domain.SessionEvent{
		At: sessionStart.Add(time.Duration(seq) * time.Second), Kind: domain.SessionEventTool, Tool: "Bash", OK: &ok,
	}}
}

func (f *sessionFixture) postEvents(t *testing.T, token, id, key string, body []byte) (int, []byte, http.Header) {
	t.Helper()
	headers := map[string]string{"Content-Type": "application/json"}
	if key != "" {
		headers["Idempotency-Key"] = key
	}
	return f.raw(t, http.MethodPost, "/v1/sessions/"+id+"/events", token, headers, body)
}

func requireSessionCode(t *testing.T, status int, payload []byte, wantStatus int, wantCode string) {
	t.Helper()
	if status != wantStatus || !strings.Contains(string(payload), `"`+wantCode+`"`) {
		t.Fatalf("status %d body %s, want %d %s", status, payload, wantStatus, wantCode)
	}
}

func decodeWorkSessions(t *testing.T, payload []byte) []ports.WorkSession {
	t.Helper()
	var body struct {
		Items []ports.WorkSession `json:"items"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("decode sessions: %v; %s", err, payload)
	}
	return body.Items
}

func TestSessionPutCreatesThenUpsertsIdempotently(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, sessionNativeOne, machineA)
	// Act
	created := f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	again := f.put(t, f.tokens["member-a"], session, map[string]any{"createOnly": true}, http.StatusOK)
	session.Status, session.EndReason, session.EndedAt = domain.SessionClosed, domain.SessionEndExit, sessionStart.Add(time.Hour)
	f.clock.Advance(2 * time.Hour)
	closed := f.put(t, f.tokens["member-a"], session, nil, http.StatusOK)
	// Assert
	var first, second, third putSessionResponse
	for raw, out := range map[string]*putSessionResponse{string(created): &first, string(again): &second, string(closed): &third} {
		if err := json.Unmarshal([]byte(raw), out); err != nil {
			t.Fatal(err)
		}
	}
	if !first.Created || first.Session.UserID != f.users["member"].ID || first.Session.Visibility != domain.VisibilityPrivate {
		t.Fatalf("create = %+v", first)
	}
	if second.Created || !second.Session.UpdatedAt.Equal(first.Session.UpdatedAt) {
		t.Fatalf("create-only replay = %+v", second)
	}
	if third.Session.Status != domain.SessionClosed || !third.Session.UpdatedAt.After(first.Session.UpdatedAt) {
		t.Fatalf("close = %+v", third)
	}
	// A closed session cannot reopen.
	session.Status, session.EndReason, session.EndedAt = domain.SessionOpen, "", time.Time{}
	payload := f.put(t, f.tokens["member-a"], session, nil, http.StatusConflict)
	requireSessionCode(t, http.StatusConflict, payload, http.StatusConflict, "session_status_conflict")
}

func TestSessionPutOwnershipRules(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	// Act + Assert: a login session (no machine) cannot write.
	payload := f.put(t, f.sessions["member"].AccessToken, session, nil, http.StatusForbidden)
	requireSessionCode(t, http.StatusForbidden, payload, http.StatusForbidden, "machine_token_required")
	// The same user on another machine: 409, whatever the body says.
	payload = f.put(t, f.tokens["member-b"], session, nil, http.StatusConflict)
	requireSessionCode(t, http.StatusConflict, payload, http.StatusConflict, "session_machine_mismatch")
	// Another user is refused before the store, so the answer never depends on
	// whether the id exists: the session of machineA is not theirs (409), and
	// a body naming their own machine does not derive this id (400).
	f.put(t, f.tokens["other-c"], session, nil, http.StatusConflict)
	forged := session
	forged.MachineID = sessionMachineC
	f.put(t, f.tokens["other-c"], forged, nil, http.StatusBadRequest)
	// A stale compare-and-swap is 409 session_stale.
	payload = f.put(t, f.tokens["member-a"], session, map[string]any{"expectedUpdatedAt": sessionStart.Add(-time.Hour)}, http.StatusConflict)
	requireSessionCode(t, http.StatusConflict, payload, http.StatusConflict, "session_stale")
	// Org visibility is refused.
	f.put(t, f.tokens["member-a"], session, map[string]any{"visibility": "org"}, http.StatusBadRequest)
	stored, err := f.store.GetWorkSession(context.Background(), session.ID)
	if err == nil {
		t.Fatalf("an unfiltered store read must not see a private session: %+v", stored)
	}
	user, machine, err := f.store.WorkSessionOwner(context.Background(), session.ID)
	if err != nil || user != f.users["member"].ID || machine != machineA {
		t.Fatalf("owner = %s %s %v", user, machine, err)
	}
}

func TestSessionPlanRefusesAnotherUser(t *testing.T) {
	// Arrange: the store-level rule behind PUT (defence in depth).
	stored := ports.WorkSession{Session: sessionRecord(t, sessionNativeOne, machineA), UserID: "user-a", Visibility: domain.VisibilityPrivate}
	incoming := stored
	incoming.UserID = "user-b"
	// Act
	_, _, err := ports.PlanWorkSessionPut(&stored, ports.WorkSessionPut{Session: incoming, Now: sessionStart})
	// Assert
	if !strings.Contains(err.Error(), domain.ErrNotFound.Error()) {
		t.Fatalf("err = %v, want not found", err)
	}
}

func TestSessionEventsOwnershipAndMachineToken(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	batch := eventBatch(t, toolEvent(1))
	// Act + Assert
	status, payload, _ := f.postEvents(t, f.sessions["member"].AccessToken, session.ID, "k-1", batch)
	requireSessionCode(t, status, payload, http.StatusForbidden, "machine_token_required")
	status, payload, _ = f.postEvents(t, f.tokens["other-c"], session.ID, "k-1", batch)
	requireSessionCode(t, status, payload, http.StatusNotFound, "not_found")
	missing := newSessionID(t, "native-missing", sessionMachineC)
	status, payload, _ = f.postEvents(t, f.tokens["other-c"], missing, "k-1", batch)
	requireSessionCode(t, status, payload, http.StatusNotFound, "not_found")
	status, payload, _ = f.postEvents(t, f.tokens["member-b"], session.ID, "k-1", batch)
	requireSessionCode(t, status, payload, http.StatusConflict, "session_machine_mismatch")
	status, payload, _ = f.postEvents(t, f.tokens["member-a"], session.ID, "", batch)
	requireSessionCode(t, status, payload, http.StatusBadRequest, "idempotency_key_required")
}

func TestSessionEventsReplayIsANoOp(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	batch := eventBatch(t, toolEvent(30), toolEvent(10), toolEvent(10))
	// Act
	status, first, _ := f.postEvents(t, f.tokens["member-a"], session.ID, "k-1", batch)
	replayStatus, replay, headers := f.postEvents(t, f.tokens["member-a"], session.ID, "k-1", batch)
	seqStatus, seqReplay, _ := f.postEvents(t, f.tokens["member-a"], session.ID, "k-2", eventBatch(t, toolEvent(10), toolEvent(20)))
	// Assert
	if status != http.StatusOK || !strings.Contains(string(first), `"inserted":2`) || !strings.Contains(string(first), `"duplicates":1`) {
		t.Fatalf("first = %d %s", status, first)
	}
	if replayStatus != http.StatusOK || string(replay) != string(first) || headers.Get(IdempotentReplayHeader) != "true" {
		t.Fatalf("replay = %d %s %v, want %s", replayStatus, replay, headers, first)
	}
	if seqStatus != http.StatusOK || !strings.Contains(string(seqReplay), `"inserted":1`) || !strings.Contains(string(seqReplay), `"duplicates":1`) {
		t.Fatalf("seq replay = %d %s", seqStatus, seqReplay)
	}
	var listed struct {
		Items []ports.WorkSessionEvent `json:"items"`
	}
	if err := json.Unmarshal(f.do(t, http.MethodGet, "/v1/sessions/"+session.ID+"/events", nil, f.tokens["member-a"], http.StatusOK), &listed); err != nil {
		t.Fatal(err)
	}
	var seqs []int64
	for _, event := range listed.Items {
		seqs = append(seqs, event.Seq)
	}
	if !slices.Equal(seqs, []int64{10, 20, 30}) {
		t.Fatalf("seqs = %v, want gaps allowed and seq order", seqs)
	}
	after := f.do(t, http.MethodGet, "/v1/sessions/"+session.ID+"/events?after=10&limit=1", nil, f.tokens["member-a"], http.StatusOK)
	if !strings.Contains(string(after), `"seq":20`) || strings.Contains(string(after), `"seq":30`) {
		t.Fatalf("after = %s", after)
	}
}

func TestSessionEventsLimitsAndCaptureLevel(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	token := f.tokens["member-a"]
	prompt := ports.WorkSessionEvent{Seq: 5, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventPrompt, Text: "a prompt", Chars: 8}}
	target := toolEvent(6)
	target.Target = "go test ./..."
	tooLong := toolEvent(7)
	tooLong.Tool = strings.Repeat("t", domain.MaxSessionToolNameBytes+1)
	big := make([]ports.WorkSessionEvent, ports.MaxWorkSessionEventBatch+1)
	for i := range big {
		big[i] = toolEvent(int64(i + 1))
	}
	for name, tc := range map[string]struct {
		body   []byte
		status int
		code   string
	}{
		"prompt text above metadata": {eventBatch(t, prompt), http.StatusBadRequest, "capture_level_exceeded"},
		"tool target above metadata": {eventBatch(t, target), http.StatusBadRequest, "capture_level_exceeded"},
		"field over its cap":         {eventBatch(t, tooLong), http.StatusBadRequest, "event_too_large"},
		"batch too large":            {eventBatch(t, big...), http.StatusRequestEntityTooLarge, "batch_too_large"},
		"empty batch":                {eventBatch(t), http.StatusBadRequest, "invalid_argument"},
		"zero seq":                   {eventBatch(t, toolEvent(0)), http.StatusBadRequest, "invalid_argument"},
	} {
		// Act
		status, payload, _ := f.postEvents(t, token, session.ID, "k-"+strings.ReplaceAll(name, " ", "-"), tc.body)
		// Assert
		if status != tc.status || !strings.Contains(string(payload), tc.code) {
			t.Errorf("%s: %d %s, want %d %s", name, status, payload, tc.status, tc.code)
		}
	}
}

func TestSessionEventsAcceptPromptsWhenThePolicyAllows(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, func(cfg *Config) {
		cfg.capturePolicyHook = func(*http.Request) CapturePolicy { return CapturePolicy{Level: domain.CapturePrompts} }
	})
	session := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	prompt := ports.WorkSessionEvent{Seq: 5, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventPrompt, Text: "a prompt", Chars: 8}}
	// Act
	status, payload, _ := f.postEvents(t, f.tokens["member-a"], session.ID, "k-1", eventBatch(t, prompt))
	// Assert
	if status != http.StatusOK || !strings.Contains(string(payload), `"inserted":1`) {
		t.Fatalf("prompt at level prompts = %d %s", status, payload)
	}
}

func TestSessionEventsPerSessionLimitDropsLaterEvents(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	var events []ports.WorkSessionEvent
	for seq := int64(1); seq <= ports.MaxWorkSessionEvents+1; seq++ {
		events = append(events, toolEvent(seq))
	}
	// Act: straight to the store (the rate limit would stop the route first).
	result, err := f.store.AppendWorkSessionEvents(context.Background(), session.ID, events)
	// Assert
	if err != nil || result.Inserted != ports.MaxWorkSessionEvents || result.Dropped != 1 {
		t.Fatalf("append = %+v, %v", result, err)
	}
}

func TestSessionEventsRateLimitPerMachine(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	seq := int64(0)
	batch := func() []byte {
		events := make([]ports.WorkSessionEvent, ports.MaxWorkSessionEventBatch)
		for i := range events {
			seq++
			events[i] = toolEvent(seq)
		}
		return eventBatch(t, events...)
	}
	for i := range ports.WorkSessionEventRateLimit / ports.MaxWorkSessionEventBatch {
		if status, payload, _ := f.postEvents(t, f.tokens["member-a"], session.ID, "k-"+strconv.Itoa(i), batch()); status != http.StatusOK {
			t.Fatalf("batch %d = %d %s", i, status, payload)
		}
	}
	// Act
	status, payload, headers := f.postEvents(t, f.tokens["member-a"], session.ID, "k-over", batch())
	// Assert
	requireSessionCode(t, status, payload, http.StatusTooManyRequests, "rate_limited")
	if wait, err := strconv.Atoi(headers.Get("Retry-After")); err != nil || wait < 1 || wait > 60 {
		t.Fatalf("Retry-After = %q", headers.Get("Retry-After"))
	}
	// The window resets after a minute.
	f.clock.Advance(time.Minute)
	if status, payload, _ := f.postEvents(t, f.tokens["member-a"], session.ID, "k-later", batch()); status != http.StatusOK {
		t.Fatalf("after the window = %d %s", status, payload)
	}
}

func TestSessionReadsFilterAMemberToSelf(t *testing.T) {
	// Arrange
	rec := &readRecorder{reads: map[string][]privateRead{}}
	f := newSessionFixture(t, func(cfg *Config) { cfg.privateReadHook = rec.hook })
	own := sessionRecord(t, sessionNativeOne, machineA)
	shared := sessionRecord(t, "native-shared", machineA)
	theirs := sessionRecord(t, "native-theirs", sessionMachineC)
	f.put(t, f.tokens["member-a"], own, nil, http.StatusCreated)
	f.put(t, f.tokens["member-a"], shared, map[string]any{"visibility": "project"}, http.StatusCreated)
	f.put(t, f.tokens["other-c"], theirs, nil, http.StatusCreated)
	member := f.users["member"].ID
	// Act + Assert: a member lists only their own sessions, even asking for others.
	for _, query := range []string{"", "?user=" + f.users["other"].ID} {
		items := decodeWorkSessions(t, f.do(t, http.MethodGet, "/v1/sessions"+query, nil, f.sessions["other"].AccessToken, http.StatusOK))
		if len(items) != 1 || items[0].ID != theirs.ID {
			t.Fatalf("other lists %q: %+v", query, items)
		}
		items = decodeWorkSessions(t, f.do(t, http.MethodGet, "/v1/sessions"+query, nil, f.sessions["member"].AccessToken, http.StatusOK))
		if len(items) != 2 || items[0].UserID != member || items[1].UserID != member {
			t.Fatalf("member lists %q: %+v", query, items)
		}
	}
	// A private session of another user is 404 on every detail route; a
	// project session is readable by a project member.
	for _, suffix := range []string{"", "/events", "/records"} {
		f.do(t, http.MethodGet, "/v1/sessions/"+own.ID+suffix, nil, f.sessions["other"].AccessToken, http.StatusNotFound)
		f.do(t, http.MethodGet, "/v1/sessions/"+shared.ID+suffix, nil, f.sessions["other"].AccessToken, http.StatusOK)
	}
	if rec.total() != 0 {
		t.Fatalf("member reads reached the private-read hook: %v", rec.reads)
	}
	// An admin reads everything; reading others' private sessions is reported.
	items := decodeWorkSessions(t, f.do(t, http.MethodGet, "/v1/sessions?user="+member, nil, f.sessions["admin"].AccessToken, http.StatusOK))
	if len(items) != 2 {
		t.Fatalf("admin lists = %+v", items)
	}
	f.do(t, http.MethodGet, "/v1/sessions/"+own.ID, nil, f.sessions["admin"].AccessToken, http.StatusOK)
	if !rec.saw("GET /v1/sessions", own.ID) || !rec.saw("GET /v1/sessions/"+own.ID, own.ID) || rec.saw("GET /v1/sessions", shared.ID) {
		t.Fatalf("private reads = %v", rec.reads)
	}
	// Filters.
	items = decodeWorkSessions(t, f.do(t, http.MethodGet, "/v1/sessions?machine="+sessionMachineC, nil, f.sessions["admin"].AccessToken, http.StatusOK))
	if len(items) != 1 || items[0].ID != theirs.ID {
		t.Fatalf("machine filter = %+v", items)
	}
	key := domain.SessionKey("claude", sessionNativeOne, machineA)
	items = decodeWorkSessions(t, f.do(t, http.MethodGet, "/v1/sessions?harness=claude&key="+key, nil, f.sessions["member"].AccessToken, http.StatusOK))
	if len(items) != 1 || items[0].ID != own.ID {
		t.Fatalf("key filter = %+v", items)
	}
	f.do(t, http.MethodGet, "/v1/sessions?key="+key, nil, f.sessions["member"].AccessToken, http.StatusBadRequest)
	f.do(t, http.MethodGet, "/v1/sessions?since=yesterday", nil, f.sessions["member"].AccessToken, http.StatusBadRequest)
}

func TestSessionRecordsAndRecordWritesNamingASession(t *testing.T) {
	// Arrange
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], session, map[string]any{"visibility": "project"}, http.StatusCreated)
	notes := "/v1/projects/" + sessionProject + "/notes"
	attributed := func(ref string) map[string]any {
		return map[string]any{"title": "from the session", "body": "b", "visibility": "project",
			"provenance": map[string]any{"session": ref, "harness": "claude"}}
	}
	// Act + Assert: the owner may attribute records to the session.
	f.do(t, http.MethodPost, notes, attributed(sessionNativeOne), f.sessions["member"].AccessToken, http.StatusCreated)
	f.do(t, http.MethodPost, notes, attributed(session.ID), f.tokens["member-a"], http.StatusCreated)
	// Another user may not name it, by native id or by session id.
	for _, ref := range []string{sessionNativeOne, session.ID} {
		payload := f.do(t, http.MethodPost, notes, attributed(ref), f.sessions["other"].AccessToken, http.StatusForbidden)
		requireSessionCode(t, http.StatusForbidden, payload, http.StatusForbidden, "session_not_owned")
	}
	// A session unknown to the server is accepted.
	f.do(t, http.MethodPost, notes, attributed("native-unknown"), f.sessions["other"].AccessToken, http.StatusCreated)
	// The records route lists the session's records through visibility.
	var listed struct {
		Items []ports.SessionRecordRef `json:"items"`
	}
	if err := json.Unmarshal(f.do(t, http.MethodGet, "/v1/sessions/"+session.ID+"/records", nil, f.sessions["other"].AccessToken, http.StatusOK), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Items) != 2 || listed.Items[0].Kind != "note" || listed.Items[0].Title != "from the session" {
		t.Fatalf("records = %+v", listed.Items)
	}
}

func gzipBytes(t *testing.T, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	if _, err := writer.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSessionTranscriptUpload(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	allow := true
	f := newSessionFixture(t, func(cfg *Config) {
		cfg.TranscriptDir = dir
		cfg.capturePolicyHook = func(*http.Request) CapturePolicy {
			return CapturePolicy{Level: domain.CaptureFull, TranscriptUpload: allow}
		}
	})
	full := sessionRecord(t, sessionNativeOne, machineA)
	full.Capture = domain.CaptureFull
	metadata := sessionRecord(t, "native-metadata", machineA)
	f.put(t, f.tokens["member-a"], full, nil, http.StatusCreated)
	f.put(t, f.tokens["member-a"], metadata, nil, http.StatusCreated)
	upload := func(token, id string, body []byte) (int, []byte) {
		status, payload, _ := f.raw(t, http.MethodPost, "/v1/sessions/"+id+"/transcript", token,
			map[string]string{"Content-Type": "application/gzip"}, body)
		return status, payload
	}
	first := gzipBytes(t, []byte(`{"role":"user","text":"one"}`+"\n"))
	second := gzipBytes(t, []byte(`{"role":"user","text":"two"}`+"\n"))
	stored := filepath.Join(dir, full.ID+".jsonl.gz")

	// Act + Assert: store, then replace.
	status, payload := upload(f.tokens["member-a"], full.ID, first)
	if status != http.StatusCreated || !strings.Contains(string(payload), `"replaced":false`) {
		t.Fatalf("first upload = %d %s", status, payload)
	}
	status, payload = upload(f.tokens["member-a"], full.ID, second)
	if status != http.StatusCreated || !strings.Contains(string(payload), `"replaced":true`) {
		t.Fatalf("replace = %d %s", status, payload)
	}
	if raw, err := os.ReadFile(stored); err != nil || !bytes.Equal(raw, second) {
		t.Fatalf("stored transcript = %v", err)
	}
	// Ownership and the machine token apply as for events.
	status, payload = upload(f.sessions["member"].AccessToken, full.ID, first)
	requireSessionCode(t, status, payload, http.StatusForbidden, "machine_token_required")
	status, payload = upload(f.tokens["other-c"], full.ID, first)
	requireSessionCode(t, status, payload, http.StatusNotFound, "not_found")
	status, payload = upload(f.tokens["member-b"], full.ID, first)
	requireSessionCode(t, status, payload, http.StatusConflict, "session_machine_mismatch")
	// A session below level full, and a body that is not gzip.
	status, payload = upload(f.tokens["member-a"], metadata.ID, first)
	requireSessionCode(t, status, payload, http.StatusBadRequest, "capture_level_exceeded")
	for name, body := range map[string][]byte{
		"plain text":     []byte("not gzip at all"),
		"truncated gzip": first[:len(first)-4],
		"trailing bytes": append(append([]byte{}, first...), []byte("junk")...),
		"empty":          nil,
	} {
		status, payload = upload(f.tokens["member-a"], full.ID, body)
		if status != http.StatusBadRequest || !strings.Contains(string(payload), "transcript_not_gzip") {
			t.Errorf("%s: %d %s", name, status, payload)
		}
	}
	// Size limits: compressed and decompressed.
	compressed, decompressed := transcriptMaxCompressed, transcriptMaxDecompressed
	t.Cleanup(func() { transcriptMaxCompressed, transcriptMaxDecompressed = compressed, decompressed })
	transcriptMaxCompressed = int64(len(second)) - 1
	status, payload = upload(f.tokens["member-a"], full.ID, second)
	requireSessionCode(t, status, payload, http.StatusRequestEntityTooLarge, "transcript_too_large")
	transcriptMaxCompressed = compressed
	transcriptMaxDecompressed = 1024
	bomb := gzipBytes(t, bytes.Repeat([]byte{'a'}, 64<<10))
	status, payload = upload(f.tokens["member-a"], full.ID, bomb)
	requireSessionCode(t, status, payload, http.StatusRequestEntityTooLarge, "transcript_too_large")
	// Nothing but the one transcript is left behind.
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != full.ID+".jsonl.gz" {
		t.Fatalf("transcript dir = %v, %v", entries, err)
	}
	if raw, _ := os.ReadFile(stored); !bytes.Equal(raw, second) {
		t.Fatal("a refused upload replaced the stored transcript")
	}
	// Disabled by the policy.
	allow = false
	status, payload = upload(f.tokens["member-a"], full.ID, first)
	requireSessionCode(t, status, payload, http.StatusForbidden, "transcript_upload_disabled")
}

func TestSessionTranscriptDisabledByDefault(t *testing.T) {
	// Arrange: no capture policy hook: metadata, no transcripts.
	f := newSessionFixture(t, func(cfg *Config) { cfg.TranscriptDir = t.TempDir() })
	full := sessionRecord(t, sessionNativeOne, machineA)
	full.Capture = domain.CaptureFull
	f.put(t, f.tokens["member-a"], full, nil, http.StatusCreated)
	// Act
	status, payload, _ := f.raw(t, http.MethodPost, "/v1/sessions/"+full.ID+"/transcript", f.tokens["member-a"], nil, gzipBytes(t, []byte("x")))
	// Assert
	requireSessionCode(t, status, payload, http.StatusForbidden, "transcript_upload_disabled")
}

func TestTranscriptPathStaysInsideTheDirectory(t *testing.T) {
	dir := t.TempDir()
	good := newSessionID(t, sessionNativeOne, machineA)
	path, err := transcriptPath(dir, good)
	if err != nil || filepath.Dir(path) != dir && !strings.HasPrefix(path, dir) {
		t.Fatalf("path = %q, %v", path, err)
	}
	for _, id := range []string{"", "..", "../" + good, good + "/../../x", `ses-2026-12-08-claude-..\x`, "ses-2026-12-08-claude-0123456789abcdeg"} {
		if _, err := transcriptPath(dir, id); err == nil {
			t.Errorf("transcriptPath(%q) accepted", id)
		}
	}
}

func TestSessionPathIDIsValidated(t *testing.T) {
	f := newSessionFixture(t, nil)
	for _, path := range []string{"/v1/sessions/not-a-session", "/v1/sessions/..%2F..%2Fetc/events"} {
		resp, payload := jsonRequest(t, http.MethodGet, f.ts.URL+path, nil, f.sessions["member"].AccessToken)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d %s", path, resp.StatusCode, payload)
		}
	}
}

func TestSessionPutRefusesVisibilityChange(t *testing.T) {
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)

	// Changing visibility via PUT is refused with 400.
	payload := f.put(t, f.tokens["member-a"], session, map[string]any{"visibility": "project"}, http.StatusBadRequest)
	requireSessionCode(t, http.StatusBadRequest, payload, http.StatusBadRequest, "invalid_argument")

	// Empty or matching visibility preserves stored visibility.
	f.put(t, f.tokens["member-a"], session, nil, http.StatusOK)
	f.put(t, f.tokens["member-a"], session, map[string]any{"visibility": "private"}, http.StatusOK)
	got := f.do(t, http.MethodGet, "/v1/sessions/"+session.ID, nil, f.tokens["member-a"], http.StatusOK)
	if !strings.Contains(string(got), `"visibility":"private"`) {
		t.Fatalf("visibility changed unexpectedly: %s", got)
	}
}

func TestSessionEventsRejectMetadataSmuggling(t *testing.T) {
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	token := f.tokens["member-a"]
	validHash := domain.SessionTextHash("legit content")

	// Legitimate metadata events succeed.
	good := eventBatch(t,
		ports.WorkSessionEvent{Seq: 1, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventPrompt, Chars: 13, Hash: validHash}},
		ports.WorkSessionEvent{Seq: 2, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventTool, Tool: "Bash", Chars: 7, Hash: validHash}},
		ports.WorkSessionEvent{Seq: 3, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventCompact, Trigger: "auto"}},
		ports.WorkSessionEvent{Seq: 4, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventTakeawayFeedback, Hash: validHash}},
	)
	if status, payload, _ := f.postEvents(t, token, session.ID, "k-good", good); status != http.StatusOK {
		t.Fatalf("valid events failed: %d %s", status, payload)
	}

	smuggleCases := map[string]ports.WorkSessionEvent{
		"hash on start":      {Seq: 10, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventStart, Hash: validHash}},
		"hash on compact":    {Seq: 11, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventCompact, Hash: validHash}},
		"short hash":         {Seq: 12, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventPrompt, Hash: "sha256:abcd"}},
		"uppercase hex hash": {Seq: 13, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventPrompt, Hash: "sha256:" + strings.Repeat("A", 64)}},
		"non-hex hash":       {Seq: 14, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventTool, Tool: "Bash", Hash: "sha256:" + strings.Repeat("z", 64)}},
		"tool on prompt":     {Seq: 15, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventPrompt, Tool: "smuggled text"}},
		"tool on start":      {Seq: 16, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventStart, Tool: "smuggled"}},
		"trigger on tool":    {Seq: 17, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventTool, Tool: "Bash", Trigger: "smuggled"}},
		"trigger on prompt":  {Seq: 18, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventPrompt, Trigger: "smuggled"}},
		"text at metadata":   {Seq: 19, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventPrompt, Text: "smuggled"}},
		"target at metadata": {Seq: 20, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventTool, Tool: "Bash", Target: "smuggled"}},
		"output at metadata": {Seq: 21, SessionEvent: domain.SessionEvent{At: sessionStart, Kind: domain.SessionEventTool, Tool: "Bash", Output: "smuggled"}},
	}
	for name, ev := range smuggleCases {
		status, payload, _ := f.postEvents(t, token, session.ID, "k-"+strings.ReplaceAll(name, " ", "-"), eventBatch(t, ev))
		if status != http.StatusBadRequest {
			t.Errorf("%s: status = %d %s, want 400", name, status, payload)
		}
	}
}

func TestSessionTranscriptConcurrentUploads(t *testing.T) {
	dir := t.TempDir()
	f := newSessionFixture(t, func(cfg *Config) {
		cfg.TranscriptDir = dir
		cfg.capturePolicyHook = func(*http.Request) CapturePolicy {
			return CapturePolicy{Level: domain.CaptureFull, TranscriptUpload: true}
		}
	})
	full := sessionRecord(t, sessionNativeOne, machineA)
	full.Capture = domain.CaptureFull
	f.put(t, f.tokens["member-a"], full, nil, http.StatusCreated)

	const workers = 8
	start := make(chan struct{})
	statuses := make([]int, workers)
	bodies := make([]string, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			payload := gzipBytes(t, []byte(`{"worker":`+strconv.Itoa(i)+`}`+"\n"))
			<-start
			status, respBody, _ := f.raw(t, http.MethodPost, "/v1/sessions/"+full.ID+"/transcript", f.tokens["member-a"],
				map[string]string{"Content-Type": "application/gzip"}, payload)
			statuses[i], bodies[i] = status, string(respBody)
		}()
	}
	close(start)
	wg.Wait()

	for i, status := range statuses {
		if status != http.StatusCreated && status != http.StatusOK {
			t.Fatalf("worker %d: status = %d body = %s", i, status, bodies[i])
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != full.ID+".jsonl.gz" {
		t.Fatalf("transcript dir = %v, %v", entries, err)
	}
}

func TestSessionPreClaimingAndCrossProjectOracle(t *testing.T) {
	f := newSessionFixture(t, nil)
	// Create a restricted project readable/writable only by member, and an open project.
	f.do(t, http.MethodPost, "/v1/projects", map[string]any{"id": "secret-proj", "name": "Secret"}, f.sessions["admin"].AccessToken, http.StatusCreated)
	f.do(t, http.MethodPut, "/v1/projects/secret-proj/members/"+f.users["member"].ID, map[string]any{"role": "maintainer"}, f.sessions["admin"].AccessToken, http.StatusCreated)
	f.do(t, http.MethodPost, "/v1/projects", map[string]any{"id": "open-proj", "name": "Open"}, f.sessions["admin"].AccessToken, http.StatusCreated)

	// Member starts a private session in secret-proj.
	secretSess := sessionRecord(t, "native-secret", machineA)
	secretSess.ProjectID = "secret-proj"
	secretSess.ID = newSessionID(t, "native-secret", machineA)
	f.put(t, f.tokens["member-a"], secretSess, nil, http.StatusCreated)

	// User "other" tries to create notes in open-proj naming secretSess's native id and session id:
	// must succeed (201), NOT leak 403 session_not_owned across projects.
	for _, ref := range []string{"native-secret", secretSess.ID} {
		f.do(t, http.MethodPost, "/v1/projects/open-proj/notes", map[string]any{
			"title": "cross project", "body": "b", "provenance": map[string]any{"session": ref, "harness": "claude"},
		}, f.sessions["other"].AccessToken, http.StatusCreated)
	}

	// Same-project attribution to another user's session still returns 403 session_not_owned.
	demoSess := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], demoSess, map[string]any{"visibility": "project"}, http.StatusCreated)
	denied := f.do(t, http.MethodPost, "/v1/projects/"+sessionProject+"/notes", map[string]any{
		"title": "same project", "body": "b", "provenance": map[string]any{"session": demoSess.ID, "harness": "claude"},
	}, f.sessions["other"].AccessToken, http.StatusForbidden)
	requireSessionCode(t, http.StatusForbidden, denied, http.StatusForbidden, "session_not_owned")

	// Pre-claiming: "other" creates a record in demo naming an unknown session id before "member" creates it.
	preClaimed := sessionRecord(t, "native-preclaim", machineA)
	f.do(t, http.MethodPost, "/v1/projects/"+sessionProject+"/notes", map[string]any{
		"title": "preclaimed", "body": "b", "visibility": "project",
		"provenance": map[string]any{"session": preClaimed.ID, "harness": "claude"},
	}, f.sessions["other"].AccessToken, http.StatusCreated)
	f.put(t, f.tokens["member-a"], preClaimed, map[string]any{"visibility": "project"}, http.StatusCreated)
	f.do(t, http.MethodPost, "/v1/projects/"+sessionProject+"/notes", map[string]any{
		"title": "real owner note", "body": "b", "visibility": "project",
		"provenance": map[string]any{"session": preClaimed.ID, "harness": "claude"},
	}, f.sessions["member"].AccessToken, http.StatusCreated)

	var listed struct {
		Items []ports.SessionRecordRef `json:"items"`
	}
	raw := f.do(t, http.MethodGet, "/v1/sessions/"+preClaimed.ID+"/records", nil, f.sessions["member"].AccessToken, http.StatusOK)
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Items) != 1 || listed.Items[0].Title != "real owner note" || listed.Items[0].CreatedBy != f.users["member"].ID {
		t.Fatalf("records = %+v, want only owner's record", listed.Items)
	}
}

func TestSessionEventsIdempotencyCacheAndConflict(t *testing.T) {
	f := newSessionFixture(t, nil)
	session := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], session, nil, http.StatusCreated)
	// Fill the session to MaxWorkSessionEvents so the next batch is completely dropped.
	var fill []ports.WorkSessionEvent
	for seq := int64(1); seq <= ports.MaxWorkSessionEvents; seq++ {
		fill = append(fill, toolEvent(seq))
	}
	if _, err := f.store.AppendWorkSessionEvents(context.Background(), session.ID, fill); err != nil {
		t.Fatal(err)
	}

	droppedBatch := eventBatch(t, toolEvent(ports.MaxWorkSessionEvents+1))
	status, first, headers := f.postEvents(t, f.tokens["member-a"], session.ID, "k-drop", droppedBatch)
	if status != http.StatusOK || !strings.Contains(string(first), `"dropped":1`) || headers.Get(IdempotentReplayHeader) != "" {
		t.Fatalf("first dropped = %d %s %v", status, first, headers)
	}
	// Replay of a completely dropped batch returns the stored response + Idempotent-Replay: true.
	status, replay, headers := f.postEvents(t, f.tokens["member-a"], session.ID, "k-drop", droppedBatch)
	if status != http.StatusOK || string(replay) != string(first) || headers.Get(IdempotentReplayHeader) != "true" {
		t.Fatalf("replay dropped = %d %s %v", status, replay, headers)
	}
	// Reusing the same Idempotency-Key with a different body returns 409 idempotency_conflict.
	otherBatch := eventBatch(t, toolEvent(ports.MaxWorkSessionEvents+2))
	status, conflict, _ := f.postEvents(t, f.tokens["member-a"], session.ID, "k-drop", otherBatch)
	requireSessionCode(t, status, conflict, http.StatusConflict, idempotencyConflictCode)

	// After TTL (15m) the key expires and can be reused.
	f.clock.Advance(16 * time.Minute)
	status, _, headers = f.postEvents(t, f.tokens["member-a"], session.ID, "k-drop", otherBatch)
	if status != http.StatusOK || headers.Get(IdempotentReplayHeader) != "" {
		t.Fatalf("after TTL = %d %v", status, headers)
	}
}

func TestPrivateReadHookPanicFailsClosed(t *testing.T) {
	f := newSessionFixture(t, func(cfg *Config) {
		cfg.privateReadHook = func(*http.Request, privateReadAction, []privateRead) error {
			panic("audit sink exploded")
		}
	})
	own := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], own, nil, http.StatusCreated)

	// Admin reads another user's private session: the panic is recovered and
	// the unaudited private read is refused (S4 WP6: fail closed).
	f.do(t, http.MethodGet, "/v1/sessions", nil, f.sessions["admin"].AccessToken, http.StatusServiceUnavailable)
	f.do(t, http.MethodGet, "/v1/sessions/"+own.ID, nil, f.sessions["admin"].AccessToken, http.StatusServiceUnavailable)
	// The owner's own reads never reach the hook.
	items := decodeWorkSessions(t, f.do(t, http.MethodGet, "/v1/sessions", nil, f.sessions["member"].AccessToken, http.StatusOK))
	if len(items) != 1 || items[0].ID != own.ID {
		t.Fatalf("owner list = %+v", items)
	}
	if !strings.Contains(f.logs.String(), "private read hook panicked") {
		t.Fatalf("expected panic log, got %s", f.logs.String())
	}
}

func TestAdminProjectLimitedTokenFiltersSessionsBeforeLimit(t *testing.T) {
	f := newSessionFixture(t, nil)
	f.do(t, http.MethodPost, "/v1/projects", map[string]any{"id": "other-proj", "name": "Other"}, f.sessions["admin"].AccessToken, http.StatusCreated)

	olderAllowed := sessionRecord(t, "native-allowed", machineA)
	olderAllowed.ProjectID = sessionProject
	f.put(t, f.tokens["member-a"], olderAllowed, nil, http.StatusCreated)

	// Create newer sessions in other-proj.
	for i := range 3 {
		s := sessionRecord(t, "native-disallowed-"+strconv.Itoa(i), machineA)
		s.ProjectID = "other-proj"
		s.StartedAt = sessionStart.Add(time.Duration(i+1) * time.Hour)
		s.ID = func() string {
			id, _ := domain.NewSessionID("claude", s.NativeID, machineA, s.StartedAt)
			return id
		}()
		f.put(t, f.tokens["member-a"], s, nil, http.StatusCreated)
	}

	// Mint a project-limited admin token restricted to sessionProject ("demo").
	tokPayload := f.do(t, http.MethodPost, "/v1/tokens", map[string]any{
		"name": "scoped-admin", "scopes": []string{"admin"}, "projectIds": []string{sessionProject},
	}, f.sessions["admin"].AccessToken, http.StatusCreated)
	var tokResp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(tokPayload, &tokResp); err != nil {
		t.Fatal(err)
	}
	items := decodeWorkSessions(t, f.do(t, http.MethodGet, "/v1/sessions?limit=1", nil, tokResp.Token, http.StatusOK))
	if len(items) != 1 || items[0].ID != olderAllowed.ID {
		t.Fatalf("project-limited admin list = %+v, want %s", items, olderAllowed.ID)
	}
}

func TestOpenAPISessionFixes(t *testing.T) {
	var spec struct {
		Components struct {
			Schemas struct {
				WorkSession struct {
					Properties struct {
						Capture struct {
							Enum []string `json:"enum"`
						} `json:"capture"`
					} `json:"properties"`
				} `json:"WorkSession"`
			} `json:"schemas"`
		} `json:"components"`
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(openAPISpec, &spec); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(spec.Components.Schemas.WorkSession.Properties.Capture.Enum, "excerpt") {
		t.Fatalf("WorkSession.capture.enum = %v, want excerpt", spec.Components.Schemas.WorkSession.Properties.Capture.Enum)
	}
	type opSpec struct {
		Description string `json:"description"`
		Responses   map[string]struct {
			Description string `json:"description"`
		} `json:"responses"`
	}
	var transcriptPost, eventsPost opSpec
	if err := json.Unmarshal(spec.Paths["/v1/sessions/{id}/transcript"]["post"], &transcriptPost); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(spec.Paths["/v1/sessions/{id}/events"]["post"], &eventsPost); err != nil {
		t.Fatal(err)
	}
	transcript400 := transcriptPost.Responses["400"].Description
	if !strings.Contains(transcript400, "transcript_not_gzip") {
		t.Fatalf("transcript 400 = %q, want transcript_not_gzip", transcript400)
	}
	if !strings.Contains(eventsPost.Description, "capturePolicy") {
		t.Fatalf("events description = %q, want capturePolicy", eventsPost.Description)
	}
}
