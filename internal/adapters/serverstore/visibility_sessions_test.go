package serverstore

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The session read routes of S4 §6.2 in the visibility route walk: each is
// walked as member A (the owner of the sessions), member B and an admin,
// against the memory store and PostgreSQL. A member lists only their own
// sessions; a detail route shows another user's session only when it is a
// project session; an admin reads everything.

// sessionWalkRoutes are the session read routes; runVisibilityRouteWalk
// counts them as decided.
var sessionWalkRoutes = map[string]bool{
	"GET /v1/sessions":              true,
	"GET /v1/sessions/{id}":         true,
	"GET /v1/sessions/{id}/events":  true,
	"GET /v1/sessions/{id}/records": true,
}

var sessionWalkActors = []string{"member-a", "member-b", "admin"}

type sessionWalkSession struct {
	id         string
	owner      string
	visibility domain.Visibility
}

func TestSessionRouteWalkMemory(t *testing.T) {
	runSessionRouteWalk(t, httpapi.NewMemoryStore())
}

func TestSessionRouteWalkPostgres(t *testing.T) {
	runSessionRouteWalk(t, newTestStore(t))
}

func runSessionRouteWalk(t *testing.T, store httpapi.Store) {
	// Arrange
	f, sessions := newSessionWalk(t, store)
	// Act + Assert
	for route := range sessionWalkRoutes {
		for _, session := range sessions {
			for _, actor := range sessionWalkActors {
				name := fmt.Sprintf("%s|%s|%s|%s", route, session.owner, session.visibility, actor)
				found := f.probeSession(route, session, actor)
				if want := sessionWalkSees(route, actor, session); found != want {
					t.Errorf("%s: found = %v, want %v", name, found, want)
				}
			}
		}
	}
}

// sessionWalkSees is the expected visibility of a session on a route.
func sessionWalkSees(route, actor string, session sessionWalkSession) bool {
	switch {
	case actor == "admin" || actor == session.owner:
		return true
	case route == "GET /v1/sessions":
		// A member is always filtered to self (S4 §13 item 3).
		return false
	default:
		return session.visibility == domain.VisibilityProject
	}
}

func (f *walkFixture) probeSession(route string, session sessionWalkSession, actor string) bool {
	if route == "GET /v1/sessions" {
		status, payload := f.request(http.MethodGet, "/v1/sessions?limit=500", nil, actor)
		if status != http.StatusOK {
			f.t.Fatalf("list as %s: status %d; body = %s", actor, status, payload)
		}
		return slices.Contains(itemField(f.t, payload, "id"), session.id)
	}
	path := strings.Replace(strings.TrimPrefix(route, "GET "), "{id}", session.id, 1)
	status, payload := f.request(http.MethodGet, path, nil, actor)
	switch status {
	case http.StatusOK:
		return route != "GET /v1/sessions/{id}" || strings.Contains(string(payload), session.id)
	case http.StatusNotFound:
		return false
	default:
		f.t.Fatalf("GET %s as %s: unexpected status %d (an invisible session must be 404, never 403)", path, actor, status)
		return false
	}
}

