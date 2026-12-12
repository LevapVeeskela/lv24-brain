package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// GET /v1/graph (S4 §10): built from what the caller reads, hidden records
// leave no trace, admin scopes are audited and fail closed. Synthetic data.

func decodeGraph(t *testing.T, payload []byte) domain.KnowledgeGraph {
	t.Helper()
	var graph domain.KnowledgeGraph
	if err := json.Unmarshal(payload, &graph); err != nil {
		t.Fatalf("decode graph: %v; %s", err, payload)
	}
	return graph
}

func graphHas(graph domain.KnowledgeGraph, id string) bool {
	return slices.ContainsFunc(graph.Nodes, func(node domain.GraphNode) bool { return node.ID == id })
}

func graphKinds(graph domain.KnowledgeGraph) []string {
	var kinds []string
	for _, node := range graph.Nodes {
		if !slices.Contains(kinds, node.Kind) {
			kinds = append(kinds, node.Kind)
		}
	}
	slices.Sort(kinds)
	return kinds
}

// graphFixture: in project demo the member has a private note and a project
// note linking to other's private note; other has a private note (with a
// relation to the member's project note) and a project note. Both have a
// session on their machines.
type graphFixture struct {
	*sessionFixture
	rec                                 *readRecorder
	memberPrivate, memberShared         string
	otherPrivate, otherShared           string
	memberSession, otherSession, hidden string
	relationTitle                       string
}

func newGraphFixture(t *testing.T, mutate func(*Config)) *graphFixture {
	t.Helper()
	rec := &readRecorder{reads: map[string][]privateRead{}}
	f := &graphFixture{rec: rec, hidden: "hidden-title-of-other"}
	f.sessionFixture = newSessionFixture(t, func(cfg *Config) {
		cfg.privateReadHook = rec.hook
		if mutate != nil {
			mutate(cfg)
		}
	})
	note := func(token, title, body, visibility string, tags ...string) string {
		return createdID(t, f.do(t, http.MethodPost, "/v1/projects/"+sessionProject+"/notes",
			map[string]any{"title": title, "body": body, "visibility": visibility, "tags": tags}, token, http.StatusCreated))
	}
	member, other := f.sessions["member"].AccessToken, f.sessions["other"].AccessToken
	f.otherPrivate = note(other, f.hidden, "secret body", "private", "hidden-tag")
	f.otherShared = note(other, "other shared", "see [["+f.otherPrivate+"]]", "project")
	f.memberPrivate = note(member, "member private", "mine", "private", "shared-tag")
	f.memberShared = note(member, "member shared", "points at [["+f.otherPrivate+"]] and [["+f.memberPrivate+"]]", "project", "shared-tag")
	f.do(t, http.MethodPost, "/v1/relations", map[string]any{"projectId": sessionProject, "id": f.otherPrivate,
		"relations": []map[string]any{{"target": f.memberShared, "relation": "relates_to"}}}, other, http.StatusOK)
	own, theirs := sessionRecord(t, sessionNativeOne, machineA), sessionRecord(t, "native-theirs", sessionMachineC)
	f.put(t, f.tokens["member-a"], own, nil, http.StatusCreated)
	f.put(t, f.tokens["other-c"], theirs, nil, http.StatusCreated)
	f.memberSession, f.otherSession = own.ID, theirs.ID
	return f
}

func (f *graphFixture) graph(t *testing.T, token, query string, want int) ([]byte, domain.KnowledgeGraph) {
	t.Helper()
	payload := f.do(t, http.MethodGet, "/v1/graph"+query, nil, token, want)
	if want != http.StatusOK {
		return payload, domain.KnowledgeGraph{}
	}
	return payload, decodeGraph(t, payload)
}

// requireNoTrace fails when the answer names a hidden record anywhere: node,
// edge end, label or count.
func (f *graphFixture) requireNoTrace(t *testing.T, payload []byte, graph domain.KnowledgeGraph, hidden ...string) {
	t.Helper()
	for _, value := range append(hidden, f.hidden, "hidden-tag") {
		if strings.Contains(string(payload), value) {
			t.Fatalf("graph leaks %q: %s", value, payload)
		}
	}
	for _, edge := range graph.Edges {
		if !graphHas(graph, edge.From) || !graphHas(graph, edge.To) {
			t.Fatalf("edge %+v has an end that is not a node", edge)
		}
	}
	if graph.Stats.DanglingEdges != 0 || graph.Stats.Nodes != len(graph.Nodes) || graph.Stats.Edges != len(graph.Edges) {
		t.Fatalf("stats = %+v for %d nodes, %d edges", graph.Stats, len(graph.Nodes), len(graph.Edges))
	}
}

