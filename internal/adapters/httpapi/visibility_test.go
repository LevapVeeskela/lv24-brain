package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Visibility (S4 §5) at the HTTP layer, in-memory store. The route walk in
// serverstore covers every read route × actor × visibility; these tests cover
// writes, sharing, live events and the revision trail after a delete.

func createdVisibility(t *testing.T, payload []byte) string {
	t.Helper()
	var body struct {
		Visibility string `json:"visibility"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("decode visibility: %v; body = %s", err, payload)
	}
	return body.Visibility
}

func TestVisibilityCreateRules(t *testing.T) {
	// Arrange
	f := newACLFixture(t)
	cases := []struct {
		name       string
		token      string
		visibility any
		want       int
		stored     string
	}{
		{"member private", f.tokens["bob"], "private", http.StatusCreated, "private"},
		{"member project", f.tokens["bob"], "project", http.StatusCreated, "project"},
		{"member default", f.tokens["bob"], nil, http.StatusCreated, "project"},
		{"member org is wider than its role", f.tokens["bob"], "org", http.StatusForbidden, ""},
		{"unknown value", f.tokens["bob"], "public", http.StatusBadRequest, ""},
		{"viewer writes nothing", f.tokens["vera"], "private", http.StatusForbidden, ""},
		{"admin org", f.admin, "org", http.StatusCreated, "org"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"title": "t", "body": "b"}
			if tc.visibility != nil {
				body["visibility"] = tc.visibility
			}
			// Act
			payload := f.do(t, http.MethodPost, "/v1/projects/secret/notes", body, tc.token, tc.want)
			// Assert
			if tc.want == http.StatusCreated {
				if got := createdVisibility(t, payload); got != tc.stored {
					t.Fatalf("visibility = %q, want %q", got, tc.stored)
				}
			}
		})
	}
}

func TestVisibilityPrivateRecordLooksMissing(t *testing.T) {
	// Arrange
	f := newACLFixture(t)
	id := createdID(t, f.do(t, http.MethodPost, "/v1/projects/secret/notes",
		map[string]any{"title": "hidden", "body": "b", "visibility": "private"}, f.tokens["bob"], http.StatusCreated))
	readOnlyAdmin, _ := mintToken(t, f, f.admin, map[string]any{"scopes": []string{"read"}}, http.StatusCreated)

	// Act + Assert: another member gets 404 on every path, never 403.
	f.do(t, http.MethodGet, "/v1/notes/"+id, nil, f.tokens["alice"], http.StatusNotFound)
	f.do(t, http.MethodPatch, "/v1/notes/"+id, map[string]any{"title": "x", "body": "y"}, f.tokens["alice"], http.StatusNotFound)
	f.do(t, http.MethodDelete, "/v1/notes/"+id, nil, f.tokens["alice"], http.StatusNotFound)
	f.do(t, http.MethodPost, "/v1/records/note/"+id+"/share", map[string]any{"visibility": "project"}, f.tokens["alice"], http.StatusNotFound)
	if ids := itemIDs(t, f.do(t, http.MethodGet, "/v1/projects/secret/notes", nil, f.tokens["alice"], http.StatusOK), "id"); slices.Contains(ids, id) {
		t.Fatalf("other member lists the private note: %v", ids)
	}
	// The owner and an admin token with the admin scope see it; an admin
	// token without the admin scope does not.
	f.do(t, http.MethodGet, "/v1/notes/"+id, nil, f.tokens["bob"], http.StatusOK)
	f.do(t, http.MethodGet, "/v1/notes/"+id, nil, f.admin, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/notes/"+id, nil, readOnlyAdmin, http.StatusNotFound)
}

func visibilityAudits(t *testing.T, f aclFixture, id string) []AuditEvent {
	t.Helper()
	var out []AuditEvent
	for _, event := range listAuditForTest(t, f.url, f.admin, "?action="+AuditRecordVisibility+"&limit=100") {
		if event.EntityID == id {
			out = append(out, event)
		}
	}
	return out
}

func TestVisibilityShareRules(t *testing.T) {
	// Arrange
	f := newACLFixture(t)
	id := createdID(t, f.do(t, http.MethodPost, "/v1/projects/secret/notes",
		map[string]any{"title": "share", "body": "secret body text", "visibility": "private"}, f.tokens["bob"], http.StatusCreated))
	share := func(token, visibility string, want int) []byte {
		return f.do(t, http.MethodPost, "/v1/records/note/"+id+"/share", map[string]any{"visibility": visibility}, token, want)
	}

	// Act + Assert
	share(f.tokens["bob"], "", http.StatusBadRequest)
	share(f.tokens["bob"], "org", http.StatusForbidden)
	if got := createdVisibility(t, share(f.tokens["bob"], "project", http.StatusOK)); got != "project" {
		t.Fatalf("owner widening: visibility = %q", got)
	}
	share(f.tokens["alice"], "private", http.StatusForbidden) // can read, does not own
	share(f.tokens["vera"], "private", http.StatusForbidden)  // viewer
	if got := createdVisibility(t, share(f.admin, "org", http.StatusOK)); got != "org" {
		t.Fatalf("admin widening: visibility = %q", got)
	}
	if got := createdVisibility(t, share(f.admin, "private", http.StatusOK)); got != "private" {
		t.Fatalf("admin narrowing: visibility = %q", got)
	}
	share(f.admin, "private", http.StatusOK) // unchanged: no audit row

	audits := visibilityAudits(t, f, id)
	if len(audits) != 3 {
		t.Fatalf("visibility audits = %d, want 3: %+v", len(audits), audits)
	}
	seen := map[string]bool{}
	for _, event := range audits {
		if raw, _ := json.Marshal(event); strings.Contains(string(raw), "secret body text") {
			t.Fatal("audit carries record content")
		}
		key := event.Detail["from"].(string) + ">" + event.Detail["to"].(string)
		seen[key] = event.Detail["widened"].(bool)
	}
	want := map[string]bool{"private>project": true, "project>org": true, "org>private": false}
	for key, widened := range want {
		if got, ok := seen[key]; !ok || got != widened {
			t.Fatalf("audit %s: widened = %v (present %v), want %v; all = %v", key, got, ok, widened, seen)
		}
	}
}

func TestVisibilityShareOwnerlessRecordCannotBePrivate(t *testing.T) {
	// Arrange: a record written without an actor has no owner.
	f := newACLFixture(t)
	note, _, err := f.store.CreateNote(context.Background(), domain.Note{ProjectID: "secret", Title: "legacy", Body: "b"})
	if err != nil {
		t.Fatalf("CreateNote: %v", err)
	}
	// Act + Assert
	f.do(t, http.MethodPost, "/v1/records/note/"+note.ID+"/share", map[string]any{"visibility": "private"}, f.admin, http.StatusBadRequest)
	f.do(t, http.MethodPost, "/v1/records/note/"+note.ID+"/share", map[string]any{"visibility": "org"}, f.admin, http.StatusOK)
}

func TestVisibilityOrgRecordReadableByRecordIDOnly(t *testing.T) {
	// Arrange: carol has no access to project "secret".
	f := newACLFixture(t)
	id := createdID(t, f.do(t, http.MethodPost, "/v1/projects/secret/notes",
		map[string]any{"title": "orgwide", "body": "b", "visibility": "org"}, f.admin, http.StatusCreated))
	// Act + Assert
	f.do(t, http.MethodGet, "/v1/notes/"+id, nil, f.tokens["carol"], http.StatusOK)
	f.do(t, http.MethodGet, "/v1/projects/secret/notes", nil, f.tokens["carol"], http.StatusNotFound)
	if ids := itemIDs(t, f.do(t, http.MethodGet, "/v1/search?q=orgwide", nil, f.tokens["carol"], http.StatusOK), "ID"); !slices.Equal(ids, []string{id}) {
		t.Fatalf("org search = %v", ids)
	}
	// A token limited to another project does not see it.
	openOnly, _ := mintToken(t, f, f.tokens["carol"], map[string]any{"projectIds": []string{"open"}}, http.StatusCreated)
	f.do(t, http.MethodGet, "/v1/notes/"+id, nil, openOnly, http.StatusNotFound)
	if ids := itemIDs(t, f.do(t, http.MethodGet, "/v1/search?q=orgwide", nil, openOnly, http.StatusOK), "ID"); len(ids) != 0 {
		t.Fatalf("allow-listed token found org record: %v", ids)
	}
}

func TestVisibilityLiveEventsSkipOthersPrivate(t *testing.T) {
	// Arrange
	f := newACLFixture(t)
	alice := openSSE(t, f.url, f.tokens["alice"], "")
	defer alice.Close()
	bob := openSSE(t, f.url, f.tokens["bob"], "")
	defer bob.Close()

	// Act
	private := createdID(t, f.do(t, http.MethodPost, "/v1/projects/secret/notes",
		map[string]any{"title": "p", "body": "b", "visibility": "private"}, f.tokens["bob"], http.StatusCreated))
	shared := createdID(t, f.do(t, http.MethodPost, "/v1/projects/secret/notes",
		map[string]any{"title": "s", "body": "b"}, f.tokens["bob"], http.StatusCreated))

	// Assert: alice gets the shared event and never the private one; bob gets both.
	if frames := framesUntil(t, alice, shared); containsFrame(frames, private) {
		t.Fatalf("alice received another member's private event: %v", frames)
	}
	if frames := framesUntil(t, bob, shared); !containsFrame(frames, private) {
		t.Fatalf("owner did not receive its private event: %v", frames)
	}
}

// framesUntil reads frames until one mentions id and returns them all.
func framesUntil(t *testing.T, stream *sseStream, id string) []string {
	t.Helper()
	var frames []string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		frame, ok := stream.NextFrame(time.Second)
		if !ok {
			continue
		}
		frames = append(frames, frame)
		if strings.Contains(frame, id) {
			return frames
		}
	}
	t.Fatalf("event for %s not delivered; frames = %v", id, frames)
	return nil
}

func containsFrame(frames []string, id string) bool {
	return slices.ContainsFunc(frames, func(frame string) bool { return strings.Contains(frame, id) })
}

func TestVisibilityRevisionTrailStaysHiddenAfterDelete(t *testing.T) {
	// Arrange
	f := newACLFixture(t)
	id := createdID(t, f.do(t, http.MethodPost, "/v1/projects/secret/notes",
		map[string]any{"title": "gone", "body": "b", "visibility": "private"}, f.tokens["bob"], http.StatusCreated))
	f.do(t, http.MethodDelete, "/v1/notes/"+id, nil, f.tokens["bob"], http.StatusNoContent)
	path := "/v1/revisions?entityKind=note&entityId=" + id

	// Act
	aliceTrail := itemIDs(t, f.do(t, http.MethodGet, path, nil, f.tokens["alice"], http.StatusOK), "entityId")
	bobTrail := itemIDs(t, f.do(t, http.MethodGet, path, nil, f.tokens["bob"], http.StatusOK), "entityId")

	// Assert
	if len(aliceTrail) != 0 {
		t.Fatalf("other member sees the deleted private trail: %v", aliceTrail)
	}
	if len(bobTrail) != 2 {
		t.Fatalf("owner trail = %v, want create and delete", bobTrail)
	}
}

func TestVisibilityPatchRefusesVisibility(t *testing.T) {
	f := newACLFixture(t)
	bodies := map[string]map[string]any{
		"note":     {"title": "t", "body": "b"},
		"decision": {"title": "t", "status": "proposed"},
		"attempt":  {"title": "t"},
	}
	for kind, body := range bodies {
		t.Run(kind, func(t *testing.T) {
			// Arrange
			create := func(visibility string) string {
				payload := map[string]any{"visibility": visibility}
				for key, value := range body {
					payload[key] = value
				}
				return createdID(t, f.do(t, http.MethodPost, "/v1/projects/secret/"+kind+"s", payload, f.tokens["bob"], http.StatusCreated))
			}
			private, shared := create("private"), create("project")
			patch := func(visibility any) map[string]any {
				payload := map[string]any{"visibility": visibility}
				for key, value := range body {
					payload[key] = value
				}
				return payload
			}
			// Act + Assert: a record the caller cannot see is 404 first.
			f.do(t, http.MethodPatch, "/v1/"+kind+"s/"+private, patch("project"), f.tokens["alice"], http.StatusNotFound)
			f.do(t, http.MethodPatch, "/v1/"+kind+"s/"+shared, patch("private"), f.tokens["carol"], http.StatusNotFound)
			// The owner naming a visibility gets 400 that points to the share route.
			payload := f.do(t, http.MethodPatch, "/v1/"+kind+"s/"+private, patch("project"), f.tokens["bob"], http.StatusBadRequest)
			if !strings.Contains(string(payload), "/v1/records/"+kind+"/{id}/share") {
				t.Fatalf("400 does not name the share route: %s", payload)
			}
			// Nothing changed; an update without the field still works.
			if got := createdVisibility(t, f.do(t, http.MethodGet, "/v1/"+kind+"s/"+private, nil, f.tokens["bob"], http.StatusOK)); got != "private" {
				t.Fatalf("visibility after refused PATCH = %q", got)
			}
			f.do(t, http.MethodPatch, "/v1/"+kind+"s/"+private, body, f.tokens["bob"], http.StatusOK)
		})
	}
}

func TestVisibilityShareNonOwnerOfOwnerlessRecordIsForbidden(t *testing.T) {
	// Arrange: alice can read the ownerless record but does not own it.
	f := newACLFixture(t)
	note, _, err := f.store.CreateNote(context.Background(), domain.Note{ProjectID: "secret", Title: "legacy", Body: "b"})
	if err != nil {
		t.Fatalf("CreateNote: %v", err)
	}
	// Act + Assert: 403 (not allowed), not 400 (validation).
	f.do(t, http.MethodPost, "/v1/records/note/"+note.ID+"/share", map[string]any{"visibility": "private"}, f.tokens["alice"], http.StatusForbidden)
}

func TestVisibleEventFailsClosedWithoutVisibility(t *testing.T) {
	member := ports.WithRecordReader(context.Background(), domain.RecordReader{UserID: "u1", OwnPrivate: true})
	admin := ports.WithRecordReader(context.Background(), domain.RecordReader{UserID: "u9", OwnPrivate: true, OthersPrivate: true})
	cases := []struct {
		name string
		ctx  context.Context
		ev   event
		want bool
	}{
		{"unknown owner hidden from member", member, event{EntityKind: "note", EntityID: "n1"}, false},
		{"other owner hidden from member", member, event{EntityKind: "note", EntityID: "n1", owner: "u2"}, false},
		{"own event delivered", member, event{EntityKind: "note", EntityID: "n1", owner: "u1"}, true},
		{"admin sees it", admin, event{EntityKind: "note", EntityID: "n1"}, true},
		{"explicit project delivered", member, event{EntityKind: "note", EntityID: "n1", visibility: domain.VisibilityProject}, true},
		{"non-knowledge unaffected", member, event{EntityKind: "project", EntityID: "p1"}, true},
	}
	for _, tc := range cases {
		if got := visibleEvent(tc.ctx, tc.ev); got != tc.want {
			t.Fatalf("%s: visibleEvent = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// readRecorder is a privateReadHook that records which routes reported which
// private reads.
type readRecorder struct {
	mu    sync.Mutex
	reads map[string][]privateRead
}

func (rec *readRecorder) hook(r *http.Request, _ privateReadAction, reads []privateRead) error {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	rec.reads[key] = append(rec.reads[key], reads...)
	return nil
}

func (rec *readRecorder) saw(path, id string) bool {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return slices.ContainsFunc(rec.reads[path], func(read privateRead) bool { return read.ID == id })
}

func (rec *readRecorder) count(path string) int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return len(rec.reads[path])
}

func (rec *readRecorder) total() int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	n := 0
	for _, reads := range rec.reads {
		n += len(reads)
	}
	return n
}

func TestPrivateReadHookCoversEveryReadPath(t *testing.T) {
	// Arrange
	rec := &readRecorder{reads: map[string][]privateRead{}}
	f := newACLFixtureWith(t, func(cfg *Config) { cfg.privateReadHook = rec.hook })
	id := createdID(t, f.do(t, http.MethodPost, "/v1/projects/secret/notes",
		map[string]any{"title": "hookword", "body": "b", "visibility": "private"}, f.tokens["bob"], http.StatusCreated))
	ownStream := openSSE(t, f.url, f.tokens["bob"], "0")
	defer ownStream.Close()
	framesUntil(t, ownStream, id)

	// Act: the owner's own reads are not reported.
	f.do(t, http.MethodGet, "/v1/notes/"+id, nil, f.tokens["bob"], http.StatusOK)
	f.do(t, http.MethodGet, "/v1/revisions?entityKind=note&entityId="+id, nil, f.tokens["bob"], http.StatusOK)
	if n := rec.total(); n != 0 {
		t.Fatalf("owner reads reported: %d", n)
	}
	// An admin reads through every path: event replay, then live events.
	replay := openSSE(t, f.url, f.admin, "0")
	defer replay.Close()
	framesUntil(t, replay, id)
	replayed := rec.count("GET /v1/events")
	if replayed == 0 {
		t.Fatalf("event replay did not reach the hook; reads = %v", rec.reads)
	}
	live := openSSE(t, f.url, f.admin, "")
	defer live.Close()
	f.do(t, http.MethodGet, "/v1/notes/"+id, nil, f.admin, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/projects/secret/notes", nil, f.admin, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/search?q=hookword", nil, f.admin, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/revisions?entityKind=note&entityId="+id, nil, f.admin, http.StatusOK)
	f.do(t, http.MethodPost, "/v1/records/note/"+id+"/share", map[string]any{"visibility": "private"}, f.admin, http.StatusOK)
	f.do(t, http.MethodPost, "/v1/records/note/"+id+"/review", map[string]any{"reviewed": true}, f.admin, http.StatusOK)
	framesUntil(t, live, id)

	// Assert
	if rec.count("GET /v1/events") <= replayed {
		t.Fatal("live events did not reach the hook")
	}
	for _, path := range []string{
		"GET /v1/notes/" + id,
		"GET /v1/projects/secret/notes",
		"GET /v1/search",
		"GET /v1/revisions",
		"GET /v1/events",
		"POST /v1/records/note/" + id + "/share",
		"POST /v1/records/note/" + id + "/review",
	} {
		if !rec.saw(path, id) {
			t.Fatalf("%s did not reach the private-read hook; reads = %v", path, rec.reads)
		}
	}
	for _, reads := range rec.reads {
		for _, read := range reads {
			if read.OwnerID != f.users["bob"].ID || read.Kind != "note" {
				t.Fatalf("read = %+v, want note owned by bob", read)
			}
		}
	}
}
