package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The guarded admin writes on another user's account (S4 WP9a item 3): the
// account check runs inside the write's transaction with the user row
// locked, so a promotion that commits first is seen and refused.

// adminCanManage is the account guard of a plain admin: members only.
func adminCanManage(role domain.Role, exists bool) bool {
	return !exists || role == domain.RoleMember || role == domain.RoleViewer
}

func revokedFamilyRows(t *testing.T, ctx context.Context, store *Store, family string) int {
	t.Helper()
	var n int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM refresh_tokens WHERE family_id = $1 AND revoked_at IS NOT NULL`, family).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// promoteUncommitted promotes userID to admin in an open transaction and
// returns its commit.
func promoteUncommitted(t *testing.T, ctx context.Context, store *Store, userID string) func() {
	t.Helper()
	tx, err := store.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET role = 'admin' WHERE id = $1`, userID); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	return func() {
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// awaitBlocked runs write and checks it waits for the open transaction
// until commit is called; it returns the write's error.
func awaitBlocked(t *testing.T, commit func(), write func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- write() }()
	select {
	case err := <-done:
		t.Fatalf("the guarded write did not wait for the role change: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	commit()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the guarded write did not finish after the commit")
		return nil
	}
}

func TestGuardedSessionRevokeSeesAConcurrentPromotion(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := testContext(t)
	now := time.Now().UTC()
	user, _, err := store.CreateUser(ctx, domain.User{Login: "guard-sessions", Role: domain.RoleMember, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	seedFamily(t, ctx, store, user.ID, "guard-sessions", now)
	commit := promoteUncommitted(t, ctx, store, user.ID)
	// Act
	err = awaitBlocked(t, commit, func() error {
		_, err := store.RevokeUserSessionsGuarded(ctx, user.ID, now, adminCanManage)
		return err
	})
	// Assert
	if !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("revoke after the promotion = %v, want ErrForbidden", err)
	}
	if n := revokedFamilyRows(t, ctx, store, "fam_guard-sessions"); n != 0 {
		t.Fatalf("revoked rows = %d, want 0", n)
	}
	// A member's sessions are revoked; an unknown user is not found.
	member, _, err := store.CreateUser(ctx, domain.User{Login: "guard-sessions-member", Role: domain.RoleMember, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	seedFamily(t, ctx, store, member.ID, "guard-member", now)
	if count, err := store.RevokeUserSessionsGuarded(ctx, member.ID, now, adminCanManage); err != nil || count != 1 {
		t.Fatalf("member revoke = %d, %v", count, err)
	}
	if n := revokedFamilyRows(t, ctx, store, "fam_guard-member"); n != 1 {
		t.Fatalf("member revoked rows = %d", n)
	}
	if _, err := store.RevokeUserSessionsGuarded(ctx, "user_missing", now, adminCanManage); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing user = %v", err)
	}
}

func TestGuardedTokenRevokeSeesAConcurrentPromotion(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := testContext(t)
	now := time.Now().UTC()
	user, _, err := store.CreateUser(ctx, domain.User{Login: "guard-token", Role: domain.RoleMember, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateAPIToken(ctx, APITokenRecord{UserID: user.ID, Name: "t", Role: domain.RoleMember, Prefix: "brain_guard", TokenHash: "hash-guard-token"})
	if err != nil {
		t.Fatal(err)
	}
	commit := promoteUncommitted(t, ctx, store, user.ID)
	// Act
	err = awaitBlocked(t, commit, func() error {
		_, err := store.RevokeAPITokenGuarded(ctx, token.ID, now, adminCanManage)
		return err
	})
	// Assert
	if !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("revoke after the promotion = %v, want ErrForbidden", err)
	}
	current, err := store.GetAPIToken(ctx, token.ID)
	if err != nil || current.RevokedAt != nil {
		t.Fatalf("token = %+v, %v", current, err)
	}
	// A superadmin guard revokes it and gets the owner back.
	owner, err := store.RevokeAPITokenGuarded(ctx, token.ID, now, func(domain.Role, bool) bool { return true })
	if err != nil || owner != user.ID {
		t.Fatalf("revoke = %q, %v", owner, err)
	}
	if current, _ := store.GetAPIToken(ctx, token.ID); current.RevokedAt == nil {
		t.Fatal("token not revoked")
	}
	if _, err := store.RevokeAPITokenGuarded(ctx, "tok_missing", now, adminCanManage); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing token = %v", err)
	}
}

func TestGuardedRevokesRaceRoleChanges(t *testing.T) {
	// Arrange: rounds of a promotion racing a guarded revoke; whichever wins,
	// the revoke succeeds only while the user is a member.
	store := newTestStore(t)
	ctx := testContext(t)
	now := time.Now().UTC()
	for round := range 10 {
		user, _, err := store.CreateUser(ctx, domain.User{Login: "guard-race-" + string(rune('a'+round)), Role: domain.RoleMember, AuthSource: "local"}, "")
		if err != nil {
			t.Fatal(err)
		}
		var seen domain.Role
		// Act
		errs := runConcurrently(
			func() error {
				_, err := store.RevokeUserSessionsGuarded(ctx, user.ID, now, func(role domain.Role, exists bool) bool {
					seen = role
					return adminCanManage(role, exists)
				})
				return err
			},
			func() error {
				_, _, err := store.UpdateUserRole(ctx, user.ID, domain.RoleAdmin, 0)
				return err
			},
		)
		// Assert
		if errs[1] != nil {
			t.Fatalf("round %d: promote: %v", round, errs[1])
		}
		switch {
		case errs[0] == nil && seen != domain.RoleMember,
			errors.Is(errs[0], domain.ErrForbidden) && seen != domain.RoleAdmin,
			errs[0] != nil && !errors.Is(errs[0], domain.ErrForbidden):
			t.Fatalf("round %d: revoke = %v with role %q", round, errs[0], seen)
		}
	}
}

// rotateFamily rotates a refresh family n times from first (consume, then
// insert the next token), the way the auth service refreshes.
func rotateFamily(ctx context.Context, store *Store, first auth.RefreshRecord, worker string, n int) error {
	current := first
	for i := range n {
		if _, err := store.ConsumeRefresh(ctx, current.TokenHash, current.IssuedAt); err != nil {
			return err
		}
		next := current
		next.TokenHash = fmt.Sprintf("%s_%s_%d", first.TokenHash, worker, i)
		if err := store.CreateRefresh(ctx, next); err != nil {
			return err
		}
		current = next
	}
	return nil
}

// insertFamilyTokens runs the insert half of a rotation n times.
func insertFamilyTokens(ctx context.Context, store *Store, first auth.RefreshRecord, worker string, n int) error {
	for i := range n {
		next := first
		next.TokenHash = fmt.Sprintf("%s_%s_%d", first.TokenHash, worker, i)
		if err := store.CreateRefresh(ctx, next); err != nil {
			return err
		}
	}
	return nil
}

func TestGuardedSessionRevokeAndRotationsDoNotDeadlock(t *testing.T) {
	// Arrange: rounds of a guarded revoke racing rotations of the same
	// family. A rotation takes the family advisory lock and then inserts a
	// row whose foreign key locks the user row FOR KEY SHARE; the revoke
	// locks the user row and then the family. With FOR UPDATE on the user
	// row this is a lock cycle (40P01).
	store := newTestStore(t)
	ctx := testContext(t)
	now := time.Now().UTC()
	for round := range 40 {
		name := fmt.Sprintf("guard-rotate-%02d", round)
		user, _, err := store.CreateUser(ctx, domain.User{Login: name, Role: domain.RoleMember, AuthSource: "local"}, "")
		if err != nil {
			t.Fatal(err)
		}
		first := seedFamily(t, ctx, store, user.ID, name, now)
		// Act
		errs := runConcurrently(
			func() error {
				_, err := store.RevokeUserSessionsGuarded(ctx, user.ID, now, adminCanManage)
				return err
			},
			func() error { return rotateFamily(ctx, store, first, "r", 15) },
			func() error { return insertFamilyTokens(ctx, store, first, "a", 15) },
			func() error { return insertFamilyTokens(ctx, store, first, "b", 15) },
		)
		// Assert: the revoke commits, a rotation either lands before it or is
		// refused, and no live token of the family is left.
		if errs[0] != nil {
			t.Fatalf("round %d: revoke: %v", round, errs[0])
		}
		for i, err := range errs[1:] {
			if err != nil && !errors.Is(err, auth.ErrInvalidRefresh) {
				t.Fatalf("round %d: rotation %d: %v", round, i, err)
			}
		}
		var live int
		if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM refresh_tokens WHERE family_id = $1 AND revoked_at IS NULL`, first.FamilyID).Scan(&live); err != nil {
			t.Fatal(err)
		}
		if live != 0 {
			t.Fatalf("round %d: %d live tokens after the revoke", round, live)
		}
		late := first
		late.TokenHash = first.TokenHash + "_late"
		if err := store.CreateRefresh(ctx, late); !errors.Is(err, auth.ErrInvalidRefresh) {
			t.Fatalf("round %d: rotation after the revoke = %v", round, err)
		}
	}
}
