package localapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
)

// The fake idea service also serves the backlog routes, so the contract
// dispatch test reaches every documented operation.

func (f *fakeIdeas) IdeaPlan(_ context.Context, opts app.IdeaPlanOptions) (app.IdeaPlan, error) {
	return app.IdeaPlan{ProjectID: "brain", ProjectSource: app.IdeaProjectExplicit, InboxIdeaProposals: -1}, nil
}

func (f *fakeIdeas) StartIdea(_ context.Context, input app.IdeaStartInput) (app.IdeaStartResult, error) {
	return app.IdeaStartResult{Idea: f.got}, nil
}

func (f *fakeIdeas) ReleaseIdea(_ context.Context, input app.IdeaReleaseInput) (domain.Idea, error) {
	return f.got, nil
}

func (f *fakeIdeas) ConfirmIdeas(_ context.Context, input app.IdeaOwnerBatchInput) (app.IdeaOwnerBatchResult, error) {
	return app.IdeaOwnerBatchResult{Changed: []domain.Idea{f.got}, Skipped: []app.IdeaBatchSkip{}}, nil
}

func (f *fakeIdeas) AcceptIdeas(_ context.Context, input app.IdeaOwnerBatchInput) (app.IdeaOwnerBatchResult, error) {
	return f.ConfirmIdeas(context.Background(), input)
}

// backlogFixture is the handler over the real idea use cases and file store,
// with two projects (brain, other).
type backlogFixture struct {
	*testFixture
	app   *app.App
	store *fsstore.Store
}

var (
	agentOne = app.IdeaActor{Session: "cc-1", Harness: "claude"}
	agentTwo = app.IdeaActor{Session: "cx-2", Harness: "codex"}
)

func newBacklogFixture(t *testing.T) backlogFixture {
	t.Helper()
	store, err := fsstore.New(t.TempDir())
	if err != nil {
		t.Fatalf("fsstore.New: %v", err)
	}
	ctx := context.Background()
	for _, id := range []string{"brain", "other"} {
		project := domain.Project{ID: id, Name: id, Kind: domain.ProjectKindRepository,
			CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
		if err := store.PutProject(ctx, project); err != nil {
			t.Fatalf("PutProject: %v", err)
		}
	}
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.User = "alice"
	service := app.New(cfg, app.Dependencies{Store: store})
	return backlogFixture{testFixture: newFixtureWithIdeas(t, service), app: service, store: store}
}

func (f backlogFixture) add(t *testing.T, project, title string) domain.Idea {
	t.Helper()
	added, err := f.app.AddIdea(context.Background(), app.IdeaInput{ProjectID: project, Title: title})
	if err != nil {
		t.Fatalf("AddIdea: %v", err)
	}
	return added.Idea
}

// agentDone starts and completes an idea as agentOne: done, unconfirmed.
func (f backlogFixture) agentDone(t *testing.T, project, title string) domain.Idea {
	t.Helper()
	idea := f.add(t, project, title)
	ctx := context.Background()
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: idea.ID, Actor: agentOne}); err != nil {
		t.Fatalf("StartIdea: %v", err)
	}
	done, err := f.app.CompleteIdea(ctx, app.IdeaCompleteInput{ID: idea.ID, Actor: agentOne})
	if err != nil || !done.AwaitingConfirmation() {
		t.Fatalf("CompleteIdea = %+v, %v", done.Completion, err)
	}
	return done
}

func (f backlogFixture) deferred(t *testing.T, project, title string) domain.Idea {
	t.Helper()
	result, err := f.app.DeferIdea(context.Background(), app.IdeaDeferInput{
		ProjectID: project, Title: title, Why: "seen in a review", Actor: agentOne,
	})
	if err != nil || !result.Idea.AwaitingAcceptance() {
		t.Fatalf("DeferIdea = %+v, %v", result.Idea, err)
	}
	return result.Idea
}