func TestGraphMemberSeesOnlyWhatItReads(t *testing.T) {
	// Arrange
	f := newGraphFixture(t, nil)
	member := f.sessions["member"].AccessToken
	// Act
	payload, mine := f.graph(t, member, "", http.StatusOK)
	projectPayload, project := f.graph(t, member, "?scope=project:"+sessionProject, http.StatusOK)
	// Assert: me = the member's own records and sessions.
	f.requireNoTrace(t, payload, mine, f.otherPrivate, f.otherSession)
	for _, id := range []string{f.memberPrivate, f.memberShared, f.memberSession, domain.GraphProjectIDPrefix + sessionProject, domain.GraphTagIDPrefix + "shared-tag"} {
		if !graphHas(mine, id) {
			t.Fatalf("me graph lacks %s: %s", id, payload)
		}
	}
	if graphHas(mine, f.otherShared) || !slices.Equal(mine.Stats.UnavailableKinds, []string{domain.GraphNodeIdea}) {
		t.Fatalf("me graph = %s", payload)
	}
	// project = everything the member reads in the project, still without
	// the private note or session of other.
	f.requireNoTrace(t, projectPayload, project, f.otherPrivate, f.otherSession)
	if !graphHas(project, f.otherShared) || !graphHas(project, f.memberPrivate) {
		t.Fatalf("project graph = %s", projectPayload)
	}
	if slices.Contains(graphKinds(project), domain.GraphNodeUser) || slices.Contains(graphKinds(project), domain.GraphNodeMachine) {
		t.Fatalf("a member graph has people: %v", graphKinds(project))
	}
	if f.rec.total() != 0 {
		t.Fatalf("member reads reached the audit: %v", f.rec.reads)
	}
}

func TestGraphScopesNeedAnAdmin(t *testing.T) {
	// Arrange
	f := newGraphFixture(t, nil)
	member := f.sessions["member"].AccessToken
	// Act + Assert
	requireErrorCode(t, f.do(t, http.MethodGet, "/v1/graph?scope=org", nil, member, http.StatusForbidden), "forbidden")
	requireErrorCode(t, f.do(t, http.MethodGet, "/v1/graph?scope=user:"+f.users["other"].ID, nil, member, http.StatusForbidden), "forbidden")
	f.do(t, http.MethodGet, "/v1/graph?scope=org", nil, f.tokens["member-a"], http.StatusForbidden)
	// Their own id is the me scope.
	_, self := f.graph(t, member, "?scope=user:"+f.users["member"].ID, http.StatusOK)
	if !graphHas(self, f.memberPrivate) || graphHas(self, f.otherShared) {
		t.Fatalf("user:<self> = %+v", self)
	}
	// A project the caller cannot read answers like a missing one.
	f.do(t, http.MethodGet, "/v1/graph?scope=project:missing", nil, member, http.StatusNotFound)
	for _, query := range []string{"?scope=everyone", "?scope=user:", "?kinds=bogus", "?limit=0", "?limit=5001", "?since=yesterday",
		"?since=2026-12-09T00:00:00Z&until=2026-12-08T00:00:00Z"} {
		f.do(t, http.MethodGet, "/v1/graph"+query, nil, member, http.StatusBadRequest)
	}
	f.do(t, http.MethodGet, "/v1/graph?scope=user:01jd0000000000000000000099", nil, f.sessions["admin"].AccessToken, http.StatusNotFound)
	if f.rec.total() != 0 {
		t.Fatalf("refused reads reached the audit: %v", f.rec.reads)
	}
}

func TestGraphMachineTokenIsItsUser(t *testing.T) {
	// Arrange
	f := newGraphFixture(t, nil)
	// Act
	payload, graph := f.graph(t, f.tokens["member-a"], "", http.StatusOK)
	// Assert
	f.requireNoTrace(t, payload, graph, f.otherPrivate, f.otherSession)
	if !graphHas(graph, f.memberPrivate) || !graphHas(graph, f.memberSession) {
		t.Fatalf("machine token graph = %s", payload)
	}
}

