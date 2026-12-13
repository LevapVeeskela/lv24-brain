package serverstore

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
)

// The routes the console's admin pages needed (S5 server package 5), over
// HTTP against the memory store and PostgreSQL: the settings write guard,
// the project access filter and the dataset recipes. Synthetic accounts
// only.

func TestAdminGapRoutesMemory(t *testing.T) {
	runAdminGapRoutes(t, httpapi.NewMemoryStore())
}

func TestAdminGapRoutesPostgres(t *testing.T) {
	runAdminGapRoutes(t, newTestStore(t))
}

type settingAnswer struct {
	Key     string `json:"key"`
	Value   any    `json:"value"`
	Set     bool   `json:"set"`
	Version int64  `json:"version"`
}

func runAdminGapRoutes(t *testing.T, store httpapi.Store) {
	next := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	f := newDisableFixtureWith(t, store, func(cfg *httpapi.Config) {
		cfg.RetentionSchedule = func() *httpapi.RetentionSchedule {
			return &httpapi.RetentionSchedule{Interval: 6 * time.Hour, NextRunAt: &next}
		}
	})
	_, durable := store.(httpapi.AdminStatusReader)
	root, _ := f.signIn("root")
	adm, _ := f.signIn("adm")
	mem, _ := f.signIn("mem")
	viewer, _ := f.signIn("viewer")

	t.Run("a setting write with a stale version is refused with the current value", func(t *testing.T) {
		const path = "/v1/settings/capture.level"
		read := func() settingAnswer {
			var item settingAnswer
			decode(t, f.call(http.MethodGet, path, nil, adm, http.StatusOK), &item)
			return item
		}
		if start := read(); start.Version != 0 || start.Set {
			t.Fatalf("an untouched key = %+v", start)
		}
		var first settingAnswer
		decode(t, f.call(http.MethodPut, path, map[string]any{"value": "full", "expectedVersion": 0}, root, http.StatusOK), &first)
		if first.Version != 1 || first.Value != "full" {
			t.Fatalf("first write = %+v", first)
		}
		// A second writer still holding version 0 is refused.
		payload := f.call(http.MethodPut, path, map[string]any{"value": "metadata", "expectedVersion": 0}, root, http.StatusConflict)
		var refusal struct {
			Error struct {
				Code    string `json:"code"`
				Details struct {
					Setting settingAnswer `json:"setting"`
				} `json:"details"`
			} `json:"error"`
		}
		decode(t, payload, &refusal)
		if refusal.Error.Code != "conflict" || refusal.Error.Details.Setting.Version != 1 || refusal.Error.Details.Setting.Value != "full" {
			t.Fatalf("stale write = %s", payload)
		}
		if after := read(); after.Value != "full" || after.Version != 1 {
			t.Fatalf("the stale write changed the setting: %+v", after)
		}
		// A clear follows the same rule and bumps the version.
		f.call(http.MethodPut, path, map[string]any{"value": nil, "expectedVersion": 0}, root, http.StatusConflict)
		var cleared settingAnswer
		decode(t, f.call(http.MethodPut, path, map[string]any{"value": nil, "expectedVersion": 1}, root, http.StatusOK), &cleared)
		if cleared.Set || cleared.Version != 2 {
			t.Fatalf("clear = %+v", cleared)
		}
		// Without expectedVersion the write applies as before.
		var unguarded settingAnswer
		decode(t, f.call(http.MethodPut, path, map[string]any{"value": "prompts"}, root, http.StatusOK), &unguarded)
		if unguarded.Version != 3 || unguarded.Value != "prompts" {
			t.Fatalf("unguarded write = %+v", unguarded)
		}
		f.call(http.MethodPut, path, map[string]any{"value": "full", "expectedVersion": -1}, root, http.StatusBadRequest)
		// The capability is checked before the version: an admin is 403.
		f.call(http.MethodPut, path, map[string]any{"value": "full", "expectedVersion": 3}, adm, http.StatusForbidden)
		var list struct {
			Items []settingAnswer `json:"items"`
		}
		decode(t, f.call(http.MethodGet, "/v1/settings", nil, adm, http.StatusOK), &list)
		for _, item := range list.Items {
			if item.Key == "capture.level" && item.Version != 3 {
				t.Fatalf("list version = %+v", item)
			}
		}
	})

	t.Run("projects filter by access", func(t *testing.T) {
		f.call(http.MethodPost, "/v1/projects", map[string]any{"id": "gap-open", "name": "Gap open"}, root, http.StatusCreated)
		f.call(http.MethodPost, "/v1/projects", map[string]any{"id": "gap-closed", "name": "Gap closed"}, root, http.StatusCreated)
		f.call(http.MethodPut, "/v1/projects/gap-closed/access", map[string]any{"restricted": true}, root, http.StatusOK)
		ids := func(query, bearer string) []string {
			var page struct {
				Items []struct {
					ID string `json:"id"`
				} `json:"items"`
				Total int `json:"total"`
			}
			decode(t, f.call(http.MethodGet, "/v1/projects?q=gap-"+query, nil, bearer, http.StatusOK), &page)
			out := []string{}
			for _, item := range page.Items {
				out = append(out, item.ID)
			}
			if page.Total != len(out) {
				t.Fatalf("total %d of %v", page.Total, out)
			}
			return out
		}
		if got := strings.Join(ids("&access=restricted", adm), ","); got != "gap-closed" {
			t.Fatalf("restricted = %s", got)
		}
		if got := strings.Join(ids("&access=open", adm), ","); got != "gap-open" {
			t.Fatalf("open = %s", got)
		}
		if got := strings.Join(ids("&access=restricted", mem), ","); got != "" {
			t.Fatalf("a member sees restricted projects it is not in: %s", got)
		}
		f.call(http.MethodGet, "/v1/projects?access=closed", nil, adm, http.StatusBadRequest)
	})

	t.Run("the status page shows retention and bounded counts", func(t *testing.T) {
		var status struct {
			Retention *struct {
				Enabled         bool       `json:"enabled"`
				IntervalSeconds int64      `json:"intervalSeconds"`
				NextRunAt       *time.Time `json:"nextRunAt"`
				LastRun         *struct {
					Outcome string `json:"outcome"`
				} `json:"lastRun"`
			} `json:"retention"`
			Counts *struct {
				Limit  int64 `json:"limit"`
				Tables []struct {
					Table   string `json:"table"`
					Rows    int64  `json:"rows"`
					AtLeast bool   `json:"atLeast"`
				} `json:"tables"`
			} `json:"counts"`
		}
		decode(t, f.call(http.MethodGet, "/v1/admin/status", nil, adm, http.StatusOK), &status)
		if !durable {
			if status.Retention != nil || status.Counts != nil {
				t.Fatalf("memory status = %+v", status)
			}
			return
		}
		r := status.Retention
		if r == nil || !r.Enabled || r.IntervalSeconds != 6*3600 || r.NextRunAt == nil || !r.NextRunAt.Equal(next) || r.LastRun != nil {
			t.Fatalf("retention = %+v", r)
		}
		if status.Counts == nil || status.Counts.Limit != 100000 || len(status.Counts.Tables) != 17 || status.Counts.Tables[0].Table != "users" {
			t.Fatalf("counts = %+v", status.Counts)
		}
		if users := status.Counts.Tables[0]; users.Rows < 6 || users.AtLeast {
			t.Fatalf("users count = %+v", users)
		}
		f.call(http.MethodGet, "/v1/admin/status", nil, mem, http.StatusForbidden)
	})

	t.Run("dataset recipes come from the server", func(t *testing.T) {
		var recipes struct {
			Items []struct {
				Name          string   `json:"name"`
				Formats       []string `json:"formats"`
				DefaultFormat string   `json:"defaultFormat"`
			} `json:"items"`
			Scopes []struct {
				Scope       string `json:"scope"`
				UserConsent string `json:"userConsent"`
				Allowed     bool   `json:"allowed"`
			} `json:"scopes"`
		}
		decode(t, f.call(http.MethodGet, "/v1/datasets/recipes", nil, mem, http.StatusOK), &recipes)
		if len(recipes.Items) == 0 || len(recipes.Scopes) != 2 {
			t.Fatalf("recipes = %+v", recipes)
		}
		for _, item := range recipes.Items {
			if len(item.Formats) == 0 || item.DefaultFormat != item.Formats[0] {
				t.Fatalf("recipe %+v", item)
			}
		}
		if recipes.Scopes[0].Scope != "me" || !recipes.Scopes[0].Allowed || recipes.Scopes[1].Scope != "org" || recipes.Scopes[1].Allowed || recipes.Scopes[1].UserConsent != "org" {
			t.Fatalf("scopes for a member = %+v", recipes.Scopes)
		}
		decode(t, f.call(http.MethodGet, "/v1/datasets/recipes", nil, root, http.StatusOK), &recipes)
		if !recipes.Scopes[1].Allowed {
			t.Fatalf("scopes for a superadmin = %+v", recipes.Scopes)
		}
		f.call(http.MethodGet, "/v1/datasets/recipes", nil, viewer, http.StatusForbidden)
	})
}
