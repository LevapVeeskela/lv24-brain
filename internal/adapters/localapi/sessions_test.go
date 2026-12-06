package localapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	fakeSessionID      = "ses-2026-12-06-claude-3fa9c1d2e4b5a601"
	fakeOtherSessionID = "ses-2026-12-05-codex-00000000000000ab"
	sessionTestMachine = "01jdxk2m3n4p5q6r7s8t9v0w1x"
)

var sessionTestStart = time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)

// fakeSessions is the session use-case double; it records the app requests.
type fakeSessions struct {
	sessions map[string]domain.Session
	events   []domain.SessionEvent
	err      error

	lastList   app.SessionListOptions
	lastGet    [2]string
	lastEvents app.SessionEventsOptions
}

func newFakeSessions() *fakeSessions {
	return &fakeSessions{sessions: map[string]domain.Session{
		fakeSessionID: {
			ID: fakeSessionID, ProjectID: "brain", SchemaVersion: 1, Harness: "claude", NativeID: "n-1",
			Machine: "host-a", MachineID: sessionTestMachine, Status: domain.SessionOpen, StartedAt: sessionTestStart,
			Counters: domain.SessionCounters{Prompts: 2, ToolCalls: 3}, Capture: domain.CaptureMetadata,
			UpdatedAt: sessionTestStart, Summary: "brain summary",
		},
		fakeOtherSessionID: {
			ID: fakeOtherSessionID, ProjectID: "other", SchemaVersion: 1, Harness: "codex", NativeID: "n-2",
			Machine: "host-b", MachineID: sessionTestMachine, Status: domain.SessionClosed,
			StartedAt: sessionTestStart.Add(-24 * time.Hour), EndedAt: sessionTestStart.Add(-23 * time.Hour),
			Capture: domain.CaptureMetadata, UpdatedAt: sessionTestStart.Add(-23 * time.Hour),
		},
	}, events: []domain.SessionEvent{
		{At: sessionTestStart, Kind: domain.SessionEventStart},
		{At: sessionTestStart.Add(time.Minute), Kind: domain.SessionEventStop},
	}}
}

func (f *fakeSessions) ListSessions(_ context.Context, opts app.SessionListOptions) (app.SessionListResult, error) {
	f.lastList = opts
	if f.err != nil {
		return app.SessionListResult{}, f.err
	}
	all := []domain.Session{f.sessions[fakeSessionID], f.sessions[fakeOtherSessionID]}
	result := app.SessionListResult{Total: len(all)}
	offset := 0
	if opts.Cursor != "" {
		_, _ = fmt.Sscan(opts.Cursor, &offset)
	}
	end := min(offset+opts.Limit, len(all))
	result.Sessions = all[offset:end]
	if end < len(all) {
		result.NextCursor = fmt.Sprint(end)
	}
	return result, nil
}

func (f *fakeSessions) GetSession(_ context.Context, projectID, id string) (domain.Session, error) {
	f.lastGet = [2]string{projectID, id}
	if f.err != nil {
		return domain.Session{}, f.err
	}
	session, ok := f.sessions[id]
	if !ok {
		return domain.Session{}, fmt.Errorf("session %s: %w", id, domain.ErrNotFound)
	}
	return session, nil
}

func (f *fakeSessions) SessionEvents(ctx context.Context, opts app.SessionEventsOptions) (app.SessionEventsResult, error) {
	f.lastEvents = opts
	session, err := f.GetSession(ctx, opts.ProjectID, opts.ID)
	if err != nil {
		return app.SessionEventsResult{}, err
	}
	return app.SessionEventsResult{Session: session, Events: f.events}, nil
}

func sessionFixture(t *testing.T) (*testFixture, *fakeSessions) {
	t.Helper()
	fixture := newFixture(t)
	sessions := newFakeSessions()
	fixture.handler.opts.Sessions = sessions
	return fixture, sessions
}

