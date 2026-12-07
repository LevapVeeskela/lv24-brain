package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Candidate selection of the background reflection worker (spec S2 §6,
// WP6b). This use case only reads: the session records of this machine and
// their machine-local event logs. It never reaches a language model; the
// worker (internal/reflectworker) does that.

// ReflectionWorkerGrace is how long after its end a session waits before the
// worker may pick it. In mode both it lets the agent path (the stop-hook ask)
// reflect first.
const ReflectionWorkerGrace = 10 * time.Minute

// ReflectionWorkerMaxAge is the oldest end a candidate may have. A session
// that ended earlier is never picked, with or without IncludeFailed, so
// switching the worker on does not send the whole history to a provider.
const ReflectionWorkerMaxAge = 14 * 24 * time.Hour

// reflectionWorkerLogReadLimit reads a whole event log: the worker's
// reflection_failed marker may lie past domain.MaxSessionEvents on a long
// session (the log stores markers past the hook-event limits), and a read is
// bounded by size anyway.
const reflectionWorkerLogReadLimit = 1 << 30

// ReflectionCandidatesOptions selects the sessions the worker may reflect on.
type ReflectionCandidatesOptions struct {
	// Events is this machine's session event log. It is required: the
	// worker reflects only on sessions whose log is here.
	Events ports.SessionEventLog
	// Machine resolves this machine; nil reads machine.json. A machine
	// without an id (no session was ever recorded here) has no candidates.
	Machine SessionMachineResolver
	// Now is the time the grace period and the maximum age are measured
	// against; zero is the app clock.
	Now time.Time
	// Grace is the wait after a session's end; zero or less is
	// ReflectionWorkerGrace.
	Grace time.Duration
	// Limit caps the candidates; zero or less returns all. The scan stops
	// reading logs as soon as Limit candidates are found.
	Limit int
	// IncludeFailed ignores the reflection_failed marker, so a person can
	// re-run sessions after fixing the provider configuration.
	IncludeFailed bool
	// Skip reports the sessions the caller already settled or put off (the
	// worker's machine-local state). It is asked after the record checks and
	// before the event log is read; nil skips nothing.
	Skip func(sessionID string) bool
}

// ReflectionCandidate is one session the worker may reflect on.
type ReflectionCandidate struct {
	SessionID string              `json:"session_id"`
	ProjectID string              `json:"project_id"`
	Harness   string              `json:"harness"`
	EndedAt   time.Time           `json:"ended_at"`
	ToolCalls int                 `json:"tool_calls"`
	Capture   domain.CaptureLevel `json:"capture"`
}

// ReflectionCandidateScan is the result of one candidate scan. Every session
// in it passed the record checks and the Skip set; the lists say what its
// event log showed.
type ReflectionCandidateScan struct {
	// Candidates are the sessions to reflect on, oldest end first.
	Candidates []ReflectionCandidate
	// NothingToReflect are sessions whose log is missing, empty or holds no
	// hook event: the worker settles them so they are never read again.
	NothingToReflect []ReflectionCandidate
	// Marked are sessions that carry the reflection_failed marker (never
	// with IncludeFailed): the worker settles them too.
	Marked []ReflectionCandidate
	// Unreadable are sessions whose log could not be read; one such log
	// never fails the scan.
	Unreadable []ReflectionCandidate
	// LogsRead counts the event logs the scan read.
	LogsRead int
}

// ReflectionCandidates scans, oldest end first, the sessions of registered
// projects that this machine recorded and that the worker may reflect on.
// The cheap checks of the session record come first: not open, no outcome,
// capture level excerpt or full, ended at least the grace period and at most
// ReflectionWorkerMaxAge ago, at least reflection.min_tool_calls tool calls.
// Then the Skip set, and only then the event log: it must hold a hook event
// and, unless IncludeFailed, no reflection_failed marker. The scan stops as
// soon as Limit candidates are found. Local and git mode only.
func (a *App) ReflectionCandidates(ctx context.Context, opts ReflectionCandidatesOptions) (ReflectionCandidateScan, error) {
	scan := ReflectionCandidateScan{Candidates: []ReflectionCandidate{}}
	if opts.Events == nil {
		return scan, domain.NewValidationError("reflection.events", "the session event log is required")
	}
	store, err := a.sessionStore()
	if err != nil {
		return scan, err
	}
	machineID, err := a.reflectionWorkerMachine(opts.Machine)
	if err != nil || machineID == "" {
		return scan, err
	}
	sessions, err := a.registeredSessionsOf(ctx, store, machineID)
	if err != nil {
		return scan, err
	}
	gates := a.reflectionWorkerGates(opts)
	eligible := make([]domain.Session, 0, len(sessions))
	for _, session := range sessions {
		if gates.pass(session) {
			eligible = append(eligible, session)
		}
	}
	slices.SortFunc(eligible, func(x, y domain.Session) int {
		if byEnd := reflectionWorkerEnd(x).Compare(reflectionWorkerEnd(y)); byEnd != 0 {
			return byEnd
		}
		return strings.Compare(x.ID, y.ID)
	})
	scanReflectionLogs(ctx, opts, eligible, &scan)
	return scan, nil
}

// reflectionWorkerMachine resolves this machine's id; "" means none yet.
func (a *App) reflectionWorkerMachine(resolve SessionMachineResolver) (string, error) {
	if resolve == nil {
		resolve = defaultSessionMachine
	}
	machine, err := resolve(a.cfg.MachineID)
	if err != nil {
		return "", fmt.Errorf("reflection candidates: resolve machine: %w", err)
	}
	return strings.TrimSpace(machine.ID), nil
}

// registeredSessionsOf lists the sessions this machine recorded in registered
// projects; sessions of orphan project directories are left out.
func (a *App) registeredSessionsOf(ctx context.Context, store ports.SessionStore, machineID string) ([]domain.Session, error) {
	projects, err := a.ListProjects(ctx)
	if err != nil {
		return nil, fmt.Errorf("reflection candidates: list projects: %w", err)
	}
	registered := make(map[string]bool, len(projects))
	for _, project := range projects {
		registered[project.ID] = true
	}
	sessions, _, err := store.ListSessions(ctx, ports.SessionFilter{MachineID: machineID})
	if err != nil {
		return nil, fmt.Errorf("reflection candidates: list sessions: %w", err)
	}
	out := make([]domain.Session, 0, len(sessions))
	for _, session := range sessions {
		if registered[session.ProjectID] {
			out = append(out, session)
		}
	}
	return out, nil
}

// reflectionGates are the record checks of a candidate.
type reflectionGates struct {
	// latest and earliest bound the end time: the grace period and the
	// maximum age.
	latest, earliest time.Time
	minToolCalls     int
	skip             func(string) bool
}

func (a *App) reflectionWorkerGates(opts ReflectionCandidatesOptions) reflectionGates {
	now := opts.Now
	if now.IsZero() {
		now = a.now()
	}
	grace := opts.Grace
	if grace <= 0 {
		grace = ReflectionWorkerGrace
	}
	return reflectionGates{latest: now.Add(-grace), earliest: now.Add(-ReflectionWorkerMaxAge),
		minToolCalls: a.cfg.Reflection.EffectiveMinToolCalls(), skip: opts.Skip}
}

// pass applies the record checks, cheapest first, then the Skip set.
func (g reflectionGates) pass(session domain.Session) bool {
	if session.Status == domain.SessionOpen || session.Outcome != "" {
		return false
	}
	if session.Capture != domain.CaptureExcerpt && session.Capture != domain.CaptureFull {
		return false
	}
	end := reflectionWorkerEnd(session)
	if end.IsZero() || end.After(g.latest) || end.Before(g.earliest) {
		return false
	}
	if session.Counters.ToolCalls < g.minToolCalls {
		return false
	}
	return g.skip == nil || !g.skip(session.ID)
}

// scanReflectionLogs reads, in order, the event logs of the sessions that
// passed the record checks until Limit candidates are found, and sorts each
// session into the scan by what its log shows.
func scanReflectionLogs(ctx context.Context, opts ReflectionCandidatesOptions, sessions []domain.Session,
	scan *ReflectionCandidateScan) {
	for _, session := range sessions {
		if opts.Limit > 0 && len(scan.Candidates) == opts.Limit {
			return
		}
		candidate := ReflectionCandidate{
			SessionID: session.ID, ProjectID: session.ProjectID, Harness: session.Harness,
			EndedAt: reflectionWorkerEnd(session), ToolCalls: session.Counters.ToolCalls, Capture: session.Capture,
		}
		scan.LogsRead++
		events, err := opts.Events.ReadSessionEvents(ctx, session.ID, reflectionWorkerLogReadLimit)
		switch {
		case err != nil:
			scan.Unreadable = append(scan.Unreadable, candidate)
		case !hasHookEvent(events):
			scan.NothingToReflect = append(scan.NothingToReflect, candidate)
		case !opts.IncludeFailed && domain.HasSessionMarker(events, domain.SessionEventReflectionFailed, ""):
			scan.Marked = append(scan.Marked, candidate)
		default:
			scan.Candidates = append(scan.Candidates, candidate)
		}
	}
}

// reflectionWorkerEnd is when a session ended: its end time, or for an
// abandoned session without one (the domain allows it) its last update.
func reflectionWorkerEnd(session domain.Session) time.Time {
	if session.EndedAt.IsZero() && session.Status == domain.SessionAbandoned {
		return session.UpdatedAt
	}
	return session.EndedAt
}

func hasHookEvent(events []domain.SessionEvent) bool {
	for _, event := range events {
		if event.Kind.IsHookEvent() {
			return true
		}
	}
	return false
}
