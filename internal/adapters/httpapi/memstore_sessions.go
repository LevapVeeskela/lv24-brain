package httpapi

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Work sessions of the in-memory store (S4 §6.2). It mirrors the PostgreSQL
// store: the same upsert plan (ports.PlanWorkSessionPut) under one lock, the
// same per-session event limits and the same reader filter.

type memWorkSessions struct {
	sessions map[string]ports.WorkSession
	// events holds session id -> seq -> event; bytes the stored data size.
	events map[string]map[int64]ports.WorkSessionEvent
	bytes  map[string]int
}

// workLocked returns the session tables, creating them on first use. The
// caller holds m.mu.
func (m *MemoryStore) workLocked() *memWorkSessions {
	if m.work == nil {
		m.work = &memWorkSessions{
			sessions: map[string]ports.WorkSession{},
			events:   map[string]map[int64]ports.WorkSessionEvent{},
			bytes:    map[string]int{},
		}
	}
	return m.work
}

// PutWorkSession applies one upsert under the store lock.
func (m *MemoryStore) PutWorkSession(ctx context.Context, put ports.WorkSessionPut) (ports.WorkSession, bool, error) {
	if err := ctx.Err(); err != nil {
		return ports.WorkSession{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	work := m.workLocked()
	var stored *ports.WorkSession
	if current, ok := work.sessions[put.Session.ID]; ok {
		stored = &current
	}
	next, write, err := ports.PlanWorkSessionPut(stored, put)
	if err != nil || !write {
		return next, false, err
	}
	work.sessions[next.ID] = next
	return next, stored == nil, nil
}

// GetWorkSession loads one session through the reader's filter.
func (m *MemoryStore) GetWorkSession(ctx context.Context, id string) (ports.WorkSession, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.work == nil {
		return ports.WorkSession{}, domain.ErrNotFound
	}
	session, ok := m.work.sessions[id]
	if !ok || !visibleTo(ctx, session.Visibility, session.UserID) {
		return ports.WorkSession{}, domain.ErrNotFound
	}
	return session, nil
}

// WorkSessionOwner returns the owner and machine of a session, unfiltered.
func (m *MemoryStore) WorkSessionOwner(_ context.Context, id string) (string, string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.work == nil {
		return "", "", domain.ErrNotFound
	}
	session, ok := m.work.sessions[id]
	if !ok {
		return "", "", domain.ErrNotFound
	}
	return session.UserID, session.MachineID, nil
}

// ListWorkSessions returns sessions newest start first, then id.
func (m *MemoryStore) ListWorkSessions(ctx context.Context, filter ports.WorkSessionFilter) ([]ports.WorkSession, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []ports.WorkSession{}
	if m.work == nil {
		return out, nil
	}
	for _, session := range m.work.sessions {
		if workSessionMatches(session, filter) && visibleTo(ctx, session.Visibility, session.UserID) {
			out = append(out, session)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.After(out[j].StartedAt)
		}
		return out[i].ID < out[j].ID
	})
	return page(out, filter.Limit, filter.Offset), nil
}

func workSessionMatches(session ports.WorkSession, filter ports.WorkSessionFilter) bool {
	switch {
	case filter.UserID != "" && session.UserID != filter.UserID,
		filter.MachineID != "" && session.MachineID != filter.MachineID,
		filter.ProjectID != "" && session.ProjectID != filter.ProjectID,
		len(filter.AllowedProjects) > 0 && !slices.Contains(filter.AllowedProjects, session.ProjectID),
		slices.Contains(filter.HiddenProjects, session.ProjectID) && session.UserID != filter.Viewer,
		filter.Harness != "" && session.Harness != filter.Harness,
		filter.Key != "" && !strings.HasSuffix(session.ID, "-"+filter.Harness+"-"+filter.Key),
		filter.Status != "" && session.Status != filter.Status,
		!filter.Since.IsZero() && session.StartedAt.Before(filter.Since),
		!filter.Until.IsZero() && session.StartedAt.After(filter.Until),
		filter.Outcome != "" && session.Outcome != string(filter.Outcome),
		filter.NativeID != "" && session.NativeID != filter.NativeID,
		!filter.UpdatedSince.IsZero() && session.UpdatedAt.Before(filter.UpdatedSince):
		return false
	}
	return true
}

// AppendWorkSessionEvents stores new events within the per-session limits.
func (m *MemoryStore) AppendWorkSessionEvents(ctx context.Context, sessionID string, events []ports.WorkSessionEvent) (ports.WorkSessionAppend, error) {
	if err := ctx.Err(); err != nil {
		return ports.WorkSessionAppend{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	work := m.workLocked()
	if _, ok := work.sessions[sessionID]; !ok {
		return ports.WorkSessionAppend{}, domain.ErrNotFound
	}
	stored := work.events[sessionID]
	if stored == nil {
		stored = map[int64]ports.WorkSessionEvent{}
		work.events[sessionID] = stored
	}
	var result ports.WorkSessionAppend
	for _, event := range events {
		if _, ok := stored[event.Seq]; ok {
			result.Duplicates++
			continue
		}
		size := workEventSize(event)
		if len(stored) >= ports.MaxWorkSessionEvents || work.bytes[sessionID]+size > ports.MaxWorkSessionEventBytes {
			result.Dropped++
			continue
		}
		stored[event.Seq] = event
		work.bytes[sessionID] += size
		result.Inserted++
	}
	return result, nil
}

// workEventSize is the size an event counts toward the per-session byte limit:
// its JSON encoding, as the PostgreSQL store measures its data column.
func workEventSize(event ports.WorkSessionEvent) int {
	raw, err := json.Marshal(event.SessionEvent)
	if err != nil {
		return 0
	}
	return len(raw)
}

// ListWorkSessionEvents returns events with seq > afterSeq in seq order.
func (m *MemoryStore) ListWorkSessionEvents(_ context.Context, sessionID string, afterSeq int64, limit int) ([]ports.WorkSessionEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []ports.WorkSessionEvent{}
	if m.work == nil {
		return out, nil
	}
	for seq, event := range m.work.events[sessionID] {
		if seq > afterSeq {
			out = append(out, event)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// WorkSessionUsers returns the owners of sessions whose id or native id is ref
// within projectID (or project-less sessions).
func (m *MemoryStore) WorkSessionUsers(_ context.Context, ref, projectID string) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	users := []string{}
	if m.work == nil {
		return users, nil
	}
	for _, session := range m.work.sessions {
		if (session.ID == ref || session.NativeID == ref) &&
			(projectID == "" || session.ProjectID == "" || session.ProjectID == projectID) &&
			!slices.Contains(users, session.UserID) {
			users = append(users, session.UserID)
		}
	}
	sort.Strings(users)
	return users, nil
}

// ListSessionRecords returns the knowledge records attributed to refs for
// ownerID (and projectID when non-empty).
func (m *MemoryStore) ListSessionRecords(ctx context.Context, refs []string, ownerID, projectID string, limit int) ([]ports.SessionRecordRef, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []ports.SessionRecordRef{}
	add := func(kind, id, recProjectID, title string, provenance domain.Provenance, visibility domain.Visibility, owner string) {
		if owner != ownerID || (projectID != "" && recProjectID != projectID) {
			return
		}
		if slices.Contains(refs, provenance.Session) && visibleTo(ctx, visibility, owner) {
			out = append(out, ports.SessionRecordRef{
				Kind: kind, ID: id, ProjectID: recProjectID, Title: title,
				Visibility: visibility.Effective(), CreatedBy: owner,
			})
		}
	}
	for _, record := range m.notes {
		add("note", record.ID, record.ProjectID, record.Title, record.Provenance, record.Visibility, record.CreatedBy)
	}
	for _, record := range m.decisions {
		add("decision", record.ID, record.ProjectID, record.Title, record.Provenance, record.Visibility, record.CreatedBy)
	}
	for _, record := range m.attempts {
		add("attempt", record.ID, record.ProjectID, record.Title, record.Provenance, record.Visibility, record.CreatedBy)
	}
	for _, record := range m.handoffs {
		add("handoff", record.ID, record.ProjectID, ports.SessionRecordTitle(record.Summary), record.Provenance, record.Visibility, record.CreatedBy)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].ID < out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
