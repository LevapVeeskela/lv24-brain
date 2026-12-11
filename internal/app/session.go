package app

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/gitinfo"
	"github.com/levapveeskela/lv24-brain/internal/machineid"
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/winproc"
)

// CheckpointHandoffPrefix starts the summary of a PreCompact checkpoint
// handoff (spec S1 §6.2). Such a handoff does not count for the "handoff
// within 30 minutes" rule of session end.
const CheckpointHandoffPrefix = "[checkpoint] "

const (
	// checkpointTextRunes bounds the assistant text quoted in a checkpoint.
	checkpointTextRunes = 600
	// checkpointMaxDecisions bounds the Decision: lines a checkpoint lists.
	checkpointMaxDecisions = 10
	// compactRefireWindow treats a second compact event this soon after the
	// previous one as the same compaction fired twice.
	compactRefireWindow = time.Minute
	// sessionModelBytes bounds the model name a hook reports.
	sessionModelBytes = 256
)

// IsCheckpointHandoff reports whether a handoff summary is a checkpoint.
func IsCheckpointHandoff(summary string) bool {
	return strings.HasPrefix(strings.TrimSpace(summary), strings.TrimSpace(CheckpointHandoffPrefix))
}

// SessionMachineResolver returns this machine's identity for the configured
// machine_id value of brain.yaml.
type SessionMachineResolver func(configuredName string) (domain.Machine, error)

// SessionGitReader reads the git range of a session. Every method is best
// effort: a directory that is not a repository reports ok=false.
type SessionGitReader interface {
	// Head returns the branch and the full commit id of HEAD.
	Head(ctx context.Context, dir string) (branch, head string, ok bool)
	// CommitsSince counts the commits reachable from HEAD but not from base.
	CommitsSince(ctx context.Context, dir, base string) (int, bool)
	// Context renders the git context stored in a handoff.
	Context(ctx context.Context, dir string) string
}

// SessionHookDeps are the collaborators of the session hook use cases. Every
// field is optional: a nil Events or Pointers skips the event log or the
// pointer, a nil Machine reads machine.json in machineid.DefaultDir and a nil
// Git spawns git (hidden on Windows).
type SessionHookDeps struct {
	Events   *SessionEvents
	Pointers ports.SessionPointerStore
	Machine  SessionMachineResolver
	Git      SessionGitReader
}

// SessionHooks runs the session lifecycle behind the agent hooks: start,
// stop, compact and end. It writes session records only in local and git
// mode at a capture level other than off; otherwise every method is a no-op
// that reports Recorded false.
type SessionHooks struct {
	app  *App
	deps SessionHookDeps
}

// SessionHooks returns the session lifecycle use cases bound to deps.
func (a *App) SessionHooks(deps SessionHookDeps) *SessionHooks {
	if deps.Machine == nil {
		deps.Machine = defaultSessionMachine
	}
	if deps.Git == nil {
		deps.Git = execSessionGit{}
	}
	return &SessionHooks{app: a, deps: deps}
}

func defaultSessionMachine(configuredName string) (domain.Machine, error) {
	dir, err := machineid.DefaultDir()
	if err != nil {
		return domain.Machine{}, err
	}
	return machineid.New(dir).Machine(configuredName)
}

// SessionRef names the harness session a hook event belongs to.
type SessionRef struct {
	// Harness is the hook protocol (claude, codex, opencode). It is the
	// attribution harness as given and, lowercased and slugged, the session
	// harness.
	Harness string
	// NativeID is the harness's own session id.
	NativeID string
	// ProjectID is the resolved project. Stop and compact may leave it empty
	// when the session pointer names the project.
	ProjectID string
	// GitDir is the project checkout git is read from; empty skips git.
	GitDir string
	// Model is the model the harness reported, if any.
	Model string
}

