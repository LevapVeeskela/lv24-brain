package httpapi

import (
	"context"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// AccountGuard decides, inside the store's write, whether the caller may act
// on an account of this role; exists is false when the account is gone. The
// stores run it with the account locked, so the account-management check and
// the write it allows are one step: a role change or a delete of the target
// cannot land between them.
type AccountGuard = func(role domain.Role, exists bool) bool

// RevokeUserSessionsGuarded revokes every session family of userID after
// allow accepted the user's role, under the store lock.
func (m *MemoryStore) RevokeUserSessionsGuarded(_ context.Context, userID string, now time.Time, allow AccountGuard) (int, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return 0, domain.NewValidationError("user.id", "is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	user, ok := m.users[userID]
	if !ok {
		return 0, domain.ErrNotFound
	}
	if !allow(user.Role, true) {
		return 0, domain.ErrForbidden
	}
	return m.revokeUserSessionsLocked(userID, "", now), nil
}

// RevokeAPITokenGuarded revokes a token after allow accepted its owner's role
// (exists false when the owner is gone), under the store lock.
func (m *MemoryStore) RevokeAPITokenGuarded(_ context.Context, id string, now time.Time, allow AccountGuard) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	record, ok := m.apiTokens[id]
	if !ok {
		return "", domain.ErrNotFound
	}
	owner, exists := m.users[record.UserID]
	if !allow(owner.Role, exists) {
		return "", domain.ErrForbidden
	}
	if record.RevokedAt == nil {
		at := now.UTC()
		record.RevokedAt = &at
		m.apiTokens[id] = record
	}
	return record.UserID, nil
}

// SetUserDisabled disables or enables a user after allow accepted its role,
// under the store lock (Store.SetUserDisabled).
func (m *MemoryStore) SetUserDisabled(ctx context.Context, id string, disabled bool, expected int64, allow AccountGuard) (UserDisableResult, error) {
	if strings.TrimSpace(id) == "" {
		return UserDisableResult{}, domain.NewValidationError("user.id", "is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	current, ok := m.users[id]
	if !ok {
		return UserDisableResult{}, domain.ErrNotFound
	}
	if !allow(current.Role, true) {
		return UserDisableResult{}, domain.ErrForbidden
	}
	if expected > 0 && current.Revision != expected {
		return UserDisableResult{}, &ConflictError{Entity: "user", ID: id, Expected: expected, Current: current.Revision}
	}
	if current.Disabled() == disabled {
		return UserDisableResult{User: current}, nil
	}
	if disabled {
		if err := m.checkRoleRemovalLocked(current, ""); err != nil {
			return UserDisableResult{}, err
		}
	}
	revision := m.nextRevisionLocked(ctx, "user", id, "update", map[string]any{"disabled": disabled})
	action := AuditUserEnabled
	current.DisabledAt = nil
	if disabled {
		at := revision.At
		action, current.DisabledAt = AuditUserDisabled, &at
	}
	current.Revision = revisionValue(revision)
	current.UpdatedAt = revision.At
	m.users[id] = current
	revoked := m.revokeUserSessionsLocked(id, "", revision.At)
	m.auditNextID++
	m.audit = append(m.audit, AuditEvent{
		ID: m.auditNextID, Revision: current.Revision, Actor: actorFromContext(ctx), Action: action,
		EntityKind: auditEntityUser, EntityID: id, Detail: map[string]any{"sessions": revoked}, CreatedAt: revision.At,
	})
	return UserDisableResult{User: current, Revision: revision, Changed: true, SessionsRevoked: revoked}, nil
}
