package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const (
	sessionAlphaID = "ses-2026-12-06-claude-3fa9c1d2e4b5a601"
	sessionBetaID  = "ses-2026-12-05-codex-00000000000000ab"
	// sessionPlantedText is summary-free event text the backend never returns;
	// the test asserts it reaches no answer.
	sessionPlantedText = "planted prompt text kiwi"
)

// sessionFake is a Backend plus SessionBackend backed by two sessions.
type sessionFake struct {
	fakeBackend
	sessions map[string]domain.Session
	lists    []SessionListQuery
	current  []string
	err      error
}

func newSessionFake() *sessionFake {
	started := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	return &sessionFake{sessions: map[string]domain.Session{
		sessionAlphaID: {
			ID: sessionAlphaID, ProjectID: "alpha", SchemaVersion: 1, Harness: "claude", NativeID: "n-1",
			Machine: "host-a", MachineID: "01jdxk2m3n4p5q6r7s8t9v0w1x", Status: domain.SessionOpen,
			StartedAt: started, Counters: domain.SessionCounters{Prompts: 2, ToolCalls: 3},
			Capture: domain.CaptureMetadata, UpdatedAt: started, Summary: "alpha summary",
		},
		sessionBetaID: {
			ID: sessionBetaID, ProjectID: "beta", SchemaVersion: 1, Harness: "codex", NativeID: "n-2",
			Machine: "host-b", MachineID: "01jdxk2m3n4p5q6r7s8t9v0w2y", Status: domain.SessionClosed,
			StartedAt: started.Add(-24 * time.Hour), EndedAt: started.Add(-23 * time.Hour),
			EndReason: "exit", Capture: domain.CaptureMetadata, UpdatedAt: started.Add(-23 * time.Hour),
		},
	}}
}

func (f *sessionFake) ListSessions(_ context.Context, in SessionListQuery) (SessionList, error) {
	f.lists = append(f.lists, in)
	if f.err != nil {
		return SessionList{}, f.err
	}
	var out []domain.Session
	for _, id := range []string{sessionAlphaID, sessionBetaID} {
		session := f.sessions[id]
		if (in.ProjectID == "" || session.ProjectID == in.ProjectID) && (in.Harness == "" || session.Harness == in.Harness) {
			out = append(out, session)
		}
	}
	list := SessionList{Total: len(out)}
	if len(out) > in.Limit {
		out, list.NextCursor = out[:in.Limit], fmt.Sprint(in.Limit)
	}
	list.Sessions = out
	return list, nil
}

func (f *sessionFake) GetSession(_ context.Context, id string) (domain.Session, error) {
	if f.err != nil {
		return domain.Session{}, f.err
	}
	session, ok := f.sessions[id]
	if !ok {
		return domain.Session{}, fmt.Errorf("session %s: %w", id, domain.ErrNotFound)
	}
	return session, nil
}

func (f *sessionFake) CurrentSession(_ context.Context, projectID string) (domain.Session, bool, error) {
	f.current = append(f.current, projectID)
	if f.err != nil {
		return domain.Session{}, false, f.err
	}
	for _, session := range f.sessions {
		if session.ProjectID == projectID && session.Status == domain.SessionOpen {
			return session, true, nil
		}
	}
	return domain.Session{}, false, nil
}

func TestSessionToolIsReadOnlyAndListedEverywhere(t *testing.T) {
	backend := newSessionFake()
	if !policyTools(t, backend, Policy{})["brain_session"] {
		t.Fatal("brain_session is not listed")
	}
	if !policyTools(t, backend, Policy{ReadOnly: true})["brain_session"] {
		t.Fatal("a read-only server dropped brain_session")
	}
	spec := findSpec(t, Catalog("test-version", DefaultProfile()), "brain_session")
	if spec.Annotations.ReadOnlyHint != true || spec.Annotations.DestructiveHint {
		t.Fatalf("annotations = %+v", spec.Annotations)
	}
	for _, profile := range []string{ProfileEngram, ProfileCodegraph, ProfileGraphify} {
		for _, entry := range Catalog("test-version", mustProfile(t, profile)) {
			if entry.Name == "brain_session" {
				t.Fatalf("migration profile %s lists brain_session", profile)
			}
		}
	}
}

func TestSessionListFiltersAndPages(t *testing.T) {
	backend := newSessionFake()

	result := toolCall(t, backend, "brain_session", `{"action":"list","harness":"claude","since":"7d","limit":1}`)

	out := structured(t, result)
	rows := out["sessions"].([]any)
	if result["isError"] != false || len(rows) != 1 || out["total"] != float64(1) {
		t.Fatalf("list = %v", out)
	}
	row := rows[0].(map[string]any)
	if row["id"] != sessionAlphaID || row["machine_id"] == "" || row["counters"].(map[string]any)["tool_calls"] != float64(3) {
		t.Fatalf("row = %v", row)
	}
	if _, has := row["summary"]; has {
		t.Fatalf("list row carries the summary: %v", row)
	}
	query := backend.lists[0]
	if query.Harness != "claude" || query.Limit != 1 || query.Since.IsZero() {
		t.Fatalf("query = %+v", query)
	}
	all := structured(t, toolCall(t, backend, "brain_session", `{"action":"list","limit":1}`))
	if all["next_cursor"] != "1" || all["total"] != float64(2) {
		t.Fatalf("paged list = %v", all)
	}
	for _, bad := range []string{`{"action":"list","limit":101}`, `{"action":"list","since":"soon"}`, `{"action":"list","status":"running"}`} {
		if got := toolCall(t, backend, "brain_session", bad); got["isError"] != true {
			t.Fatalf("%s accepted: %v", bad, got)
		}
	}
}

