package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// GET /v1/admin/status table counts: cached per process for
// statusCountsTTL, with their age, a failing table reported as unknown.

type countingStatusStore struct {
	*MemoryStore
	calls atomic.Int64
	fail  atomic.Bool
}

func (s *countingStatusStore) LastRetentionRun(context.Context) (*RetentionRun, error) {
	return nil, nil
}

func (s *countingStatusStore) CountStatusTables(_ context.Context, limit int64) ([]TableCount, error) {
	n := s.calls.Add(1)
	if s.fail.Load() {
		return nil, errors.New("synthetic count failure")
	}
	return []TableCount{
		{Table: "notes", Rows: n},
		{Table: "audit_events", Rows: limit, AtLeast: true},
		{Table: "revisions", Unknown: true},
	}, nil
}

func TestAdminStatusCountsAreCachedWithTheirAge(t *testing.T) {
	// Arrange: a store with counts and a clock the test moves.
	store := &countingStatusStore{MemoryStore: NewMemoryStore()}
	base := time.Now()
	var offset atomic.Int64
	cfg := testConfig()
	cfg.Now = func() time.Time { return base.Add(time.Duration(offset.Load())) }
	user, _, err := store.CreateUser(context.Background(), domain.User{Login: "statusadmin", Role: domain.RoleAdmin, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	token := createAPIToken(t, store.MemoryStore, user.ID, domain.RoleAdmin)
	api, err := New(cfg, store)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(func() { ts.Close(); api.Close() })
	status := func() *tableCounts {
		t.Helper()
		resp, payload := jsonRequest(t, http.MethodGet, ts.URL+"/v1/admin/status", nil, token)
		requireStatus(t, resp, payload, http.StatusOK)
		var body serverStatusResponse
		if err := json.Unmarshal(payload, &body); err != nil {
			t.Fatal(err)
		}
		return body.Counts
	}
	// Act and assert: the first load counts.
	first := status()
	if first == nil || store.calls.Load() != 1 || first.AgeSeconds != 0 || first.Tables[0].Rows != 1 || !first.Tables[1].AtLeast || !first.Tables[2].Unknown {
		t.Fatalf("first = %+v, calls = %d", first, store.calls.Load())
	}
	// Within the TTL: no new count, the age grows.
	offset.Store(int64(12 * time.Second))
	if again := status(); store.calls.Load() != 1 || again.AgeSeconds != 12 || !again.CountedAt.Equal(first.CountedAt) {
		t.Fatalf("again = %+v, calls = %d", again, store.calls.Load())
	}
	// Past the TTL with a failing count: the previous counts stay, older.
	offset.Store(int64(statusCountsTTL + 5*time.Second))
	store.fail.Store(true)
	if stale := status(); store.calls.Load() != 2 || stale == nil || stale.AgeSeconds != 25 || stale.Tables[0].Rows != 1 {
		t.Fatalf("stale = %+v, calls = %d", stale, store.calls.Load())
	}
	// The count back: counted again, age 0.
	store.fail.Store(false)
	if fresh := status(); store.calls.Load() != 3 || fresh.AgeSeconds != 0 || fresh.Tables[0].Rows != 3 {
		t.Fatalf("fresh = %+v, calls = %d", fresh, store.calls.Load())
	}
}
