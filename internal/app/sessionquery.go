package app

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Read use cases of the session records (WP6 of the S1 spec). Every one goes
// through sessionStore, so server mode answers domain.ErrUnsupported. None of
// them writes a session; the only mutation is the removal of expired event
// logs by PruneSessionEvents.

// SessionListOptions narrows ListSessions.
//
// ProjectID is a project id, alias or checkout path; "" and "auto" list every
// project. Machine is a machine id (a ULID) or the machine label stored in
// the record. Limit <= 0 lists every match; Cursor is the offset returned as
// NextCursor by the previous page.
type SessionListOptions struct {
	ProjectID string
	Harness   string
	Machine   string
	Status    domain.SessionStatus
	Since     time.Time
	Limit     int
	Cursor    string
}

// SessionListResult is one page of sessions, newest start first. Total counts
// every match before paging; Problems are the session files the store skipped.
type SessionListResult struct {
	Sessions   []domain.Session
	Problems   []ports.RecordProblem
	Total      int
	NextCursor string
}

// SessionEventsOptions selects the event log of one session. ProjectID is an
// optional selector; Limit <= 0 returns every stored event (at most
// domain.MaxSessionEvents), otherwise the most recent Limit events.
type SessionEventsOptions struct {
	ProjectID string
	ID        string
	Limit     int
}

// SessionEventsResult is a session with its stored events in append order.
// The events hold only what the capture level of the session allowed.
type SessionEventsResult struct {
	Session domain.Session
	Events  []domain.SessionEvent
}

// ListSessions lists session records with the filters of the CLI, MCP and
// local API surfaces.
func (a *App) ListSessions(ctx context.Context, opts SessionListOptions) (SessionListResult, error) {
	store, err := a.sessionStore()
	if err != nil {
		return SessionListResult{}, err
	}
	offset, err := parseSessionCursor(opts.Cursor)
	if err != nil {
		return SessionListResult{}, err
	}
	filter, machineLabel, err := a.sessionFilter(ctx, opts)
	if err != nil {
		return SessionListResult{}, err
	}
	sessions, problems, err := store.ListSessions(ctx, filter)
	if err != nil {
		return SessionListResult{}, fmt.Errorf("list sessions: %w", err)
	}
	if machineLabel != "" {
		sessions = sessionsOnMachine(sessions, machineLabel)
	}
	return pageSessions(sessions, problems, offset, opts.Limit), nil
}

// sessionFilter validates the options and builds the store filter. A machine
// label is not a store predicate; it is returned to be applied after listing.
func (a *App) sessionFilter(ctx context.Context, opts SessionListOptions) (ports.SessionFilter, string, error) {
	filter := ports.SessionFilter{Since: opts.Since}
	if selector := strings.TrimSpace(opts.ProjectID); selector != "" && selector != "auto" {
		project, err := a.explicitIdeaProject(ctx, selector)
		if err != nil {
			return ports.SessionFilter{}, "", err
		}
		filter.ProjectID = project.ID
	}
	if harness := strings.ToLower(strings.TrimSpace(opts.Harness)); harness != "" {
		if err := domain.ValidateSessionHarness(harness); err != nil {
			return ports.SessionFilter{}, "", err
		}
		filter.Harness = harness
	}
	if opts.Status != "" {
		if !opts.Status.Valid() {
			return ports.SessionFilter{}, "", domain.NewValidationError("session.status",
				fmt.Sprintf("%q is not open, closed or abandoned", opts.Status))
		}
		filter.Status = opts.Status
	}
	machine := strings.TrimSpace(opts.Machine)
	if machine == "" {
		return filter, "", nil
	}
	if domain.IsULID(strings.ToLower(machine)) {
		filter.MachineID = strings.ToLower(machine)
		return filter, "", nil
	}
	return filter, machine, nil
}

// sessionsOnMachine keeps the sessions whose stored machine label equals
// label, ignoring case: host names are case-insensitive.
func sessionsOnMachine(sessions []domain.Session, label string) []domain.Session {
	kept := sessions[:0:0]
	for _, session := range sessions {
		if strings.EqualFold(session.Machine, label) {
			kept = append(kept, session)
		}
	}
	return kept
}

// pageSessions slices the ordered matches into one page.
func pageSessions(sessions []domain.Session, problems []ports.RecordProblem, offset, limit int) SessionListResult {
	result := SessionListResult{Problems: problems, Total: len(sessions)}
	if offset >= len(sessions) {
		result.Sessions = []domain.Session{}
		return result
	}
	end := len(sessions)
	if limit > 0 && offset+limit < end {
		end = offset + limit
		result.NextCursor = strconv.Itoa(end)
	}
	result.Sessions = sessions[offset:end]
	return result
}

