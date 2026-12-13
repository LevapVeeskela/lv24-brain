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

// scriptedStatusStore answers each count pass with the next function.
type scriptedStatusStore struct {
	*MemoryStore
	passes []func(ctx context.Context) []TableCount
	calls  int
}

func (s *scriptedStatusStore) LastRetentionRun(context.Context) (*RetentionRun, error) {
	return nil, nil
}

func (s *scriptedStatusStore) CountStatusTables(ctx context.Context, _ int64) ([]TableCount, error) {
	pass := s.passes[min(s.calls, len(s.passes)-1)]
	s.calls++
	return pass(ctx), nil
}

func statusCountsAPI(t *testing.T, store AdminStatusReader, now func() time.Time) *API {
	t.Helper()
	cfg := testConfig()
	cfg.Now = now
	api, err := New(cfg, store.(Store))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(api.Close)
	return api
}

func TestStatusCountsSurviveACancelledFirstCaller(t *testing.T) {
	// Arrange: the first caller has gone away before the count runs.
	var seen context.Context
	store := &scriptedStatusStore{MemoryStore: NewMemoryStore(), passes: []func(context.Context) []TableCount{
		func(ctx context.Context) []TableCount {
			seen = ctx
			if ctx.Err() != nil {
				return []TableCount{{Table: "notes", Unknown: true}}
			}
			return []TableCount{{Table: "notes", Rows: 7}}
		},
	}}
	api := statusCountsAPI(t, store, time.Now)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest(http.MethodGet, "/v1/admin/status", nil).WithContext(ctx)
	// Act
	counts := api.statusCounts(r, store)
	// Assert: counted in full, under the budget's deadline only.
	deadline, ok := seen.Deadline()
	if counts == nil || counts.Tables[0].Rows != 7 || counts.Tables[0].Unknown || !ok || time.Until(deadline) > statusCountsBudget {
		t.Fatalf("counts = %+v, deadline = %v %v", counts, deadline, ok)
	}
}

func TestStatusCountsKeepThePreviousValueOfATableAPassCouldNotCount(t *testing.T) {
	// Arrange: pass one counts both tables; pass two runs out of budget
	// after notes (the rest unknown); pass three counts again.
	base := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	var offset atomic.Int64
	store := &scriptedStatusStore{MemoryStore: NewMemoryStore(), passes: []func(context.Context) []TableCount{
		func(context.Context) []TableCount {
			return []TableCount{{Table: "notes", Rows: 5}, {Table: "revisions", Rows: 100, AtLeast: true}}
		},
		func(context.Context) []TableCount {
			return []TableCount{{Table: "notes", Rows: 6}, {Table: "revisions", Unknown: true}, {Table: "api_tokens", Unknown: true}}
		},
		func(context.Context) []TableCount {
			return []TableCount{{Table: "notes", Rows: 8}, {Table: "revisions", Rows: 3}, {Table: "api_tokens", Rows: 1}}
		},
	}}
	api := statusCountsAPI(t, store, func() time.Time { return base.Add(time.Duration(offset.Load())) })
	r := httptest.NewRequest(http.MethodGet, "/v1/admin/status", nil)
	api.statusCounts(r, store)
	// Act: past the TTL, the partial pass.
	offset.Store(int64(statusCountsTTL + 5*time.Second))
	partial := api.statusCounts(r, store)
	// Assert: notes fresh; revisions keeps the earlier value, marked stale
	// with its age; api_tokens has no earlier value and stays unknown.
	notes, revisions, tokens := partial.Tables[0], partial.Tables[1], partial.Tables[2]
	if partial.AgeSeconds != 0 || notes.Rows != 6 || notes.Stale || notes.AgeSeconds != nil {
		t.Fatalf("notes = %+v, counts = %+v", notes, partial)
	}
	if !revisions.Stale || revisions.Unknown || revisions.Rows != 100 || !revisions.AtLeast || revisions.AgeSeconds == nil || *revisions.AgeSeconds != 25 {
		t.Fatalf("revisions = %+v", revisions)
	}
	if !tokens.Unknown || tokens.Stale || tokens.AgeSeconds != nil {
		t.Fatalf("api_tokens = %+v", tokens)
	}
	// Within the TTL the stale table ages with the clock.
	offset.Store(int64(statusCountsTTL + 15*time.Second))
	if again := api.statusCounts(r, store); *again.Tables[1].AgeSeconds != 35 || again.AgeSeconds != 10 {
		t.Fatalf("again = %+v", again.Tables[1])
	}
	// A pass that counts it again clears the mark.
	offset.Store(int64(2*statusCountsTTL + 10*time.Second))
	fresh := api.statusCounts(r, store)
	if fresh.Tables[1].Stale || fresh.Tables[1].Rows != 3 || fresh.Tables[2].Unknown {
		t.Fatalf("fresh = %+v", fresh.Tables)
	}
}

func TestStatusCountsTreatAPassThatCountedNoTableAsFailed(t *testing.T) {
	// Arrange: pass one counts nothing (no earlier value), pass two counts
	// both tables, pass three counts nothing again.
	base := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	var offset atomic.Int64
	none := func(context.Context) []TableCount {
		return []TableCount{{Table: "notes", Unknown: true}, {Table: "revisions", Unknown: true}}
	}
	store := &scriptedStatusStore{MemoryStore: NewMemoryStore(), passes: []func(context.Context) []TableCount{
		none,
		func(context.Context) []TableCount {
			return []TableCount{{Table: "notes", Rows: 5}, {Table: "revisions", Rows: 9}}
		},
		none,
	}}
	api := statusCountsAPI(t, store, func() time.Time { return base.Add(time.Duration(offset.Load())) })
	r := httptest.NewRequest(http.MethodGet, "/v1/admin/status", nil)
	// Act + Assert: with nothing to keep, the counts are left out and the
	// next load counts again.
	if counts := api.statusCounts(r, store); counts != nil {
		t.Fatalf("first pass = %+v, want no counts", counts)
	}
	counted := api.statusCounts(r, store)
	if counted == nil || counted.Tables[0].Rows != 5 || store.calls != 2 {
		t.Fatalf("second pass = %+v, calls = %d", counted, store.calls)
	}
	// Past the TTL a pass counts nothing: countedAt stays, its age grows,
	// and every table keeps its value marked stale.
	offset.Store(int64(statusCountsTTL + 5*time.Second))
	failed := api.statusCounts(r, store)
	if !failed.CountedAt.Equal(counted.CountedAt) || failed.AgeSeconds != 25 {
		t.Fatalf("after a pass that counted nothing = %+v", failed)
	}
	for _, table := range failed.Tables {
		if !table.Stale || table.Unknown || table.AgeSeconds == nil || *table.AgeSeconds != 25 {
			t.Fatalf("table = %+v", table)
		}
	}
	// That pass still started the TTL: the next load does not count again.
	offset.Store(int64(statusCountsTTL + 10*time.Second))
	if again := api.statusCounts(r, store); store.calls != 3 || again.AgeSeconds != 30 {
		t.Fatalf("calls = %d, again = %+v", store.calls, again)
	}
}