func TestSessionRoutesListAndPage(t *testing.T) {
	fixture, sessions := sessionFixture(t)

	first := request(fixture, http.MethodGet, "/v1/sessions?limit=1&harness=claude&status=open&machine=host-a&since=7d", "", nil)

	if first.Code != http.StatusOK {
		t.Fatalf("list = %d %s", first.Code, first.Body.String())
	}
	page := decodeMap(t, first.Body.String())
	items := page["items"].([]any)
	if len(items) != 1 || page["total"] != float64(2) || page["next_cursor"] == nil || page["problems"] == nil {
		t.Fatalf("page = %v", page)
	}
	row := items[0].(map[string]any)
	if row["id"] != fakeSessionID || row["ended_at"] != nil || row["counters"].(map[string]any)["tool_calls"] != float64(3) {
		t.Fatalf("row = %v", row)
	}
	if _, has := row["summary"]; has {
		t.Fatalf("list row carries the summary: %v", row)
	}
	opts := sessions.lastList
	if opts.Harness != "claude" || opts.Status != domain.SessionOpen || opts.Machine != "host-a" || opts.Since.IsZero() || opts.Limit != 1 {
		t.Fatalf("list options = %+v", opts)
	}

	next := request(fixture, http.MethodGet, "/v1/sessions?limit=1&harness=claude&status=open&machine=host-a&since=7d&cursor="+page["next_cursor"].(string), "", nil)
	if next.Code != http.StatusOK || sessions.lastList.Cursor != "1" {
		t.Fatalf("second page = %d %s (%+v)", next.Code, next.Body.String(), sessions.lastList)
	}
	foreign := request(fixture, http.MethodGet, "/v1/sessions?limit=1&harness=codex&cursor="+page["next_cursor"].(string), "", nil)
	if foreign.Code != http.StatusBadRequest {
		t.Fatalf("cursor of another query = %d", foreign.Code)
	}
	for _, query := range []string{"limit=0", "limit=201", "since=soon"} {
		if got := request(fixture, http.MethodGet, "/v1/sessions?"+query, "", nil); got.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d", query, got.Code)
		}
	}
}

func TestSessionRoutesGetAndValidateIDs(t *testing.T) {
	fixture, sessions := sessionFixture(t)

	got := request(fixture, http.MethodGet, "/v1/sessions/"+fakeSessionID+"?project=brain", "", nil)

	if got.Code != http.StatusOK {
		t.Fatalf("get = %d %s", got.Code, got.Body.String())
	}
	row := decodeMap(t, got.Body.String())["session"].(map[string]any)
	if row["summary"] != "brain summary" || row["path"] != "projects/brain/sessions/"+fakeSessionID+".md" {
		t.Fatalf("row = %v", row)
	}
	if sessions.lastGet != [2]string{"brain", fakeSessionID} {
		t.Fatalf("get request = %v", sessions.lastGet)
	}
	if missing := request(fixture, http.MethodGet, "/v1/sessions/ses-2026-12-06-claude-ffffffffffffffff", "", nil); missing.Code != http.StatusNotFound {
		t.Fatalf("unknown id = %d", missing.Code)
	}
	sessions.lastGet = [2]string{}
	for path, want := range map[string]int{
		"/v1/sessions/not-a-session":                      http.StatusBadRequest,
		"/v1/sessions/ses-2026-12-06-claude-..%2Fx":       http.StatusNotFound,
		"/v1/sessions/..":                                 http.StatusNotFound,
		"/v1/sessions/%2e%2e/events":                      http.StatusNotFound,
		"/v1/sessions/ses-2026-12-06-claude-ab%5Cx":       http.StatusBadRequest,
		"/v1/sessions/" + fakeSessionID + "/transcript":   http.StatusNotFound,
		"/v1/sessions/" + fakeSessionID + "/events/extra": http.StatusNotFound,
	} {
		if got := request(fixture, http.MethodGet, path, "", nil); got.Code != want {
			t.Errorf("%s = %d, want %d", path, got.Code, want)
		}
	}
	if sessions.lastGet != [2]string{} {
		t.Fatalf("an invalid id reached the service: %v", sessions.lastGet)
	}
	if post := request(fixture, http.MethodPost, "/v1/sessions", "{}", nil); post.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d", post.Code)
	}
	if del := request(fixture, http.MethodDelete, "/v1/sessions/"+fakeSessionID, "", nil); del.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE = %d", del.Code)
	}
}

func TestSessionRoutesEventsPage(t *testing.T) {
	fixture, _ := sessionFixture(t)

	first := request(fixture, http.MethodGet, "/v1/sessions/"+fakeSessionID+"/events?limit=1", "", nil)

	page := decodeMap(t, first.Body.String())
	if first.Code != http.StatusOK || page["session_id"] != fakeSessionID || page["capture"] != "metadata" ||
		page["total"] != float64(2) || len(page["items"].([]any)) != 1 || page["next_cursor"] == nil {
		t.Fatalf("events = %d %v", first.Code, page)
	}
	second := decodeMap(t, request(fixture, http.MethodGet,
		"/v1/sessions/"+fakeSessionID+"/events?limit=1&cursor="+page["next_cursor"].(string), "", nil).Body.String())
	items := second["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["kind"] != "stop" || second["next_cursor"] != nil {
		t.Fatalf("second page = %v", second)
	}
}