func (f backlogFixture) post(t *testing.T, path, body string) (int, map[string]any) {
	t.Helper()
	response := request(f.testFixture, http.MethodPost, path, body, nil)
	return response.Code, decodeMap(t, response.Body.String())
}

func errorCode(body map[string]any) string {
	envelope, _ := body["error"].(map[string]any)
	code, _ := envelope["code"].(string)
	return code
}

func rowOf(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	row, ok := body["idea"].(map[string]any)
	if !ok {
		t.Fatalf("no idea in %v", body)
	}
	return row
}

// GET /v1/ideas/plan returns exactly the plan JSON of the app for the same
// data (the data of `brain plan --json`).
func TestIdeasPlanRouteEqualsAppPlan(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	f.add(t, "brain", "Plain next")
	claimed := f.add(t, "brain", "Claimed by an agent")
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: claimed.ID, Actor: agentTwo}); err != nil {
		t.Fatal(err)
	}
	f.agentDone(t, "brain", "Agent completed")
	f.deferred(t, "brain", "Agent deferred work")
	f.add(t, "other", "Other project idea")

	response := request(f.testFixture, http.MethodGet, "/v1/ideas/plan?project=brain", "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("plan = %d %s", response.Code, response.Body.String())
	}
	plan, err := f.app.IdeaPlan(ctx, app.IdeaPlanOptions{ProjectID: "brain"})
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(ideasview.PlanOf(plan))
	var got, expected any
	_ = json.Unmarshal(response.Body.Bytes(), &got)
	_ = json.Unmarshal(want, &expected)
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(expected)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("plan route\n%s\nwant\n%s", gotJSON, wantJSON)
	}
	body := decodeMap(t, response.Body.String())
	for key, length := range map[string]int{"in_work": 1, "from_agents": 1, "unconfirmed": 1, "next": 1} {
		if rows, _ := body[key].([]any); len(rows) != length {
			t.Fatalf("%s = %v", key, body[key])
		}
	}
	if strings.Contains(response.Body.String(), "Other project idea") {
		t.Fatal("plan lists another project's idea")
	}
	if code := request(f.testFixture, http.MethodGet, "/v1/ideas/plan?project=nope", "", nil).Code; code != http.StatusBadRequest {
		t.Fatalf("unknown project = %d", code)
	}
	missing := request(f.testFixture, http.MethodGet, "/v1/ideas/plan", "", nil)
	if body := decodeMap(t, missing.Body.String()); missing.Code != http.StatusBadRequest || errorCode(body) != "validation" ||
		body["error"].(map[string]any)["message"] != "project is required" {
		t.Fatalf("plan without project = %d %v", missing.Code, body)
	}
	if code := request(f.testFixture, http.MethodPost, "/v1/ideas/plan", "{}", nil).Code; code != http.StatusMethodNotAllowed {
		t.Fatalf("POST plan = %d", code)
	}
}

// List and get rows carry claim, completion and deferred (WP1).
func TestIdeaRowsCarryBacklogObjects(t *testing.T) {
	f := newBacklogFixture(t)
	done := f.agentDone(t, "brain", "Agent completed")
	deferred := f.deferred(t, "brain", "Agent deferred work")
	claimed := f.add(t, "brain", "Claimed")
	if _, err := f.app.StartIdea(context.Background(), app.IdeaStartInput{ID: claimed.ID, Actor: agentTwo}); err != nil {
		t.Fatal(err)
	}
	for id, key := range map[string]string{done.ID: "completion", deferred.ID: "deferred", claimed.ID: "claim"} {
		row := rowOf(t, decodeMap(t, request(f.testFixture, http.MethodGet, "/v1/ideas/"+id, "", nil).Body.String()))
		if _, ok := row[key].(map[string]any); !ok {
			t.Fatalf("get %s has no %s: %v", id, key, row)
		}
	}
	list := request(f.testFixture, http.MethodGet, "/v1/ideas?project=brain&status=done,someday,doing", "", nil).Body.String()
	for _, key := range []string{`"completion":{`, `"deferred":{`, `"claim":{`} {
		if !strings.Contains(list, key) {
			t.Fatalf("list has no %s: %s", key, list)
		}
	}
}