func TestSessionGetReturnsRecordAndCountersOnly(t *testing.T) {
	backend := newSessionFake()

	result := toolCall(t, backend, "brain_session", `{"action":"get","id":"`+sessionAlphaID+`"}`)

	row, ok := structured(t, result)["session"].(map[string]any)
	if result["isError"] != false || !ok || row["summary"] != "alpha summary" || row["status"] != "open" {
		t.Fatalf("get = %v", result)
	}
	raw, _ := json.Marshal(result)
	if strings.Contains(string(raw), sessionPlantedText) || strings.Contains(string(raw), `"events"`) {
		t.Fatalf("get leaked event data: %s", raw)
	}
	notFound := structured(t, toolCall(t, backend, "brain_session", `{"action":"get","id":"ses-2026-12-06-claude-ffffffffffffffff"}`))
	if notFound["code"] != RefusalNotFound || !strings.Contains(notFound["try_instead"].(string), "brain_session") {
		t.Fatalf("not found = %v", notFound)
	}
	for _, bad := range []string{`..`, `ses-2026-12-06-claude-../x`, `a/b`, `a\\b`} {
		refusal := structured(t, toolCall(t, backend, "brain_session", `{"action":"get","id":"`+bad+`"}`))
		if refusal["code"] != RefusalInvalidArguments {
			t.Fatalf("id %q = %v", bad, refusal)
		}
	}
}

func TestSessionPolicyScopesReads(t *testing.T) {
	backend := newSessionFake()
	limited := Policy{Projects: []string{"alpha"}}

	if got := policyCall(t, backend, limited, "brain_session", `{"action":"get","id":"`+sessionBetaID+`"}`); got["isError"] != true {
		t.Fatalf("a session outside the allowlist was returned: %v", got)
	}
	list := policyCall(t, backend, limited, "brain_session", `{"action":"list"}`)
	if list["isError"] != false || backend.lists[len(backend.lists)-1].ProjectID != "alpha" {
		t.Fatalf("unscoped list under an allowlist = %v %+v", list, backend.lists)
	}
	if got := policyCall(t, backend, limited, "brain_session", `{"action":"list","project":"beta"}`); got["isError"] != true {
		t.Fatalf("list of a project outside the allowlist = %v", got)
	}
}

func TestSessionCurrent(t *testing.T) {
	backend := newSessionFake()

	found := structured(t, toolCall(t, backend, "brain_session", `{"action":"current","project":"alpha"}`))
	empty := structured(t, toolCall(t, backend, "brain_session", `{"action":"current","project":"beta"}`))
	byDefault := structured(t, policyCall(t, backend, Policy{DefaultProject: "alpha"}, "brain_session", `{"action":"current"}`))

	if found["found"] != true || found["session"].(map[string]any)["id"] != sessionAlphaID {
		t.Fatalf("current alpha = %v", found)
	}
	if empty["found"] != false || empty["session"] != nil {
		t.Fatalf("current beta = %v", empty)
	}
	if byDefault["found"] != true {
		t.Fatalf("current with the default project = %v", byDefault)
	}
	if got := toolCall(t, backend, "brain_session", `{"action":"current"}`); got["isError"] != true {
		t.Fatalf("current without a project = %v", got)
	}
}

func TestSessionUnsupportedBackendsAndModes(t *testing.T) {
	refusal := structured(t, toolCall(t, &fakeBackend{}, "brain_session", `{"action":"list"}`))
	if refusal["code"] != RefusalUnsupported {
		t.Fatalf("backend without sessions = %v", refusal)
	}
	backend := newSessionFake()
	backend.err = fmt.Errorf("session records: %w (local and git mode only)", domain.ErrUnsupported)
	for _, args := range []string{`{"action":"list"}`, `{"action":"get","id":"` + sessionAlphaID + `"}`, `{"action":"current","project":"alpha"}`} {
		if got := structured(t, toolCall(t, backend, "brain_session", args)); got["code"] != RefusalUnsupported {
			t.Fatalf("server mode %s = %v", args, got)
		}
	}
	for _, args := range []string{`{}`, `{"action":"delete","id":"x"}`, `{"action":"list","text":"x"}`} {
		if got := toolCall(t, backend, "brain_session", args); got["isError"] != true {
			t.Fatalf("%s accepted", args)
		}
	}
}
