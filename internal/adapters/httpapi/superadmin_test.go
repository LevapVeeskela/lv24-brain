package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const (
	rootLogin      = "root@example.test"
	rootPassword   = "root-password-1"
	admin2Login    = "admin2@example.test"
	admin2Password = "admin-password-2"
)

// superadminFixture is a server with one superadmin (root), two admins
// (admin, admin2) and one member, each with a login session.
type superadminFixture struct {
	url    string
	store  *MemoryStore
	ids    map[string]string
	tokens map[string]string
}

func newSuperadminFixture(t *testing.T) superadminFixture {
	t.Helper()
	ts, _, store := newTestServer(t, nil)
	ctx := context.Background()
	f := superadminFixture{url: ts.URL, store: store, ids: map[string]string{}, tokens: map[string]string{}}
	seed := []struct {
		name, login, password string
		role                  domain.Role
	}{
		{"root", rootLogin, rootPassword, domain.RoleSuperadmin},
		{"admin2", admin2Login, admin2Password, domain.RoleAdmin},
		{"member", memberLogin, memberPassword, domain.RoleMember},
	}
	for _, s := range seed {
		record, _, err := store.CreateUser(ctx, domain.User{Login: s.login, Role: s.role, AuthSource: "local"}, mustHash(t, s.password))
		if err != nil {
			t.Fatalf("seed %s: %v", s.name, err)
		}
		f.ids[s.name] = record.ID
		f.tokens[s.name] = loginAs(t, ts.URL, s.login, s.password).AccessToken
	}
	admin, err := store.GetUserByLogin(ctx, adminLogin)
	if err != nil {
		t.Fatal(err)
	}
	f.ids["admin"] = admin.ID
	f.tokens["admin"] = loginAs(t, ts.URL, adminLogin, adminPassword).AccessToken
	return f
}

func (f superadminFixture) do(t *testing.T, method, path string, body any, token string, want int) []byte {
	t.Helper()
	resp, payload := jsonRequest(t, method, f.url+path, body, token)
	requireStatus(t, resp, payload, want)
	return payload
}

func (f superadminFixture) mint(t *testing.T, caller string, body map[string]any, want int) string {
	t.Helper()
	body["name"] = "t"
	payload := f.do(t, http.MethodPost, "/v1/tokens", body, caller, want)
	if want != http.StatusCreated {
		return ""
	}
	var created createTokenResponse
	if err := json.Unmarshal(payload, &created); err != nil {
		t.Fatalf("decode token: %v", err)
	}
	return created.Token
}

