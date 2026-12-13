package serverstore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The visibility route walk (S4 §5, §13 item 2). Every GET route the API
// registers must be either a record read route with a probe below or an
// explicitly exempt route with a reason; a new read route without a
// visibility decision fails TestVisibilityRouteTable* until someone decides.
//
// The walk runs against the in-memory store and, when
// BRAIN_TEST_DATABASE_URL is set, against PostgreSQL, so both stores are held
// to the same expectations.

// visibilityExemptRoutes are GET routes that return no knowledge record
// content and reveal no record id.
var visibilityExemptRoutes = map[string]string{
	"GET /v1/auth/me":                       "the caller's own principal",
	"GET /v1/users":                         "accounts, admin only",
	"GET /v1/users/{id}":                    "accounts, admin only",
	"GET /v1/users/{id}/stats":              "counts only, admin only; the read of another user is audited (TestUserDisableRoutes*)",
	"GET /v1/tokens":                        "the caller's API tokens",
	"GET /v1/machines":                      "enrolled machines are credentials, not knowledge records; a member is filtered to self",
	"GET /v1/projects":                      "project metadata, filtered by the project ACL",
	"GET /v1/projects/{id}":                 "project metadata, gated by the project ACL",
	"GET /v1/projects/{id}/members":         "project ACL, admin only",
	"GET /v1/projects/{id}/state":           "project state is project-level and has no private form (S4 §5)",
	"GET /v1/audit":                         "admin audit trail; carries ids and actions, no content (read audit is S4 WP6)",
	"GET /v1/connectors/runs":               "connector runs are not knowledge records",
	"GET /v1/connectors/runs/{id}":          "connector runs are not knowledge records",
	"GET /v1/connectors/runs/{id}/markdown": "connector run export, not knowledge records",
	"GET /v1/settings":                      "server settings, admin only; no records (S4 §7)",
	"GET /v1/settings/{key}":                "server settings, admin only; no records (S4 §7)",
	"GET /v1/policy":                        "the client capture and reflection policy; no records (S4 §7)",
	"GET /v1/access-audit":                  "audit of reads, admin only; ids and counts, no content; not itself audited (S4 §9)",
	"GET /v1/access-audit/mine":             "the caller's own audit-of-read rows; ids and counts, no content (S4 §9)",
	"GET /v1/logs":                          "server log lines, audit.read (admin) only; redacted, no record content (S4 §10)",
	"GET /v1/logs/stream":                   "server log lines, audit.read (admin) only; redacted, no record content (S4 §10)",
	"GET /v1/hooks/health":                  "machine capture health: ids, harness names and times, no records; walked by TestWP7RouteWalk*",
	"GET /v1/admin/status":                  "build, readiness, schema version, retention job and bounded table counts, audit.read (admin) only; no records",
	"GET /v1/datasets/recipes":              "the server's recipe catalogue and the caller's own scope rights; no records",
	"GET /v1/stats/mine":                    "counts of the caller's own rows only; no record content",
}

// visibilityReadRoutes maps every record read route to its probe.
var visibilityReadRoutes = map[string]routeProbe{
	"GET /v1/notes/{id}":              getProbe("note", "/v1/notes/"),
	"GET /v1/decisions/{id}":          getProbe("decision", "/v1/decisions/"),
	"GET /v1/attempts/{id}":           getProbe("attempt", "/v1/attempts/"),
	"GET /v1/handoffs/{id}":           getProbe("handoff", "/v1/handoffs/"),
	"GET /v1/projects/{id}/notes":     listProbe("note", "notes"),
	"GET /v1/projects/{id}/decisions": listProbe("decision", "decisions"),
	"GET /v1/projects/{id}/attempts":  listProbe("attempt", "attempts"),
	"GET /v1/projects/{id}/handoffs":  listProbe("handoff", "handoffs"),
	"GET /v1/search":                  searchProbe,
	"GET /v1/revisions":               revisionsProbe,
	"GET /v1/events":                  eventsProbe,
	"GET /v1/graph":                   graphProbe,
}

var walkKinds = []string{"note", "decision", "attempt", "handoff"}