func TestSessionRoutesHonourTheAllowlist(t *testing.T) {
	fixture, sessions := sessionFixture(t)
	fixture.handler.opts.ProjectAllowlist = []string{"brain"}

	if got := request(fixture, http.MethodGet, "/v1/sessions/"+fakeOtherSessionID, "", nil); got.Code != http.StatusNotFound {
		t.Fatalf("session outside the allowlist = %d %s", got.Code, got.Body.String())
	}
	if got := request(fixture, http.MethodGet, "/v1/sessions/"+fakeOtherSessionID+"/events", "", nil); got.Code != http.StatusNotFound {
		t.Fatalf("events outside the allowlist = %d", got.Code)
	}
	if got := request(fixture, http.MethodGet, "/v1/sessions", "", nil); got.Code != http.StatusOK || sessions.lastList.ProjectID != "brain" {
		t.Fatalf("unscoped list = %d (%+v)", got.Code, sessions.lastList)
	}
	if got := request(fixture, http.MethodGet, "/v1/sessions?project=other", "", nil); got.Code != http.StatusBadRequest {
		t.Fatalf("list of another project = %d", got.Code)
	}
	fixture.handler.opts.ProjectAllowlist = []string{"brain", "other"}
	if got := request(fixture, http.MethodGet, "/v1/sessions", "", nil); got.Code != http.StatusBadRequest {
		t.Fatalf("all-projects list under a wide allowlist = %d", got.Code)
	}
}

func TestSessionRoutesUnavailableAndUnsupported(t *testing.T) {
	fixture := newFixture(t)
	if got := request(fixture, http.MethodGet, "/v1/sessions", "", nil); got.Code != http.StatusInternalServerError ||
		!strings.Contains(got.Body.String(), "unavailable") {
		t.Fatalf("without a service = %d %s", got.Code, got.Body.String())
	}
	if got := request(fixture, http.MethodGet, "/v1/sessions", "", func(r *http.Request) { r.Header.Del("Authorization") }); got.Code != http.StatusUnauthorized {
		t.Fatalf("without a token = %d", got.Code)
	}
	fixture, sessions := sessionFixture(t)
	sessions.err = fmt.Errorf("session records: %w (local and git mode only)", domain.ErrUnsupported)
	for _, path := range []string{"/v1/sessions", "/v1/sessions/" + fakeSessionID, "/v1/sessions/" + fakeSessionID + "/events"} {
		got := request(fixture, http.MethodGet, path, "", nil)
		if got.Code != http.StatusBadRequest || !strings.Contains(got.Body.String(), `"unsupported"`) {
			t.Fatalf("server mode %s = %d %s", path, got.Code, got.Body.String())
		}
	}
}

// sessionAppService binds a real app to a real event log, as the composition
// layer does.
type sessionAppService struct {
	*app.App
	log ports.SessionEventLog
}

func (s sessionAppService) SessionEvents(ctx context.Context, opts app.SessionEventsOptions) (app.SessionEventsResult, error) {
	return s.ReadSessionEvents(ctx, s.log, opts)
}

func TestSessionEventsAtMetadataHoldNoPromptOrCommandText(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutProject(ctx, domain.Project{ID: "brain", Name: "Brain", Kind: domain.ProjectKindOther}); err != nil {
		t.Fatal(err)
	}
	session, _, err := store.CreateSession(ctx, domain.Session{
		ProjectID: "brain", Harness: "claude", NativeID: "n-1", Machine: "host-a", MachineID: sessionTestMachine,
		StartedAt: sessionTestStart, Capture: domain.CaptureMetadata,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Mode, cfg.DataDir = config.ModeLocal, dataDir
	log := fsstore.NewSessionLog(dataDir)
	recorder := app.NewSessionEvents(log, nil, config.CaptureConfig{Level: domain.CaptureMetadata}, nil)
	const prompt, command = "kiwi plan for the secret rollout", "rm -rf ./kiwi-build"
	failed := false
	for _, event := range []domain.SessionEvent{
		{Kind: domain.SessionEventPrompt, Text: prompt},
		{Kind: domain.SessionEventTool, Tool: "Bash", Target: command, OK: &failed, Output: "kiwi failure output"},
	} {
		if err := recorder.Record(ctx, session.ID, event); err != nil {
			t.Fatal(err)
		}
	}
	fixture := newFixture(t)
	fixture.handler.opts.Sessions = sessionAppService{App: app.New(cfg, app.Dependencies{Store: store, Sessions: store}), log: log}

	got := request(fixture, http.MethodGet, "/v1/sessions/"+session.ID+"/events", "", nil)

	if got.Code != http.StatusOK {
		t.Fatalf("events = %d %s", got.Code, got.Body.String())
	}
	body := got.Body.String()
	if strings.Contains(body, "kiwi") || strings.Contains(body, `"text"`) || strings.Contains(body, `"target"`) {
		t.Fatalf("metadata events leak text: %s", body)
	}
	page := decodeMap(t, body)
	if page["total"] != float64(2) || page["capture"] != "metadata" {
		t.Fatalf("page = %v", page)
	}
	if list := request(fixture, http.MethodGet, "/v1/sessions?project=brain", "", nil); list.Code != http.StatusOK ||
		!strings.Contains(list.Body.String(), session.ID) {
		t.Fatalf("real list = %d %s", list.Code, list.Body.String())
	}
}