// TestUserManagementRoutesByRole walks the user-management routes with each
// caller role: admins manage viewers and members only, a superadmin manages
// every account, members and viewers reach none of the routes.
func TestUserManagementRoutesByRole(t *testing.T) {
	cases := []struct {
		name   string
		caller string
		method string
		path   func(f superadminFixture) string
		body   map[string]any
		want   int
	}{
		{"member lists users", "member", http.MethodGet, func(superadminFixture) string { return "/v1/users" }, nil, http.StatusForbidden},
		{"admin lists users", "admin", http.MethodGet, func(superadminFixture) string { return "/v1/users" }, nil, http.StatusOK},
		{"superadmin lists users", "root", http.MethodGet, func(superadminFixture) string { return "/v1/users" }, nil, http.StatusOK},
		{"admin creates member", "admin", http.MethodPost, func(superadminFixture) string { return "/v1/users" },
			map[string]any{"login": "new-member@example.test", "password": "new-password-1", "role": "member"}, http.StatusCreated},
		{"admin creates admin", "admin", http.MethodPost, func(superadminFixture) string { return "/v1/users" },
			map[string]any{"login": "new-admin@example.test", "password": "new-password-1", "role": "admin"}, http.StatusForbidden},
		{"admin creates superadmin", "admin", http.MethodPost, func(superadminFixture) string { return "/v1/users" },
			map[string]any{"login": "new-root@example.test", "password": "new-password-1", "role": "superadmin"}, http.StatusForbidden},
		{"superadmin creates admin", "root", http.MethodPost, func(superadminFixture) string { return "/v1/users" },
			map[string]any{"login": "new-admin@example.test", "password": "new-password-1", "role": "admin"}, http.StatusCreated},
		{"superadmin creates superadmin", "root", http.MethodPost, func(superadminFixture) string { return "/v1/users" },
			map[string]any{"login": "new-root@example.test", "password": "new-password-1", "role": "superadmin"}, http.StatusCreated},
		{"admin promotes member to admin", "admin", http.MethodPatch, func(f superadminFixture) string { return "/v1/users/" + f.ids["member"] },
			map[string]any{"role": "admin"}, http.StatusForbidden},
		{"admin demotes member", "admin", http.MethodPatch, func(f superadminFixture) string { return "/v1/users/" + f.ids["member"] },
			map[string]any{"role": "viewer"}, http.StatusOK},
		{"admin renames another admin", "admin", http.MethodPatch, func(f superadminFixture) string { return "/v1/users/" + f.ids["admin2"] },
			map[string]any{"displayName": "x"}, http.StatusForbidden},
		{"admin demotes another admin", "admin", http.MethodPatch, func(f superadminFixture) string { return "/v1/users/" + f.ids["admin2"] },
			map[string]any{"role": "member"}, http.StatusForbidden},
		{"admin renames self", "admin", http.MethodPatch, func(f superadminFixture) string { return "/v1/users/" + f.ids["admin"] },
			map[string]any{"displayName": "Me"}, http.StatusOK},
		{"admin promotes self", "admin", http.MethodPatch, func(f superadminFixture) string { return "/v1/users/" + f.ids["admin"] },
			map[string]any{"role": "superadmin"}, http.StatusForbidden},
		{"admin demotes superadmin", "admin", http.MethodPatch, func(f superadminFixture) string { return "/v1/users/" + f.ids["root"] },
			map[string]any{"role": "member"}, http.StatusForbidden},
		{"superadmin demotes admin", "root", http.MethodPatch, func(f superadminFixture) string { return "/v1/users/" + f.ids["admin2"] },
			map[string]any{"role": "member"}, http.StatusOK},
		{"superadmin promotes member", "root", http.MethodPatch, func(f superadminFixture) string { return "/v1/users/" + f.ids["member"] },
			map[string]any{"role": "admin"}, http.StatusOK},
		{"admin deletes another admin", "admin", http.MethodDelete, func(f superadminFixture) string { return "/v1/users/" + f.ids["admin2"] }, nil, http.StatusForbidden},
		{"admin deletes member", "admin", http.MethodDelete, func(f superadminFixture) string { return "/v1/users/" + f.ids["member"] }, nil, http.StatusNoContent},
		{"superadmin deletes admin", "root", http.MethodDelete, func(f superadminFixture) string { return "/v1/users/" + f.ids["admin2"] }, nil, http.StatusNoContent},
		{"admin revokes superadmin sessions", "admin", http.MethodPost, func(f superadminFixture) string { return "/v1/users/" + f.ids["root"] + "/sessions/revoke" }, nil, http.StatusForbidden},
		{"admin revokes member sessions", "admin", http.MethodPost, func(f superadminFixture) string { return "/v1/users/" + f.ids["member"] + "/sessions/revoke" }, nil, http.StatusNoContent},
		{"superadmin revokes admin sessions", "root", http.MethodPost, func(f superadminFixture) string { return "/v1/users/" + f.ids["admin2"] + "/sessions/revoke" }, nil, http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newSuperadminFixture(t)
			var body any
			if tc.body != nil {
				body = tc.body
			}
			// Act and assert
			f.do(t, tc.method, tc.path(f), body, f.tokens[tc.caller], tc.want)
		})
	}
}

