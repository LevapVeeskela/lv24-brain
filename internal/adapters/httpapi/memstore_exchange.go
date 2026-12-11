package httpapi

import (
	"context"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// createdAtOr keeps a create's given created date (an LvEF import, S4 §10),
// as the PostgreSQL store does, and stamps now otherwise. The create routes
// never pass one.
func createdAtOr(given, now time.Time) time.Time {
	if given.IsZero() {
		return now
	}
	return given.UTC().Truncate(time.Microsecond)
}

// CreateStateIfAbsent writes project state only when the project has none;
// the check and the write hold one lock.
func (m *MemoryStore) CreateStateIfAbsent(ctx context.Context, state domain.State) (StateRecord, domain.SyncRevision, error) {
	if err := state.Validate(); err != nil {
		return StateRecord{}, domain.SyncRevision{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.projects[state.ProjectID]; !ok {
		return StateRecord{}, domain.SyncRevision{}, domain.ErrNotFound
	}
	if _, exists := m.states[state.ProjectID]; exists {
		return StateRecord{}, domain.SyncRevision{}, domain.ErrConflict
	}
	revision := m.nextRevisionLocked(ctx, "project_state", state.ProjectID, "put", nil)
	state.Active = nonNilStrings(state.Active)
	state.Blocked = nonNilStrings(state.Blocked)
	state.OpenQuestions = nonNilStrings(state.OpenQuestions)
	state.UpdatedAt = revision.At
	record := StateRecord{State: state, Revision: revisionValue(revision)}
	m.states[state.ProjectID] = record
	return record, revision, nil
}
