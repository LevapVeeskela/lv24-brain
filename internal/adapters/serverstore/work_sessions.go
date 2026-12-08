package serverstore

import (
	"context"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Work-session passthroughs (S4 §6.2, migration 0015). The PostgreSQL store
// owns the transactions and the reader filter; this adapter only maps errors.

// PutWorkSession applies one idempotent upsert.
func (s *Store) PutWorkSession(ctx context.Context, put ports.WorkSessionPut) (ports.WorkSession, bool, error) {
	session, created, err := s.pg.PutWorkSession(ctx, put)
	return session, created, mapError(err)
}

// GetWorkSession loads one session through the reader's filter.
func (s *Store) GetWorkSession(ctx context.Context, id string) (ports.WorkSession, error) {
	session, err := s.pg.GetWorkSession(ctx, id)
	return session, mapError(err)
}

// WorkSessionOwner returns the owner and machine of a session, unfiltered.
func (s *Store) WorkSessionOwner(ctx context.Context, id string) (string, string, error) {
	userID, machineID, err := s.pg.WorkSessionOwner(ctx, id)
	return userID, machineID, mapError(err)
}

// ListWorkSessions returns sessions newest start first through the filter.
func (s *Store) ListWorkSessions(ctx context.Context, filter ports.WorkSessionFilter) ([]ports.WorkSession, error) {
	sessions, err := s.pg.ListWorkSessions(ctx, filter)
	return sessions, mapError(err)
}

// AppendWorkSessionEvents stores new events within the per-session limits.
func (s *Store) AppendWorkSessionEvents(ctx context.Context, sessionID string, events []ports.WorkSessionEvent) (ports.WorkSessionAppend, error) {
	result, err := s.pg.AppendWorkSessionEvents(ctx, sessionID, events)
	return result, mapError(err)
}

// ListWorkSessionEvents returns events with seq > afterSeq in seq order.
func (s *Store) ListWorkSessionEvents(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]ports.WorkSessionEvent, error) {
	events, err := s.pg.ListWorkSessionEvents(ctx, sessionID, afterSeq, limit)
	return events, mapError(err)
}

// WorkSessionUsers returns the owners of sessions whose id or native id is ref
// within projectID (or project-less sessions).
func (s *Store) WorkSessionUsers(ctx context.Context, ref, projectID string) ([]string, error) {
	users, err := s.pg.WorkSessionUsers(ctx, ref, projectID)
	return users, mapError(err)
}

// ListSessionRecords returns knowledge records attributed to refs for ownerID
// (and projectID when non-empty).
func (s *Store) ListSessionRecords(ctx context.Context, refs []string, ownerID, projectID string, limit int) ([]ports.SessionRecordRef, error) {
	records, err := s.pg.ListSessionRecords(ctx, refs, ownerID, projectID, limit)
	return records, mapError(err)
}