// TestAdminCannotManageAdminCredentials covers tokens minted for or revoked
// from another account: admin accounts need a superadmin.
func TestAdminCannotManageAdminCredentials(t *testing.T) {
	f := newSuperadminFixture(t)

	f.mint(t, f.tokens["admin"], map[string]any{"userId": f.ids["member"], "role": "member"}, http.StatusCreated)
	f.mint(t, f.tokens["admin"], map[string]any{"userId": f.ids["admin2"], "role": "member"}, http.StatusForbidden)
	f.mint(t, f.tokens["root"], map[string]any{"userId": f.ids["admin2"], "role": "member"}, http.StatusCreated)

	payload := f.do(t, http.MethodPost, "/v1/tokens", map[string]any{"name": "own"}, f.tokens["admin2"], http.StatusCreated)
	var created createTokenResponse
	if err := json.Unmarshal(payload, &created); err != nil {
		t.Fatal(err)
	}
	f.do(t, http.MethodDelete, "/v1/tokens/"+created.APIToken.ID, nil, f.tokens["admin"], http.StatusForbidden)
	f.do(t, http.MethodDelete, "/v1/tokens/"+created.APIToken.ID, nil, f.tokens["root"], http.StatusNoContent)
}

// TestLastSuperadminGuardOverHTTP checks the guard on demote and delete, and
// that a second superadmin lifts it.
func TestLastSuperadminGuardOverHTTP(t *testing.T) {
	f := newSuperadminFixture(t)
	root := "/v1/users/" + f.ids["root"]

	payload := f.do(t, http.MethodPatch, root, map[string]any{"role": "admin"}, f.tokens["root"], http.StatusConflict)
	if code := errorCode(t, payload); code != "last_superadmin" {
		t.Fatalf("demote code = %q, want last_superadmin", code)
	}
	payload = f.do(t, http.MethodDelete, root, nil, f.tokens["root"], http.StatusConflict)
	if code := errorCode(t, payload); code != "last_superadmin" {
		t.Fatalf("delete code = %q, want last_superadmin", code)
	}

	f.do(t, http.MethodPatch, "/v1/users/"+f.ids["admin2"], map[string]any{"role": "superadmin"}, f.tokens["root"], http.StatusOK)
	f.do(t, http.MethodPatch, root, map[string]any{"role": "admin"}, f.tokens["root"], http.StatusOK)
}

// TestSuperadminTokenScopeNarrows checks that a token only narrows its owner:
// the admin scope reaches admin routes but not admin management, the
// superadmin scope needs a superadmin-role token.
func TestSuperadminTokenScopeNarrows(t *testing.T) {
	f := newSuperadminFixture(t)
	newAdmin := func(login string) map[string]any {
		return map[string]any{"login": login, "password": "new-password-1", "role": "admin"}
	}

	adminScoped := f.mint(t, f.tokens["root"], map[string]any{"scopes": []string{"admin"}}, http.StatusCreated)
	f.do(t, http.MethodGet, "/v1/users", nil, adminScoped, http.StatusOK)
	f.do(t, http.MethodPost, "/v1/users", newAdmin("a1@example.test"), adminScoped, http.StatusForbidden)

	superScoped := f.mint(t, f.tokens["root"], map[string]any{"scopes": []string{"superadmin"}}, http.StatusCreated)
	f.do(t, http.MethodGet, "/v1/users", nil, superScoped, http.StatusOK)
	f.do(t, http.MethodPost, "/v1/users", newAdmin("a2@example.test"), superScoped, http.StatusCreated)

	// An unscoped token with role admin narrows a superadmin to admin.
	adminRole := f.mint(t, f.tokens["root"], map[string]any{"role": "admin"}, http.StatusCreated)
	f.do(t, http.MethodPost, "/v1/users", newAdmin("a3@example.test"), adminRole, http.StatusForbidden)

	// The superadmin scope needs a superadmin token role and owner.
	f.mint(t, f.tokens["root"], map[string]any{"role": "admin", "scopes": []string{"superadmin"}}, http.StatusBadRequest)
	f.mint(t, f.tokens["admin"], map[string]any{"scopes": []string{"superadmin"}}, http.StatusBadRequest)
	f.mint(t, f.tokens["admin"], map[string]any{"role": "superadmin"}, http.StatusForbidden)

	// A token scoped to admin cannot mint a superadmin-scoped token.
	f.mint(t, adminScoped, map[string]any{"scopes": []string{"superadmin"}}, http.StatusForbidden)
}

