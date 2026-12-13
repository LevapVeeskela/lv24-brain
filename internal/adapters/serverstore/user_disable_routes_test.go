package serverstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Disabling and enabling accounts, the user directory filters and the
// per-user counts over HTTP, against the memory store and PostgreSQL: a
// disabled account's every credential refuses as an invalid one would, the
// account and its data stay, and enabling restores sign-in but not the
// ended sessions. Synthetic accounts only.

func TestUserDisableRoutesMemory(t *testing.T) {
	runUserDisableRoutes(t, httpapi.NewMemoryStore())
}

func TestUserDisableRoutesPostgres(t *testing.T) {
	runUserDisableRoutes(t, newTestStore(t))
}

const disablePassword = "disable-walk-password-1"

// disableFixture is a server over one store with signed-in accounts.
type disableFixture struct {
	t     *testing.T
	url   string
	store httpapi.Store
	ids   map[string]string
	login map[string]string
}

func newDisableFixture(t *testing.T, store httpapi.Store) *disableFixture {
	t.Helper()
	return newDisableFixtureWith(t, store, nil)
}

// newDisableFixtureWith applies mutate to the API config before start.
func newDisableFixtureWith(t *testing.T, store httpapi.Store, mutate func(*httpapi.Config)) *disableFixture {
	t.Helper()
	params := auth.Argon2Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1}
	cfg := httpapi.Config{
		Secret: []byte("disable-walk-signing-key-12345678"), AccessTTL: 5 * time.Minute, RefreshTTL: time.Hour,
		SSEHeartbeat: time.Hour, PasswordParams: params,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	api, err := httpapi.New(cfg, store)
	if err != nil {
		t.Fatalf("httpapi.New: %v", err)
	}
	server := httptest.NewServer(api.Handler())
	t.Cleanup(func() {
		server.Close()
		api.Close()
	})
	hash, err := auth.HashPassword(disablePassword, params)
	if err != nil {
		t.Fatal(err)
	}
	f := &disableFixture{t: t, url: server.URL, store: store, ids: map[string]string{}, login: map[string]string{}}
	accounts := []struct {
		key  string
		role domain.Role
	}{
		{"root", domain.RoleSuperadmin}, {"root2", domain.RoleSuperadmin}, {"adm", domain.RoleAdmin},
		{"mem", domain.RoleMember}, {"mem2", domain.RoleMember}, {"viewer", domain.RoleViewer},
	}
	for _, account := range accounts {
		login := "disable-" + account.key + "@example.test"
		record, _, err := store.CreateUser(context.Background(), domain.User{Login: login, DisplayName: "Walk " + account.key, Role: account.role, AuthSource: "local"}, hash)
		if err != nil {
			t.Fatalf("create %s: %v", account.key, err)
		}
		f.ids[account.key], f.login[account.key] = record.ID, login
	}
	return f
}

func (f *disableFixture) request(method, path string, body any, bearer string) (int, []byte) {
	f.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, f.url+path, reader)
	if err != nil {
		f.t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		f.t.Fatal(err)
	}
	return resp.StatusCode, payload
}

func (f *disableFixture) call(method, path string, body any, bearer string, want int) []byte {
	f.t.Helper()
	status, payload := f.request(method, path, body, bearer)
	if status != want {
		f.t.Fatalf("%s %s: status %d, want %d; body = %s", method, path, status, want, payload)
	}
	return payload
}

// signIn signs key in with a password and returns its access and refresh
// tokens.
func (f *disableFixture) signIn(key string) (access, refresh string) {
	f.t.Helper()
	var session struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
	}
	decode(f.t, f.call(http.MethodPost, "/v1/auth/login", map[string]string{"login": f.login[key], "password": disablePassword}, "", http.StatusOK), &session)
	return session.AccessToken, session.RefreshToken
}

func decode(t *testing.T, payload []byte, into any) {
	t.Helper()
	if err := json.Unmarshal(payload, into); err != nil {
		t.Fatalf("decode %s: %v", payload, err)
	}
}

