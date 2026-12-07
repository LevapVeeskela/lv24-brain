package httpapi

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Machine registry of the in-memory store (S4 §6.1). It mirrors the
// PostgreSQL store: the same ownership rule, the same revision counter and
// the same revoke-with-tokens transaction (here: under one lock).

// EnrollMachine registers or refreshes a machine and stores its bound token.
func (m *MemoryStore) EnrollMachine(_ context.Context, machine domain.EnrolledMachine, token APITokenRecord, now time.Time) (domain.EnrolledMachine, APITokenRecord, bool, error) {
	if err := machine.ValidateEnrolment(); err != nil {
		return domain.EnrolledMachine{}, APITokenRecord{}, false, err
	}
	if err := validateNewToken(token); err != nil {
		return domain.EnrolledMachine{}, APITokenRecord{}, false, err
	}
	if token.UserID != machine.UserID {
		return domain.EnrolledMachine{}, APITokenRecord{}, false, domain.NewValidationError("token.userId", "must be the machine owner")
	}
	if token.ID == "" {
		id, err := auth.RandomID("token")
		if err != nil {
			return domain.EnrolledMachine{}, APITokenRecord{}, false, err
		}
		token.ID = id
	}
	at := now.UTC().Truncate(time.Microsecond)
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[machine.UserID]; !ok {
		return domain.EnrolledMachine{}, APITokenRecord{}, false, domain.ErrNotFound
	}
	current, exists := m.machines[machine.ID]
	reactivated := false
	switch {
	case exists && current.UserID != machine.UserID:
		return domain.EnrolledMachine{}, APITokenRecord{}, false, domain.ErrMachineOwned
	case exists && current.Status == domain.MachineRevoked && current.RevokedBy != "" && current.RevokedBy != machine.UserID:
		return domain.EnrolledMachine{}, APITokenRecord{}, false, domain.ErrMachineRevoked
	case exists:
		reactivated = current.Status == domain.MachineRevoked
		current.RevokedBy = ""
		// One live credential per machine: earlier tokens are revoked.
		for tokenID, previous := range m.apiTokens {
			if previous.MachineID == current.ID && previous.RevokedAt == nil {
				revokedAt := at
				previous.RevokedAt = &revokedAt
				m.apiTokens[tokenID] = previous
			}
		}
		current.OS, current.Arch = machine.OS, machine.Arch
		if machine.EngineVersion != "" {
			current.EngineVersion = machine.EngineVersion
		}
		current.Status = domain.MachineActive
		current.LastSeen = at
		current.Revision++
	default:
		current = domain.EnrolledMachine{
			ID: machine.ID, UserID: machine.UserID, Name: machine.Name,
			OS: machine.OS, Arch: machine.Arch, EngineVersion: machine.EngineVersion,
			Status: domain.MachineActive, FirstSeen: at, LastSeen: at, Revision: 1,
		}
	}
	m.machines[current.ID] = current
	token.MachineID = current.ID
	if token.CreatedAt.IsZero() {
		token.CreatedAt = at
	}
	m.apiTokens[token.ID] = token
	return current, token, reactivated, nil
}

// GetMachine loads one machine.
func (m *MemoryStore) GetMachine(_ context.Context, id string) (domain.EnrolledMachine, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	machine, ok := m.machines[id]
	if !ok {
		return domain.EnrolledMachine{}, domain.ErrNotFound
	}
	return machine, nil
}

// ListMachines returns machines newest-seen first.
func (m *MemoryStore) ListMachines(_ context.Context, filter MachineFilter) ([]domain.EnrolledMachine, error) {
	m.mu.RLock()
	out := make([]domain.EnrolledMachine, 0, len(m.machines))
	for _, machine := range m.machines {
		if filter.UserID != "" && machine.UserID != filter.UserID {
			continue
		}
		out = append(out, machine)
	}
	m.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastSeen.Equal(out[j].LastSeen) {
			return out[i].ID < out[j].ID
		}
		return out[i].LastSeen.After(out[j].LastSeen)
	})
	return page(out, filter.Limit, filter.Offset), nil
}

// RenameMachine changes the display name.
func (m *MemoryStore) RenameMachine(_ context.Context, id, name string, expected int64) (domain.EnrolledMachine, error) {
	name = strings.TrimSpace(name)
	if err := domain.ValidateMachineName(name); err != nil {
		return domain.EnrolledMachine{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	machine, ok := m.machines[id]
	if !ok {
		return domain.EnrolledMachine{}, domain.ErrNotFound
	}
	if expected > 0 && machine.Revision != expected {
		return domain.EnrolledMachine{}, &ConflictError{Entity: "machine", ID: id, Expected: expected, Current: machine.Revision}
	}
	machine.Name = name
	machine.Revision++
	m.machines[id] = machine
	return machine, nil
}

// RevokeMachine marks the machine revoked by revokedBy and revokes its
// tokens.
func (m *MemoryStore) RevokeMachine(_ context.Context, id string, expected, ownerRevision int64, revokedBy string, now time.Time) (domain.EnrolledMachine, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	machine, ok := m.machines[id]
	if !ok {
		return domain.EnrolledMachine{}, 0, domain.ErrNotFound
	}
	if expected > 0 && machine.Revision != expected {
		return domain.EnrolledMachine{}, 0, &ConflictError{Entity: "machine", ID: id, Expected: expected, Current: machine.Revision}
	}
	if ownerRevision > 0 {
		owner, ok := m.users[machine.UserID]
		if !ok {
			return domain.EnrolledMachine{}, 0, domain.ErrNotFound
		}
		if owner.Revision != ownerRevision {
			return domain.EnrolledMachine{}, 0, &ConflictError{Entity: "user", ID: owner.ID, Expected: ownerRevision, Current: owner.Revision}
		}
	}
	if machine.Status != domain.MachineRevoked {
		machine.Status = domain.MachineRevoked
		machine.RevokedBy = revokedBy
		machine.Revision++
		m.machines[id] = machine
	}
	at := now.UTC()
	revoked := 0
	for tokenID, token := range m.apiTokens {
		if token.MachineID != id || token.RevokedAt != nil {
			continue
		}
		token.RevokedAt = &at
		m.apiTokens[tokenID] = token
		revoked++
	}
	return machine, revoked, nil
}

// TouchMachine records last_seen and the engine version of an active
// machine at most once per domain.MachineSeenInterval.
func (m *MemoryStore) TouchMachine(_ context.Context, id, engineVersion string, now time.Time) error {
	at := now.UTC().Truncate(time.Microsecond)
	m.mu.Lock()
	defer m.mu.Unlock()
	machine, ok := m.machines[id]
	if !ok || machine.Status != domain.MachineActive || at.Sub(machine.LastSeen) < domain.MachineSeenInterval {
		return nil
	}
	machine.LastSeen = at
	if engineVersion != "" {
		machine.EngineVersion = engineVersion
	}
	m.machines[id] = machine
	return nil
}

// validateNewToken applies the CreateAPIToken field checks.
func validateNewToken(token APITokenRecord) error {
	if strings.TrimSpace(token.UserID) == "" {
		return domain.NewValidationError("token.userId", "is required")
	}
	if strings.TrimSpace(token.Name) == "" {
		return domain.NewValidationError("token.name", "is required")
	}
	if !token.Role.Valid() {
		return domain.NewValidationError("token.role", "unknown role")
	}
	if token.TokenHash == "" {
		return domain.NewValidationError("token.hash", "is required")
	}
	return nil
}