// seedClockedUsers creates users with strictly increasing creation times.
func seedClockedUsers(t *testing.T, store *MemoryStore, users ...domain.User) {
	t.Helper()
	clock := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	store.now = func() time.Time { clock = clock.Add(time.Minute); return clock }
	for _, user := range users {
		user.AuthSource = "local"
		if _, _, err := store.CreateUser(context.Background(), user, ""); err != nil {
			t.Fatal(err)
		}
	}
}

func promotionAudit(t *testing.T, store *MemoryStore) []AuditEvent {
	t.Helper()
	events, err := store.ListAuditEvents(context.Background(), AuditFilter{Action: domain.AuditSuperadminPromoted})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// TestMemoryBootstrapSuperadmin covers the start-up step: creation on a fresh
// store, promotion of the configured bootstrap admin, fallback to the oldest
// admin, and idempotence.
func TestMemoryBootstrapSuperadmin(t *testing.T) {
	admins := []domain.User{
		{Login: "first-member@example.test", Role: domain.RoleMember},
		{Login: "oldest-admin@example.test", Role: domain.RoleAdmin},
		{Login: "boot@example.test", Role: domain.RoleAdmin},
	}
	cases := []struct {
		name        string
		seed        []domain.User
		login       string
		wantCreated bool
		wantPromote string
	}{
		{"fresh store creates the bootstrap superadmin", nil, "boot@example.test", true, ""},
		{"upgrade promotes the bootstrap admin", admins, "boot@example.test", false, "boot@example.test"},
		{"upgrade without bootstrap login promotes the oldest admin", admins, "", false, "oldest-admin@example.test"},
		{"bootstrap login is a member: oldest admin", append(admins[:2:2], domain.User{Login: "boot@example.test", Role: domain.RoleMember}), "boot@example.test", false, "oldest-admin@example.test"},
		{"no admin at all promotes nobody", admins[:1], "", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			store := NewMemoryStore()
			seedClockedUsers(t, store, tc.seed...)
			account := domain.User{Login: tc.login, AuthSource: "local"}
			ctx := context.Background()

			// Act
			first, err := store.BootstrapSuperadmin(ctx, account, "")
			if err != nil {
				t.Fatal(err)
			}
			second, err := store.BootstrapSuperadmin(ctx, account, "")
			if err != nil {
				t.Fatal(err)
			}

			// Assert
			if first.Created != tc.wantCreated {
				t.Fatalf("created = %v, want %v", first.Created, tc.wantCreated)
			}
			promoted := ""
			if first.Promoted != nil {
				promoted = first.Promoted.Login
			}
			if promoted != tc.wantPromote {
				t.Fatalf("promoted = %q, want %q", promoted, tc.wantPromote)
			}
			if second.Created || second.Promoted != nil {
				t.Fatalf("second run = %+v, want no change", second)
			}
			wantEvents := 0
			if tc.wantPromote != "" {
				wantEvents = 1
			}
			if events := promotionAudit(t, store); len(events) != wantEvents {
				t.Fatalf("promotion audit rows = %d, want %d", len(events), wantEvents)
			}
			if tc.login != "" {
				record, err := store.GetUserByLogin(ctx, tc.login)
				wantRole := domain.RoleSuperadmin
				if tc.wantPromote != tc.login && !tc.wantCreated {
					wantRole = domain.RoleMember
				}
				if err != nil || record.Role != wantRole {
					t.Fatalf("bootstrap account role = %q, %v; want %q", record.Role, err, wantRole)
				}
			}
		})
	}
}

