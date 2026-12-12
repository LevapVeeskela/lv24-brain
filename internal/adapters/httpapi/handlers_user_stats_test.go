package httpapi

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
)

// GET /v1/users/{id}/stats checks in this order: the capability (403), the
// user (404), the private-read gate (reason, audit row), and only then does
// it count. Synthetic identities only.

func TestUserStatsGatesRunBeforeTheCounts(t *testing.T) {
	// Arrange
	var audited atomic.Int64
	var auditDown atomic.Bool
	f := newMachineFixtureWith(t, func(cfg *Config) {
		cfg.privateReadHook = func(r *http.Request, _ privateReadAction, reads []privateRead) error {
			if auditDown.Load() {
				return errAccessAuditUnavailable
			}
			if r.Header.Get(AccessReasonHeader) == "" {
				return errAccessReasonRequired
			}
			audited.Add(int64(len(reads)))
			return nil
		}
	})
	admin := f.sessions["admin"].AccessToken
	path := "/v1/users/" + f.users["member"].ID + "/stats"
	withReason := map[string]string{AccessReasonHeader: "synthetic support case"}

	// Act + Assert: an unknown user is 404 before any audit or count.
	f.do(t, http.MethodGet, "/v1/users/01jd00000000000000000000zz/stats", nil, admin, http.StatusNotFound)
	// No reason: refused before the counts.
	status, payload := headerRequest(t, http.MethodGet, f.ts.URL+path, nil, admin, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("no reason = %d %s", status, payload)
	}
	requireErrorCode(t, payload, accessReasonRequiredCode)
	// The audit cannot be written: refused before the counts.
	auditDown.Store(true)
	if status, payload := headerRequest(t, http.MethodGet, f.ts.URL+path, nil, admin, withReason); status < 500 {
		t.Fatalf("audit down = %d %s", status, payload)
	}
	auditDown.Store(false)
	if n := f.store.countMine.Load(); n != 0 || audited.Load() != 0 {
		t.Fatalf("counted %d times, audited %d reads before a gate passed", n, audited.Load())
	}
	// With a reason: one audited read, then one count.
	if status, payload := headerRequest(t, http.MethodGet, f.ts.URL+path, nil, admin, withReason); status != http.StatusOK {
		t.Fatalf("with a reason = %d %s", status, payload)
	}
	if f.store.countMine.Load() != 1 || audited.Load() != 1 {
		t.Fatalf("counted %d, audited %d", f.store.countMine.Load(), audited.Load())
	}
}

// TestUserStatsOfAProjectLimitedTokenCountNoMachines: as in GET
// /v1/stats/mine, a project-limited token counts only what lies in its
// projects, and a machine lies in none.
func TestUserStatsOfAProjectLimitedTokenCountNoMachines(t *testing.T) {
	// Arrange
	f := newMachineFixtureWith(t, func(cfg *Config) {
		cfg.privateReadHook = func(*http.Request, privateReadAction, []privateRead) error { return nil }
	})
	admin := f.sessions["admin"].AccessToken
	f.enroll(t, "member", machineA)
	f.do(t, http.MethodPost, "/v1/projects", map[string]any{"id": "alpha", "name": "alpha"}, admin, http.StatusCreated)
	var limited createTokenResponse
	if err := json.Unmarshal(f.do(t, http.MethodPost, "/v1/tokens", map[string]any{"name": "limited", "projectIds": []string{"alpha"}}, admin, http.StatusCreated), &limited); err != nil {
		t.Fatal(err)
	}
	path := "/v1/users/" + f.users["member"].ID + "/stats"
	machines := func(token string) int {
		var body userStatsResponse
		if err := json.Unmarshal(f.do(t, http.MethodGet, path, nil, token, http.StatusOK), &body); err != nil {
			t.Fatal(err)
		}
		return body.Machines
	}
	// Act + Assert
	if got := machines(admin); got != 1 {
		t.Fatalf("unlimited machines = %d", got)
	}
	if got := machines(limited.Token); got != 0 {
		t.Fatalf("project-limited machines = %d", got)
	}
}
