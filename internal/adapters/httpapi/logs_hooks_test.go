package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// GET /v1/logs, GET /v1/logs/stream and GET /v1/hooks/health (S4 §10).
// The ring itself is tested in internal/server; fakeLogs stands in here.

type fakeLogs struct {
	mu      sync.Mutex
	entries []LogEntry
	subs    []chan LogEntry
	evicted int
	epoch   string
}

// evict drops the n oldest records, as a full ring does.
func (f *fakeLogs) evict(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries = f.entries[n:]
	f.evicted += n
}

func (f *fakeLogs) add(level slog.Level, msg string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := LogEntry{Seq: int64(f.evicted + len(f.entries) + 1), Time: at, Level: level.String(), Message: msg}
	f.entries = append(f.entries, entry)
	for _, sub := range f.subs {
		sub <- entry
	}
}

// setEpoch models a process restart's new ring name.
func (f *fakeLogs) setEpoch(epoch string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.epoch = epoch
}

// Epoch is the fake ring's epoch; tests may set it to model a restart.
func (f *fakeLogs) Epoch() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.epoch == "" {
		return "fakeepoch1"
	}
	return f.epoch
}

func (f *fakeLogs) Window() (int64, int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.entries) == 0 {
		return 0, 0
	}
	return f.entries[0].Seq, f.entries[len(f.entries)-1].Seq
}

func (f *fakeLogs) Logs(filter LogFilter) []LogEntry {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []LogEntry
	if filter.Oldest {
		for _, entry := range f.entries {
			if filter.Matches(entry) && (filter.Limit == 0 || len(out) < filter.Limit) {
				out = append(out, entry)
			}
		}
		return out
	}
	for i := len(f.entries) - 1; i >= 0 && (filter.Limit == 0 || len(out) < filter.Limit); i-- {
		if filter.Matches(f.entries[i]) {
			out = append([]LogEntry{f.entries[i]}, out...)
		}
	}
	return out
}

func (f *fakeLogs) Subscribe() (<-chan LogEntry, func() int64, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sub := make(chan LogEntry, 16)
	f.subs = append(f.subs, sub)
	return sub, func() int64 { return 0 }, func() {}
}

func (f *fakeLogs) subscribers() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.subs)
}