func TestIdeaConfirmRoutes(t *testing.T) {
	f := newBacklogFixture(t)
	done := f.agentDone(t, "brain", "Agent completed")
	code, body := f.post(t, "/v1/ideas/"+done.ID+"/confirm", `{}`)
	completion, _ := rowOf(t, body)["completion"].(map[string]any)
	if code != http.StatusOK || completion["confirmed"] != true {
		t.Fatalf("confirm = %d %v", code, body)
	}
	// Idempotent: a second confirm is 200 with the idea unchanged.
	if code, body := f.post(t, "/v1/ideas/"+done.ID+"/confirm", `{}`); code != http.StatusOK || rowOf(t, body)["id"] != done.ID {
		t.Fatalf("second confirm = %d %v", code, body)
	}
	open := f.add(t, "brain", "Still open")
	if code, body := f.post(t, "/v1/ideas/"+open.ID+"/confirm", `{}`); code != http.StatusBadRequest || errorCode(body) != "validation" {
		t.Fatalf("confirm of an open idea = %d %v", code, body)
	}
	if code, body := f.post(t, "/v1/ideas/idea-2026-01-01-missing-01aaaaaaaaaaaaaaaaaaaaaaaa/confirm", `{}`); code != http.StatusNotFound || errorCode(body) != "not_found" {
		t.Fatalf("unknown id = %d %v", code, body)
	}
	// Ids are global, as on every id route: another project's idea is found.
	other := f.agentDone(t, "other", "Other completed")
	if code, _ := f.post(t, "/v1/ideas/"+other.ID+"/confirm", `{}`); code != http.StatusOK {
		t.Fatalf("other project confirm = %d", code)
	}

	first, second := f.agentDone(t, "brain", "First"), f.agentDone(t, "brain", "Second")
	code, body = f.post(t, "/v1/ideas/confirm", `{"project":"brain","all":true}`)
	if changed, _ := body["changed"].([]any); code != http.StatusOK || len(changed) != 2 {
		t.Fatalf("bulk confirm = %d %v", code, body)
	}
	code, body = f.post(t, "/v1/ideas/confirm", `{"ids":["`+first.ID+`","`+second.ID+`"]}`)
	if skipped, _ := body["skipped"].([]any); code != http.StatusOK || len(skipped) != 2 {
		t.Fatalf("bulk confirm again = %d %v", code, body)
	}
	for _, bad := range []string{`{}`, `{"ids":["x"],"all":true,"project":"brain"}`, `{"ids":["x"],"project":"brain"}`} {
		if code, body := f.post(t, "/v1/ideas/confirm", bad); code != http.StatusBadRequest || errorCode(body) != "validation" {
			t.Fatalf("bulk %s = %d %v", bad, code, body)
		}
	}
}

func TestIdeaAcceptRoutes(t *testing.T) {
	f := newBacklogFixture(t)
	deferred := f.deferred(t, "brain", "Agent deferred work")
	code, body := f.post(t, "/v1/ideas/"+deferred.ID+"/accept", `{}`)
	provenance, _ := rowOf(t, body)["provenance"].(map[string]any)
	if code != http.StatusOK || provenance["reviewed"] != true {
		t.Fatalf("accept = %d %v", code, body)
	}
	if code, _ := f.post(t, "/v1/ideas/"+deferred.ID+"/accept", `{}`); code != http.StatusOK {
		t.Fatalf("second accept = %d", code)
	}
	f.deferred(t, "brain", "Another deferred item")
	f.deferred(t, "other", "Deferred elsewhere")
	code, body = f.post(t, "/v1/ideas/accept", `{"project":"brain","all":true}`)
	if changed, _ := body["changed"].([]any); code != http.StatusOK || len(changed) != 1 {
		t.Fatalf("bulk accept = %d %v", code, body)
	}
	plan, _ := f.app.IdeaPlan(context.Background(), app.IdeaPlanOptions{ProjectID: "other"})
	if len(plan.FromAgents) != 1 {
		t.Fatalf("bulk accept of brain touched other: %d", len(plan.FromAgents))
	}
}