// TestMemoryBootstrapSuperadminConcurrent: two starts at once create one
// account and promote at most one admin.
func TestMemoryBootstrapSuperadminConcurrent(t *testing.T) {
	for _, login := range []string{"", "boot@example.test"} {
		store := NewMemoryStore()
		seedClockedUsers(t, store,
			domain.User{Login: "a1@example.test", Role: domain.RoleAdmin},
			domain.User{Login: "a2@example.test", Role: domain.RoleAdmin})
		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = store.BootstrapSuperadmin(context.Background(), domain.User{Login: login, AuthSource: "local"}, "")
			}()
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatalf("login %q: %v", login, err)
			}
		}
		supers := 0
		users, _ := store.ListUsers(context.Background())
		for _, user := range users {
			if user.Role == domain.RoleSuperadmin {
				supers++
			}
		}
		if supers != 1 {
			t.Fatalf("login %q: superadmins = %d, want 1", login, supers)
		}
		if login != "" && len(promotionAudit(t, store)) != 0 {
			t.Fatalf("login %q: promotion with a created bootstrap superadmin", login)
		}
	}
}

// interleavingStore runs hook once, right after the n-th GetUser of id, to
// inject a concurrent change between a handler's read and its write.
type interleavingStore struct {
	*MemoryStore
	id    string
	n     int
	calls int
	hook  func()
}

func (s *interleavingStore) GetUser(ctx context.Context, id string) (UserRecord, error) {
	record, err := s.MemoryStore.GetUser(ctx, id)
	if id == s.id {
		s.calls++
		if s.calls == s.n && s.hook != nil {
			s.hook()
		}
	}
	return record, err
}

func newInterleavingServer(t *testing.T, store *interleavingStore) string {
	t.Helper()
	api, err := New(testConfig(), store)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(func() { ts.Close(); api.Close() })
	return ts.URL
}

func setRole(t *testing.T, store *MemoryStore, id string, role domain.Role) {
	t.Helper()
	current, err := store.GetUser(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	current.Role = role
	if _, _, err := store.UpdateUser(context.Background(), current.User, 0); err != nil {
		t.Fatal(err)
	}
}

// TestUserWritesArePinnedToTheAuthorisedRevision: a role change between the
// handler's read and its write is not overwritten (PATCH, DELETE without a
// client revision answer 409 instead).
func TestUserWritesArePinnedToTheAuthorisedRevision(t *testing.T) {
	cases := []struct {
		name     string
		caller   string
		target   string
		reads    int // GetUser calls of the target before the hook (auth counts for self)
		change   domain.Role
		method   string
		body     map[string]any
		wantRole domain.Role
	}{
		{"admin PATCH on a member promoted meanwhile", "admin", "member", 1, domain.RoleAdmin, http.MethodPatch, map[string]any{"displayName": "x"}, domain.RoleAdmin},
		{"self PATCH of an admin demoted meanwhile", "admin2", "admin2", 2, domain.RoleMember, http.MethodPatch, map[string]any{"displayName": "x"}, domain.RoleMember},
		{"admin DELETE of a member promoted meanwhile", "admin", "member", 1, domain.RoleAdmin, http.MethodDelete, nil, domain.RoleAdmin},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			mem := NewMemoryStore()
			logins := map[string]domain.User{
				"admin":  {Login: adminLogin, Role: domain.RoleAdmin},
				"admin2": {Login: admin2Login, Role: domain.RoleAdmin},
				"root":   {Login: rootLogin, Role: domain.RoleSuperadmin},
				"member": {Login: memberLogin, Role: domain.RoleMember},
			}
			passwords := map[string]string{"admin": adminPassword, "admin2": admin2Password, "root": rootPassword, "member": memberPassword}
			ids := map[string]string{}
			for name, user := range logins {
				user.AuthSource = "local"
				record, _, err := mem.CreateUser(context.Background(), user, mustHash(t, passwords[name]))
				if err != nil {
					t.Fatal(err)
				}
				ids[name] = record.ID
			}
			store := &interleavingStore{MemoryStore: mem, id: ids[tc.target], n: tc.reads}
			url := newInterleavingServer(t, store)
			token := loginAs(t, url, logins[tc.caller].Login, passwords[tc.caller]).AccessToken
			store.calls = 0
			store.hook = func() { setRole(t, mem, ids[tc.target], tc.change) }

			// Act
			var body any
			if tc.body != nil {
				body = tc.body
			}
			resp, payload := jsonRequest(t, tc.method, url+"/v1/users/"+ids[tc.target], body, token)

			// Assert
			requireStatus(t, resp, payload, http.StatusConflict)
			record, err := mem.GetUser(context.Background(), ids[tc.target])
			if err != nil || record.Role != tc.wantRole {
				t.Fatalf("target = %q, %v; want role %q kept", record.Role, err, tc.wantRole)
			}
		})
	}
}