// SessionStartResult is what session start needs to print its extra
// context line (spec S1 §7).
type SessionStartResult struct {
	Recorded bool
	Created  bool
	Session  domain.Session
	// MachineLabel is the machine as the record shows it.
	MachineLabel string
	// PreviousID is the latest other session of this project on this
	// machine, or empty.
	PreviousID string
	Abandoned  int
	Pruned     int
}

// SessionCompactInput is the data a compaction hook passes.
type SessionCompactInput struct {
	Trigger string
	// LastAssistantText is the agent's latest message, if known.
	LastAssistantText string
	// Decisions are the Decision: lines found in the transcript so far.
	Decisions []string
}

// SessionCompactResult reports what a compaction wrote.
type SessionCompactResult struct {
	Recorded bool
	// Refire is true when the event repeated the previous compaction and
	// was ignored.
	Refire     bool
	Checkpoint string
}

// SessionEndInput is the data a session end hook passes.
type SessionEndInput struct {
	Reason domain.SessionEndReason
	// Summary is the handoff summary of the session, or empty.
	Summary string
}

// enabled reports whether the capture level writes session records.
func (h *SessionHooks) enabled() bool {
	return h.capture().Level.RecordsSession()
}

// capture is the capture the event log applies when one is wired (in server
// mode the level resolved under the server policy), else the config block.
func (h *SessionHooks) capture() config.CaptureConfig {
	if h.deps.Events != nil {
		return h.deps.Events.capture
	}
	return h.app.cfg.EffectiveCapture()
}

// sessionTarget is where a hook writes: the store, the harness slug and this
// machine with its record label.
type sessionTarget struct {
	store   ports.SessionStore
	harness string
	machine domain.Machine
	label   string
}

// target validates the ref and resolves the store, harness slug and machine.
// ok is false (with a nil error) when no record should be written: capture
// off, server mode, or a hook without a usable session id.
func (h *SessionHooks) target(ref SessionRef) (sessionTarget, bool, error) {
	if !h.enabled() {
		return sessionTarget{}, false, nil
	}
	store, err := h.app.sessionStore()
	if errors.Is(err, domain.ErrUnsupported) {
		return sessionTarget{}, false, nil
	}
	if err != nil {
		return sessionTarget{}, false, err
	}
	harness, ok := SessionHarnessSlug(ref.Harness)
	if !ok || !validNativeID(ref.NativeID) {
		return sessionTarget{}, false, nil
	}
	machine, err := h.deps.Machine(h.app.cfg.MachineID)
	if err != nil {
		return sessionTarget{}, false, fmt.Errorf("session record: resolve machine: %w", err)
	}
	label := machine.Name
	if h.capture().MachineName == config.CaptureMachineNameID {
		label = machine.ID
	}
	return sessionTarget{store: store, harness: harness, machine: machine, label: label}, true, nil
}

// SessionHarnessSlug lowercases a hook harness name and replaces every
// character outside [a-z0-9-] with a dash, so it passes
// domain.ValidateSessionHarness. ok is false when nothing usable remains.
func SessionHarnessSlug(harness string) (string, bool) {
	slug := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			return r
		case r >= 'A' && r <= 'Z':
			return unicode.ToLower(r)
		default:
			return '-'
		}
	}, strings.TrimSpace(harness))
	slug = strings.Trim(slug, "-")
	if len(slug) > domain.MaxSessionHarnessBytes {
		slug = strings.TrimRight(slug[:domain.MaxSessionHarnessBytes], "-")
	}
	return slug, domain.ValidateSessionHarness(slug) == nil
}

func validNativeID(id string) bool {
	return id != "" && id == strings.TrimSpace(id) && len(id) <= domain.MaxAttributionSessionBytes &&
		utf8.ValidString(id) && strings.IndexFunc(id, unicode.IsControl) < 0
}