func newSessionWalk(t *testing.T, store httpapi.Store) (*walkFixture, []sessionWalkSession) {
	t.Helper()
	ctx := context.Background()
	api, err := httpapi.New(httpapi.Config{
		Secret:         []byte("session-walk-signing-key-12345678"),
		AccessTTL:      5 * time.Minute,
		RefreshTTL:     time.Hour,
		SSEHeartbeat:   time.Hour,
		PasswordParams: auth.Argon2Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1},
	}, store)
	if err != nil {
		t.Fatalf("httpapi.New: %v", err)
	}
	server := httptest.NewServer(api.Handler())
	t.Cleanup(func() {
		server.Close()
		api.Close()
	})
	f := &walkFixture{t: t, url: server.URL, tokens: map[string]string{}, events: map[string][]string{}}
	machines := map[string]string{"member-a": "01jd00000000000000000000a1", "member-b": "01jd00000000000000000000b1"}
	for _, actor := range sessionWalkActors {
		role := domain.RoleMember
		if actor == "admin" {
			role = domain.RoleAdmin
		}
		user, _, err := store.CreateUser(ctx, domain.User{Login: "swalk-" + actor, Role: role, AuthSource: "local"}, "")
		if err != nil {
			t.Fatalf("create %s: %v", actor, err)
		}
		raw, hash, display, err := auth.GenerateToken("brain_", 32)
		if err != nil {
			t.Fatalf("token: %v", err)
		}
		token := httpapi.APITokenRecord{UserID: user.ID, Name: "walk", Role: role, Prefix: display, TokenHash: hash, CreatedAt: time.Now().UTC()}
		if machine, ok := machines[actor]; ok {
			enrolled := domain.EnrolledMachine{ID: machine, UserID: user.ID, Name: "devbox", OS: "linux", Arch: "amd64"}
			if _, _, _, err := store.EnrollMachine(ctx, enrolled, token, time.Now().UTC()); err != nil {
				t.Fatalf("enrol %s: %v", actor, err)
			}
		} else if _, err := store.CreateAPIToken(ctx, token); err != nil {
			t.Fatalf("create token %s: %v", actor, err)
		}
		f.tokens[actor] = raw
	}
	f.call(http.MethodPost, "/v1/projects", map[string]any{"id": walkProject, "name": walkProject}, "admin", http.StatusCreated)
	started := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	var sessions []sessionWalkSession
	for i, spec := range []struct {
		owner      string
		visibility domain.Visibility
	}{{"member-a", domain.VisibilityPrivate}, {"member-a", domain.VisibilityProject}, {"member-b", domain.VisibilityPrivate}} {
		native := fmt.Sprintf("walk-native-%d", i)
		id, err := domain.NewSessionID("claude", native, machines[spec.owner], started)
		if err != nil {
			t.Fatal(err)
		}
		body := map[string]any{
			"id": id, "projectId": walkProject, "schemaVersion": 1, "harness": "claude", "session": native,
			"machine": "devbox", "machineId": machines[spec.owner], "status": "open", "startedAt": started,
			"capture": "metadata", "visibility": string(spec.visibility),
		}
		f.call(http.MethodPut, "/v1/sessions/"+id, body, spec.owner, http.StatusCreated)
		events := map[string]any{"events": []map[string]any{{"seq": 1, "t": started, "e": "tool", "tool": "Bash"}}}
		raw, _ := json.Marshal(events)
		req, _ := http.NewRequest(http.MethodPost, f.url+"/v1/sessions/"+id+"/events", strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer "+f.tokens[spec.owner])
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "walk-"+native)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("events for %s: %v %v", id, resp, err)
		}
		_ = resp.Body.Close()
		sessions = append(sessions, sessionWalkSession{id: id, owner: spec.owner, visibility: spec.visibility})
	}
	return f, sessions
}

// TestSessionShareWalk* walk POST /v1/sessions/{id}/share (S4 WP6): an
// invisible session is 404, a visible one the caller may not share is 403,
// the owner and an admin change it.
func TestSessionShareWalkMemory(t *testing.T) {
	runSessionShareWalk(t, httpapi.NewMemoryStore())
}

func TestSessionShareWalkPostgres(t *testing.T) {
	runSessionShareWalk(t, newTestStore(t))
}

func runSessionShareWalk(t *testing.T, store httpapi.Store) {
	// Arrange
	f, sessions := newSessionWalk(t, store)
	share := func(session sessionWalkSession, actor, visibility string) int {
		status, _ := f.request(http.MethodPost, "/v1/sessions/"+session.id+"/share", map[string]any{"visibility": visibility}, actor)
		return status
	}
	privateA, projectA, privateB := sessions[0], sessions[1], sessions[2]
	// Act + Assert
	cases := []struct {
		name    string
		session sessionWalkSession
		actor   string
		target  string
		want    int
	}{
		{"other member, private", privateA, "member-b", "project", http.StatusNotFound},
		{"other member, project", projectA, "member-b", "private", http.StatusForbidden},
		{"owner widens", privateA, "member-a", "project", http.StatusOK},
		{"owner narrows", projectA, "member-a", "private", http.StatusOK},
		{"org refused", privateB, "member-b", "org", http.StatusBadRequest},
		{"admin narrows another user's", privateA, "admin", "private", http.StatusOK},
	}
	for _, tc := range cases {
		if got := share(tc.session, tc.actor, tc.target); got != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, got, tc.want)
		}
	}
}
