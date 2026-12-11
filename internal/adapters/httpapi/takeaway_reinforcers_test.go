package httpapi

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// S4 WP9a item 4: a reinforcement by someone other than the owner or an
// admin counts once per user, whatever session id it names.
func TestTakeawayReinforcementCountsOncePerUser(t *testing.T) {
	// Arrange: bob owns a project takeaway in secret; alice maintains it and
	// carol is a plain member.
	f := newWP6Fixture(t, nil)
	f.do(t, http.MethodPut, "/v1/projects/secret/members/carol", map[string]any{"role": "member"}, f.admin, http.StatusCreated)
	takeaway := programTakeaway(t, "secret", "Count each reader once", domain.TakeawayOriginHuman)
	current, _ := decodeServerTakeaway(t, f.do(t, http.MethodPost, "/v1/takeaways", takeawayBody(takeaway, "project"), f.tokens["bob"], http.StatusCreated))
	path := "/v1/takeaways/" + takeaway.ID
	reinforce := func(token, session string) []byte {
		t.Helper()
		next := current
		next.Seen++
		next.ReinforcedBy = append(slices.Clone(next.ReinforcedBy), session)
		payload := f.do(t, http.MethodPut, path, map[string]any{"takeaway": next, "expectedUpdatedAt": current.UpdatedAt}, token, http.StatusOK)
		current, _ = decodeServerTakeaway(t, payload)
		return payload
	}
	// Act + Assert
	first := reinforce(f.tokens["carol"], "carol-session-1")
	if current.Seen != 1 {
		t.Fatalf("first reinforcement = seen %d", current.Seen)
	}
	// An invented second session of carol's is accepted but not counted.
	reinforce(f.tokens["carol"], "carol-session-2")
	if current.Seen != 1 || slices.Contains(current.ReinforcedBy, "carol-session-2") {
		t.Fatalf("second reinforcement by carol = seen %d by %v", current.Seen, current.ReinforcedBy)
	}
	// Another writer counts; so does the owner, without a bound.
	reinforce(f.tokens["alice"], "alice-session-1")
	reinforce(f.tokens["bob"], "bob-session-1")
	reinforce(f.tokens["bob"], "bob-session-2")
	if current.Seen != 4 {
		t.Fatalf("after alice and bob = seen %d by %v", current.Seen, current.ReinforcedBy)
	}
	stored, err := f.store.GetTakeaway(context.Background(), takeaway.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"carol-session-1": f.users["carol"].ID, "alice-session-1": f.users["alice"].ID}
	if !maps.Equal(stored.ReinforcedUsers, want) {
		t.Fatalf("reinforcing users = %v, want %v", stored.ReinforcedUsers, want)
	}
	// Nobody reads who reinforced: not carol, not the owner.
	for _, payload := range [][]byte{first, f.do(t, http.MethodGet, path, nil, f.tokens["bob"], http.StatusOK)} {
		if strings.Contains(string(payload), f.users["carol"].ID) || strings.Contains(string(payload), "einforcedUsers") {
			t.Fatalf("the reinforcing users leaked: %s", payload)
		}
	}
	// The owner dropping carol's session drops her entry: she may count again.
	next := current
	next.ReinforcedBy = slices.DeleteFunc(slices.Clone(next.ReinforcedBy), func(s string) bool { return s == "carol-session-1" })
	next.Seen--
	current, _ = decodeServerTakeaway(t, f.do(t, http.MethodPut, path, map[string]any{"takeaway": next, "expectedUpdatedAt": current.UpdatedAt}, f.tokens["bob"], http.StatusOK))
	reinforce(f.tokens["carol"], "carol-session-3")
	if current.Seen != 4 || !slices.Contains(current.ReinforcedBy, "carol-session-3") {
		t.Fatalf("carol after the owner's edit = seen %d by %v", current.Seen, current.ReinforcedBy)
	}
}

// S4 WP9a item 5: an export of a project the caller cannot read is a 404
// that leaves an exchange.export row with the refusal code (not_found), like
// the other refusals.
func TestExportOfAnUnreadableProjectIsAudited(t *testing.T) {
	// Arrange: carol is not a member of the restricted project secret.
	f := newWP6Fixture(t, nil)
	// Act
	requireExchangeCode(t, f.export(t, f.tokens["carol"], "?scope=me&project=secret", nil), http.StatusNotFound, "not_found")
	// Assert
	events := listAuditForTest(t, f.url, f.admin, "?action="+AuditExchangeExport)
	if len(events) != 1 || events[0].Detail["outcome"] != "not_found" || events[0].Detail["project"] != "secret" {
		t.Fatalf("export audit = %+v", events)
	}
}

// projectListFailStore fails the project list of an export.
type projectListFailStore struct{ *MemoryStore }

func (projectListFailStore) ListProjects(context.Context) ([]ProjectRecord, error) {
	return nil, errors.New("projects table down")
}

// A server error before the export starts writes no exchange.export row,
// as in the other export paths.
func TestExportWithAFailedProjectListWritesNoAuditRow(t *testing.T) {
	// Arrange
	memory := NewMemoryStore()
	api, err := New(testConfig(), projectListFailStore{memory})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(api.Close)
	principal := auth.Principal{User: domain.User{ID: "user_export", Login: "export", Role: domain.RoleMember}}
	ctx := context.WithValue(context.Background(), principalContextKey{}, principal)
	request := httptest.NewRequest(http.MethodPost, "/v1/export?scope=me&project=open", nil).WithContext(ctx)
	recorder := httptest.NewRecorder()
	// Act
	api.exportArchive(recorder, request)
	// Assert
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", recorder.Code)
	}
	events, err := memory.ListAuditEvents(ctx, AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Action == AuditExchangeExport {
			t.Fatalf("server error wrote an export row: %+v", event)
		}
	}
}
