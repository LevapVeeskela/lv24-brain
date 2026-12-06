package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// keyedRequest posts body with an optional Idempotency-Key header.
func keyedRequest(t *testing.T, target string, body any, token string, keys ...string) (*http.Response, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	for _, key := range keys {
		req.Header.Add(IdempotencyKeyHeader, key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return resp, payload
}

type keyedRecord struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectId"`
	Revision  int64  `json:"revision"`
}

func decodeKeyed(t *testing.T, payload []byte) keyedRecord {
	t.Helper()
	var record keyedRecord
	if err := json.Unmarshal(payload, &record); err != nil || record.ID == "" {
		t.Fatalf("decode record %s: %v", payload, err)
	}
	return record
}

// idempotencyFixture is a server with two members and two projects.
type idempotencyFixture struct {
	url    string
	store  *MemoryStore
	alice  string
	bob    string
	others string
}

func newIdempotencyFixture(t *testing.T) idempotencyFixture {
	t.Helper()
	ts, _, store := newTestServer(t, nil)
	for _, login := range []string{"alice@example.test", "bob@example.test"} {
		if _, _, err := store.CreateUser(context.Background(), domain.User{Login: login, Role: domain.RoleMember, AuthSource: "local"}, mustHash(t, "member-password-1")); err != nil {
			t.Fatalf("create %s: %v", login, err)
		}
	}
	f := idempotencyFixture{
		url:   ts.URL,
		store: store,
		alice: loginAs(t, ts.URL, "alice@example.test", "member-password-1").AccessToken,
		bob:   loginAs(t, ts.URL, "bob@example.test", "member-password-1").AccessToken,
	}
	for _, id := range []string{"shared", "other"} {
		resp, payload := jsonRequest(t, http.MethodPost, ts.URL+"/v1/projects", map[string]any{"id": id, "name": id, "kind": "app"}, f.alice)
		requireStatus(t, resp, payload, http.StatusCreated)
	}
	return f
}

var idempotencyKinds = []struct {
	path string
	body map[string]any
	list func(*MemoryStore) int
}{
	{"notes", map[string]any{"title": "n", "body": "note body"}, func(s *MemoryStore) int { return len(s.notes) }},
	{"decisions", map[string]any{"title": "a decision title"}, func(s *MemoryStore) int { return len(s.decisions) }},
	{"attempts", map[string]any{"title": "an attempt"}, func(s *MemoryStore) int { return len(s.attempts) }},
	{"handoffs", map[string]any{"summary": "a handoff"}, func(s *MemoryStore) int { return len(s.handoffs) }},
}

func TestIdempotentCreateReplaysTheStoredRecord(t *testing.T) {
	for _, kind := range idempotencyKinds {
		t.Run(kind.path, func(t *testing.T) {
			// Arrange
			f := newIdempotencyFixture(t)
			target := f.url + "/v1/projects/shared/" + kind.path
			ctx := context.Background()

			// Act: first write, then the same key again.
			resp, payload := keyedRequest(t, target, kind.body, f.alice, "ob-01:retry.key_A")
			requireStatus(t, resp, payload, http.StatusCreated)
			first := decodeKeyed(t, payload)
			if resp.Header.Get(IdempotentReplayHeader) != "" {
				t.Fatalf("first write carries %s", IdempotentReplayHeader)
			}
			revision, err := f.store.CurrentRevision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			countAfterFirst := kind.list(f.store)
			resp, payload = keyedRequest(t, target, kind.body, f.alice, "ob-01:retry.key_A")

			// Assert
			requireStatus(t, resp, payload, http.StatusOK)
			if resp.Header.Get(IdempotentReplayHeader) != "true" {
				t.Fatalf("replay header = %q", resp.Header.Get(IdempotentReplayHeader))
			}
			replay := decodeKeyed(t, payload)
			if replay.ID != first.ID || replay.Revision != first.Revision {
				t.Fatalf("replay = %+v, first = %+v", replay, first)
			}
			if got := kind.list(f.store); got != countAfterFirst || got != 1 {
				t.Fatalf("records = %d, want exactly 1", got)
			}
			after, err := f.store.CurrentRevision(ctx)
			if err != nil || after.Value != revision.Value {
				t.Fatalf("revision moved from %s to %s (%v)", revision.Value, after.Value, err)
			}
			if !strings.HasPrefix(first.ID, strings.TrimSuffix(kind.path, "s")+"_") || len(first.ID) != len(strings.TrimSuffix(kind.path, "s"))+1+24 {
				t.Fatalf("derived id %q does not have the generated shape", first.ID)
			}
		})
	}
}

func TestIdempotencyKeyIsScopedToActorProjectAndKind(t *testing.T) {
	// Arrange
	f := newIdempotencyFixture(t)
	const key = "shared-key"
	post := func(token, project, kind string, body map[string]any) keyedRecord {
		t.Helper()
		resp, payload := keyedRequest(t, f.url+"/v1/projects/"+project+"/"+kind, body, token, key)
		requireStatus(t, resp, payload, http.StatusCreated)
		return decodeKeyed(t, payload)
	}

	// Act
	aliceNote := post(f.alice, "shared", "notes", map[string]any{"body": "alice"})
	bobNote := post(f.bob, "shared", "notes", map[string]any{"body": "bob"})
	otherProject := post(f.alice, "other", "notes", map[string]any{"body": "elsewhere"})
	attempt := post(f.alice, "shared", "attempts", map[string]any{"title": "same key other kind"})

	// Assert: four records, none of them reachable through another's key.
	ids := map[string]bool{aliceNote.ID: true, bobNote.ID: true, otherProject.ID: true, attempt.ID: true}
	if len(ids) != 4 {
		t.Fatalf("ids collide: %v", ids)
	}
	if bobNote.ProjectID != "shared" || otherProject.ProjectID != "other" {
		t.Fatalf("records = %+v %+v", bobNote, otherProject)
	}
	if len(f.store.notes) != 3 || len(f.store.attempts) != 1 {
		t.Fatalf("notes = %d attempts = %d", len(f.store.notes), len(f.store.attempts))
	}
	stored, err := f.store.GetNote(context.Background(), bobNote.ID)
	if err != nil || stored.Body != "bob" {
		t.Fatalf("bob's note = %+v, %v", stored, err)
	}
}

func TestIdempotencyKeyValidation(t *testing.T) {
	f := newIdempotencyFixture(t)
	target := f.url + "/v1/projects/shared/handoffs"
	body := map[string]any{"summary": "s"}
	for name, keys := range map[string][]string{
		"empty":     {""},
		"space":     {"two words"},
		"slash":     {"a/b"},
		"too long":  {strings.Repeat("k", 129)},
		"non-ascii": {"ключ"},
		"repeated":  {"a", "b"},
	} {
		t.Run(name, func(t *testing.T) {
			resp, payload := keyedRequest(t, target, body, f.alice, keys...)
			requireStatus(t, resp, payload, http.StatusBadRequest)
			if !strings.Contains(string(payload), "invalid_idempotency_key") {
				t.Fatalf("payload = %s", payload)
			}
		})
	}
	if len(f.store.handoffs) != 0 {
		t.Fatalf("a refused request wrote %d handoffs", len(f.store.handoffs))
	}
	resp, payload := keyedRequest(t, target, body, f.alice, strings.Repeat("k", 128))
	requireStatus(t, resp, payload, http.StatusCreated)
}

func TestCreateWithoutIdempotencyKeyIsUnchanged(t *testing.T) {
	f := newIdempotencyFixture(t)
	target := f.url + "/v1/projects/shared/notes"
	first := decodeKeyed(t, func() []byte {
		resp, payload := keyedRequest(t, target, map[string]any{"body": "same"}, f.alice)
		requireStatus(t, resp, payload, http.StatusCreated)
		return payload
	}())
	resp, payload := keyedRequest(t, target, map[string]any{"body": "same"}, f.alice)
	requireStatus(t, resp, payload, http.StatusCreated)
	if second := decodeKeyed(t, payload); second.ID == first.ID {
		t.Fatalf("two unkeyed creates share id %s", first.ID)
	}
	if resp.Header.Get(IdempotentReplayHeader) != "" || len(f.store.notes) != 2 {
		t.Fatalf("unkeyed create behaved like a replay")
	}
}

// TestIdempotentCreateConflictRace covers the race in which the pre-check
// misses the record and the insert meets the primary key instead.
func TestIdempotentCreateConflictRace(t *testing.T) {
	f := newIdempotencyFixture(t)
	ctx := context.Background()
	resp, payload := keyedRequest(t, f.url+"/v1/projects/shared/handoffs", map[string]any{"summary": "s"}, f.alice, "race")
	requireStatus(t, resp, payload, http.StatusCreated)
	stored := decodeKeyed(t, payload)

	_, _, err := f.store.CreateHandoff(ctx, domain.Handoff{ID: stored.ID, ProjectID: "shared", Summary: "s"})
	record, ok := conflictReplay(ctx, err, stored.ID, "shared", f.store.GetHandoff, handoffProject)
	if !ok || record.ID != stored.ID {
		t.Fatalf("conflict replay = %+v, %v (err %v)", record, ok, err)
	}
	if _, ok := conflictReplay(ctx, err, stored.ID, "other", f.store.GetHandoff, handoffProject); ok {
		t.Fatal("a record of another project must not be replayed")
	}
}

// TestIdempotentCreateChecksAccessBeforeTheLookup: a read-capped member gets
// 403 and a non-member 404 with a key, also when a record with the id their
// key derives already exists, so a replay never reveals a record to a caller
// without write access.
func TestIdempotentCreateChecksAccessBeforeTheLookup(t *testing.T) {
	f := newACLFixture(t)
	ctx := context.Background()
	for login, want := range map[string]int{"vera": http.StatusForbidden, "carol": http.StatusNotFound} {
		user := f.users[login]
		id := idempotentRecordID(ports.WithActorID(ctx, user.ID), "handoff", "secret", "planted")
		if _, _, err := f.store.CreateHandoff(ctx, domain.Handoff{ID: id, ProjectID: "secret", Summary: "planted for " + login}); err != nil {
			t.Fatal(err)
		}
		before := len(f.store.handoffs)

		resp, payload := keyedRequest(t, f.url+"/v1/projects/secret/handoffs", map[string]any{"summary": "s"}, f.tokens[login], "planted")

		requireStatus(t, resp, payload, want)
		if resp.Header.Get(IdempotentReplayHeader) != "" || strings.Contains(string(payload), id) || strings.Contains(string(payload), "planted for") {
			t.Fatalf("%s: a refused create revealed the stored record: %s", login, payload)
		}
		resp, payload = keyedRequest(t, f.url+"/v1/projects/secret/handoffs", map[string]any{"summary": "s"}, f.tokens[login], "fresh-key")
		requireStatus(t, resp, payload, want)
		if len(f.store.handoffs) != before {
			t.Fatalf("%s: a refused keyed create wrote a record", login)
		}
	}
	// Control: the same planting for a writer is replayed, so the ids above
	// were derived exactly as the server derives them.
	alice := f.users["alice"]
	id := idempotentRecordID(ports.WithActorID(ctx, alice.ID), "handoff", "secret", "planted")
	if _, _, err := f.store.CreateHandoff(ctx, domain.Handoff{ID: id, ProjectID: "secret", Summary: "planted for alice"}); err != nil {
		t.Fatal(err)
	}
	resp, payload := keyedRequest(t, f.url+"/v1/projects/secret/handoffs", map[string]any{"summary": "s"}, f.tokens["alice"], "planted")
	requireStatus(t, resp, payload, http.StatusOK)
	if decodeKeyed(t, payload).ID != id || resp.Header.Get(IdempotentReplayHeader) != "true" {
		t.Fatalf("control replay = %s", payload)
	}
}