// Start opens the session record (idempotent: a repeated start returns the
// stored session), leaves the session pointer for the fast hook path, marks
// stale open sessions of this machine abandoned, prunes event logs past the
// retention and records a start event. The returned error is non-nil also
// for non-fatal problems next to a recorded session; Recorded tells them
// apart.
func (h *SessionHooks) Start(ctx context.Context, ref SessionRef) (SessionStartResult, error) {
	target, ok, err := h.target(ref)
	if !ok || err != nil {
		return SessionStartResult{}, err
	}
	var problems []error
	result := SessionStartResult{MachineLabel: target.label}
	if h.deps.Events != nil {
		pruned, pruneErr := h.deps.Events.Prune(ctx)
		result.Pruned = pruned
		problems = append(problems, pruneErr)
	}
	abandoned, abandonErr := h.abandonStale(ctx, target)
	result.Abandoned = abandoned
	problems = append(problems, abandonErr)
	stored, created, createErr := h.create(ctx, ref, target)
	if stored.ID == "" {
		return result, errors.Join(append(problems, createErr)...)
	}
	problems = append(problems, createErr)
	result.Recorded, result.Created, result.Session = true, created, stored
	if created && h.deps.Events != nil {
		problems = append(problems, h.deps.Events.Record(ctx, stored.ID, domain.SessionEvent{Kind: domain.SessionEventStart}))
	}
	previous, listErr := h.previousSession(ctx, target, stored)
	result.PreviousID = previous
	problems = append(problems, listErr)
	return result, errors.Join(problems...)
}

// create writes the open session create-only and refreshes the pointer.
func (h *SessionHooks) create(ctx context.Context, ref SessionRef, target sessionTarget) (domain.Session, bool, error) {
	if strings.TrimSpace(ref.ProjectID) == "" {
		return domain.Session{}, false, nil
	}
	now := h.app.now()
	session := domain.Session{
		ProjectID:     ref.ProjectID,
		SchemaVersion: domain.SessionSchemaVersion,
		Harness:       target.harness,
		NativeID:      ref.NativeID,
		Machine:       target.label,
		MachineID:     target.machine.ID,
		User:          sessionUser(h.app.JournalUser()),
		Status:        domain.SessionOpen,
		StartedAt:     now,
		Model:         sessionModel(ref.Model),
		Capture:       h.capture().Level,
		UpdatedAt:     now,
	}
	if branch, head, ok := h.deps.Git.Head(ctx, ref.GitDir); ok {
		session.Git.Branch, session.Git.HeadStart = branch, head
	}
	stored, created, err := target.store.CreateSession(ctx, session)
	if stored.ID == "" {
		return stored, false, err
	}
	return stored, created, errors.Join(err, h.writePointer(ctx, ref, target, stored))
}

func (h *SessionHooks) writePointer(ctx context.Context, ref SessionRef, target sessionTarget, stored domain.Session) error {
	if h.deps.Pointers == nil {
		return nil
	}
	return h.deps.Pointers.WriteSessionPointer(ctx, target.harness, ref.NativeID, ports.SessionPointer{
		SessionID: stored.ID, ProjectID: stored.ProjectID,
	})
}

func sessionUser(user string) string {
	user = strings.TrimSpace(user)
	if user == "unknown" || len(user) > 256 || strings.IndexFunc(user, unicode.IsControl) >= 0 || !utf8.ValidString(user) {
		return ""
	}
	return user
}

func sessionModel(model string) string {
	model = strings.TrimSpace(model)
	if len(model) > sessionModelBytes || strings.IndexFunc(model, unicode.IsControl) >= 0 || !utf8.ValidString(model) {
		return ""
	}
	return model
}