// parseSessionCursor reads the offset cursor of ListSessions; empty is zero.
func parseSessionCursor(cursor string) (int, error) {
	cursor = strings.TrimSpace(cursor)
	if cursor == "" {
		return 0, nil
	}
	offset, err := strconv.Atoi(cursor)
	if err != nil || offset < 0 {
		return 0, domain.NewValidationError("session.cursor", "is not a cursor returned by a session list")
	}
	return offset, nil
}

// GetSession reads one session record. The id is checked with
// domain.IsSessionID before any path is built; projectID is an optional
// selector (empty looks in every project).
func (a *App) GetSession(ctx context.Context, projectID, id string) (domain.Session, error) {
	store, err := a.sessionStore()
	if err != nil {
		return domain.Session{}, err
	}
	id = strings.TrimSpace(id)
	if !domain.IsSessionID(id) {
		return domain.Session{}, domain.NewValidationError("session.id", fmt.Sprintf("%q is not a session id", id))
	}
	owner := ""
	if selector := strings.TrimSpace(projectID); selector != "" && selector != "auto" {
		project, err := a.explicitIdeaProject(ctx, selector)
		if err != nil {
			return domain.Session{}, err
		}
		owner = project.ID
	}
	return store.GetSession(ctx, owner, id)
}

// CurrentSession returns the latest open session of the project started on
// the machine machineID. An open session past domain.SessionAbandonAfter is
// not current. No session (or no machine id yet) is found=false, not an error.
func (a *App) CurrentSession(ctx context.Context, projectID, machineID string) (domain.Session, bool, error) {
	store, err := a.sessionStore()
	if err != nil {
		return domain.Session{}, false, err
	}
	selector := strings.TrimSpace(projectID)
	if selector == "" || selector == "auto" {
		return domain.Session{}, false, domain.NewValidationError("session.project", "is required to find the current session")
	}
	project, err := a.explicitIdeaProject(ctx, selector)
	if err != nil {
		return domain.Session{}, false, err
	}
	machineID = strings.ToLower(strings.TrimSpace(machineID))
	if machineID == "" {
		return domain.Session{}, false, nil
	}
	sessions, _, err := store.ListSessions(ctx, ports.SessionFilter{
		ProjectID: project.ID, MachineID: machineID, Status: domain.SessionOpen,
	})
	if err != nil {
		return domain.Session{}, false, fmt.Errorf("list sessions: %w", err)
	}
	now := a.deps.Now()
	for _, session := range sessions {
		if !domain.IsSessionAbandoned(session, now) {
			return session, true, nil
		}
	}
	return domain.Session{}, false, nil
}

// ReadSessionEvents returns a session record and the events its machine-local
// log holds. log is the event log of this data directory; the session must
// exist, so an unknown or malformed id never reaches the log.
func (a *App) ReadSessionEvents(ctx context.Context, log ports.SessionEventLog, opts SessionEventsOptions) (SessionEventsResult, error) {
	session, err := a.GetSession(ctx, opts.ProjectID, opts.ID)
	if err != nil {
		return SessionEventsResult{}, err
	}
	if log == nil {
		return SessionEventsResult{}, fmt.Errorf("session event log: %w", domain.ErrUnsupported)
	}
	limit := opts.Limit
	if limit <= 0 || limit > domain.MaxSessionEvents {
		limit = domain.MaxSessionEvents
	}
	events, err := log.ReadSessionEvents(ctx, session.ID, limit)
	if err != nil {
		return SessionEventsResult{}, fmt.Errorf("read events of session %s: %w", session.ID, err)
	}
	if events == nil {
		events = []domain.SessionEvent{}
	}
	return SessionEventsResult{Session: session, Events: events}, nil
}

// PruneSessionEvents removes the event logs not modified within
// capture.retention_days and reports how many sessions lost their log. The
// session records themselves are never removed.
func (a *App) PruneSessionEvents(ctx context.Context, log ports.SessionEventLog) (int, error) {
	if _, err := a.sessionStore(); err != nil {
		return 0, err
	}
	if log == nil {
		return 0, fmt.Errorf("session event log: %w", domain.ErrUnsupported)
	}
	return NewSessionEvents(log, a.deps.Now, a.cfg.EffectiveCapture(), nil).Prune(ctx)
}
