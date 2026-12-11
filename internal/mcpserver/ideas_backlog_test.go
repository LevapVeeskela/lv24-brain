package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// backlogFake serves the backlog actions from a real app over a temporary
// Markdown store with project alpha; the project resolution and the rest of
// the surface come from the idea fake.
type backlogFake struct {
	*ideaFake
	app *app.App
}

func newBacklogFake(t *testing.T) *backlogFake {
	t.Helper()
	store, err := fsstore.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutProject(context.Background(), domain.Project{ID: "alpha", Name: "alpha", Kind: domain.ProjectKindOther}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.MachineID = "test-machine"
	return &backlogFake{ideaFake: newIdeaFake(), app: app.New(cfg, app.Dependencies{Store: store})}
}

func (f *backlogFake) add(t *testing.T, title string) domain.Idea {
	t.Helper()
	result, err := f.app.AddIdea(context.Background(), app.IdeaInput{ProjectID: "alpha", Title: title})
	if err != nil {
		t.Fatal(err)
	}
	return result.Idea
}

func (f *backlogFake) GetIdea(ctx context.Context, id string) (domain.Idea, error) {
	return f.app.GetIdea(ctx, id)
}

func (f *backlogFake) MatchIdeas(ctx context.Context, opts app.IdeaMatchOptions) (app.IdeaMatchResult, error) {
	return f.app.MatchIdeas(ctx, opts)
}

func (f *backlogFake) StartIdea(ctx context.Context, in app.IdeaStartInput) (app.IdeaStartResult, error) {
	return f.app.StartIdea(ctx, in)
}

func (f *backlogFake) ReleaseIdea(ctx context.Context, in app.IdeaReleaseInput) (domain.Idea, error) {
	return f.app.ReleaseIdea(ctx, in)
}

func (f *backlogFake) CompleteIdea(ctx context.Context, in app.IdeaCompleteInput) (domain.Idea, error) {
	return f.app.CompleteIdea(ctx, in)
}

func (f *backlogFake) DeferIdea(ctx context.Context, in app.IdeaDeferInput) (app.IdeaDeferResult, error) {
	return f.app.DeferIdea(ctx, in)
}

func (f *backlogFake) ConfirmIdeas(ctx context.Context, in app.IdeaOwnerBatchInput) (app.IdeaOwnerBatchResult, error) {
	return f.app.ConfirmIdeas(ctx, in)
}

func (f *backlogFake) AcceptIdeas(ctx context.Context, in app.IdeaOwnerBatchInput) (app.IdeaOwnerBatchResult, error) {
	return f.app.AcceptIdeas(ctx, in)
}

func (f *backlogFake) GuardIdeaClaim(ctx context.Context, id string, actor app.IdeaActor, action string) error {
	return f.app.GuardIdeaClaim(ctx, id, actor, action)
}

func (f *backlogFake) IdeaPlan(ctx context.Context, opts app.IdeaPlanOptions) (app.IdeaPlan, error) {
	return f.app.IdeaPlan(ctx, opts)
}

func refusalCode(t *testing.T, result map[string]any) string {
	t.Helper()
	if result["isError"] != true {
		t.Fatalf("call was accepted: %v", result)
	}
	code, _ := structured(t, result)["code"].(string)
	return code
}

// Acceptance 5 (MCP): done by a session needs its own claim and stays
// unconfirmed; confirm and accept are refused over MCP with or without
// session_id; the owner confirms outside MCP.
func TestBrainIdeaBacklogAgentDoneAndOwnerActions(t *testing.T) {
	backend := newBacklogFake(t)
	idea := backend.add(t, "Add the retry")
	done := `{"action":"done","id":"` + idea.ID + `","commit":"abc1234","session_id":"sess-one","harness":"claude"}`
	if code := refusalCode(t, toolCall(t, backend, "brain_idea", done)); code != RefusalUnsupported {
		t.Fatalf("agent done without a claim = %s", code)
	}
	if code := refusalCode(t, toolCall(t, backend, "brain_idea",
		`{"action":"update","id":"`+idea.ID+`","status":"done","session_id":"sess-one"}`)); code != RefusalInvalidArguments {
		t.Fatalf("agent status edit to done = %s", code)
	}
	start := toolCall(t, backend, "brain_idea", `{"action":"start","id":"`+idea.ID+`","session_id":"sess-one","harness":"claude"}`)
	if start["isError"] != false {
		t.Fatalf("start = %v", start)
	}
	second := toolCall(t, backend, "brain_idea", `{"action":"start","id":"`+idea.ID+`","session_id":"sess-two"}`)
	if code := refusalCode(t, second); code != RefusalConflict || !strings.Contains(structured(t, second)["message"].(string), "sess-one") {
		t.Fatalf("second start = %v", structured(t, second))
	}
	result := toolCall(t, backend, "brain_idea", done)
	if result["isError"] != false {
		t.Fatalf("agent done on its claim = %v", result)
	}
	completion := structured(t, result)["idea"].(map[string]any)["completion"].(map[string]any)
	if completion["by"] != "agent" || completion["confirmed"] != false || completion["commit"] != "abc1234" {
		t.Fatalf("completion = %v", completion)
	}

	for _, action := range []string{
		`{"action":"confirm","ids":["` + idea.ID + `"],"session_id":"sess-one"}`,
		`{"action":"accept","all":true,"project":"alpha","session_id":"sess-one"}`,
	} {
		if code := refusalCode(t, toolCall(t, backend, "brain_idea", action)); code != RefusalUnsupported {
			t.Fatalf("%s = %s, want UNSUPPORTED", action, code)
		}
	}
	if got, _ := backend.app.GetIdea(context.Background(), idea.ID); got.Completion.Confirmed {
		t.Fatal("a refused confirm changed the idea")
	}
	for _, action := range []string{
		`{"action":"confirm","all":true,"project":"alpha"}`,
		`{"action":"accept","ids":["` + idea.ID + `"]}`,
	} {
		if code := refusalCode(t, toolCall(t, backend, "brain_idea", action)); code != RefusalUnsupported {
			t.Fatalf("%s without session_id = %s, want UNSUPPORTED", action, code)
		}
	}
	result2, err := backend.app.ConfirmIdeas(context.Background(), app.IdeaOwnerBatchInput{All: true, ProjectID: "alpha"})
	if err != nil || len(result2.Changed) != 1 {
		t.Fatalf("owner confirm = %+v, %v", result2, err)
	}
}

// Every MCP call is an agent (review item 5): start, release and defer need
// session_id; done without session_id records an unconfirmed agent
// completion and is refused on another session's live claim; a status edit
// to doing or done is refused with or without session_id.
func TestBrainIdeaMCPCallsAreAgents(t *testing.T) {
	backend := newBacklogFake(t)
	free := backend.add(t, "Free idea")
	held := backend.add(t, "Held idea")
	for _, action := range []string{
		`{"action":"start","id":"` + free.ID + `"}`,
		`{"action":"release","id":"` + free.ID + `"}`,
		`{"action":"defer","project":"alpha","title":"x","why":"y"}`,
		`{"action":"update","id":"` + free.ID + `","status":"doing"}`,
		`{"action":"update","id":"` + free.ID + `","status":"done"}`,
		`{"action":"update","id":"` + free.ID + `","status":"doing","session_id":"sess-one"}`,
	} {
		if code := refusalCode(t, toolCall(t, backend, "brain_idea", action)); code != RefusalInvalidArguments {
			t.Fatalf("%s = %s, want INVALID_ARGUMENTS", action, code)
		}
	}
	if got := toolCall(t, backend, "brain_idea", `{"action":"start","id":"`+held.ID+`","session_id":"sess-one"}`); got["isError"] != false {
		t.Fatalf("start = %v", got)
	}
	refused := toolCall(t, backend, "brain_idea", `{"action":"done","id":"`+held.ID+`"}`)
	if code := refusalCode(t, refused); code != RefusalConflict ||
		!strings.Contains(structured(t, refused)["message"].(string), "start it first: brain_idea action=start, or ask the owner") {
		t.Fatalf("done without session on a live claim = %v", structured(t, refused))
	}
	other := toolCall(t, backend, "brain_idea", `{"action":"done","id":"`+held.ID+`","session_id":"sess-two"}`)
	if code := refusalCode(t, other); code != RefusalUnsupported ||
		!strings.Contains(structured(t, other)["message"].(string), "start it first: brain_idea action=start, or ask the owner") {
		t.Fatalf("done by another session = %v", structured(t, other))
	}
	done := toolCall(t, backend, "brain_idea", `{"action":"done","id":"`+free.ID+`"}`)
	if done["isError"] != false {
		t.Fatalf("done without session = %v", done)
	}
	completion := structured(t, done)["idea"].(map[string]any)["completion"].(map[string]any)
	if completion["by"] != "agent" || completion["confirmed"] != false {
		t.Fatalf("done without session recorded %v, want an unconfirmed agent completion", completion)
	}
}

// No sideways stripping (review item 6): an MCP caller cannot update the
// status or project of, drop, reopen, rm or snooze an idea another session
// holds a live claim on; the holder can.
func TestBrainIdeaMCPGuardsLiveClaim(t *testing.T) {
	backend := newBacklogFake(t)
	idea := backend.add(t, "Held idea")
	if got := toolCall(t, backend, "brain_idea", `{"action":"start","id":"`+idea.ID+`","session_id":"sess-one","harness":"claude"}`); got["isError"] != false {
		t.Fatalf("start = %v", got)
	}
	for _, action := range []string{
		`{"action":"update","id":"` + idea.ID + `","status":"open","session_id":"sess-two"}`,
		`{"action":"update","id":"` + idea.ID + `","project":"alpha"}`,
		`{"action":"drop","id":"` + idea.ID + `","reason":"no"}`,
		`{"action":"reopen","id":"` + idea.ID + `","session_id":"sess-two"}`,
		`{"action":"rm","id":"` + idea.ID + `"}`,
		`{"action":"snooze","id":"` + idea.ID + `","until":"2026-12-30","session_id":"sess-two"}`,
	} {
		result := toolCall(t, backend, "brain_idea", action)
		if code := refusalCode(t, result); code != RefusalConflict || !strings.Contains(structured(t, result)["message"].(string), "sess-one") {
			t.Fatalf("%s = %v, want CONFLICT naming the holder", action, structured(t, result))
		}
	}
	if got := toolCall(t, backend, "brain_idea", `{"action":"snooze","id":"`+idea.ID+`","until":"2026-12-30","session_id":"sess-one"}`); got["isError"] != false {
		t.Fatalf("the holder's snooze = %v", got)
	}
}

// A read-only MCP server (review item 14) refuses every new write action and
// still answers match and plan.
func TestBrainIdeaBacklogReadOnlyServer(t *testing.T) {
	backend := newBacklogFake(t)
	idea := backend.add(t, "Some idea")
	for _, action := range []string{
		`{"action":"start","id":"` + idea.ID + `","session_id":"s"}`,
		`{"action":"release","id":"` + idea.ID + `","session_id":"s"}`,
		`{"action":"done","id":"` + idea.ID + `","session_id":"s"}`,
		`{"action":"defer","project":"alpha","title":"x","why":"y","session_id":"s"}`,
		`{"action":"confirm","ids":["` + idea.ID + `"]}`,
		`{"action":"accept","ids":["` + idea.ID + `"]}`,
	} {
		result := policyCall(t, backend, Policy{ReadOnly: true}, "brain_idea", action)
		if result["isError"] != true {
			t.Fatalf("read-only %s was accepted: %v", action, result)
		}
	}
	if got, _ := backend.app.GetIdea(context.Background(), idea.ID); got.Status != domain.IdeaOpen || got.Claim != nil {
		t.Fatalf("a read-only server changed the idea: %+v", got)
	}
	for _, action := range []string{
		`{"action":"match","project":"alpha","query":"some idea"}`,
		`{"action":"plan","project":"alpha"}`,
	} {
		if result := policyCall(t, backend, Policy{ReadOnly: true}, "brain_idea", action); result["isError"] != false {
			t.Fatalf("read-only %s = %v", action, result)
		}
	}
}

func TestBrainIdeaBacklogDeferMatchAndPlan(t *testing.T) {
	backend := newBacklogFake(t)
	deferArgs := `{"action":"defer","project":"alpha","title":"Cache the registry lookups","why":"seen while profiling","session_id":"sess-one","harness":"claude"}`
	first := toolCall(t, backend, "brain_idea", deferArgs)
	if first["isError"] != false || structured(t, first)["duplicate"] != false {
		t.Fatalf("defer = %v", first)
	}
	again := toolCall(t, backend, "brain_idea", deferArgs)
	row := structured(t, again)["idea"].(map[string]any)
	if structured(t, again)["duplicate"] != true || row["deferred"].(map[string]any)["seen"] != float64(2) {
		t.Fatalf("duplicate defer = %v", structured(t, again))
	}
	if code := refusalCode(t, toolCall(t, backend, "brain_idea",
		`{"action":"defer","project":"alpha","title":"x","why":"y"}`)); code != RefusalInvalidArguments {
		t.Fatalf("defer without a session = %s", code)
	}
	if code := refusalCode(t, toolCall(t, backend, "brain_idea",
		`{"action":"match","project":"alpha","query":"cache","session_id":"sess-one"}`)); code != RefusalInvalidArguments {
		t.Fatalf("match with session_id = %s", code)
	}
	if code := refusalCode(t, toolCall(t, backend, "brain_idea",
		`{"action":"start","id":"idea-x","commit":"abc1234"}`)); code != RefusalInvalidArguments {
		t.Fatalf("commit on start = %s", code)
	}
	match := toolCall(t, backend, "brain_idea", `{"action":"match","project":"alpha","query":"registry lookups"}`)
	if match["isError"] != false {
		t.Fatalf("match = %v", match)
	}
	if note, _ := structured(t, match)["note"].(string); note == "" {
		t.Fatalf("match without an index has no note: %v", structured(t, match))
	}
	plan := toolCall(t, backend, "brain_idea", `{"action":"plan","project":"alpha"}`)
	if plan["isError"] != false {
		t.Fatalf("plan = %v", plan)
	}
	view := structured(t, plan)["plan"].(map[string]any)
	if view["project_id"] != "alpha" || view["later"] != float64(1) || len(view["from_agents"].([]any)) != 1 {
		t.Fatalf("plan view = %v", view)
	}
}

// Acceptance 9 (MCP): every backlog action answers UNSUPPORTED on a backend
// without the backlog actions and on a store without ideas (server mode);
// stdout stays JSON-RPC only.
func TestBrainIdeaBacklogUnsupportedAndProtocolOnly(t *testing.T) {
	actions := []string{
		`{"action":"match","project":"alpha","query":"x"}`,
		`{"action":"start","id":"idea-alpha-1","session_id":"s"}`,
		`{"action":"release","id":"idea-alpha-1","session_id":"s"}`,
		`{"action":"defer","project":"alpha","title":"x","why":"y","session_id":"s"}`,
		`{"action":"confirm","ids":["idea-alpha-1"]}`,
		`{"action":"accept","ids":["idea-alpha-1"]}`,
		`{"action":"plan","project":"alpha"}`,
		`{"action":"done","id":"idea-alpha-1","commit":"abc1234"}`,
	}
	plain := newIdeaFake()
	plain.ideas["idea-alpha-1"] = domain.Idea{ID: "idea-alpha-1", ProjectID: "alpha", Title: "x", Status: domain.IdeaOpen}
	server := &backlogFake{ideaFake: plain, app: app.New(config.Default(), app.Dependencies{Store: serverModeStore{}})}
	for name, backend := range map[string]Backend{"no backlog backend": plain, "server-mode app": serverStoreBacklog{server}} {
		messages := make([]string, 0, len(actions))
		for i, action := range actions {
			messages = append(messages, callMessage(i+1, "brain_idea", action))
		}
		var out strings.Builder
		in := strings.NewReader(strings.Join(messages, "\n") + "\n")
		if err := New(backend, "test").Serve(context.Background(), in, &out); err != nil {
			t.Fatalf("%s: Serve: %v", name, err)
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) != len(actions) {
			t.Fatalf("%s: %d stdout lines for %d calls", name, len(lines), len(actions))
		}
		for i, line := range lines {
			var msg struct {
				JSONRPC string         `json:"jsonrpc"`
				Result  map[string]any `json:"result"`
			}
			if err := json.Unmarshal([]byte(line), &msg); err != nil || msg.JSONRPC != "2.0" {
				t.Fatalf("%s: stdout line is not JSON-RPC: %q", name, line)
			}
			code, _ := msg.Result["structuredContent"].(map[string]any)["code"].(string)
			if msg.Result["isError"] != true || code != RefusalUnsupported {
				t.Fatalf("%s: %s = %v, want UNSUPPORTED", name, actions[i], msg.Result)
			}
		}
	}
}

// serverModeStore is a store without the idea methods, like the server store.
type serverModeStore struct{ ports.Store }

// serverStoreBacklog keeps the fake's GetIdea so the live-write check passes
// and the call reaches the app, which answers ErrUnsupported.
type serverStoreBacklog struct{ *backlogFake }

func (s serverStoreBacklog) GetIdea(ctx context.Context, id string) (domain.Idea, error) {
	return s.ideaFake.GetIdea(ctx, id)
}