// abandonStale marks every open session of this machine whose last activity
// is more than 24 h old abandoned, with its counters refreshed from the log.
func (h *SessionHooks) abandonStale(ctx context.Context, target sessionTarget) (int, error) {
	open, _, err := target.store.ListSessions(ctx, ports.SessionFilter{
		MachineID: target.machine.ID, Status: domain.SessionOpen,
	})
	if err != nil {
		return 0, fmt.Errorf("list open sessions: %w", err)
	}
	now := h.app.now()
	abandoned := 0
	var problems []error
	for _, session := range open {
		if !domain.IsSessionAbandoned(session, now) {
			continue
		}
		counters := h.eventCounters(ctx, session)
		_, mutateErr := target.store.MutateSession(ctx, session.ProjectID, session.ID, session.UpdatedAt,
			func(s *domain.Session) error {
				last := s.StartedAt
				if s.UpdatedAt.After(last) {
					last = s.UpdatedAt
				}
				s.Status, s.EndReason, s.EndedAt = domain.SessionAbandoned, domain.SessionEndUnknown, last
				s.Counters = mergeCounters(s.Counters, counters)
				return nil
			})
		if mutateErr != nil {
			problems = append(problems, fmt.Errorf("abandon session %s: %w", session.ID, mutateErr))
			continue
		}
		abandoned++
	}
	return abandoned, errors.Join(problems...)
}

// previousSession is the newest other session of the project on this
// machine.
func (h *SessionHooks) previousSession(ctx context.Context, target sessionTarget, current domain.Session) (string, error) {
	sessions, _, err := target.store.ListSessions(ctx, ports.SessionFilter{
		ProjectID: current.ProjectID, MachineID: target.machine.ID, Limit: 2,
	})
	if err != nil {
		return "", fmt.Errorf("list previous sessions: %w", err)
	}
	for _, session := range sessions {
		if session.ID != current.ID {
			return session.ID, nil
		}
	}
	return "", nil
}

// eventCounters returns the log counters of a session, or nil when there is
// no event log or it cannot be read.
func (h *SessionHooks) eventCounters(ctx context.Context, session domain.Session) *domain.SessionCounters {
	if h.deps.Events == nil {
		return nil
	}
	counters, err := h.deps.Events.Counters(ctx, session.ID)
	if err != nil {
		return nil
	}
	return &counters
}

// mergeCounters takes the event counters from the log and keeps
// RecordsWritten, which the log does not hold. A nil log keeps stored.
func mergeCounters(stored domain.SessionCounters, fromLog *domain.SessionCounters) domain.SessionCounters {
	if fromLog == nil {
		return stored
	}
	merged := *fromLog
	merged.RecordsWritten = stored.RecordsWritten
	return merged
}

// locate finds the session of ref: through the pointer first, then by key
// in the ref's project. lazy creates it (without a start event) when it is
// missing and the project is known, for hooks installed mid-session.
func (h *SessionHooks) locate(ctx context.Context, ref SessionRef, target sessionTarget, lazy bool) (domain.Session, error) {
	if h.deps.Pointers != nil {
		pointer, err := h.deps.Pointers.ReadSessionPointer(ctx, target.harness, ref.NativeID)
		if err == nil {
			session, getErr := target.store.GetSession(ctx, pointer.ProjectID, pointer.SessionID)
			if getErr == nil && session.NativeID == ref.NativeID && session.MachineID == target.machine.ID {
				return session, nil
			}
		}
	}
	if strings.TrimSpace(ref.ProjectID) == "" {
		return domain.Session{}, domain.ErrNotFound
	}
	key := domain.SessionKey(target.harness, ref.NativeID, target.machine.ID)
	session, err := target.store.FindSession(ctx, ref.ProjectID, target.harness, key)
	if err == nil {
		return session, h.writePointer(ctx, ref, target, session)
	}
	if !errors.Is(err, domain.ErrNotFound) || !lazy {
		return domain.Session{}, err
	}
	stored, _, createErr := h.create(ctx, ref, target)
	if stored.ID == "" {
		if createErr == nil {
			createErr = domain.ErrNotFound
		}
		return domain.Session{}, createErr
	}
	return stored, nil
}