func decodeLogItems(t *testing.T, payload []byte) []LogEntry {
	t.Helper()
	var body struct {
		Items []LogEntry `json:"items"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("decode logs: %v; %s", err, payload)
	}
	return body.Items
}

func TestLogsNeedAuditReadAndFilter(t *testing.T) {
	// Arrange
	logs := &fakeLogs{}
	base := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	logs.add(slog.LevelDebug, "debug detail", base)
	logs.add(slog.LevelInfo, "http request GET /v1/graph", base.Add(time.Minute))
	logs.add(slog.LevelWarn, "readiness check failed", base.Add(2*time.Minute))
	logs.add(slog.LevelError, "connector run failed", base.Add(3*time.Minute))
	f := newMachineFixtureWith(t, func(cfg *Config) { cfg.Logs = logs })
	admin := f.sessions["admin"].AccessToken
	machine := f.enroll(t, "member", machineA).Token
	readOnly, _ := mintToken(t, aclFixture{url: f.ts.URL}, admin, map[string]any{"scopes": []string{"read"}}, http.StatusCreated)
	// Act + Assert: capability audit.read (admin role and admin scope).
	f.do(t, http.MethodGet, "/v1/logs", nil, f.sessions["member"].AccessToken, http.StatusForbidden)
	f.do(t, http.MethodGet, "/v1/logs", nil, machine, http.StatusForbidden)
	f.do(t, http.MethodGet, "/v1/logs", nil, readOnly, http.StatusForbidden)
	f.do(t, http.MethodGet, "/v1/logs", nil, "", http.StatusUnauthorized)
	if items := decodeLogItems(t, f.do(t, http.MethodGet, "/v1/logs", nil, admin, http.StatusOK)); len(items) != 3 || items[0].Seq != 2 {
		t.Fatalf("default (info+) = %+v", items)
	}
	cases := map[string][]int64{
		"?level=debug":                    {1, 2, 3, 4},
		"?level=warn":                     {3, 4},
		"?level=error&limit=5":            {4},
		"?q=v1/GRAPH":                     {2},
		"?since=2026-12-08T09:02:00Z":     {3, 4},
		"?level=debug&limit=2":            {3, 4},
		"?level=debug&q=nothing-matching": {},
	}
	for query, want := range cases {
		items := decodeLogItems(t, f.do(t, http.MethodGet, "/v1/logs"+query, nil, f.sessions["super"].AccessToken, http.StatusOK))
		got := []int64{}
		for _, item := range items {
			got = append(got, item.Seq)
		}
		if len(got) != len(want) || (len(want) > 0 && (got[0] != want[0] || got[len(got)-1] != want[len(want)-1])) {
			t.Fatalf("%s = %v, want %v", query, got, want)
		}
	}
	for _, query := range []string{"?level=trace", "?since=today", "?limit=0", "?limit=5001", "?q=" + strings.Repeat("x", 201)} {
		f.do(t, http.MethodGet, "/v1/logs"+query, nil, admin, http.StatusBadRequest)
	}
}

func TestLogsWithoutARingAnswer503(t *testing.T) {
	f := newMachineFixture(t)
	requireCode(t, f.do(t, http.MethodGet, "/v1/logs", nil, f.sessions["admin"].AccessToken, http.StatusServiceUnavailable), logsUnavailableCode)
	requireCode(t, f.do(t, http.MethodGet, "/v1/logs/stream", nil, f.sessions["admin"].AccessToken, http.StatusServiceUnavailable), logsUnavailableCode)
}

func TestLogStreamWithATicketReplaysAndFollows(t *testing.T) {
	// Arrange
	logs := &fakeLogs{}
	base := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	logs.add(slog.LevelInfo, "first", base)
	logs.add(slog.LevelInfo, "second", base)
	f := newMachineFixtureWith(t, func(cfg *Config) { cfg.Logs = logs })
	ticket := func(token string) string {
		var body struct {
			Ticket string `json:"ticket"`
		}
		if err := json.Unmarshal(f.do(t, http.MethodPost, "/v1/events/ticket", nil, token, http.StatusCreated), &body); err != nil {
			t.Fatal(err)
		}
		return body.Ticket
	}
	// A member's ticket opens nothing.
	resp, body := jsonRequest(t, http.MethodGet, f.ts.URL+"/v1/logs/stream?ticket="+ticket(f.sessions["member"].AccessToken), nil, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("member ticket = %d %s", resp.StatusCode, body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.ts.URL+"/v1/logs/stream?ticket="+ticket(f.sessions["admin"].AccessToken), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Last-Event-ID", "1")
	// Act
	stream, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Body.Close() }()
	if stream.StatusCode != http.StatusOK || !strings.HasPrefix(stream.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("stream = %d %v", stream.StatusCode, stream.Header)
	}
	for logs.subscribers() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	logs.add(slog.LevelDebug, "below the level", base)
	logs.add(slog.LevelWarn, "third", base)
	// Assert: the replay after id 1, then the live warn record.
	reader := bufio.NewReader(stream.Body)
	var ids []string
	for len(ids) < 2 {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read stream: %v (ids %v)", err, ids)
		}
		if id, ok := strings.CutPrefix(strings.TrimSpace(line), "id: "); ok {
			ids = append(ids, id)
		}
		if strings.Contains(line, "below the level") {
			t.Fatalf("filtered record streamed: %s", line)
		}
	}
	if ids[0] != "fakeepoch1:2" || ids[1] != "fakeepoch1:4" {
		t.Fatalf("ids = %v", ids)
	}
}

func decodeHookHealth(t *testing.T, payload []byte) []HookHealth {
	t.Helper()
	var body struct {
		Items      []HookHealth `json:"items"`
		StaleAfter string       `json:"staleAfter"`
	}
	if err := json.Unmarshal(payload, &body); err != nil || body.StaleAfter == "" {
		t.Fatalf("decode hook health: %v; %s", err, payload)
	}
	return body.Items
}

func TestHookHealthMemberSeesOwnMachines(t *testing.T) {
	// Arrange: member runs claude on A (now) and nothing on B; other runs C.
	rec := &readRecorder{reads: map[string][]privateRead{}}
	f := newSessionFixture(t, func(cfg *Config) { cfg.privateReadHook = rec.hook })
	own := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], own, nil, http.StatusCreated)
	theirs := sessionRecord(t, "native-theirs", sessionMachineC)
	f.put(t, f.tokens["other-c"], theirs, nil, http.StatusCreated)
	// Act
	items := decodeHookHealth(t, f.do(t, http.MethodGet, "/v1/hooks/health?userId="+f.users["other"].ID, nil, f.sessions["member"].AccessToken, http.StatusOK))
	f.clock.Advance(time.Hour)
	viaMachine := decodeHookHealth(t, f.do(t, http.MethodGet, "/v1/hooks/health?staleAfter=30m", nil, f.tokens["member-a"], http.StatusOK))
	// Assert: the userId of a member is ignored; only A and B.
	if len(items) != 2 || items[0].UserID != f.users["member"].ID || items[1].UserID != f.users["member"].ID {
		t.Fatalf("member items = %+v", items)
	}
	byID := map[string]HookHealth{}
	for _, item := range items {
		byID[item.MachineID] = item
	}
	a, b := byID[machineA], byID[machineB]
	if a.Stale || len(a.Harnesses) != 1 || a.Harnesses[0].Harness != "claude" || a.Harnesses[0].Sessions != 1 || a.LastEventAt.IsZero() {
		t.Fatalf("machine A = %+v", a)
	}
	if !b.Stale || !b.LastEventAt.IsZero() || len(b.Harnesses) != 0 {
		t.Fatalf("machine B = %+v", b)
	}
	// An hour later, staleAfter=30m makes A stale too (asked with its own
	// machine token).
	if len(viaMachine) != 2 || !viaMachine[0].Stale || !viaMachine[1].Stale {
		t.Fatalf("an hour later with staleAfter=30m = %+v", viaMachine)
	}
	if rec.total() != 0 {
		t.Fatalf("own reads reached the audit: %v", rec.reads)
	}
	for _, query := range []string{"?staleAfter=1s", "?staleAfter=721h", "?staleAfter=soon"} {
		f.do(t, http.MethodGet, "/v1/hooks/health"+query, nil, f.tokens["member-a"], http.StatusBadRequest)
	}
}

func TestHookHealthAdminIsAuditedAndFailsClosed(t *testing.T) {
	// Arrange
	rec := &readRecorder{reads: map[string][]privateRead{}}
	var failing atomic.Bool
	f := newSessionFixture(t, func(cfg *Config) {
		cfg.privateReadHook = func(r *http.Request, action privateReadAction, reads []privateRead) error {
			if failing.Load() {
				return errors.New("audit sink down")
			}
			return rec.hook(r, action, reads)
		}
	})
	admin := f.sessions["admin"].AccessToken
	// Act
	all := decodeHookHealth(t, f.do(t, http.MethodGet, "/v1/hooks/health", nil, admin, http.StatusOK))
	one := decodeHookHealth(t, f.do(t, http.MethodGet, "/v1/hooks/health?userId="+f.users["other"].ID, nil, admin, http.StatusOK))
	// Assert
	if len(all) != 3 || len(one) != 1 || one[0].MachineID != sessionMachineC {
		t.Fatalf("all = %+v; one = %+v", all, one)
	}
	if !rec.saw("GET /v1/hooks/health", machineA) || !rec.saw("GET /v1/hooks/health", sessionMachineC) {
		t.Fatalf("admin reads = %v", rec.reads)
	}
	for _, read := range rec.reads["GET /v1/hooks/health"] {
		if read.Kind != privateReadKindHookHealth || read.OwnerID == f.users["admin"].ID {
			t.Fatalf("read = %+v", read)
		}
	}
	failing.Store(true)
	requireCode(t, f.do(t, http.MethodGet, "/v1/hooks/health", nil, admin, http.StatusServiceUnavailable), "audit_unavailable")
	f.do(t, http.MethodGet, "/v1/hooks/health", nil, f.sessions["member"].AccessToken, http.StatusOK)
	// userId=me reads only the admin's own machines: no audit row is needed,
	// so the failing sink does not block it.
	for _, item := range decodeHookHealth(t, f.do(t, http.MethodGet, "/v1/hooks/health?userId=me", nil, admin, http.StatusOK)) {
		if item.UserID != f.users["admin"].ID {
			t.Fatalf("userId=me returned %+v", item)
		}
	}
}

func TestHookHealthProjectLimitedTokenCountsAllowedSessionsOnly(t *testing.T) {
	// Arrange: the member's session sits in demo; its token is limited to
	// another project.
	f := newSessionFixture(t, nil)
	f.do(t, http.MethodPost, "/v1/projects", map[string]any{"id": "elsewhere", "name": "Elsewhere"}, f.sessions["admin"].AccessToken, http.StatusCreated)
	own := sessionRecord(t, sessionNativeOne, machineA)
	f.put(t, f.tokens["member-a"], own, nil, http.StatusCreated)
	limited, _ := mintToken(t, aclFixture{url: f.ts.URL}, f.sessions["member"].AccessToken, map[string]any{"projectIds": []string{"elsewhere"}}, http.StatusCreated)
	// Act
	items := decodeHookHealth(t, f.do(t, http.MethodGet, "/v1/hooks/health", nil, limited, http.StatusOK))
	// Assert
	for _, item := range items {
		if len(item.Harnesses) != 0 {
			t.Fatalf("a session outside the token's projects counted: %+v", item)
		}
	}
	if len(items) != 2 || items[0].Status != domain.MachineActive {
		t.Fatalf("items = %+v", items)
	}
}

func TestOpenAPIDocumentsGraphLogsAndHookHealth(t *testing.T) {
	ts, _, _ := newTestServer(t, nil)
	resp, payload := jsonRequest(t, http.MethodGet, ts.URL+"/openapi.json", nil, "")
	requireStatus(t, resp, payload, http.StatusOK)
	var spec struct {
		Paths      map[string]map[string]any `json:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(payload, &spec); err != nil {
		t.Fatalf("decode spec: %v", err)
	}
	for _, path := range []string{"/v1/graph", "/v1/logs", "/v1/logs/stream", "/v1/hooks/health"} {
		if _, ok := spec.Paths[path]["get"]; !ok {
			t.Errorf("openapi lacks GET %s", path)
		}
	}
	for _, schema := range []string{"LogEntry", "HookHealth"} {
		if spec.Components.Schemas[schema] == nil {
			t.Errorf("openapi lacks schema %s", schema)
		}
	}
}