var walkVisibilities = []domain.Visibility{domain.VisibilityPrivate, domain.VisibilityProject, domain.VisibilityOrg}

// walkActors: owner wrote every record; other is a member of the restricted
// project; viewer is a global viewer member of it; outsider is a global
// member without access to it; admin bypasses the ACL.
var walkActors = []string{"owner", "other", "admin", "viewer", "outsider"}

const walkProject = "vis_walk"

// sees is the expected visibility of a record for an actor on routes
// addressed by record id or across projects.
func sees(actor string, visibility domain.Visibility) bool {
	switch visibility {
	case domain.VisibilityPrivate:
		return actor == "owner" || actor == "admin"
	case domain.VisibilityProject:
		return actor != "outsider"
	default:
		return true
	}
}

type walkRecord struct {
	kind       string
	visibility domain.Visibility
	id         string
	word       string
}

type walkFixture struct {
	t       *testing.T
	url     string
	tokens  map[string]string
	records []walkRecord
	// events holds, per actor, the entity ids of a full event replay.
	events map[string][]string
}

type routeProbe func(f *walkFixture, actor string, record walkRecord) (bool, int)

func TestVisibilityRouteTableMemory(t *testing.T) {
	runVisibilityRouteWalk(t, httpapi.NewMemoryStore())
}

func TestVisibilityRouteTablePostgres(t *testing.T) {
	runVisibilityRouteWalk(t, newTestStore(t))
}

func runVisibilityRouteWalk(t *testing.T, store httpapi.Store) {
	// Arrange
	api, f := newWalkFixture(t, store)
	routes := api.Routes()
	// Act + Assert: every GET route has a decision.
	for _, route := range routes {
		if !strings.HasPrefix(route, http.MethodGet+" ") {
			continue
		}
		_, probed := visibilityReadRoutes[route]
		probed = probed || sessionWalkRoutes[route] // walked by TestSessionRouteWalk*
		probed = probed || programWalkRoutes[route] // walked by TestProgramRouteWalk*
		probed = probed || datasetWalkRoutes[route] // walked by TestDatasetRouteWalk*
		_, exempt := visibilityExemptRoutes[route]
		if probed == exempt {
			t.Fatalf("route %q needs exactly one visibility decision: add a probe to visibilityReadRoutes or a reason to visibilityExemptRoutes", route)
		}
	}
	for route := range visibilityReadRoutes {
		if !slices.Contains(routes, route) {
			t.Fatalf("probe for %q, but the API no longer registers it", route)
		}
	}
	f.loadEvents()
	for route, probe := range visibilityReadRoutes {
		for _, record := range f.records {
			for _, actor := range walkActors {
				name := fmt.Sprintf("%s|%s|%s|%s", route, record.kind, record.visibility, actor)
				found, status := probe(f, actor, record)
				want := sees(actor, record.visibility)
				if (strings.HasPrefix(route, "GET /v1/projects/{id}/") || route == "GET /v1/graph") && actor == "outsider" {
					// Routes addressed by project keep the project gate even
					// for org records: the restricted project stays hidden.
					if status != http.StatusNotFound {
						t.Errorf("%s: status %d, want 404 (project gate)", name, status)
					}
					continue
				}
				if found != want {
					t.Errorf("%s: found = %v (status %d), want %v", name, found, status, want)
				}
			}
		}
	}
}