// Stop records a stop event and refreshes the counters of the record. A
// session that was never started is opened lazily.
func (h *SessionHooks) Stop(ctx context.Context, ref SessionRef) (domain.Session, bool, error) {
	target, ok, err := h.target(ref)
	if !ok || err != nil {
		return domain.Session{}, false, err
	}
	session, err := h.locate(ctx, ref, target, true)
	if err != nil {
		return domain.Session{}, false, notFoundIsQuiet(err)
	}
	var problems []error
	if h.deps.Events != nil {
		problems = append(problems, h.deps.Events.Record(ctx, session.ID, domain.SessionEvent{Kind: domain.SessionEventStop}))
	}
	updated, err := h.refresh(ctx, target, session, nil)
	problems = append(problems, err)
	if updated.ID == "" {
		updated = session
	}
	return updated, true, errors.Join(problems...)
}

// refresh rewrites the counters (and applies extra) as one read-modify-write
// under the store's file lock. The latest stored revision is mutated (no
// expected revision), so concurrent hooks never lose each other's update.
// A committed write whose index update failed is still returned.
func (h *SessionHooks) refresh(ctx context.Context, target sessionTarget, session domain.Session, extra func(*domain.Session)) (domain.Session, error) {
	counters := h.eventCounters(ctx, session)
	stored, err := target.store.MutateSession(ctx, session.ProjectID, session.ID, time.Time{},
		func(s *domain.Session) error {
			s.Counters = mergeCounters(s.Counters, counters)
			if extra != nil {
				extra(s)
			}
			return nil
		})
	if err != nil {
		err = fmt.Errorf("update session %s: %w", session.ID, err)
	}
	return stored, err
}

func notFoundIsQuiet(err error) error {
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	return err
}

// Compact records a compaction and writes one [checkpoint] handoff from
// data the engine already holds: state, git context, counters, the latest
// assistant text and the Decision: lines found so far. No LLM is involved.
// A compact event within a minute of the previous one is the same
// compaction fired twice and is ignored.
func (h *SessionHooks) Compact(ctx context.Context, ref SessionRef, input SessionCompactInput) (SessionCompactResult, error) {
	target, ok, err := h.target(ref)
	if !ok || err != nil {
		return SessionCompactResult{}, err
	}
	session, err := h.locate(ctx, ref, target, true)
	if err != nil {
		return SessionCompactResult{}, notFoundIsQuiet(err)
	}
	if h.compactRefired(ctx, session.ID) {
		return SessionCompactResult{Recorded: true, Refire: true}, nil
	}
	var problems []error
	if h.deps.Events != nil {
		problems = append(problems, h.deps.Events.Record(ctx, session.ID, domain.SessionEvent{
			Kind: domain.SessionEventCompact, Trigger: input.Trigger,
		}))
	}
	updated, err := h.refresh(ctx, target, session, nil)
	problems = append(problems, err)
	if updated.ID == "" {
		updated = session
	}
	result := SessionCompactResult{Recorded: true}
	id, err := h.writeCheckpoint(ctx, ref, updated, input)
	result.Checkpoint = id
	problems = append(problems, err)
	return result, errors.Join(problems...)
}

func (h *SessionHooks) compactRefired(ctx context.Context, sessionID string) bool {
	if h.deps.Events == nil {
		return false
	}
	events, err := h.deps.Events.log.ReadSessionEvents(ctx, sessionID, 0)
	if err != nil {
		return false
	}
	now := h.app.now()
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Kind == domain.SessionEventCompact {
			return now.Sub(events[i].At) < compactRefireWindow
		}
	}
	return false
}

func (h *SessionHooks) writeCheckpoint(ctx context.Context, ref SessionRef, session domain.Session, input SessionCompactInput) (string, error) {
	_, state, err := h.app.GetState(ctx, session.ProjectID)
	if err != nil {
		return "", fmt.Errorf("checkpoint: read state: %w", err)
	}
	summary := checkpointSummary(session, state, input)
	result, err := h.app.Handoff(ctx, HandoffInput{
		ProjectID:  session.ProjectID,
		Summary:    summary,
		GitContext: h.deps.Git.Context(ctx, ref.GitDir),
		NextAction: state.NextAction,
		Provenance: h.app.AutoCaptureProvenance(ref.NativeID, ref.Harness),
	})
	var duplicate *domain.DuplicateError
	if errors.As(err, &duplicate) {
		return duplicate.ID, nil
	}
	if result.Handoff.ID != "" {
		return result.Handoff.ID, err
	}
	if err != nil {
		return "", fmt.Errorf("checkpoint: %w", err)
	}
	return "", nil
}

