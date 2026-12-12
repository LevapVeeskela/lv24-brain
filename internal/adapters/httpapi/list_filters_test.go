package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// quarantinedNote is a note body with unreviewed agent provenance.
func quarantinedNote(title string) map[string]any {
	return map[string]any{"title": title, "body": "body", "provenance": map[string]any{"origin": "agent", "reviewed": false}}
}

// pagedIDs walks a list with limit, stopping at the first short page the way
// a "full page means more" client does.
func pagedIDs(t *testing.T, f aclFixture, path, token string, limit int) []string {
	t.Helper()
	var all []string
	for offset := 0; offset < 1000; offset += limit {
		page := itemIDs(t, f.do(t, http.MethodGet, fmt.Sprintf("%s?limit=%d&offset=%d", path, limit, offset), nil, token, http.StatusOK), "id")
		all = append(all, page...)
		if len(page) < limit {
			break
		}
	}
	return all
}

func TestRecordListsPageCompletelyAroundQuarantinedRows(t *testing.T) {
	// Arrange: visible and quarantined notes interleaved, newest last.
	f := newACLFixture(t)
	var visible []string
	for i := 0; i < 9; i++ {
		if i%2 == 1 {
			f.do(t, http.MethodPost, "/v1/projects/open/notes", quarantinedNote(fmt.Sprintf("agent %d", i)), f.tokens["alice"], http.StatusCreated)
			continue
		}
		visible = append(visible, createdID(t, f.do(t, http.MethodPost, "/v1/projects/open/notes",
			map[string]any{"title": fmt.Sprintf("human %d", i), "body": "body"}, f.tokens["alice"], http.StatusCreated)))
		time.Sleep(2 * time.Millisecond)
	}
	slices.Reverse(visible)

	// Act / Assert: pages of 2 reach every visible row exactly once, in order.
	got := pagedIDs(t, f, "/v1/projects/open/notes", f.tokens["alice"], 2)
	if !slices.Equal(got, visible) {
		t.Fatalf("paged ids = %v, want %v", got, visible)
	}
	// limit=1 is the newest visible row, even when a newer one is quarantined.
	f.do(t, http.MethodPost, "/v1/projects/open/notes", quarantinedNote("newest agent"), f.tokens["alice"], http.StatusCreated)
	if first := itemIDs(t, f.do(t, http.MethodGet, "/v1/projects/open/notes?limit=1", nil, f.tokens["alice"], http.StatusOK), "id"); !slices.Equal(first, visible[:1]) {
		t.Fatalf("limit=1 = %v, want %v", first, visible[:1])
	}
	// include_unreviewed=true still returns everything.
	if all := itemIDs(t, f.do(t, http.MethodGet, "/v1/projects/open/notes?include_unreviewed=true&limit=100", nil, f.tokens["alice"], http.StatusOK), "id"); len(all) != 10 {
		t.Fatalf("include_unreviewed list = %d rows, want 10", len(all))
	}
}

func TestHandoffListLimitOneSkipsAnUnreviewedNewestHandoff(t *testing.T) {
	f := newACLFixture(t)
	want := createdID(t, f.do(t, http.MethodPost, "/v1/projects/open/handoffs", map[string]any{"summary": "human handoff"}, f.tokens["alice"], http.StatusCreated))
	time.Sleep(2 * time.Millisecond)
	f.do(t, http.MethodPost, "/v1/projects/open/handoffs", map[string]any{"summary": "agent handoff",
		"provenance": map[string]any{"origin": "agent", "reviewed": false}}, f.tokens["alice"], http.StatusCreated)
	if got := itemIDs(t, f.do(t, http.MethodGet, "/v1/projects/open/handoffs?limit=1", nil, f.tokens["alice"], http.StatusOK), "id"); !slices.Equal(got, []string{want}) {
		t.Fatalf("limit=1 handoffs = %v, want [%s]", got, want)
	}
}

