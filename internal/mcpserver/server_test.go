package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// fakeBackend records calls and returns canned data.
type fakeBackend struct {
	notes        []NoteInput
	decisions    []DecisionInput
	attempts     []AttemptInput
	handoffs     []HandoffInput
	journalQuery JournalQuery
	budget       int
	search       SearchInput
	contextIn    ContextInput
}

func (f *fakeBackend) Resolve(_ context.Context, selector string) (Target, error) {
	switch selector {
	case "":
		return Target{ID: "alpha", Path: "C:/work/alpha", Source: "cwd"}, nil
	case "alpha":
		return Target{ID: "alpha", Path: "C:/work/alpha", Source: "id"}, nil
	case "Alpha-alias":
		return Target{ID: "alpha", Path: "C:/work/alpha", Source: "alias"}, nil
	case "beta":
		return Target{ID: "beta", Source: "id"}, nil
	default:
		return Target{}, fmt.Errorf("%q is not a registered project id or alias", selector)
	}
}

func (f *fakeBackend) Bootstrap(_ context.Context, projectID string, budget int, _ bool) (string, error) {
	f.budget = budget
	return "# " + projectID + " — bootstrap\nstate: ok", nil
}

func (f *fakeBackend) Search(_ context.Context, in SearchInput) ([]Hit, error) {
	f.search = in
	return []Hit{{ID: "note-alpha-1", ProjectID: "alpha", Kind: "note", Title: "Cache fix", Snippet: "fixed the cache"}}, nil
}

func (f *fakeBackend) Context(_ context.Context, in ContextInput) (TaskContext, error) {
	f.contextIn = in
	return TaskContext{
		ProjectID: in.ProjectID, Query: in.Query, Budget: in.Budget,
		Records: []ContextRecord{{ID: "decision-alpha-1", Kind: "decision", Title: "Cache in SQLite", Score: 0.9}},
		Summary: "# " + in.ProjectID + " — context\ntask: " + in.Query,
	}, nil
}

func (f *fakeBackend) Note(_ context.Context, in NoteInput) (Record, error) {
	f.notes = append(f.notes, in)
	return Record{ID: "note-" + in.ProjectID + "-1", ProjectID: in.ProjectID}, nil
}

func (f *fakeBackend) Decision(_ context.Context, in DecisionInput) (Record, error) {
	f.decisions = append(f.decisions, in)
	return Record{ID: "decision-" + in.ProjectID + "-1", ProjectID: in.ProjectID}, nil
}

func (f *fakeBackend) Attempt(_ context.Context, in AttemptInput) (Record, error) {
	f.attempts = append(f.attempts, in)
	return Record{ID: "attempt-" + in.ProjectID + "-1", ProjectID: in.ProjectID}, nil
}

func (f *fakeBackend) Handoff(_ context.Context, in HandoffInput) (Record, error) {
	f.handoffs = append(f.handoffs, in)
	return Record{ID: "handoff-" + in.ProjectID + "-1", ProjectID: in.ProjectID}, nil
}

func (f *fakeBackend) Journal(_ context.Context, query JournalQuery) ([]JournalEntry, error) {
	f.journalQuery = query
	return []JournalEntry{{
		Time:    time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC),
		User:    "veeskela",
		Event:   "note",
		Project: "alpha",
		ID:      "note-alpha-1",
		Title:   "Cache fix",
	}}, nil
}

func (f *fakeBackend) Projects(context.Context) ([]Project, error) {
	return []Project{{ID: "alpha", Name: "Alpha", Kind: "repository", Paths: []string{"C:/work/alpha"}, RepoURL: "https://example.test/alpha.git"}}, nil
}

// session feeds messages to a fresh server and returns the decoded responses.
func session(t *testing.T, backend Backend, messages ...string) []map[string]any {
	t.Helper()
	server := New(backend, "test-version")
	var out bytes.Buffer
	in := strings.NewReader(strings.Join(messages, "\n") + "\n")
	if err := server.Serve(context.Background(), in, &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	var responses []map[string]any
	for _, line := range strings.Split(out.String(), "\n") {
		if line == "" {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatalf("stdout line is not JSON: %q: %v", line, err)
		}
		responses = append(responses, msg)
	}
	return responses
}

func callMessage(id int, name string, args string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, id, name, args)
}