func TestGraphAdminScopesAreAudited(t *testing.T) {
	// Arrange
	f := newGraphFixture(t, nil)
	admin := f.sessions["admin"].AccessToken
	member, other := f.users["member"].ID, f.users["other"].ID
	// Act
	orgPayload, org := f.graph(t, admin, "?scope=org", http.StatusOK)
	_, user := f.graph(t, admin, "?scope=user:"+member, http.StatusOK)
	// Assert: org has every record, session, user and machine.
	for _, id := range []string{f.otherPrivate, f.memberPrivate, f.memberSession, f.otherSession,
		domain.GraphUserIDPrefix + member, domain.GraphUserIDPrefix + other,
		domain.GraphMachineIDPrefix + machineA, domain.GraphMachineIDPrefix + sessionMachineC} {
		if !graphHas(org, id) {
			t.Fatalf("org graph lacks %s: %s", id, orgPayload)
		}
	}
	owns := slices.ContainsFunc(org.Edges, func(edge domain.GraphEdge) bool {
		return edge.From == domain.GraphUserIDPrefix+member && edge.To == f.memberSession && edge.Type == domain.GraphEdgeOwns
	})
	ran := slices.ContainsFunc(org.Edges, func(edge domain.GraphEdge) bool {
		return edge.From == domain.GraphMachineIDPrefix+sessionMachineC && edge.To == f.otherSession && edge.Type == domain.GraphEdgeRan
	})
	if !owns || !ran {
		t.Fatalf("org edges = %+v", org.Edges)
	}
	for _, id := range []string{f.otherPrivate, f.memberPrivate, f.memberSession, f.otherSession} {
		if !f.rec.saw("GET /v1/graph", id) {
			t.Fatalf("org read of %s not audited: %v", id, f.rec.reads)
		}
	}
	if f.rec.saw("GET /v1/graph", f.memberShared) {
		t.Fatalf("a project note was audited: %v", f.rec.reads)
	}
	// user:<id> = that user's records, plus one graph row naming the subject.
	if !graphHas(user, f.memberPrivate) || graphHas(user, f.otherPrivate) || graphHas(user, f.otherShared) {
		t.Fatalf("user graph = %+v", user)
	}
	if !f.rec.saw("GET /v1/graph", domain.GraphUserIDPrefix+member) {
		t.Fatalf("user graph not audited: %v", f.rec.reads)
	}
}

func TestGraphAdminReadFailsClosed(t *testing.T) {
	// Arrange
	f := newGraphFixture(t, func(cfg *Config) {
		cfg.privateReadHook = func(*http.Request, privateReadAction, []privateRead) error { return errors.New("audit sink down") }
	})
	admin := f.sessions["admin"].AccessToken
	// Act + Assert: both admin scopes refuse; the member's own graph does not
	// reach the sink.
	requireErrorCode(t, f.do(t, http.MethodGet, "/v1/graph?scope=org", nil, admin, http.StatusServiceUnavailable), "audit_unavailable")
	requireErrorCode(t, f.do(t, http.MethodGet, "/v1/graph?scope=user:"+f.users["member"].ID, nil, admin, http.StatusServiceUnavailable), "audit_unavailable")
	f.graph(t, f.sessions["member"].AccessToken, "", http.StatusOK)
}

func TestGraphAccessAuditRowsAndSinkFailure(t *testing.T) {
	// Arrange: the real access audit of the WP6 fixture.
	f := newWP6Fixture(t, nil)
	private := f.note(t, "bob", "bob private", "private")
	// Act
	f.do(t, http.MethodGet, "/v1/graph?scope=user:"+f.users["bob"].ID, nil, f.admin, http.StatusOK)
	// Assert
	rows := f.allAccessAudit(t, "")
	kinds := map[string]bool{}
	for _, row := range rows {
		if row.SubjectUserID != f.users["bob"].ID || row.Route != "GET /v1/graph" {
			t.Fatalf("row = %+v", row)
		}
		kinds[row.EntityKind+":"+row.EntityID] = true
	}
	if !kinds["graph:"+domain.GraphUserIDPrefix+f.users["bob"].ID] || !kinds["note:"+private] {
		t.Fatalf("rows = %+v", rows)
	}
	// A failing sink refuses the read.
	f.faults.failAudit.Store(true)
	requireErrorCode(t, f.do(t, http.MethodGet, "/v1/graph?scope=org", nil, f.admin, http.StatusServiceUnavailable), "audit_unavailable")
}

