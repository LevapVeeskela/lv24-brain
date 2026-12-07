package serverstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// TestIdempotentCreatesOnPostgres runs the Idempotency-Key contract of the
// record creates against the Postgres-backed store: a repeated key writes no
// row, no revision and no audit entry; actor, project and kind scope the key.
func TestIdempotentCreatesOnPostgres(t *testing.T) {
	store := newTestStore(t)
	ctx := testContext(t)
	params := auth.Argon2Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1}
	for _, login := range []string{"alice@example.test", "bob@example.test"} {
		hash, err := auth.HashPassword("member-password-1", params)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.CreateUser(ctx, domain.User{Login: login, Role: domain.RoleMember, AuthSource: "local"}, hash); err != nil {
			t.Fatalf("create %s: %v", login, err)
		}
	}
	api, err := httpapi.New(httpapi.Config{
		Secret:         []byte("serverstore-idempotency-signing-key"),
		AccessTTL:      5 * time.Minute,
		RefreshTTL:     time.Hour,
		PasswordParams: params,
	}, store)
	if err != nil {
		t.Fatalf("httpapi.New: %v", err)
	}
	server := httptest.NewServer(api.Handler())
	t.Cleanup(func() {
		server.Close()
		api.Close()
	})
	alice := login(t, server.URL, "alice@example.test", "member-password-1")
	bob := login(t, server.URL, "bob@example.test", "member-password-1")
	for _, id := range []string{"shared", "other"} {
		if status, payload := postKeyed(t, server.URL+"/v1/projects", map[string]any{"id": id, "name": id, "kind": "app"}, alice, ""); status != http.StatusCreated {
			t.Fatalf("create project %s = %d %s", id, status, payload)
		}
	}

	for _, kind := range []struct {
		path string
		body map[string]any
	}{
		{"notes", map[string]any{"title": "n", "body": "note body"}},
		{"decisions", map[string]any{"title": "a decision"}},
		{"attempts", map[string]any{"title": "an attempt"}},
		{"handoffs", map[string]any{"summary": "a handoff"}},
	} {
		t.Run(kind.path, func(t *testing.T) {
			target := server.URL + "/v1/projects/shared/" + kind.path
			status, payload := postKeyed(t, target, kind.body, alice, "pg-key-1")
			if status != http.StatusCreated {
				t.Fatalf("first write = %d %s", status, payload)
			}
			first := recordID(t, payload)
			before, err := store.CurrentRevision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			status, payload = postKeyed(t, target, kind.body, alice, "pg-key-1")
			if status != http.StatusOK || recordID(t, payload) != first {
				t.Fatalf("replay = %d %s, want 200 with %s", status, payload, first)
			}
			after, err := store.CurrentRevision(ctx)
			if err != nil || after.Value != before.Value {
				t.Fatalf("replay moved the revision from %s to %s (%v)", before.Value, after.Value, err)
			}
			// Bob's key, another project and no key each create a new record.
			for _, other := range []struct{ token, project, key string }{
				{bob, "shared", "pg-key-1"}, {alice, "other", "pg-key-1"}, {alice, "shared", ""},
			} {
				status, payload := postKeyed(t, server.URL+"/v1/projects/"+other.project+"/"+kind.path, kind.body, other.token, other.key)
				if status != http.StatusCreated || recordID(t, payload) == first {
					t.Fatalf("%+v = %d %s", other, status, payload)
				}
			}
		})
	}

	// The primary key turns a racing duplicate insert into a conflict that
	// writes no revision.
	status, payload := postKeyed(t, server.URL+"/v1/projects/shared/handoffs", map[string]any{"summary": "race"}, alice, "pg-race")
	if status != http.StatusCreated {
		t.Fatalf("race seed = %d %s", status, payload)
	}
	before, err := store.CurrentRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = store.CreateHandoff(ctx, domain.Handoff{ID: recordID(t, payload), ProjectID: "shared", Summary: "race"})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate id insert = %v, want conflict", err)
	}
	if after, err := store.CurrentRevision(ctx); err != nil || after.Value != before.Value {
		t.Fatalf("failed insert moved the revision from %s to %s (%v)", before.Value, after.Value, err)
	}
}

func postKeyed(t *testing.T, target string, body any, token, key string) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	if key != "" {
		request.Header.Set(httpapi.IdempotencyKeyHeader, key)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, payload
}

func recordID(t *testing.T, payload []byte) string {
	t.Helper()
	var record struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(payload, &record); err != nil || record.ID == "" {
		t.Fatalf("decode %s: %v", payload, err)
	}
	return record.ID
}