// TestScopedAdminTokensNeedTheAdminScope: users.manage needs the admin scope
// on the three token-management branches; superadmin powers need the
// superadmin scope.
func TestScopedAdminTokensNeedTheAdminScope(t *testing.T) {
	f := newSuperadminFixture(t)
	memberTokenPayload := f.do(t, http.MethodPost, "/v1/tokens", map[string]any{"name": "m"}, f.tokens["member"], http.StatusCreated)
	var memberToken createTokenResponse
	if err := json.Unmarshal(memberTokenPayload, &memberToken); err != nil {
		t.Fatal(err)
	}
	for _, scopes := range [][]string{{"read"}, {"write"}} {
		token := f.mint(t, f.tokens["admin"], map[string]any{"scopes": scopes}, http.StatusCreated)
		for _, check := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPost, "/v1/tokens", map[string]any{"name": "x", "userId": f.ids["member"], "role": "member"}},
			{http.MethodGet, "/v1/tokens?userId=" + f.ids["member"], nil},
			{http.MethodGet, "/v1/tokens?all=true", nil},
			{http.MethodDelete, "/v1/tokens/" + memberToken.APIToken.ID, nil},
		} {
			resp, payload := jsonRequest(t, check.method, f.url+check.path, check.body, token)
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("%v %s %s = %d, want 403; %s", scopes, check.method, check.path, resp.StatusCode, payload)
			}
		}
	}
	adminScoped := f.mint(t, f.tokens["admin"], map[string]any{"scopes": []string{"admin"}}, http.StatusCreated)
	f.do(t, http.MethodGet, "/v1/tokens?userId="+f.ids["member"], nil, adminScoped, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/tokens?all=true", nil, adminScoped, http.StatusOK)
	// Minting and revoking also need the write scope of their routes.
	adminWriter := f.mint(t, f.tokens["admin"], map[string]any{"scopes": []string{"admin", "write"}}, http.StatusCreated)
	f.mint(t, adminWriter, map[string]any{"userId": f.ids["member"], "role": "member", "scopes": []string{"read"}}, http.StatusCreated)
	f.do(t, http.MethodDelete, "/v1/tokens/"+memberToken.APIToken.ID, nil, adminWriter, http.StatusNoContent)

	rootWriter := f.mint(t, f.tokens["root"], map[string]any{"scopes": []string{"write"}}, http.StatusCreated)
	f.mint(t, rootWriter, map[string]any{"userId": f.ids["admin2"], "role": "member", "scopes": []string{"read"}}, http.StatusForbidden)
	f.mint(t, f.tokens["admin"], map[string]any{"userId": f.ids["root"], "role": "member"}, http.StatusForbidden)
}

