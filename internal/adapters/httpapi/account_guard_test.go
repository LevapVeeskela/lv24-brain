package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// promotingStore promotes the target account to admin just before the
// guarded write runs: a role change that lands between the handler's reads
// and the write. The account check must see it.
type promotingStore struct {
	*MemoryStore
	promote bool
}

func (s *promotingStore) raise(ctx context.Context, userID string) {
	if s.promote {
		setStoredRole(ctx, s.MemoryStore, userID, domain.RoleAdmin)
	}
}

// setRole changes a user's role in the store directly.
func setStoredRole(ctx context.Context, store *MemoryStore, userID string, role domain.Role) {
	current, err := store.GetUser(ctx, userID)
	if err != nil {
		panic(err)
	}
	user := current.User
	user.Role = role
	if _, _, err := store.UpdateUser(ctx, user, 0); err != nil {
		panic(err)
	}
}

func (s *promotingStore) RevokeUserSessionsGuarded(ctx context.Context, userID string, now time.Time, allow AccountGuard) (int, error) {
	s.raise(ctx, userID)
	return s.MemoryStore.RevokeUserSessionsGuarded(ctx, userID, now, allow)
}

func (s *promotingStore) RevokeAPITokenGuarded(ctx context.Context, id string, now time.Time, allow AccountGuard) (string, error) {
	if token, err := s.MemoryStore.GetAPIToken(ctx, id); err == nil {
		s.raise(ctx, token.UserID)
	}
	return s.MemoryStore.RevokeAPITokenGuarded(ctx, id, now, allow)
}

// newGuardFixture serves an admin (a plain admin manages members only) and a
// member with an API token over store; it returns the token's id.
func newGuardFixture(t *testing.T, store *promotingStore) (url, admin, memberID, tokenID string) {
	t.Helper()
	ctx := context.Background()
	for _, account := range []struct {
		login string
		role  domain.Role
	}{{adminLogin, domain.RoleAdmin}, {"guard-member", domain.RoleMember}} {
		hash, err := auth.HashPassword(adminPassword, fastArgon)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.CreateUser(ctx, domain.User{Login: account.login, Role: account.role, AuthSource: "local"}, hash); err != nil {
			t.Fatal(err)
		}
	}
	api, err := New(testConfig(), store)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(func() {
		ts.Close()
		api.Close()
	})
	member := loginAs(t, ts.URL, "guard-member", adminPassword)
	_, payload := mintToken(t, aclFixture{url: ts.URL}, member.AccessToken, map[string]any{}, http.StatusCreated)
	var created createTokenResponse
	if err := json.Unmarshal(payload, &created); err != nil {
		t.Fatal(err)
	}
	return ts.URL, loginAs(t, ts.URL, adminLogin, adminPassword).AccessToken, member.User.ID, created.APIToken.ID
}

func TestAdminRevokesSeeAPromotionThatLandsFirst(t *testing.T) {
	// Arrange
	store := &promotingStore{MemoryStore: NewMemoryStore()}
	url, admin, memberID, tokenID := newGuardFixture(t, store)
	f := aclFixture{url: url}
	store.promote = true
	// Act + Assert: the target became an admin before the write; a plain
	// admin is refused for both writes.
	requireErrorCode(t, f.do(t, http.MethodPost, "/v1/users/"+memberID+"/sessions/revoke", nil, admin, http.StatusForbidden), "forbidden")
	requireErrorCode(t, f.do(t, http.MethodDelete, "/v1/tokens/"+tokenID, nil, admin, http.StatusForbidden), "forbidden")
	if token, err := store.GetAPIToken(context.Background(), tokenID); err != nil || token.RevokedAt != nil {
		t.Fatalf("token = %+v, %v", token, err)
	}
}

func TestAdminRevokesOfAMemberAndConcurrentRoleChanges(t *testing.T) {
	// Arrange
	store := &promotingStore{MemoryStore: NewMemoryStore()}
	url, admin, memberID, tokenID := newGuardFixture(t, store)
	f := aclFixture{url: url}
	// Act: revokes race role flips (run with -race).
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			role := domain.RoleMember
			if i%2 == 0 {
				role = domain.RoleAdmin
			}
			setStoredRole(context.Background(), store.MemoryStore, memberID, role)
		}()
		go func() {
			defer wg.Done()
			resp, body := jsonRequest(t, http.MethodPost, url+"/v1/users/"+memberID+"/sessions/revoke", nil, admin)
			if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusForbidden {
				t.Errorf("revoke = %d %s", resp.StatusCode, body)
			}
		}()
	}
	wg.Wait()
	setStoredRole(context.Background(), store.MemoryStore, memberID, domain.RoleMember)
	// Assert: as a member, both writes go through.
	f.do(t, http.MethodPost, "/v1/users/"+memberID+"/sessions/revoke", nil, admin, http.StatusNoContent)
	f.do(t, http.MethodDelete, "/v1/tokens/"+tokenID, nil, admin, http.StatusNoContent)
	if token, err := store.GetAPIToken(context.Background(), tokenID); err != nil || token.RevokedAt == nil {
		t.Fatalf("token = %+v, %v", token, err)
	}
	f.do(t, http.MethodPost, "/v1/users/user_missing/sessions/revoke", nil, admin, http.StatusNotFound)
}
