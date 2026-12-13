package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func decodeMyStats(t *testing.T, payload []byte) myStatsResponse {
	t.Helper()
	var stats myStatsResponse
	if err := json.Unmarshal(payload, &stats); err != nil {
		t.Fatalf("decode stats: %v; %s", err, payload)
	}
	return stats
}

func TestMyStatsCountsOnlyTheCallersRows(t *testing.T) {
	// Arrange: alice writes in both projects, bob in one; carol is no member
	// of the restricted project.
	f := newACLFixture(t)
	alice := f.tokens["alice"]
	for _, path := range []string{"/v1/projects/open/notes", "/v1/projects/secret/notes"} {
		f.do(t, http.MethodPost, path, map[string]any{"title": "t", "body": "b"}, alice, http.StatusCreated)
	}
	f.do(t, http.MethodPost, "/v1/projects/open/notes", quarantinedNote("agent"), alice, http.StatusCreated)
	f.do(t, http.MethodPost, "/v1/projects/open/decisions", map[string]any{"title": "d"}, alice, http.StatusCreated)
	f.do(t, http.MethodPost, "/v1/projects/open/notes", map[string]any{"title": "bob", "body": "b"}, f.tokens["bob"], http.StatusCreated)

	// Act
	stats := decodeMyStats(t, f.do(t, http.MethodGet, "/v1/stats/mine", nil, alice, http.StatusOK))

	// Assert: three notes (the quarantined one included) and one decision.
	if stats.Records != (myRecordCounts{Notes: 3, Decisions: 1}) || stats.Takeaways != 0 || stats.Sessions != 0 {
		t.Fatalf("alice stats = %+v", stats)
	}
	if stats.SessionsSince.IsZero() || time.Since(stats.SessionsSince) < 6*24*time.Hour {
		t.Fatalf("sessionsSince = %v, want about 7 days ago", stats.SessionsSince)
	}
	if bob := decodeMyStats(t, f.do(t, http.MethodGet, "/v1/stats/mine", nil, f.tokens["bob"], http.StatusOK)); bob.Records.Notes != 1 {
		t.Fatalf("bob stats = %+v", bob)
	}
	// A token limited to the open project counts only there.
	limited := createLimitedToken(t, f.store, f.users["alice"].ID, domain.RoleMember, []string{"open"})
	if got := decodeMyStats(t, f.do(t, http.MethodGet, "/v1/stats/mine", nil, limited, http.StatusOK)); got.Records.Notes != 2 {
		t.Fatalf("limited token notes = %d, want 2", got.Records.Notes)
	}
}

func TestAdminStatusIsAdminOnly(t *testing.T) {
	f := newACLFixture(t)
	payload := f.do(t, http.MethodGet, "/v1/admin/status", nil, f.admin, http.StatusOK)
	var status serverStatusResponse
	if err := json.Unmarshal(payload, &status); err != nil || !status.Ready || status.Build.Version == "" {
		t.Fatalf("status = %+v %v; %s", status, err, payload)
	}
	// The memory store has no schema: the version is left out.
	if status.SchemaVersion != 0 {
		t.Fatalf("memory schema version = %d", status.SchemaVersion)
	}
	// Nor retention or table counts.
	if status.Retention != nil || status.Counts != nil {
		t.Fatalf("memory retention/counts = %+v %+v", status.Retention, status.Counts)
	}
	f.do(t, http.MethodGet, "/v1/admin/status", nil, f.tokens["alice"], http.StatusForbidden)
}