// checkpointSummary renders the checkpoint handoff text.
func checkpointSummary(session domain.Session, state domain.State, input SessionCompactInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%scompaction %d", CheckpointHandoffPrefix, max(session.Counters.Compactions, 1))
	if trigger := strings.TrimSpace(input.Trigger); trigger != "" {
		fmt.Fprintf(&b, " (%s)", singleLineText(trigger, 32))
	}
	text := strings.Join(strings.Fields(input.LastAssistantText), " ")
	if text == "" {
		text = singleLineText(state.Goal, 200)
		if text != "" {
			text = "goal: " + text
		}
	}
	if text != "" {
		b.WriteString(": ")
		b.WriteString(truncateCheckpointRunes(text, checkpointTextRunes))
	}
	c := session.Counters
	fmt.Fprintf(&b, "\ncounters: %d prompts, %d tool calls (%d failed), %d subagents, %d compactions",
		c.Prompts, c.ToolCalls, c.ToolErrors, c.Subagents, c.Compactions)
	if len(input.Decisions) > 0 {
		b.WriteString("\nDecision lines so far:")
		for i, decision := range input.Decisions {
			if i == checkpointMaxDecisions {
				break
			}
			b.WriteString("\n- ")
			b.WriteString(singleLineText(decision, 200))
		}
	}
	return DropConflictMarkerLines(b.String())
}

func singleLineText(text string, limit int) string {
	return truncateCheckpointRunes(strings.Join(strings.Fields(text), " "), limit)
}

func truncateCheckpointRunes(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return strings.TrimSpace(string(runes[:limit])) + "…"
	}
	return text
}

// conflictMarkers start the lines git writes into a conflicted file. A
// session summary line that starts with one turns the record into a problem
// file, so such lines are never written.
var conflictMarkers = []string{"<<<<<<<", "=======", ">>>>>>>", "|||||||"}