func newWalkFixture(t *testing.T, store httpapi.Store, configure ...func(*httpapi.Config)) (*httpapi.API, *walkFixture) {
	t.Helper()
	ctx := context.Background()
	cfg := httpapi.Config{
		Secret:         []byte("visibility-walk-signing-key-123456"),
		AccessTTL:      5 * time.Minute,
		RefreshTTL:     time.Hour,
		SSEHeartbeat:   time.Hour,
		PasswordParams: auth.Argon2Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1},
	}
	for _, apply := range configure {
		apply(&cfg)
	}
	api, err := httpapi.New(cfg, store)
	if err != nil {
		t.Fatalf("httpapi.New: %v", err)
	}
	server := httptest.NewServer(api.Handler())
	t.Cleanup(func() {
		server.Close()
		api.Close()
	})
	f := &walkFixture{t: t, url: server.URL, tokens: map[string]string{}, events: map[string][]string{}}
	roles := map[string]domain.Role{
		"owner": domain.RoleMember, "other": domain.RoleMember, "admin": domain.RoleAdmin,
		"viewer": domain.RoleViewer, "outsider": domain.RoleMember,
	}
	users := map[string]string{}
	for _, actor := range walkActors {
		user, _, err := store.CreateUser(ctx, domain.User{Login: "walk-" + actor, Role: roles[actor], AuthSource: "local"}, "")
		if err != nil {
			t.Fatalf("create %s: %v", actor, err)
		}
		users[actor] = user.ID
		raw, hash, display, err := auth.GenerateToken("brain_", 32)
		if err != nil {
			t.Fatalf("token: %v", err)
		}
		if _, err := store.CreateAPIToken(ctx, httpapi.APITokenRecord{
			UserID: user.ID, Name: "walk", Role: roles[actor], Prefix: display, TokenHash: hash, CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("create token %s: %v", actor, err)
		}
		f.tokens[actor] = raw
	}
	f.call(http.MethodPost, "/v1/projects", map[string]any{"id": walkProject, "name": walkProject}, "admin", http.StatusCreated)
	for _, actor := range []string{"owner", "other", "viewer"} {
		f.call(http.MethodPut, "/v1/projects/"+walkProject+"/members/"+users[actor], map[string]any{"role": "member"}, "admin", http.StatusCreated)
	}
	for _, kind := range walkKinds {
		for _, visibility := range walkVisibilities {
			f.records = append(f.records, f.createRecord(kind, visibility))
		}
	}
	return api, f
}

// createRecord creates one record as the owner. Org needs an admin, so an org
// record is created as project and shared to org by the admin.
func (f *walkFixture) createRecord(kind string, visibility domain.Visibility) walkRecord {
	word := "vwalk" + kind + string(visibility)
	create := visibility
	if visibility == domain.VisibilityOrg {
		create = domain.VisibilityProject
	}
	body := map[string]any{"visibility": string(create)}
	switch kind {
	case "note":
		body["title"], body["body"] = word, "walk body"
	case "handoff":
		body["summary"] = word
	default:
		body["title"] = word
	}
	payload := f.call(http.MethodPost, "/v1/projects/"+walkProject+"/"+kind+"s", body, "owner", http.StatusCreated)
	var created struct {
		ID         string `json:"id"`
		Visibility string `json:"visibility"`
	}
	if err := json.Unmarshal(payload, &created); err != nil || created.ID == "" || created.Visibility != string(create) {
		f.t.Fatalf("create %s: %+v, %v; body = %s", kind, created, err, payload)
	}
	if visibility == domain.VisibilityOrg {
		f.call(http.MethodPost, "/v1/records/"+kind+"/"+created.ID+"/share", map[string]any{"visibility": "org"}, "admin", http.StatusOK)
	}
	return walkRecord{kind: kind, visibility: visibility, id: created.ID, word: word}
}

func (f *walkFixture) call(method, path string, body any, actor string, want int) []byte {
	f.t.Helper()
	status, payload := f.request(method, path, body, actor)
	if status != want {
		f.t.Fatalf("%s %s as %s: status %d, want %d; body = %s", method, path, actor, status, want, payload)
	}
	return payload
}

