package serverstore

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The S4 WP7 routes (graph, logs, hook health) with the actors the main walk
// does not have: a project-limited token, a machine-bound token, and an admin
// with the access audit on and off. Both stores.

const wp7Machine = "01jd00000000000000000000c1"

func TestWP7RouteWalkMemory(t *testing.T) {
	runWP7RouteWalk(t, httpapi.NewMemoryStore())
}

func TestWP7RouteWalkPostgres(t *testing.T) {
	runWP7RouteWalk(t, newTestStore(t))
}

// addWalkActor creates a user with an API token (record mutated by with) and
// returns the user id.
func addWalkActor(t *testing.T, store httpapi.Store, f *walkFixture, actor string, role domain.Role, with func(*httpapi.APITokenRecord) func(httpapi.APITokenRecord) error) string {
	t.Helper()
	ctx := context.Background()
	user, _, err := store.CreateUser(ctx, domain.User{Login: "wp7-" + actor, Role: role, AuthSource: "local"}, "")
	if err != nil {
		t.Fatalf("create %s: %v", actor, err)
	}
	raw, hash, display, err := auth.GenerateToken("brain_", 32)
	if err != nil {
		t.Fatal(err)
	}
	record := httpapi.APITokenRecord{UserID: user.ID, Name: "wp7", Role: role, Prefix: display, TokenHash: hash, CreatedAt: time.Now().UTC()}
	save := func(record httpapi.APITokenRecord) error { _, err := store.CreateAPIToken(ctx, record); return err }
	if with != nil {
		save = with(&record)
	}
	if err := save(record); err != nil {
		t.Fatalf("token %s: %v", actor, err)
	}
	f.tokens[actor] = raw
	return user.ID
}

func (f *walkFixture) graphIDs(actor, query string) []string {
	f.t.Helper()
	var graph domain.KnowledgeGraph
	if err := json.Unmarshal(f.call(http.MethodGet, "/v1/graph"+query, nil, actor, http.StatusOK), &graph); err != nil {
		f.t.Fatalf("decode graph: %v", err)
	}
	ids := make([]string, 0, len(graph.Nodes))
	for _, node := range graph.Nodes {
		ids = append(ids, node.ID)
	}
	return ids
}

func (f *walkFixture) accessAuditIDs(actor string) []string {
	f.t.Helper()
	return itemField(f.t, f.call(http.MethodGet, "/v1/access-audit?limit=500", nil, actor, http.StatusOK), "entityId")
}

func runWP7RouteWalk(t *testing.T, store httpapi.Store) {
	// Arrange
	_, f := newWalkFixture(t, store)
	ctx := context.Background()
	f.call(http.MethodPost, "/v1/projects", map[string]any{"id": "vis_wp7", "name": "vis_wp7"}, "admin", http.StatusCreated)
	owner := f.userID("owner")
	addWalkActor(t, store, f, "limited", domain.RoleMember, func(record *httpapi.APITokenRecord) func(httpapi.APITokenRecord) error {
		record.UserID, record.ProjectIDs = owner, []string{"vis_wp7"}
		return func(record httpapi.APITokenRecord) error { _, err := store.CreateAPIToken(ctx, record); return err }
	})
	addWalkActor(t, store, f, "machine", domain.RoleMember, func(record *httpapi.APITokenRecord) func(httpapi.APITokenRecord) error {
		record.UserID = owner
		return func(record httpapi.APITokenRecord) error {
			machine := domain.EnrolledMachine{ID: wp7Machine, UserID: owner, Name: "devbox", OS: "linux", Arch: "amd64"}
			_, _, _, err := store.EnrollMachine(ctx, machine, record, time.Now().UTC())
			return err
		}
	})
	addWalkActor(t, store, f, "super", domain.RoleSuperadmin, nil)
	var private []string
	for _, record := range f.records {
		if record.visibility == domain.VisibilityPrivate {
			private = append(private, record.id)
		}
	}
	// Act + Assert: graph.
	// A token limited to another project sees none of the walk records and
	// the walk project answers like a missing one.
	f.call(http.MethodGet, "/v1/graph?scope=project:"+walkProject, nil, "limited", http.StatusNotFound)
	for _, id := range f.graphIDs("limited", "") {
		if slices.ContainsFunc(f.records, func(record walkRecord) bool { return record.id == id }) {
			t.Fatalf("a project-limited token's graph has %s", id)
		}
	}
	// The machine token is its user: every record of the owner, no admin
	// scope.
	mine := f.graphIDs("machine", "")
	for _, record := range f.records {
		if !slices.Contains(mine, record.id) {
			t.Fatalf("machine token graph lacks the owner's %s %s", record.kind, record.visibility)
		}
	}
	f.call(http.MethodGet, "/v1/graph?scope=org", nil, "machine", http.StatusForbidden)
	f.call(http.MethodGet, "/v1/graph?scope=user:"+owner, nil, "other", http.StatusForbidden)
	// The admin's org graph writes access-audit rows for the owner's private
	// records; with the audit off it writes none.
	f.graphIDs("admin", "?scope=org")
	f.graphIDs("admin", "?scope=user:"+owner)
	rows := f.accessAuditIDs("admin")
	for _, id := range append(slices.Clone(private), domain.GraphUserIDPrefix+owner) {
		if !slices.Contains(rows, id) {
			t.Fatalf("access audit lacks %s: %v", id, rows)
		}
	}
	f.call(http.MethodPut, "/v1/settings/"+domain.SettingAuditAdminReads, map[string]any{"value": false}, "super", http.StatusOK)
	before := len(f.accessAuditIDs("admin"))
	if ids := f.graphIDs("admin", "?scope=org"); !slices.Contains(ids, private[0]) {
		t.Fatalf("admin org graph with the audit off lacks %s", private[0])
	}
	if after := len(f.accessAuditIDs("admin")); after != before {
		t.Fatalf("audit off wrote rows: %d -> %d", before, after)
	}
	f.call(http.MethodPut, "/v1/settings/"+domain.SettingAuditAdminReads, map[string]any{"value": true}, "super", http.StatusOK)
	// Hook health: the owner (and its machine token) sees its machine, the
	// outsider nothing, the admin every machine with an audit row.
	for _, actor := range []string{"owner", "machine", "limited"} {
		if ids := itemField(t, f.call(http.MethodGet, "/v1/hooks/health", nil, actor, http.StatusOK), "machineId"); !slices.Equal(ids, []string{wp7Machine}) {
			t.Fatalf("hook health as %s = %v", actor, ids)
		}
	}
	if ids := itemField(t, f.call(http.MethodGet, "/v1/hooks/health?userId="+owner, nil, "outsider", http.StatusOK), "machineId"); len(ids) != 0 {
		t.Fatalf("hook health as outsider = %v", ids)
	}
	if ids := itemField(t, f.call(http.MethodGet, "/v1/hooks/health", nil, "admin", http.StatusOK), "machineId"); !slices.Equal(ids, []string{wp7Machine}) {
		t.Fatalf("hook health as admin = %v", ids)
	}
	if !slices.Contains(f.accessAuditIDs("admin"), wp7Machine) {
		t.Fatal("the admin's hook health read was not audited")
	}
	// Logs: audit.read only; this server keeps no ring.
	for _, actor := range []string{"owner", "machine", "limited", "viewer", "outsider"} {
		f.call(http.MethodGet, "/v1/logs", nil, actor, http.StatusForbidden)
	}
	if body := f.call(http.MethodGet, "/v1/logs", nil, "admin", http.StatusServiceUnavailable); !strings.Contains(string(body), "logs_unavailable") {
		t.Fatalf("logs without a ring = %s", body)
	}
}