// TestWorkSessionHiddenProjectsApplyBeforeLimit: the store drops the
// sessions of hidden projects (unless the viewer owns them) before LIMIT, so
// pages of the listing reach every kept session without a short page.
func TestWorkSessionHiddenProjectsApplyBeforeLimit(t *testing.T) {
	// Arrange
	store := NewMemoryStore()
	ctx := ports.WithRecordReader(context.Background(), domain.SystemReader())
	start := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	var want []string
	for i := 0; i < 9; i++ {
		project, owner := "open", "user-bob"
		switch i % 3 {
		case 1:
			project = "secret"
		case 2:
			project, owner = "secret", "user-carol"
		}
		at := start.Add(time.Duration(i) * time.Minute)
		id, err := domain.NewSessionID("claude", fmt.Sprintf("n%d", i), "01hzzzzzzzzzzzzzzzzzzzzzzz", at)
		if err != nil {
			t.Fatal(err)
		}
		session := ports.WorkSession{Session: domain.Session{
			ID: id, ProjectID: project, SchemaVersion: domain.SessionSchemaVersion,
			Harness: "claude", NativeID: fmt.Sprintf("n%d", i), Machine: "laptop-1", MachineID: "01hzzzzzzzzzzzzzzzzzzzzzzz", Status: domain.SessionOpen,
			StartedAt: start.Add(time.Duration(i) * time.Minute), UpdatedAt: start.Add(time.Duration(i) * time.Minute), Capture: domain.CaptureMetadata,
		}, UserID: owner, Visibility: domain.VisibilityProject}
		if _, _, err := store.PutWorkSession(ctx, ports.WorkSessionPut{Session: session, Now: session.UpdatedAt}); err != nil {
			t.Fatalf("put session %d: %v", i, err)
		}
		if project == "open" || owner == "user-carol" {
			want = append(want, session.ID)
		}
	}
	slices.Reverse(want)

	// Act: pages of 2 for carol, who may not read "secret" but owns some there.
	var got []string
	for offset := 0; ; offset += 2 {
		page, err := store.ListWorkSessions(ctx, ports.WorkSessionFilter{
			HiddenProjects: []string{"secret"}, Viewer: "user-carol", Limit: 2, Offset: offset,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, session := range page {
			got = append(got, session.ID)
		}
		if len(page) < 2 {
			break
		}
	}

	// Assert
	if !slices.Equal(got, want) {
		t.Fatalf("paged sessions = %v, want %v", got, want)
	}
}

func TestCreatedByMeListsOnlyOwnRecordsWithoutAudit(t *testing.T) {
	// Arrange: an admin may read others' private notes; bob owns one.
	f := newWP6Fixture(t, nil)
	f.note(t, "bob", "bob private", "private")
	own := createdID(t, f.do(t, http.MethodPost, "/v1/projects/secret/notes",
		map[string]any{"title": "admin own", "body": "b"}, f.admin, http.StatusCreated))
	// Act
	got := itemIDs(t, f.do(t, http.MethodGet, "/v1/projects/secret/notes?createdBy=me", nil, f.admin, http.StatusOK), "id")
	// Assert
	if !slices.Equal(got, []string{own}) {
		t.Fatalf("createdBy=me = %v, want [%s]", got, own)
	}
	if rows := f.allAccessAudit(t, ""); len(rows) != 0 {
		t.Fatalf("createdBy=me wrote access audit rows: %+v", rows)
	}
	// Naming bob as admin reads his private note and audits it, as before.
	if got := itemIDs(t, f.do(t, http.MethodGet, "/v1/projects/secret/notes?createdBy="+f.users["bob"].ID, nil, f.admin, http.StatusOK), "id"); len(got) != 1 {
		t.Fatalf("createdBy=bob = %v, want one note", got)
	}
	if rows := f.allAccessAudit(t, ""); len(rows) != 1 {
		t.Fatalf("createdBy=bob audit rows = %+v, want one", rows)
	}
	// Search: createdBy=me never returns bob's private note and writes no row.
	if got := itemIDs(t, f.do(t, http.MethodGet, "/v1/search?q=bob&createdBy=me", nil, f.admin, http.StatusOK), "id"); len(got) != 0 {
		t.Fatalf("search createdBy=me = %v, want none", got)
	}
	if got := itemIDs(t, f.do(t, http.MethodGet, "/v1/search?q=admin&createdBy=me", nil, f.admin, http.StatusOK), "id"); !slices.Equal(got, []string{own}) {
		t.Fatalf("search createdBy=me = %v, want [%s]", got, own)
	}
	if rows := f.allAccessAudit(t, ""); len(rows) != 1 {
		t.Fatalf("search createdBy=me wrote audit rows: %+v", rows)
	}
	if got := itemIDs(t, f.do(t, http.MethodGet, "/v1/search?q=bob&createdBy="+f.users["bob"].ID, nil, f.admin, http.StatusOK), "id"); len(got) != 1 {
		t.Fatalf("search createdBy=bob = %v, want bob's note", got)
	}
}

func TestCreatedByAnotherUserIsForbiddenWithoutOthersPrivate(t *testing.T) {
	f := newACLFixture(t)
	alice, bob := f.tokens["alice"], f.users["bob"].ID
	for _, path := range []string{
		"/v1/projects/open/notes", "/v1/projects/open/decisions", "/v1/projects/open/attempts",
		"/v1/projects/open/handoffs", "/v1/sessions", "/v1/takeaways", "/v1/proposals?project=open&x=1",
		"/v1/search?q=anything",
	} {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		payload := f.do(t, http.MethodGet, path+sep+"createdBy="+bob, nil, alice, http.StatusForbidden)
		if !strings.Contains(string(payload), "forbidden") {
			t.Fatalf("%s: body = %s", path, payload)
		}
		f.do(t, http.MethodGet, path+sep+"createdBy=me", nil, alice, http.StatusOK)
		f.do(t, http.MethodGet, path+sep+"createdBy="+f.users["alice"].ID, nil, alice, http.StatusOK)
	}
	// user=me is the caller like createdBy=me, so the pair agrees (not 400),
	// for a member and for an admin.
	for _, token := range []string{alice, f.admin} {
		f.do(t, http.MethodGet, "/v1/sessions?user=me&createdBy=me", nil, token, http.StatusOK)
		f.do(t, http.MethodGet, "/v1/proposals?project=open&user=me&createdBy=me", nil, token, http.StatusOK)
		f.do(t, http.MethodGet, "/v1/proposals?project=open&user=me", nil, token, http.StatusOK)
	}
	f.do(t, http.MethodGet, "/v1/sessions?user=me&createdBy="+bob, nil, f.admin, http.StatusBadRequest)
}

func TestCreatedByFiltersEveryRecordKind(t *testing.T) {
	f := newACLFixture(t)
	bodies := map[string]map[string]any{
		"notes":     {"title": "t", "body": "b"},
		"decisions": {"title": "t"},
		"attempts":  {"title": "t", "hypothesis": "h", "result": "r", "reason": "x"},
		"handoffs":  {"summary": "s"},
	}
	for kind, body := range bodies {
		mine := createdID(t, f.do(t, http.MethodPost, "/v1/projects/open/"+kind, body, f.tokens["alice"], http.StatusCreated))
		f.do(t, http.MethodPost, "/v1/projects/open/"+kind, body, f.tokens["bob"], http.StatusCreated)
		got := itemIDs(t, f.do(t, http.MethodGet, "/v1/projects/open/"+kind+"?createdBy=me", nil, f.tokens["alice"], http.StatusOK), "id")
		if !slices.Equal(got, []string{mine}) {
			t.Fatalf("%s createdBy=me = %v, want [%s]", kind, got, mine)
		}
	}
}

// TestRelationsOfAnOrgRecordListOnlyOrgEnds: carol is no member of the
// restricted project; she may read its org records, so she may list the
// relations of one, but only those whose other end is org too.
func TestRelationsOfAnOrgRecordListOnlyOrgEnds(t *testing.T) {
	// Arrange
	f := newACLFixture(t)
	alice := f.tokens["alice"]
	note := func(title string, org bool) string {
		id := createdID(t, f.do(t, http.MethodPost, "/v1/projects/secret/notes", map[string]any{"title": title, "body": "b"}, alice, http.StatusCreated))
		if org {
			f.do(t, http.MethodPost, "/v1/records/note/"+id+"/share", map[string]any{"visibility": "org"}, f.admin, http.StatusOK)
		}
		return id
	}
	anchor, orgEnd, hidden := note("org anchor", true), note("org end", true), note("hidden project title", false)
	f.do(t, http.MethodPost, "/v1/relations", map[string]any{"projectId": "secret", "id": anchor, "relations": []map[string]any{
		{"target": orgEnd, "relation": "relates_to"}, {"target": hidden, "relation": "relates_to", "reason": "secret reason"},
	}}, alice, http.StatusOK)
	f.do(t, http.MethodPost, "/v1/relations", map[string]any{"projectId": "secret", "id": hidden, "relations": []map[string]any{
		{"target": anchor, "relation": "depends_on"},
	}}, alice, http.StatusOK)

	// Act / Assert: a member sees every relation of the anchor.
	if got := itemIDs(t, f.do(t, http.MethodGet, "/v1/relations?project=secret&source="+anchor, nil, alice, http.StatusOK), "toId"); len(got) != 2 {
		t.Fatalf("member relations = %v, want 2", got)
	}
	// carol: only the org end, from either side; nothing about the hidden one.
	carol := f.tokens["carol"]
	for _, query := range []string{"source=" + anchor, "target=" + anchor} {
		payload := f.do(t, http.MethodGet, "/v1/relations?project=secret&"+query, nil, carol, http.StatusOK)
		if strings.Contains(string(payload), hidden) || strings.Contains(string(payload), "secret reason") || strings.Contains(string(payload), "hidden project title") {
			t.Fatalf("%s leaks the hidden record: %s", query, payload)
		}
		if query == "source="+anchor {
			if got := itemIDs(t, payload, "toId"); !slices.Equal(got, []string{orgEnd}) {
				t.Fatalf("carol relations = %v, want [%s]", got, orgEnd)
			}
		}
	}
	// No anchor, or an anchor that is not org: the project stays hidden.
	f.do(t, http.MethodGet, "/v1/relations?project=secret", nil, carol, http.StatusNotFound)
	f.do(t, http.MethodGet, "/v1/relations?project=secret&source="+hidden, nil, carol, http.StatusNotFound)
	f.do(t, http.MethodGet, "/v1/relations?project=secret&source=missing-id", nil, carol, http.StatusNotFound)
}

// TestProjectlessSessionIsNeverHidden is the memory half of the Postgres
// test of the same name: a session without a project (possible in stored
// rows) is kept by HiddenProjects and counted by CountMine.
func TestProjectlessSessionIsNeverHidden(t *testing.T) {
	// Arrange
	store := NewMemoryStore()
	ctx := ports.WithRecordReader(context.Background(), domain.SystemReader())
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	id, err := domain.NewSessionID("claude", "loose", "01hzzzzzzzzzzzzzzzzzzzzzzz", at)
	if err != nil {
		t.Fatal(err)
	}
	session := ports.WorkSession{Session: domain.Session{
		ID: id, ProjectID: "p1", SchemaVersion: domain.SessionSchemaVersion, Harness: "claude", NativeID: "loose",
		Machine: "laptop-1", MachineID: "01hzzzzzzzzzzzzzzzzzzzzzzz", Status: domain.SessionOpen,
		StartedAt: at, UpdatedAt: at, Capture: domain.CaptureMetadata,
	}, UserID: "user-a", Visibility: domain.VisibilityProject}
	if _, _, err := store.PutWorkSession(ctx, ports.WorkSessionPut{Session: session, Now: at}); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	stored := store.work.sessions[id]
	stored.ProjectID = ""
	store.work.sessions[id] = stored
	store.mu.Unlock()
	// Act
	listed, err := store.ListWorkSessions(ctx, ports.WorkSessionFilter{HiddenProjects: []string{"p1"}, Viewer: "user-b", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	stats, err := store.CountMine(ctx, MyStatsFilter{UserID: "user-a", Unreadable: []string{"p1"}, SessionsSince: at.Add(-time.Hour)})
	// Assert
	if err != nil || len(listed) != 1 || stats.Sessions != 1 {
		t.Fatalf("listed %d sessions, counted %d (%v); want 1 and 1", len(listed), stats.Sessions, err)
	}
}

// TestTakeawaySessionFilterParameters: session= is accepted alone and with
// createdBy and harness; harness without session is 400.
func TestTakeawaySessionFilterParameters(t *testing.T) {
	f := newACLFixture(t)
	alice := f.tokens["alice"]
	f.do(t, http.MethodGet, "/v1/takeaways?session=native-1", nil, alice, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/takeaways?session=native-1&harness=claude&createdBy=me", nil, alice, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/takeaways?harness=claude", nil, alice, http.StatusBadRequest)
}

// TestSessionListUntilAndOutcomeParameters validates the new filters.
func TestSessionListUntilAndOutcomeParameters(t *testing.T) {
	f := newACLFixture(t)
	alice := f.tokens["alice"]
	f.do(t, http.MethodGet, "/v1/sessions?since=2026-11-01T00:00:00Z&until=2026-12-01T00:00:00Z&outcome=success", nil, alice, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/sessions?until=yesterday", nil, alice, http.StatusBadRequest)
	f.do(t, http.MethodGet, "/v1/sessions?outcome=great", nil, alice, http.StatusBadRequest)
}