func (f *walkFixture) request(method, path string, body any, actor string) (int, []byte) {
	f.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			f.t.Fatalf("marshal: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, f.url+path, reader)
	if err != nil {
		f.t.Fatalf("request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+f.tokens[actor])
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		f.t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, payload
}

// itemField collects field from every item of an {"items": [...]} body.
func itemField(t *testing.T, payload []byte, field string) []string {
	t.Helper()
	var body struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("decode items: %v; body = %s", err, payload)
	}
	out := make([]string, 0, len(body.Items))
	for _, item := range body.Items {
		value, _ := item[field].(string)
		out = append(out, value)
	}
	return out
}

func getProbe(kind, prefix string) routeProbe {
	return func(f *walkFixture, actor string, record walkRecord) (bool, int) {
		if record.kind != kind {
			return sees(actor, record.visibility), http.StatusOK
		}
		status, payload := f.request(http.MethodGet, prefix+record.id, nil, actor)
		switch status {
		case http.StatusOK:
			return strings.Contains(string(payload), record.id), status
		case http.StatusNotFound:
			return false, status
		default:
			f.t.Fatalf("GET %s%s as %s: unexpected status %d (an invisible record must be 404, never 403)", prefix, record.id, actor, status)
			return false, status
		}
	}
}

func listProbe(kind, plural string) routeProbe {
	return func(f *walkFixture, actor string, record walkRecord) (bool, int) {
		status, payload := f.request(http.MethodGet, "/v1/projects/"+walkProject+"/"+plural+"?limit=500", nil, actor)
		if status != http.StatusOK {
			return false, status
		}
		if record.kind != kind {
			return sees(actor, record.visibility), status
		}
		return slices.Contains(itemField(f.t, payload, "id"), record.id), status
	}
}

func searchProbe(f *walkFixture, actor string, record walkRecord) (bool, int) {
	status, payload := f.request(http.MethodGet, "/v1/search?q="+url.QueryEscape(record.word), nil, actor)
	if status != http.StatusOK {
		f.t.Fatalf("search as %s: status %d; body = %s", actor, status, payload)
	}
	// A search hit carries its id as "id" (searchHitResponse).
	return slices.Contains(itemField(f.t, payload, "id"), record.id), status
}

func revisionsProbe(f *walkFixture, actor string, record walkRecord) (bool, int) {
	path := "/v1/revisions?entityKind=" + record.kind + "&entityId=" + url.QueryEscape(record.id)
	status, payload := f.request(http.MethodGet, path, nil, actor)
	if status != http.StatusOK {
		f.t.Fatalf("revisions as %s: status %d; body = %s", actor, status, payload)
	}
	return slices.Contains(itemField(f.t, payload, "entityId"), record.id), status
}

// graphProbe reads the project graph (scope=project:<walk project>); the
// admin reads the organisation graph, its audited scope.
func graphProbe(f *walkFixture, actor string, record walkRecord) (bool, int) {
	scope := "project:" + walkProject
	if actor == "admin" {
		scope = "org"
	}
	status, payload := f.request(http.MethodGet, "/v1/graph?scope="+scope, nil, actor)
	if status != http.StatusOK {
		return false, status
	}
	var graph domain.KnowledgeGraph
	if err := json.Unmarshal(payload, &graph); err != nil {
		f.t.Fatalf("decode graph: %v; body = %s", err, payload)
	}
	node := slices.ContainsFunc(graph.Nodes, func(node domain.GraphNode) bool { return node.ID == record.id })
	// A record that is not a node leaves no trace: no id in an edge, no
	// title anywhere.
	trace := strings.Contains(string(payload), record.id) || strings.Contains(string(payload), record.word)
	if node != trace {
		f.t.Fatalf("graph as %s: node %v but trace %v of %s; body = %s", actor, node, trace, record.id, payload)
	}
	return node, status
}

func eventsProbe(f *walkFixture, actor string, record walkRecord) (bool, int) {
	return slices.Contains(f.events[actor], record.id), http.StatusOK
}

// loadEvents replays the whole event stream once per actor and keeps the
// entity ids it delivered.
func (f *walkFixture) loadEvents() {
	for _, actor := range walkActors {
		f.events[actor] = replayEventIDs(f.t, f.url, f.tokens[actor])
	}
}

// replayEventIDs opens GET /v1/events from revision 0 and collects the
// entityId of every revision frame until the stream is idle.
func replayEventIDs(t *testing.T, baseURL, token string) []string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/v1/events", nil)
	if err != nil {
		t.Fatalf("events request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Last-Event-ID", "0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open events: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("events status %d", resp.StatusCode)
	}
	lines := make(chan string)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	var ids []string
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				return ids
			}
			if data, found := strings.CutPrefix(line, "data: "); found {
				var ev struct {
					EntityID string `json:"entityId"`
				}
				if json.Unmarshal([]byte(data), &ev) == nil && ev.EntityID != "" {
					ids = append(ids, ev.EntityID)
				}
			}
		case <-time.After(500 * time.Millisecond):
			return ids
		}
	}
}