// errorCode is the code of an error answer.
func errorCode(t *testing.T, payload []byte) string {
	t.Helper()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
		Code string `json:"code"`
	}
	decode(t, payload, &body)
	if body.Error.Code != "" {
		return body.Error.Code
	}
	return body.Code
}

type disableUser struct {
	ID         string     `json:"id"`
	Revision   int64      `json:"revision"`
	DisabledAt *time.Time `json:"disabledAt"`
}

func runUserDisableRoutes(t *testing.T, store httpapi.Store) {
	f := newDisableFixture(t, store)
	root, _ := f.signIn("root")
	adm, _ := f.signIn("adm")
	memAccess, memRefresh := f.signIn("mem")
	var minted struct {
		Token string `json:"token"`
	}
	decode(t, f.call(http.MethodPost, "/v1/tokens", map[string]any{"name": "walk"}, memAccess, http.StatusCreated), &minted)
	var enrolled struct {
		Token string `json:"token"`
	}
	decode(t, f.call(http.MethodPost, "/v1/machines", map[string]any{
		"id": "01jd0000000000000000000d01", "name": "walk-box", "os": "linux", "arch": "amd64", "engineVersion": "0.34.0",
	}, memAccess, http.StatusCreated), &enrolled)
	var ticket struct {
		Ticket string `json:"ticket"`
	}
	decode(t, f.call(http.MethodPost, "/v1/events/ticket", nil, minted.Token, http.StatusCreated), &ticket)
	f.call(http.MethodPost, "/v1/projects", map[string]any{"id": "disable-walk", "name": "Disable walk"}, root, http.StatusCreated)
	f.call(http.MethodPost, "/v1/projects/disable-walk/notes", map[string]any{"title": "Private walk note", "body": "A private note.", "visibility": "private"}, memAccess, http.StatusCreated)
	wrongStatus, wrongPayload := f.request(http.MethodPost, "/v1/auth/login", map[string]string{"login": f.login["mem2"], "password": "not-the-password-1"}, "")
	memPath := "/v1/users/" + f.ids["mem"]

	t.Run("an admin disables a member and every credential refuses", func(t *testing.T) {
		var disabled disableUser
		decode(t, f.call(http.MethodPost, memPath+"/disable", nil, adm, http.StatusOK), &disabled)
		if disabled.DisabledAt == nil || disabled.ID != f.ids["mem"] {
			t.Fatalf("disable = %+v", disabled)
		}
		status, payload := f.request(http.MethodPost, "/v1/auth/login", map[string]string{"login": f.login["mem"], "password": disablePassword}, "")
		if status != wrongStatus || errorCode(t, payload) != errorCode(t, wrongPayload) || status != http.StatusUnauthorized {
			t.Fatalf("sign-in of a disabled account = %d %s; a wrong password = %d %s", status, payload, wrongStatus, wrongPayload)
		}
		f.call(http.MethodPost, "/v1/auth/refresh", map[string]string{"refreshToken": memRefresh}, "", http.StatusUnauthorized)
		for name, bearer := range map[string]string{"access": memAccess, "api": minted.Token, "machine": enrolled.Token} {
			if status, payload := f.request(http.MethodGet, "/v1/projects", nil, bearer); status != http.StatusUnauthorized {
				t.Fatalf("%s token of a disabled account = %d %s", name, status, payload)
			}
		}
		req, err := http.NewRequest(http.MethodGet, f.url+"/v1/events?"+url.Values{"ticket": {ticket.Ticket}}.Encode(), nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("event ticket of a disabled account = %d", resp.StatusCode)
		}
		// The account, its machine and its tokens stay.
		var kept disableUser
		decode(t, f.call(http.MethodGet, memPath, nil, adm, http.StatusOK), &kept)
		if kept.DisabledAt == nil || kept.Revision != disabled.Revision {
			t.Fatalf("stored account = %+v", kept)
		}
		var machines struct {
			Items []domain.EnrolledMachine `json:"items"`
		}
		decode(t, f.call(http.MethodGet, "/v1/machines?userId="+f.ids["mem"], nil, adm, http.StatusOK), &machines)
		if len(machines.Items) != 1 || machines.Items[0].Status != domain.MachineActive {
			t.Fatalf("machines of a disabled account = %+v", machines.Items)
		}
		var audit struct {
			Items []httpapi.AuditEvent `json:"items"`
		}
		decode(t, f.call(http.MethodGet, "/v1/audit?action=user.disable", nil, root, http.StatusOK), &audit)
		if len(audit.Items) != 1 || audit.Items[0].EntityID != f.ids["mem"] {
			t.Fatalf("user.disable audit = %+v", audit.Items)
		}
	})

	t.Run("disabling a disabled account changes nothing", func(t *testing.T) {
		var before, after disableUser
		decode(t, f.call(http.MethodGet, memPath, nil, adm, http.StatusOK), &before)
		decode(t, f.call(http.MethodPost, memPath+"/disable", map[string]any{"revision": before.Revision}, adm, http.StatusOK), &after)
		if after.Revision != before.Revision || after.DisabledAt == nil {
			t.Fatalf("repeat disable = %+v, before %+v", after, before)
		}
	})

	t.Run("refusals", func(t *testing.T) {
		cases := []struct {
			name, path, bearer string
			body               any
			status             int
			code               string
		}{
			{"self", "/v1/users/" + f.ids["adm"] + "/disable", adm, nil, http.StatusForbidden, "cannot_disable_self"},
			{"an admin disables a superadmin", "/v1/users/" + f.ids["root"] + "/disable", adm, nil, http.StatusForbidden, "forbidden"},
			{"no credential", "/v1/users/" + f.ids["mem2"] + "/disable", "", nil, http.StatusUnauthorized, ""},
			{"a stale revision", "/v1/users/" + f.ids["mem2"] + "/disable", adm, map[string]any{"revision": 1}, http.StatusConflict, "conflict"},
			{"an unknown user", "/v1/users/user_missing/disable", adm, nil, http.StatusNotFound, ""},
			{"an unknown field", "/v1/users/" + f.ids["mem2"] + "/disable", adm, map[string]any{"why": "x"}, http.StatusBadRequest, ""},
		}
		for _, tc := range cases {
			status, payload := f.request(http.MethodPost, tc.path, tc.body, tc.bearer)
			if status != tc.status || (tc.code != "" && errorCode(t, payload) != tc.code) {
				t.Fatalf("%s: %d %s, want %d %s", tc.name, status, payload, tc.status, tc.code)
			}
		}
		// A token for the disabled account is refused.
		status, payload := f.request(http.MethodPost, "/v1/tokens", map[string]any{"name": "for-mem", "userId": f.ids["mem"]}, adm)
		if status != http.StatusConflict || errorCode(t, payload) != "user_disabled" {
			t.Fatalf("token for a disabled account = %d %s", status, payload)
		}
	})

	t.Run("a disabled superadmin does not count as remaining", func(t *testing.T) {
		f.call(http.MethodPost, "/v1/users/"+f.ids["root2"]+"/disable", nil, root, http.StatusOK)
		status, payload := f.request(http.MethodPatch, "/v1/users/"+f.ids["root"], map[string]any{"role": "admin"}, root)
		if status != http.StatusConflict || errorCode(t, payload) != "last_superadmin" {
			t.Fatalf("demoting the last enabled superadmin = %d %s", status, payload)
		}
		allow := func(domain.Role, bool) bool { return true }
		if _, err := store.SetUserDisabled(context.Background(), f.ids["root"], true, 0, allow); !errors.Is(err, domain.ErrLastSuperadmin) {
			t.Fatalf("disabling the last enabled superadmin = %v", err)
		}
		f.call(http.MethodPost, "/v1/users/"+f.ids["root2"]+"/enable", nil, root, http.StatusOK)
	})

	t.Run("the directory filters and pages", func(t *testing.T) {
		type userPage struct {
			Items []disableUser `json:"items"`
			Total int           `json:"total"`
		}
		list := func(query string) userPage {
			var page userPage
			decode(t, f.call(http.MethodGet, "/v1/users"+query, nil, adm, http.StatusOK), &page)
			return page
		}
		page := list("?state=disabled")
		if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != f.ids["mem"] {
			t.Fatalf("disabled users = %+v", page)
		}
		page = list("?state=enabled&role=member")
		if page.Total != 1 || page.Items[0].ID != f.ids["mem2"] {
			t.Fatalf("enabled members = %+v", page)
		}
		page = list("?q=WALK%20ROOT")
		if page.Total != 2 {
			t.Fatalf("q on the display name = %+v", page)
		}
		all := list("").Items
		page = list("?limit=2&offset=1")
		if page.Total != len(all) || len(page.Items) != 2 || page.Items[0].ID != all[1].ID || page.Items[1].ID != all[2].ID {
			t.Fatalf("page = %+v of %+v", page, all)
		}
		for _, query := range []string{"limit=0", "limit=x", "offset=-1", "state=gone", "role=owner"} {
			f.call(http.MethodGet, "/v1/users?"+query, nil, adm, http.StatusBadRequest)
		}
		type projectPage struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
			Total int `json:"total"`
		}
		var projects projectPage
		decode(t, f.call(http.MethodGet, "/v1/projects?q=DISABLE&limit=1", nil, adm, http.StatusOK), &projects)
		if projects.Total != 1 || len(projects.Items) != 1 || projects.Items[0].ID != "disable-walk" {
			t.Fatalf("projects = %+v", projects)
		}
		projects = projectPage{}
		decode(t, f.call(http.MethodGet, "/v1/projects?q=nothing-matches", nil, adm, http.StatusOK), &projects)
		if projects.Total != 0 || len(projects.Items) != 0 {
			t.Fatalf("projects = %+v", projects)
		}
	})

	t.Run("the counts of another user are an audited read", func(t *testing.T) {
		var stats struct {
			Records struct {
				Notes int `json:"notes"`
			} `json:"records"`
			Machines int `json:"machines"`
		}
		decode(t, f.call(http.MethodGet, memPath+"/stats", nil, adm, http.StatusOK), &stats)
		if stats.Records.Notes != 1 || stats.Machines != 1 {
			t.Fatalf("stats = %+v", stats)
		}
		mem2Access, _ := f.signIn("mem2")
		f.call(http.MethodGet, memPath+"/stats", nil, mem2Access, http.StatusForbidden)
		f.call(http.MethodGet, "/v1/users/"+f.ids["mem2"]+"/stats", nil, mem2Access, http.StatusForbidden)
		f.call(http.MethodGet, "/v1/users/"+f.ids["adm"]+"/stats", nil, adm, http.StatusOK)
		var rows struct {
			Items []httpapi.AccessAuditEntry `json:"items"`
		}
		decode(t, f.call(http.MethodGet, "/v1/access-audit?entityKind=user_stats", nil, root, http.StatusOK), &rows)
		if len(rows.Items) != 1 || rows.Items[0].SubjectUserID != f.ids["mem"] || rows.Items[0].ActorID != f.ids["adm"] || rows.Items[0].Action != "read" {
			t.Fatalf("user_stats audit = %+v", rows.Items)
		}
	})

	t.Run("enabling restores sign-in but not the ended sessions", func(t *testing.T) {
		var enabled disableUser
		decode(t, f.call(http.MethodPost, memPath+"/enable", nil, adm, http.StatusOK), &enabled)
		if enabled.DisabledAt != nil {
			t.Fatalf("enable = %+v", enabled)
		}
		f.signIn("mem")
		f.call(http.MethodPost, "/v1/auth/refresh", map[string]string{"refreshToken": memRefresh}, "", http.StatusUnauthorized)
		f.call(http.MethodGet, "/v1/projects", nil, memAccess, http.StatusUnauthorized)
		f.call(http.MethodGet, "/v1/projects", nil, minted.Token, http.StatusOK)
		f.call(http.MethodGet, "/v1/projects", nil, enrolled.Token, http.StatusOK)
		var audit struct {
			Items []httpapi.AuditEvent `json:"items"`
		}
		decode(t, f.call(http.MethodGet, "/v1/audit?action=user.enable&entityId="+f.ids["mem"], nil, root, http.StatusOK), &audit)
		if len(audit.Items) != 1 {
			t.Fatalf("user.enable audit = %+v", audit.Items)
		}
	})
}