func TestIdeaStartAndReleaseRoutes(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	idea := f.add(t, "brain", "Agent holds it")
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: idea.ID, Actor: agentOne}); err != nil {
		t.Fatal(err)
	}
	code, body := f.post(t, "/v1/ideas/"+idea.ID+"/start", `{"take_over":false}`)
	if code != http.StatusConflict || errorCode(body) != "conflict" ||
		!strings.Contains(body["error"].(map[string]any)["message"].(string), "cc-1") {
		t.Fatalf("start over an agent's claim = %d %v", code, body)
	}
	code, body = f.post(t, "/v1/ideas/"+idea.ID+"/start", `{"take_over":true}`)
	claim, _ := rowOf(t, body)["claim"].(map[string]any)
	previous, _ := body["previous_claim"].(map[string]any)
	if code != http.StatusOK || claim["holder"] != "owner" || previous["session"] != "cc-1" {
		t.Fatalf("take over = %d %v", code, body)
	}

	// The owner releases a live agent claim; the status goes back to open.
	held := f.add(t, "brain", "Held by an agent")
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: held.ID, Actor: agentTwo}); err != nil {
		t.Fatal(err)
	}
	code, body = f.post(t, "/v1/ideas/"+held.ID+"/release", `{}`)
	if row := rowOf(t, body); code != http.StatusOK || row["status"] != "open" || row["claim"] != nil {
		t.Fatalf("release = %d %v", code, body)
	}
	if code, body := f.post(t, "/v1/ideas/"+held.ID+"/release", `{}`); code != http.StatusBadRequest || errorCode(body) != "validation" {
		t.Fatalf("release of an unclaimed idea = %d %v", code, body)
	}

	someday := f.add(t, "brain", "Parked")
	status := domain.IdeaSomeday
	if _, err := f.app.UpdateIdea(ctx, app.IdeaUpdateInput{ID: someday.ID, Status: &status}); err != nil {
		t.Fatal(err)
	}
	if code, body := f.post(t, "/v1/ideas/"+someday.ID+"/start", `{}`); code != http.StatusOK || rowOf(t, body)["status"] != "doing" {
		t.Fatalf("owner start = %d %v", code, body)
	}
	if code, body := f.post(t, "/v1/ideas/"+someday.ID+"/release", `{}`); code != http.StatusOK || rowOf(t, body)["status"] != "someday" {
		t.Fatalf("release back to someday = %d %v", code, body)
	}
	if code, _ := f.post(t, "/v1/ideas/idea-2026-01-01-missing-01aaaaaaaaaaaaaaaaaaaaaaaa/start", `{}`); code != http.StatusNotFound {
		t.Fatalf("unknown start = %d", code)
	}
}

// No agent path: a body with session fields is refused before any use case.
func TestIdeaBacklogRoutesRefuseSessionFields(t *testing.T) {
	f := newBacklogFixture(t)
	idea := f.agentDone(t, "brain", "Agent completed")
	for _, path := range []string{"/start", "/release", "/confirm", "/accept"} {
		code, body := f.post(t, "/v1/ideas/"+idea.ID+path, `{"session_id":"cc-9"}`)
		if code != http.StatusBadRequest || errorCode(body) != "invalid_json" {
			t.Fatalf("%s with session_id = %d %v", path, code, body)
		}
	}
	for _, path := range []string{"/v1/ideas/confirm", "/v1/ideas/accept"} {
		if code, body := f.post(t, path, `{"ids":["`+idea.ID+`"],"harness":"claude"}`); code != http.StatusBadRequest || errorCode(body) != "invalid_json" {
			t.Fatalf("%s with harness = %d %v", path, code, body)
		}
	}
	if got, _ := f.app.GetIdea(context.Background(), idea.ID); got.Completion.Confirmed {
		t.Fatal("a refused request wrote")
	}
}