// DropConflictMarkerLines removes every line that starts with a git conflict
// marker.
func DropConflictMarkerLines(text string) string {
	lines := strings.Split(text, "\n")
	kept := lines[:0]
	for _, line := range lines {
		if !startsWithConflictMarker(line) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func startsWithConflictMarker(line string) bool {
	line = strings.TrimSuffix(line, "\r")
	for _, marker := range conflictMarkers {
		if strings.HasPrefix(line, marker) {
			return true
		}
	}
	return false
}

// End records an end event and closes the record: end reason, final
// counters (records written with this session's attribution included), the
// summary and the git range. A session that was never started is left
// alone. A closed or abandoned session keeps its status and only gets the
// fresh counters and summary.
func (h *SessionHooks) End(ctx context.Context, ref SessionRef, input SessionEndInput) (domain.Session, bool, error) {
	target, ok, err := h.target(ref)
	if !ok || err != nil {
		return domain.Session{}, false, err
	}
	session, err := h.locate(ctx, ref, target, false)
	if err != nil {
		return domain.Session{}, false, notFoundIsQuiet(err)
	}
	var problems []error
	if h.deps.Events != nil {
		problems = append(problems, h.deps.Events.Record(ctx, session.ID, domain.SessionEvent{Kind: domain.SessionEventEnd}))
	}
	written, countErr := h.recordsWritten(ctx, session.ProjectID, ref)
	problems = append(problems, countErr)
	branch, head, gitOK := h.deps.Git.Head(ctx, ref.GitDir)
	commits := 0
	if gitOK && session.Git.HeadStart != "" && head != session.Git.HeadStart {
		commits, _ = h.deps.Git.CommitsSince(ctx, ref.GitDir, session.Git.HeadStart)
	}
	reason := input.Reason
	if !reason.Valid() {
		reason = domain.SessionEndUnknown
	}
	now := h.app.now()
	summary := boundSessionSummary(DropConflictMarkerLines(strings.TrimSpace(input.Summary)))
	updated, err := h.refresh(ctx, target, session, func(s *domain.Session) {
		if s.Status == domain.SessionOpen {
			s.Status, s.EndedAt, s.EndReason = domain.SessionClosed, now, reason
		}
		if written >= 0 {
			s.Counters.RecordsWritten = written
		}
		if gitOK {
			if s.Git.Branch == "" {
				s.Git.Branch = branch
			}
			s.Git.HeadEnd, s.Git.Commits = head, commits
		}
		if summary != "" {
			s.Summary = summary
		}
	})
	problems = append(problems, err)
	if updated.ID == "" {
		return session, true, errors.Join(problems...)
	}
	return updated, true, errors.Join(problems...)
}

// boundSessionSummary keeps a summary within the record limit on a rune
// boundary.
func boundSessionSummary(summary string) string {
	return domain.TruncateSessionBytes(strings.ToValidUTF8(strings.ReplaceAll(summary, "\x00", ""), "�"),
		domain.MaxSessionSummaryBytes)
}

// recordsWritten counts the notes, decisions, attempts and handoffs that
// carry this session's attribution. It returns -1 with the error when a
// list fails, so the stored counter is kept.
func (h *SessionHooks) recordsWritten(ctx context.Context, projectID string, ref SessionRef) (int, error) {
	if h.app.deps.Store == nil {
		return -1, nil
	}
	match := func(p domain.Provenance) bool {
		return p.Session == ref.NativeID && p.Harness == ref.Harness
	}
	count := 0
	notes, err := h.app.listNotes(ctx, projectID)
	if err != nil {
		return -1, fmt.Errorf("count session records: %w", err)
	}
	for _, record := range notes {
		if match(record.Provenance) {
			count++
		}
	}
	decisions, err := h.app.listDecisions(ctx, projectID)
	if err != nil {
		return -1, fmt.Errorf("count session records: %w", err)
	}
	for _, record := range decisions {
		if match(record.Provenance) {
			count++
		}
	}
	attempts, err := h.app.listAttempts(ctx, projectID)
	if err != nil {
		return -1, fmt.Errorf("count session records: %w", err)
	}
	for _, record := range attempts {
		if match(record.Provenance) {
			count++
		}
	}
	handoffs, err := h.app.listHandoffs(ctx, projectID)
	if err != nil {
		return -1, fmt.Errorf("count session records: %w", err)
	}
	for _, record := range handoffs {
		if match(record.Provenance) {
			count++
		}
	}
	return count, nil
}

// execSessionGit reads git through the git binary with a hidden console
// window, bounded by gitinfo.Timeout per call.
type execSessionGit struct{}

func (execSessionGit) run(ctx context.Context, dir string, args ...string) (string, bool) {
	if strings.TrimSpace(dir) == "" {
		return "", false
	}
	runCtx, cancel := context.WithTimeout(ctx, gitinfo.Timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "git", append([]string{"-C", dir}, args...)...)
	winproc.Hide(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

func (g execSessionGit) Head(ctx context.Context, dir string) (string, string, bool) {
	head, ok := g.run(ctx, dir, "rev-parse", "HEAD")
	if !ok || head == "" {
		return "", "", false
	}
	branch, _ := g.run(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
	return branch, strings.ToLower(head), true
}

func (g execSessionGit) CommitsSince(ctx context.Context, dir, base string) (int, bool) {
	out, ok := g.run(ctx, dir, "rev-list", "--count", base+"..HEAD")
	if !ok {
		return 0, false
	}
	count, err := strconv.Atoi(out)
	return count, err == nil
}

func (execSessionGit) Context(ctx context.Context, dir string) string {
	return gitinfo.Read(ctx, dir).Context()
}