// TestTokenFollowsItsOwner: a token acts with its owner's current role and
// stops working when the owner is deleted; an admin can still revoke it.
func TestTokenFollowsItsOwner(t *testing.T) {
	f := newSuperadminFixture(t)
	payload := f.do(t, http.MethodPost, "/v1/tokens", map[string]any{"name": "own"}, f.tokens["admin2"], http.StatusCreated)
	var created createTokenResponse
	if err := json.Unmarshal(payload, &created); err != nil {
		t.Fatal(err)
	}
	f.do(t, http.MethodGet, "/v1/users", nil, created.Token, http.StatusOK)

	f.do(t, http.MethodPatch, "/v1/users/"+f.ids["admin2"], map[string]any{"role": "member"}, f.tokens["root"], http.StatusOK)
	f.do(t, http.MethodGet, "/v1/users", nil, created.Token, http.StatusForbidden)
	f.do(t, http.MethodGet, "/v1/auth/me", nil, created.Token, http.StatusOK)

	f.do(t, http.MethodDelete, "/v1/users/"+f.ids["admin2"], nil, f.tokens["admin"], http.StatusNoContent)
	f.do(t, http.MethodGet, "/v1/auth/me", nil, created.Token, http.StatusUnauthorized)
	f.do(t, http.MethodDelete, "/v1/tokens/"+created.APIToken.ID, nil, f.tokens["admin"], http.StatusNoContent)
}

// TestLastAdminWithoutSuperadminIsUnreachableOverHTTP: with no superadmin, no
// caller holds admins.manage, so the request is refused with 403 before the
// last-admin guard (409 last_admin) can answer; the guard stays a store-level
// backstop.
func TestLastAdminWithoutSuperadminIsUnreachableOverHTTP(t *testing.T) {
	ts, _, store := newTestServer(t, nil)
	admin, err := store.GetUserByLogin(context.Background(), adminLogin)
	if err != nil {
		t.Fatal(err)
	}
	token := loginAs(t, ts.URL, adminLogin, adminPassword).AccessToken
	resp, payload := jsonRequest(t, http.MethodPatch, ts.URL+"/v1/users/"+admin.ID, map[string]any{"role": "member"}, token)
	requireStatus(t, resp, payload, http.StatusForbidden)
	resp, payload = jsonRequest(t, http.MethodDelete, ts.URL+"/v1/users/"+admin.ID, nil, token)
	requireStatus(t, resp, payload, http.StatusForbidden)
	if _, err := store.DeleteUser(context.Background(), admin.ID, 0); !errors.Is(err, domain.ErrLastAdmin) || errors.Is(err, domain.ErrLastSuperadmin) {
		t.Fatalf("store delete = %v, want ErrLastAdmin", err)
	}
}

// TestMemoryBootstrapIgnoresADisabledSuperadmin mirrors the Postgres test:
// a disabled superadmin does not block the promotion of an enabled admin.
func TestMemoryBootstrapIgnoresADisabledSuperadmin(t *testing.T) {
	// Arrange
	store := NewMemoryStore()
	ctx := context.Background()
	super, _, err := store.CreateUser(ctx, domain.User{Login: "disabled-super@example.test", Role: domain.RoleSuperadmin, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	admin, _, err := store.CreateUser(ctx, domain.User{Login: "enabled-admin@example.test", Role: domain.RoleAdmin, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	edited := store.users[super.ID]
	at := time.Now().UTC()
	edited.DisabledAt = &at
	store.users[super.ID] = edited
	store.mu.Unlock()
	// Act
	result, err := store.BootstrapSuperadmin(ctx, domain.User{}, "")
	// Assert
	if err != nil || result.SuperadminExisted || result.Promoted == nil || result.Promoted.ID != admin.ID {
		t.Fatalf("bootstrap = %+v, %v; want %s promoted", result, err, admin.ID)
	}
}