func TestGraphProjectLimitedTokenAndRestrictedProject(t *testing.T) {
	// Arrange: carol is not a member of the restricted project secret.
	f := newWP6Fixture(t, nil)
	hidden := f.note(t, "bob", "restricted project note", "project")
	open := createdID(t, f.do(t, http.MethodPost, "/v1/projects/open/notes",
		map[string]any{"title": "open note", "body": "b", "visibility": "project"}, f.tokens["carol"], http.StatusCreated))
	openOnly, _ := mintToken(t, f.aclFixture, f.admin, map[string]any{"projectIds": []string{"open"}}, http.StatusCreated)
	// Act
	carol := f.do(t, http.MethodGet, "/v1/graph?scope=project:open", nil, f.tokens["carol"], http.StatusOK)
	limited := f.do(t, http.MethodGet, "/v1/graph?scope=org", nil, openOnly, http.StatusOK)
	// Assert
	f.do(t, http.MethodGet, "/v1/graph?scope=project:secret", nil, f.tokens["carol"], http.StatusNotFound)
	f.do(t, http.MethodGet, "/v1/graph?scope=project:secret", nil, openOnly, http.StatusNotFound)
	for name, payload := range map[string][]byte{"carol": carol, "limited admin": limited} {
		graph := decodeGraph(t, payload)
		if strings.Contains(string(payload), hidden) || strings.Contains(string(payload), "secret") || !graphHas(graph, open) {
			t.Fatalf("%s graph = %s", name, payload)
		}
	}
}

func TestGraphNodeCapComesAfterTheFilter(t *testing.T) {
	// Arrange
	f := newGraphFixture(t, nil)
	member := f.sessions["member"].AccessToken
	// Act
	payload, capped := f.graph(t, member, "?limit=2", http.StatusOK)
	_, notes := f.graph(t, member, "?kinds=note", http.StatusOK)
	// Assert
	f.requireNoTrace(t, payload, capped, f.otherPrivate, f.otherSession)
	if !capped.Truncated || len(capped.Nodes) != 2 || capped.Stats.TotalNodes <= 2 {
		t.Fatalf("capped = %s", payload)
	}
	if !slices.Equal(graphKinds(notes), []string{domain.GraphNodeNote}) || len(notes.Nodes) != 2 || notes.Truncated {
		t.Fatalf("notes = %+v", notes)
	}
	if notes.Stats.UnavailableKinds != nil {
		t.Fatalf("a graph without ideas reports them unavailable: %+v", notes.Stats)
	}
}

// TestGraphUserScopeCheckOrder: the capability comes first, so a member
// learns nothing about whether a user exists (403 for both); for an admin
// the subject's existence comes before the reason, as for records, where a
// missing record is 404 whatever the headers say and the reason is asked
// only for data that exists.
func TestGraphUserScopeCheckOrder(t *testing.T) {
	// Arrange
	f := newGraphFixture(t, nil)
	f.do(t, http.MethodPut, "/v1/settings/"+domain.SettingRequireReason, map[string]any{"value": true}, f.sessions["super"].AccessToken, http.StatusOK)
	member, admin := f.sessions["member"].AccessToken, f.sessions["admin"].AccessToken
	missing := "/v1/graph?scope=user:01jd0000000000000000000099"
	existing := "/v1/graph?scope=user:" + f.users["other"].ID
	// Act + Assert
	requireErrorCode(t, f.do(t, http.MethodGet, missing, nil, member, http.StatusForbidden), "forbidden")
	requireErrorCode(t, f.do(t, http.MethodGet, existing, nil, member, http.StatusForbidden), "forbidden")
	requireErrorCode(t, f.do(t, http.MethodGet, missing, nil, admin, http.StatusNotFound), "not_found")
	requireErrorCode(t, f.do(t, http.MethodGet, existing, nil, admin, http.StatusBadRequest), accessReasonRequiredCode)
	if status, payload := headerRequest(t, http.MethodGet, f.ts.URL+existing, nil, admin, map[string]string{AccessReasonHeader: "support case"}); status != http.StatusOK {
		t.Fatalf("with a reason = %d %s", status, payload)
	}
}