// toolCall runs one tools/call and returns its result object.
func toolCall(t *testing.T, backend Backend, name, args string) map[string]any {
	t.Helper()
	responses := session(t, backend, callMessage(1, name, args))
	if len(responses) != 1 {
		t.Fatalf("responses = %d, want 1", len(responses))
	}
	if errObj, ok := responses[0]["error"]; ok {
		t.Fatalf("unexpected JSON-RPC error: %v", errObj)
	}
	result, ok := responses[0]["result"].(map[string]any)
	if !ok {
		t.Fatalf("result missing: %v", responses[0])
	}
	return result
}

func errorOf(t *testing.T, response map[string]any) (int, string) {
	t.Helper()
	errObj, ok := response["error"].(map[string]any)
	if !ok {
		t.Fatalf("expected JSON-RPC error, got %v", response)
	}
	code, _ := errObj["code"].(float64)
	message, _ := errObj["message"].(string)
	return int(code), message
}

func structured(t *testing.T, result map[string]any) map[string]any {
	t.Helper()
	obj, ok := result["structuredContent"].(map[string]any)
	if !ok {
		t.Fatalf("structuredContent = %v, want object", result["structuredContent"])
	}
	return obj
}

func TestMCPServerInitializeEchoesSupportedVersion(t *testing.T) {
	for _, version := range []string{"2025-03-26", "2024-11-05", "2025-06-18"} {
		responses := session(t, &fakeBackend{}, fmt.Sprintf(
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":%q,"capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`, version))
		result := responses[0]["result"].(map[string]any)
		if got := result["protocolVersion"]; got != version {
			t.Fatalf("protocolVersion for %s = %v", version, got)
		}
	}
}

func TestMCPServerInitializeFallsBackForUnknownVersion(t *testing.T) {
	responses := session(t, &fakeBackend{}, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`)
	result := responses[0]["result"].(map[string]any)
	if got := result["protocolVersion"]; got != ProtocolVersion {
		t.Fatalf("protocolVersion = %v, want %s", got, ProtocolVersion)
	}
}

func TestMCPServerInitializeResultShape(t *testing.T) {
	responses := session(t, &fakeBackend{}, `{"jsonrpc":"2.0","id":"init","method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if responses[0]["id"] != "init" {
		t.Fatalf("id not echoed: %v", responses[0]["id"])
	}
	result := responses[0]["result"].(map[string]any)
	caps := result["capabilities"].(map[string]any)
	tools := caps["tools"].(map[string]any)
	if tools["listChanged"] != false {
		t.Fatalf("tools.listChanged = %v, want false", tools["listChanged"])
	}
	info := result["serverInfo"].(map[string]any)
	if info["name"] != "lv24-brain" || info["version"] != "test-version" {
		t.Fatalf("serverInfo = %v", info)
	}
	instructions, _ := result["instructions"].(string)
	for _, want := range []string{"brain_open", "brain_handoff"} {
		if !strings.Contains(instructions, want) {
			t.Fatalf("instructions missing %q: %s", want, instructions)
		}
	}
}

func TestMCPServerNotificationsGetNoResponse(t *testing.T) {
	responses := session(t, &fakeBackend{},
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`,
		`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"brain_note","arguments":{"text":"x"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"ping"}`,
	)
	if len(responses) != 1 {
		t.Fatalf("responses = %d, want 1 (notifications must not be answered or run)", len(responses))
	}
	if responses[0]["id"] != float64(7) {
		t.Fatalf("response id = %v, want 7", responses[0]["id"])
	}
}

func TestMCPServerPing(t *testing.T) {
	responses := session(t, &fakeBackend{}, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	result, ok := responses[0]["result"].(map[string]any)
	if !ok || len(result) != 0 {
		t.Fatalf("ping result = %v, want {}", responses[0]["result"])
	}
}

func TestMCPServerToolsListSchemas(t *testing.T) {
	responses := session(t, &fakeBackend{}, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	tools := responses[0]["result"].(map[string]any)["tools"].([]any)
	want := []string{
		"brain_open", "brain_context", "brain_search", "brain_record", "brain_idea", "brain_memo", "brain_session",
		"brain_note", "brain_decision", "brain_attempt", "brain_handoff", "brain_reflect", "brain_state", "brain_catchup",
		"brain_review", "brain_judge", "brain_projects", "brain_prompt", "brain_code",
		"brain_graph", "brain_capabilities",
	}
	if len(tools) != len(want) {
		t.Fatalf("tools = %d, want %d", len(tools), len(want))
	}
	for i, raw := range tools {
		tool := raw.(map[string]any)
		if tool["name"] != want[i] {
			t.Fatalf("tool %d = %v, want %s", i, tool["name"], want[i])
		}
		if desc, _ := tool["description"].(string); desc == "" {
			t.Fatalf("%s has no description", want[i])
		}
		schema := tool["inputSchema"].(map[string]any)
		if schema["type"] != "object" || schema["additionalProperties"] != false {
			t.Fatalf("%s schema = %v", want[i], schema)
		}
		props, ok := schema["properties"].(map[string]any)
		if !ok {
			t.Fatalf("%s properties missing", want[i])
		}
		required, _ := schema["required"].([]any)
		for _, name := range required {
			if _, ok := props[name.(string)]; !ok {
				t.Fatalf("%s requires undeclared property %v", want[i], name)
			}
		}
	}
}

func TestMCPServerToolsCallOpen(t *testing.T) {
	backend := &fakeBackend{}
	result := toolCall(t, backend, "brain_open", `{"project":"beta","budget":500}`)
	if result["isError"] != false {
		t.Fatalf("isError = %v", result["isError"])
	}
	content := result["content"].([]any)[0].(map[string]any)
	if content["type"] != "text" || !strings.Contains(content["text"].(string), "beta — bootstrap") {
		t.Fatalf("content = %v", content)
	}
	obj := structured(t, result)
	if obj["project_id"] != "beta" || obj["summary"] == "" {
		t.Fatalf("structured = %v", obj)
	}
	if backend.budget != 500 {
		t.Fatalf("budget = %d", backend.budget)
	}
}

func TestMCPServerToolsCallOpenDefaultsToWorkingDirectory(t *testing.T) {
	result := toolCall(t, &fakeBackend{}, "brain_open", `{}`)
	obj := structured(t, result)
	if obj["project_id"] != "alpha" || obj["path"] != "C:/work/alpha" {
		t.Fatalf("structured = %v", obj)
	}
}

func TestMCPServerToolsCallSearch(t *testing.T) {
	backend := &fakeBackend{}
	result := toolCall(t, backend, "brain_search", `{"query":"cache","project":"alpha","limit":5}`)
	if result["isError"] != false {
		t.Fatalf("isError = %v", result["isError"])
	}
	hits := structured(t, result)["hits"].([]any)
	hit := hits[0].(map[string]any)
	if hit["id"] != "note-alpha-1" || hit["project_id"] != "alpha" || hit["kind"] != "note" || hit["snippet"] == "" {
		t.Fatalf("hit = %v", hit)
	}
	// The tool asks for one look-ahead row past the page so has_more is exact.
	if backend.search.Query != "cache" || backend.search.ProjectID != "alpha" || backend.search.Limit != 6 {
		t.Fatalf("search call = %+v", backend.search)
	}
	if len(backend.search.Kinds) != 0 || backend.search.IncludeDumps {
		t.Fatalf("default search passed filters = %+v", backend.search)
	}
}

func TestMCPServerToolsCallSearchWithoutProjectSearchesAll(t *testing.T) {
	backend := &fakeBackend{}
	toolCall(t, backend, "brain_search", `{"query":"cache"}`)
	if backend.search.ProjectID != "" {
		t.Fatalf("project = %q, want all projects", backend.search.ProjectID)
	}
}

func TestMCPServerToolsCallSearchPassesKindsAndDumps(t *testing.T) {
	backend := &fakeBackend{}
	toolCall(t, backend, "brain_search", `{"query":"cache","kinds":["note","dump"],"include_dumps":true}`)
	if got := backend.search.Kinds; len(got) != 2 || got[0] != "note" || got[1] != "dump" {
		t.Fatalf("Kinds = %v, want [note dump]", got)
	}
	if !backend.search.IncludeDumps {
		t.Fatalf("IncludeDumps = false, want true")
	}
}

func TestMCPServerToolsCallSearchRejectsUnknownArgs(t *testing.T) {
	backend := &fakeBackend{}
	result := toolCall(t, backend, "brain_search", `{"query":"cache","kinds":"note"}`)
	if result["isError"] != true {
		t.Fatalf("isError = %v, want true for non-array kinds", result["isError"])
	}
}

func TestMCPServerToolsCallNote(t *testing.T) {
	backend := &fakeBackend{}
	result := toolCall(t, backend, "brain_note", `{"text":"Fixed the cache","title":"Cache","project":"beta","session_id":"s1","harness":"opencode"}`)
	if result["isError"] != false {
		t.Fatalf("isError = %v", result["isError"])
	}
	obj := structured(t, result)
	if obj["id"] != "note-beta-1" || obj["project_id"] != "beta" {
		t.Fatalf("structured = %v", obj)
	}
	if len(backend.notes) != 1 || backend.notes[0].Body != "Fixed the cache" || backend.notes[0].Title != "Cache" || backend.notes[0].ProjectID != "beta" {
		t.Fatalf("notes = %+v", backend.notes)
	}
}

func TestMCPServerToolsCallDecision(t *testing.T) {
	backend := &fakeBackend{}
	result := toolCall(t, backend, "brain_decision",
		`{"title":"Adopt Go","context":"speed","alternatives":["Rust","Node"],"consequences":["one binary"],"session_id":"s1","harness":"opencode"}`)
	if result["isError"] != false {
		t.Fatalf("isError = %v", result["isError"])
	}
	if obj := structured(t, result); obj["id"] != "decision-alpha-1" {
		t.Fatalf("structured = %v", obj)
	}
	got := backend.decisions[0]
	if got.Title != "Adopt Go" || got.Status != "" || len(got.Alternatives) != 2 || got.Consequences[0] != "one binary" || got.ProjectID != "alpha" {
		t.Fatalf("decision input = %+v", got)
	}
}

func TestMCPServerToolsCallAttempt(t *testing.T) {
	backend := &fakeBackend{}
	result := toolCall(t, backend, "brain_attempt", `{"title":"Try cache","hypothesis":"faster","result":"no gain","reason":"reverted","session_id":"s1","harness":"opencode"}`)
	if result["isError"] != false {
		t.Fatalf("isError = %v", result["isError"])
	}
	if obj := structured(t, result); obj["id"] != "attempt-alpha-1" || obj["project_id"] != "alpha" {
		t.Fatalf("structured = %v", obj)
	}
	if backend.attempts[0].Reason != "reverted" {
		t.Fatalf("attempt input = %+v", backend.attempts[0])
	}
}

func TestMCPServerToolsCallHandoff(t *testing.T) {
	backend := &fakeBackend{}
	result := toolCall(t, backend, "brain_handoff", `{"summary":"Session done","next":"ship it","session_id":"s1","harness":"opencode"}`)
	if result["isError"] != false {
		t.Fatalf("isError = %v", result["isError"])
	}
	if obj := structured(t, result); obj["id"] != "handoff-alpha-1" {
		t.Fatalf("structured = %v", obj)
	}
	if backend.handoffs[0].NextAction != "ship it" || backend.handoffs[0].Summary != "Session done" {
		t.Fatalf("handoff input = %+v", backend.handoffs[0])
	}
}

func TestMCPServerToolsCallJournal(t *testing.T) {
	backend := &fakeBackend{}
	result := toolCall(t, backend, "brain_catchup", `{"mode":"journal","project":"alpha"}`)
	if result["isError"] != false {
		t.Fatalf("isError = %v", result["isError"])
	}
	entries := structured(t, result)["entries"].([]any)
	entry := entries[0].(map[string]any)
	if entry["event"] != "note" || entry["id"] != "note-alpha-1" || entry["time"] != "2026-11-07T10:00:00Z" {
		t.Fatalf("entry = %v", entry)
	}
	// Default page of 20 plus one look-ahead row.
	if backend.journalQuery.Limit != DefaultJournalLimit+1 || backend.journalQuery.ProjectID != "alpha" {
		t.Fatalf("journal query = %+v", backend.journalQuery)
	}
}

func TestMCPServerToolsCallProjects(t *testing.T) {
	result := toolCall(t, &fakeBackend{}, "brain_projects", `{}`)
	projects := structured(t, result)["projects"].([]any)
	project := projects[0].(map[string]any)
	if project["id"] != "alpha" || project["repo_url"] != "https://example.test/alpha.git" {
		t.Fatalf("project = %v", project)
	}
}

func TestMCPServerToolFailuresAreReportedAsIsError(t *testing.T) {
	cases := []struct {
		name string
		args string
		want string
	}{
		{"missing required", `{"project":"alpha"}`, "text is required"},
		{"blank required", `{"text":"   "}`, "text is required"},
		{"unknown field", `{"text":"x","colour":"red"}`, "unknown field"},
		{"wrong type", `{"text":5}`, "invalid arguments"},
		{"unregistered project", `{"text":"x","project":"ghost"}`, "not a registered project"},
		{"bad status", `{"title":"t","status":"maybe"}`, "no longer accepts status"},
		{"negative limit", `{"query":"q","limit":-1}`, "limit must not be negative"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			backend := &fakeBackend{}
			tool := "brain_note"
			if strings.Contains(tc.name, "status") {
				tool = "brain_decision"
			}
			if strings.Contains(tc.name, "limit") {
				tool = "brain_search"
			}
			result := toolCall(t, backend, tool, tc.args)
			if result["isError"] != true {
				t.Fatalf("isError = %v, want true", result["isError"])
			}
			text := result["content"].([]any)[0].(map[string]any)["text"].(string)
			if !strings.Contains(text, tc.want) {
				t.Fatalf("text = %q, want it to contain %q", text, tc.want)
			}
			if len(backend.notes) != 0 || len(backend.decisions) != 0 {
				t.Fatalf("a failed call must not write: %+v %+v", backend.notes, backend.decisions)
			}
		})
	}
}

func TestMCPServerUnresolvedProjectNeverWrites(t *testing.T) {
	backend := &fakeBackend{}
	result := toolCall(t, backend, "brain_handoff", `{"summary":"s","project":"ghost"}`)
	if result["isError"] != true {
		t.Fatalf("isError = %v, want true", result["isError"])
	}
	if len(backend.handoffs) != 0 {
		t.Fatalf("handoff written for unresolved project")
	}
}

func TestMCPServerUnknownToolIsInvalidParams(t *testing.T) {
	responses := session(t, &fakeBackend{}, callMessage(3, "brain_delete", `{}`))
	code, message := errorOf(t, responses[0])
	if code != -32602 || !strings.Contains(message, "brain_delete") {
		t.Fatalf("error = %d %q", code, message)
	}
}

func TestMCPServerToolsCallWithBadParamsIsInvalidParams(t *testing.T) {
	cases := []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":"nope"}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`,
	}
	for _, msg := range cases {
		responses := session(t, &fakeBackend{}, msg)
		if code, _ := errorOf(t, responses[0]); code != -32602 {
			t.Fatalf("code = %d for %s, want -32602", code, msg)
		}
	}
}

func TestMCPServerInitializeBadParamsIsInvalidParams(t *testing.T) {
	responses := session(t, &fakeBackend{}, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":[1]}`)
	if code, _ := errorOf(t, responses[0]); code != -32602 {
		t.Fatalf("code = %d, want -32602", code)
	}
}

func TestMCPServerUnknownMethodIsMethodNotFound(t *testing.T) {
	responses := session(t, &fakeBackend{}, `{"jsonrpc":"2.0","id":9,"method":"resources/subscribe"}`)
	code, _ := errorOf(t, responses[0])
	if code != -32601 || responses[0]["id"] != float64(9) {
		t.Fatalf("response = %v", responses[0])
	}
}

func TestMCPServerMalformedJSONIsParseError(t *testing.T) {
	responses := session(t, &fakeBackend{}, `{"jsonrpc":"2.0","id":1,`, `{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if len(responses) != 2 {
		t.Fatalf("responses = %d, want 2", len(responses))
	}
	code, _ := errorOf(t, responses[0])
	if code != -32700 || responses[0]["id"] != nil {
		t.Fatalf("parse error response = %v", responses[0])
	}
	if responses[1]["id"] != float64(2) {
		t.Fatalf("server did not continue after a parse error: %v", responses[1])
	}
}

func TestMCPServerNonObjectMessageIsInvalidRequest(t *testing.T) {
	responses := session(t, &fakeBackend{}, `[1,2]`)
	if code, _ := errorOf(t, responses[0]); code != -32600 {
		t.Fatalf("code = %d, want -32600", code)
	}
}

func TestMCPServerStdoutContainsOnlyJSONLines(t *testing.T) {
	server := New(&fakeBackend{}, "test-version")
	var out bytes.Buffer
	in := strings.NewReader(strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`garbage`,
		``,
		callMessage(3, "brain_projects", `{}`),
	}, "\n"))
	if err := server.Serve(context.Background(), in, &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("lines = %d, want 4:\n%s", len(lines), out.String())
	}
	for _, line := range lines {
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			t.Fatalf("non-JSON line on stdout: %q", line)
		}
		if msg["jsonrpc"] != "2.0" {
			t.Fatalf("missing jsonrpc in %q", line)
		}
	}
}

func TestMCPServerServeStopsOnWriteError(t *testing.T) {
	server := New(&fakeBackend{}, "test-version")
	err := server.Serve(context.Background(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), failingWriter{})
	if !errors.Is(err, errWrite) {
		t.Fatalf("err = %v, want write error", err)
	}
}

var errWrite = errors.New("write failed")

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errWrite }

func TestMCPServerServeReturnsOnCancelledContext(t *testing.T) {
	server := New(&fakeBackend{}, "test-version")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := server.Serve(ctx, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), &bytes.Buffer{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// attributionArgs adds string fields to a JSON argument object, so a case
// states only the arguments it varies.
func attributionArgs(base string, fields ...string) string {
	trimmed := strings.TrimSuffix(strings.TrimSpace(base), "}")
	for i := 0; i+1 < len(fields); i += 2 {
		trimmed += fmt.Sprintf(",%q:%q", fields[i], fields[i+1])
	}
	return trimmed + "}"
}

// assertAttributionRefusal asserts the actionable session-start refusal every
// native write returns when session_id or harness is missing.
func assertAttributionRefusal(t *testing.T, result map[string]any) {
	t.Helper()
	if result["isError"] != true {
		t.Fatalf("write without attribution was accepted: %v", result)
	}
	refusal := structured(t, result)
	if refusal["code"] != RefusalInvalidArguments {
		t.Fatalf("code = %v, want %s", refusal["code"], RefusalInvalidArguments)
	}
	message, _ := refusal["message"].(string)
	for _, want := range []string{"session_id", "harness", "session-start"} {
		if !strings.Contains(message, want) {
			t.Fatalf("message %q does not name %q", message, want)
		}
	}
}

func TestMCPAttributionRequiredOnRecordTools(t *testing.T) {
	cases := []struct {
		tool   string
		base   string
		got    func(*fakeBackend) (session, harness string)
		landed func(*fakeBackend) int
	}{
		{
			tool: "brain_note", base: `{"text":"x"}`,
			got:    func(b *fakeBackend) (string, string) { return b.notes[0].SessionID, b.notes[0].Harness },
			landed: func(b *fakeBackend) int { return len(b.notes) },
		},
		{
			tool: "brain_decision", base: `{"title":"T"}`,
			got:    func(b *fakeBackend) (string, string) { return b.decisions[0].SessionID, b.decisions[0].Harness },
			landed: func(b *fakeBackend) int { return len(b.decisions) },
		},
		{
			tool: "brain_attempt", base: `{"title":"T"}`,
			got:    func(b *fakeBackend) (string, string) { return b.attempts[0].SessionID, b.attempts[0].Harness },
			landed: func(b *fakeBackend) int { return len(b.attempts) },
		},
		{
			tool: "brain_handoff", base: `{"summary":"S"}`,
			got:    func(b *fakeBackend) (string, string) { return b.handoffs[0].SessionID, b.handoffs[0].Harness },
			landed: func(b *fakeBackend) int { return len(b.handoffs) },
		},
	}
	missing := []struct {
		name   string
		fields []string
	}{
		{"missing-both", nil},
		{"missing-harness", []string{"session_id", "s1"}},
		{"missing-session", []string{"harness", "opencode"}},
	}
	for _, tc := range cases {
		for _, variant := range missing {
			t.Run(tc.tool+"/"+variant.name, func(t *testing.T) {
				backend := &fakeBackend{}
				assertAttributionRefusal(t, toolCall(t, backend, tc.tool, attributionArgs(tc.base, variant.fields...)))
				if tc.landed(backend) != 0 {
					t.Fatalf("%s wrote without attribution", tc.tool)
				}
			})
		}
		t.Run(tc.tool+"/success", func(t *testing.T) {
			backend := &fakeBackend{}
			result := toolCall(t, backend, tc.tool, attributionArgs(tc.base, "session_id", "s1", "harness", "opencode"))
			if result["isError"] != false {
				t.Fatalf("%s with attribution = %v", tc.tool, result)
			}
			session, harness := tc.got(backend)
			if session != "s1" || harness != "opencode" {
				t.Fatalf("%s input attribution = %q/%q, want s1/opencode", tc.tool, session, harness)
			}
		})
	}
}

func TestMCPAttributionSchemaRequired(t *testing.T) {
	responses := session(t, &fakeBackend{}, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	seen := map[string]bool{}
	for _, raw := range responses[0]["result"].(map[string]any)["tools"].([]any) {
		entry := raw.(map[string]any)
		name, _ := entry["name"].(string)
		switch name {
		case "brain_note", "brain_decision", "brain_attempt", "brain_handoff":
		default:
			continue
		}
		seen[name] = true
		schema, _ := entry["inputSchema"].(map[string]any)
		properties, _ := schema["properties"].(map[string]any)
		for _, field := range []string{"session_id", "harness"} {
			if _, ok := properties[field]; !ok {
				t.Fatalf("%s schema lacks %s", name, field)
			}
		}
		if name == "brain_note" {
			// action=suggest_topic writes nothing and needs no attribution.
			if required, _ := schema["required"].([]any); len(required) != 0 {
				t.Fatalf("brain_note schema requires %v; suggest_topic must not need the pair", required)
			}
			continue
		}
		required := map[string]bool{}
		if list, ok := schema["required"].([]any); ok {
			for _, value := range list {
				required[value.(string)] = true
			}
		}
		for _, field := range []string{"session_id", "harness"} {
			if !required[field] {
				t.Fatalf("%s schema does not require %s: %v", name, field, schema["required"])
			}
		}
	}
	if len(seen) != 4 {
		t.Fatalf("native write tools seen = %v, want four", seen)
	}
}

func TestMCPAttributionExemptsSuggestTopic(t *testing.T) {
	backend := &fakeBackend{}
	result := toolCall(t, backend, "brain_note", `{"action":"suggest_topic","title":"Cache fix"}`)
	if result["isError"] != false {
		t.Fatalf("suggest_topic without attribution = %v", result)
	}
	if got := structured(t, result)["topic_key"]; got != "cache-fix" {
		t.Fatalf("topic_key = %v, want cache-fix", got)
	}
	if len(backend.notes) != 0 {
		t.Fatal("suggest_topic wrote a note")
	}
}
