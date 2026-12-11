package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// WP7 review round: access.require_reason on the admin graph scopes and
// admin hook health, the owner filter of the graph's candidate budget, the
// log stream cap and the hook health flags.

func TestGraphAdminScopesRequireAReasonWhenConfigured(t *testing.T) {
	// Arrange
	f := newWP6Fixture(t, nil)
	f.note(t, "bob", "bob private", "private")
	f.putSetting(t, f.super, domain.SettingRequireReason, true, http.StatusOK)
	scopes := []string{"user:" + f.users["bob"].ID, "org"}
	for _, scope := range scopes {
		// Act + Assert: no reason, then a reason.
		status, payload := headerRequest(t, http.MethodGet, f.url+"/v1/graph?scope="+scope, nil, f.admin, nil)
		if status != http.StatusBadRequest {
			t.Fatalf("%s without a reason = %d %s", scope, status, payload)
		}
		requireErrorCode(t, payload, accessReasonRequiredCode)
		reason := "synthetic case " + scope
		if status, payload := headerRequest(t, http.MethodGet, f.url+"/v1/graph?scope="+scope, nil, f.admin, map[string]string{AccessReasonHeader: reason}); status != http.StatusOK {
			t.Fatalf("%s with a reason = %d %s", scope, status, payload)
		}
		rows := 0
		for _, row := range f.allAccessAudit(t, "") {
			if row.Route == "GET /v1/graph" && row.Reason == reason {
				rows++
			}
		}
		if rows == 0 {
			t.Fatalf("%s: no audit row carries the reason", scope)
		}
	}
	// Own data needs no reason.
	f.do(t, http.MethodGet, "/v1/graph?scope=me", nil, f.admin, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/graph?scope=user:"+f.users["bob"].ID, nil, f.tokens["bob"], http.StatusOK)
}

func TestAdminHookHealthOfOthersRequiresAReasonWhenConfigured(t *testing.T) {
	// Arrange
	var reasons []string
	f := newSessionFixture(t, func(cfg *Config) {
		cfg.privateReadHook = func(r *http.Request, _ privateReadAction, _ []privateRead) error {
			reasons = append(reasons, r.Header.Get(AccessReasonHeader))
			return nil
		}
	})
	admin := f.sessions["admin"].AccessToken
	f.do(t, http.MethodPut, "/v1/settings/"+domain.SettingRequireReason, map[string]any{"value": true}, f.sessions["super"].AccessToken, http.StatusOK)
	// Act + Assert
	status, payload := headerRequest(t, http.MethodGet, f.ts.URL+"/v1/hooks/health", nil, admin, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("no reason = %d %s", status, payload)
	}
	requireErrorCode(t, payload, accessReasonRequiredCode)
	if status, payload := headerRequest(t, http.MethodGet, f.ts.URL+"/v1/hooks/health", nil, admin, map[string]string{AccessReasonHeader: "synthetic support case"}); status != http.StatusOK {
		t.Fatalf("with a reason = %d %s", status, payload)
	}
	if len(reasons) != 1 || reasons[0] != "synthetic support case" {
		t.Fatalf("audited reasons = %q", reasons)
	}
	// A member's own machines and an admin's own machines need none.
	f.do(t, http.MethodGet, "/v1/hooks/health", nil, f.sessions["member"].AccessToken, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/hooks/health?userId="+f.users["admin"].ID, nil, admin, http.StatusOK)
}

func TestGraphMeIsNotStarvedByOtherUsersRecords(t *testing.T) {
	// Arrange: a budget of 10 candidates and 15 project records of another
	// user in the project the owner also writes to.
	saved := graphMaxCandidates
	graphMaxCandidates = 10
	t.Cleanup(func() { graphMaxCandidates = saved })
	f := newWP6Fixture(t, nil)
	for i := range 15 {
		f.do(t, http.MethodPost, "/v1/projects/open/notes",
			map[string]any{"title": fmt.Sprintf("admin note %d", i), "body": "b", "visibility": "project"}, f.admin, http.StatusCreated)
	}
	own := createdID(t, f.do(t, http.MethodPost, "/v1/projects/open/notes",
		map[string]any{"title": "carol own", "body": "b", "visibility": "private"}, f.tokens["carol"], http.StatusCreated))
	// Act
	me := decodeGraph(t, f.do(t, http.MethodGet, "/v1/graph?scope=me", nil, f.tokens["carol"], http.StatusOK))
	org := decodeGraph(t, f.do(t, http.MethodGet, "/v1/graph?scope=project:open", nil, f.tokens["carol"], http.StatusOK))
	// Assert: the owner filter runs in the store, so scope=me is complete;
	// the project scope reads everyone's records and hits the budget.
	if !graphHas(me, own) || me.Truncated {
		t.Fatalf("scope=me = %+v", me)
	}
	if !org.Truncated {
		t.Fatalf("scope=project:open was not truncated: %d nodes", len(org.Nodes))
	}
}

func TestLogStreamsAreCapped(t *testing.T) {
	// Arrange
	f := newMachineFixtureWith(t, func(cfg *Config) { cfg.Logs = &fakeLogs{} })
	admin := f.sessions["admin"].AccessToken
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	open := func(ctx context.Context) *http.Response {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.ts.URL+"/v1/logs/stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+admin)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	streamCtx, closeStreams := context.WithCancel(ctx)
	for range maxLogStreams {
		resp := open(streamCtx)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("stream = %d", resp.StatusCode)
		}
	}
	// Act
	over := open(ctx)
	over.Body.Close()
	closeStreams()
	// Assert
	if over.StatusCode != http.StatusTooManyRequests || over.Header.Get("Retry-After") == "" {
		t.Fatalf("stream over the cap = %d (Retry-After %q)", over.StatusCode, over.Header.Get("Retry-After"))
	}
	for {
		resp := open(ctx)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("slots were not released after the streams closed")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type hookHealthAnswer struct {
	Items             []HookHealth `json:"items"`
	Truncated         bool         `json:"truncated"`
	LimitedToProjects bool         `json:"limitedToProjects"`
}

func decodeHookHealthAnswer(t *testing.T, payload []byte) hookHealthAnswer {
	t.Helper()
	var answer hookHealthAnswer
	if err := json.Unmarshal(payload, &answer); err != nil {
		t.Fatalf("decode %s: %v", payload, err)
	}
	return answer
}

func TestHookHealthFlagsAndUpdatedWindow(t *testing.T) {
	// Arrange: a session started 40 days ago and updated now, and a second
	// one on another machine.
	f := newSessionFixture(t, nil)
	old := sessionRecord(t, sessionNativeOne, machineA)
	old.StartedAt = f.clock.Now().Add(-40 * 24 * time.Hour)
	id, err := domain.NewSessionID("claude", sessionNativeOne, machineA, old.StartedAt)
	if err != nil {
		t.Fatal(err)
	}
	old.ID = id
	f.put(t, f.tokens["member-a"], old, nil, http.StatusCreated)
	f.put(t, f.tokens["member-b"], sessionRecord(t, "native-two", machineB), nil, http.StatusCreated)
	member := f.sessions["member"].AccessToken
	f.do(t, http.MethodPost, "/v1/projects", map[string]any{"id": "elsewhere", "name": "Elsewhere"}, f.sessions["admin"].AccessToken, http.StatusCreated)
	limited, _ := mintToken(t, aclFixture{url: f.ts.URL}, member, map[string]any{"projectIds": []string{"elsewhere"}}, http.StatusCreated)
	// Act
	full := decodeHookHealthAnswer(t, f.do(t, http.MethodGet, "/v1/hooks/health", nil, member, http.StatusOK))
	narrow := decodeHookHealthAnswer(t, f.do(t, http.MethodGet, "/v1/hooks/health", nil, limited, http.StatusOK))
	saved := hookHealthMaxSessions
	hookHealthMaxSessions = 1
	capped := decodeHookHealthAnswer(t, f.do(t, http.MethodGet, "/v1/hooks/health", nil, member, http.StatusOK))
	hookHealthMaxSessions = saved
	// Assert
	counted := 0
	for _, item := range full.Items {
		for _, harness := range item.Harnesses {
			counted += harness.Sessions
		}
	}
	if counted != 2 || full.Truncated || full.LimitedToProjects {
		t.Fatalf("full = %+v", full)
	}
	if !narrow.LimitedToProjects || narrow.Truncated {
		t.Fatalf("limited token = %+v", narrow)
	}
	if !capped.Truncated {
		t.Fatalf("capped = %+v", capped)
	}
	if !strings.Contains(string(f.do(t, http.MethodGet, "/v1/hooks/health", nil, member, http.StatusOK)), `"limitedToProjects":false`) {
		t.Fatal("limitedToProjects is not always present")
	}
}