// Server mode (a store without ideas) answers 400 unsupported, as every
// other ideas route; a service without the backlog methods is unavailable.
func TestIdeaBacklogRoutesInServerMode(t *testing.T) {
	cfg := config.Default()
	cfg.Mode = config.ModeServer
	f := newFixtureWithIdeas(t, app.New(cfg, app.Dependencies{}))
	for _, call := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/ideas/plan?project=brain", ""},
		{http.MethodPost, "/v1/ideas/idea-x/start", `{}`},
		{http.MethodPost, "/v1/ideas/idea-x/release", `{}`},
		{http.MethodPost, "/v1/ideas/confirm", `{"ids":["idea-x"]}`},
		{http.MethodPost, "/v1/ideas/accept", `{"project":"brain","all":true}`},
	} {
		response := request(f, call.method, call.path, call.body, nil)
		if response.Code != http.StatusBadRequest || errorCode(decodeMap(t, response.Body.String())) != "unsupported" {
			t.Fatalf("%s %s = %d %s", call.method, call.path, response.Code, response.Body.String())
		}
	}
	type listOnly struct{ IdeaService }
	plain := newFixtureWithIdeas(t, listOnly{newFakeIdeas()})
	if response := request(plain, http.MethodGet, "/v1/ideas/plan?project=brain", "", nil); response.Code != http.StatusInternalServerError {
		t.Fatalf("service without backlog = %d", response.Code)
	}
}

// A bulk confirm is not all-or-nothing: A and C are confirmed, B (protected
// project) is skipped as "protected", and the call is 200. all over the
// protected project is 403 and writes nothing.
func TestIdeaBulkConfirmSkipsProtectedIdeas(t *testing.T) {
	f := newBacklogFixture(t)
	a, b, c := f.agentDone(t, "brain", "First"), f.agentDone(t, "other", "Protected"), f.agentDone(t, "brain", "Third")
	cfg := config.Default()
	cfg.Mode = config.ModeGit
	cfg.User = "alice"
	cfg.Limits.ProtectedProjects = []string{"other"}
	protected := backlogFixture{testFixture: newFixtureWithIdeas(t, app.New(cfg, app.Dependencies{Store: f.store})), app: f.app}

	code, body := protected.post(t, "/v1/ideas/confirm", `{"ids":["`+a.ID+`","`+b.ID+`","`+c.ID+`"]}`)
	changed, _ := body["changed"].([]any)
	skipped, _ := body["skipped"].([]any)
	if code != http.StatusOK || len(changed) != 2 || len(skipped) != 1 {
		t.Fatalf("bulk confirm = %d %v", code, body)
	}
	if skip := skipped[0].(map[string]any); skip["id"] != b.ID || skip["reason"] != "protected" {
		t.Fatalf("skipped = %v", skip)
	}
	if code, body := protected.post(t, "/v1/ideas/confirm", `{"ids":["`+b.ID+`"]}`); code != http.StatusOK || len(body["changed"].([]any)) != 0 {
		t.Fatalf("only protected = %d %v", code, body)
	}
	if code, body := protected.post(t, "/v1/ideas/confirm", `{"project":"other","all":true}`); code != http.StatusForbidden || errorCode(body) != "forbidden" {
		t.Fatalf("all over a protected project = %d %v", code, body)
	}
	if code, _ := protected.post(t, "/v1/ideas/"+b.ID+"/confirm", `{}`); code != http.StatusForbidden {
		t.Fatalf("single confirm of a protected idea = %d", code)
	}
	if got, _ := f.app.GetIdea(context.Background(), b.ID); got.Completion.Confirmed {
		t.Fatal("the protected idea was confirmed")
	}
}
