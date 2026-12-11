package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Reflection pack and reflection-due check (spec S2 §5, WP3b). The pack is
// what brain_reflect(prepare) returns: stored, already-redacted data about one
// session, the fixed rubric and the JSON schema of one takeaway draft. Nothing
// here writes; submit, dedup and feedback live in their own use cases.

// ReflectionRubricVersion versions ReflectionRubric ("rubric: 1" in §5).
const ReflectionRubricVersion = 1

// ReflectionRubric is the fixed rubric of spec S2 §5, version
// ReflectionRubricVersion. Changing the text requires a new version.
const ReflectionRubric = `- At most five takeaways; zero is a valid answer for a routine session.
- Each must be specific enough to change what an agent does next time, and must cite evidence from the pack.
- At least one negative takeaway when the pack shows a failed attempt or a reverted commit.
- No restating of the handoff, no praise, nothing about people.`

// TakeawayDraftSchema is the JSON schema of one takeaway draft in a submit.
// Its closed sets and bounds mirror the domain (a test keeps them equal);
// project, status, origin and attribution are set by the engine, not by the
// producer.
const TakeawayDraftSchema = `{
  "title": "takeaway draft",
  "type": "object",
  "additionalProperties": false,
  "required": ["polarity", "category", "trigger", "recommendation", "evidence"],
  "properties": {
    "polarity": {"enum": ["positive", "negative"]},
    "category": {"enum": ["approach", "tooling", "codebase", "process", "environment", "verification"]},
    "scope": {"enum": ["project", "harness", "global"], "default": "project"},
    "trigger": {"type": "string", "minLength": 8, "maxLength": 300, "description": "when this happens (one line)"},
    "recommendation": {"type": "string", "minLength": 8, "maxLength": 300, "description": "do this (positive) or do this instead (negative), one line"},
    "confidence": {"type": "number", "minimum": 0, "maximum": 1},
    "evidence": {
      "type": "array",
      "minItems": 1,
      "maxItems": 32,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["kind", "id"],
        "properties": {
          "kind": {"enum": ["attempt", "decision", "note", "handoff", "session", "commit"]},
          "id": {"type": "string", "minLength": 1}
        }
      }
    },
    "body": {"type": "string", "maxLength": 2000, "description": "what happened, two to six sentences"}
  }
}`

// Caps of the reflection pack. Each list keeps the earliest entries in time
// order and reports the total, so a long session still yields a bounded pack.
const (
	reflectionPackMaxRecords   = 50
	reflectionPackMaxFailed    = 20
	reflectionPackMaxCommits   = 20
	reflectionPackMaxDecisions = 20
	reflectionDecisionRunes    = 200
	reflectionDecisionPrefix   = "decision:"
	reflectionCheckpointList   = "decision lines so far:"
	// Text caps of the pack, applied after the redaction.
	reflectionNameRunes   = 100
	reflectionTargetRunes = 300
	reflectionOutputRunes = 500
	// reflectionOpenWindow bounds the window of an open session that has
	// neither an update time nor an event.
	reflectionOpenWindow = 24 * time.Hour
)

// ReflectionCodeOff refuses a reflection pack while reflection.mode is off.
// It is reported through domain.TakeawayError like the takeaway codes.
const ReflectionCodeOff domain.TakeawayErrorCode = "reflection_off"

// How a record of the pack is tied to the session.
const (
	// ReflectionMatchSession is a record whose attribution names the session.
	ReflectionMatchSession = "session"
	// ReflectionMatchWindow is a record without session attribution created
	// while the session ran.
	ReflectionMatchWindow = "window"
)

// ReflectionSessionRef names the session of a reflection call.
//
// ProjectID is a project selector (id, alias or checkout path) and is
// required. SessionID is a brain session id (ses-…) or the harness's own
// session id; the latter needs Harness and is resolved the way the session
// hooks resolve it: this machine's session pointer first (Pointers, optional),
// then the session key of harness, native id and this machine in the project.
// Machine resolves this machine; nil reads machine.json.
type ReflectionSessionRef struct {
	ProjectID string
	SessionID string
	Harness   string
	Pointers  ports.SessionPointerStore
	Machine   SessionMachineResolver
}

// ReflectionPackOptions selects the session of a pack. Events is the
// machine-local event log; nil, or a log with no events for the session,
// leaves the failed tool calls out (EventsRead false).
type ReflectionPackOptions struct {
	ReflectionSessionRef
	Events ports.SessionEventLog
}

// ReflectionSessionSummary is the stored session record as the pack shows it.
type ReflectionSessionSummary struct {
	ID        string                 `json:"id"`
	ProjectID string                 `json:"project_id"`
	Harness   string                 `json:"harness"`
	NativeID  string                 `json:"session"`
	Status    domain.SessionStatus   `json:"status"`
	StartedAt time.Time              `json:"started_at"`
	EndedAt   time.Time              `json:"ended_at,omitzero"`
	Capture   domain.CaptureLevel    `json:"capture"`
	Counters  domain.SessionCounters `json:"counters"`
	Git       domain.SessionGit      `json:"git"`
	Model     string                 `json:"model,omitempty"`
	Outcome   string                 `json:"outcome,omitempty"`
}

// ReflectionRecord is one record written during the session.
type ReflectionRecord struct {
	Kind      string    `json:"kind"`
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at"`
	// Match is ReflectionMatchSession or ReflectionMatchWindow.
	Match string `json:"match"`
}

// ReflectionFailedCall is one tool call that reported failure. Target and
// Output are present only from capture level excerpt upward.
type ReflectionFailedCall struct {
	At         time.Time `json:"at"`
	Tool       string    `json:"tool"`
	Target     string    `json:"target,omitempty"`
	Output     string    `json:"output,omitempty"`
	DurationMS int64     `json:"ms,omitempty"`
}

// ReflectionCommit is one commit the journal recorded during the session.
type ReflectionCommit struct {
	At      time.Time `json:"at"`
	Head    string    `json:"head"`
	Branch  string    `json:"branch,omitempty"`
	Subject string    `json:"subject,omitempty"`
}

// ReflectionLimits are the reflection settings a producer must respect.
type ReflectionLimits struct {
	MaxPerSession int `json:"max_per_session"`
}

// ReflectionPack is the answer of brain_reflect(prepare). SessionFound false
// means no session record matched: the session part is empty and the rubric,
// schema and limits are still returned.
type ReflectionPack struct {
	SessionFound bool                      `json:"session_found"`
	Session      *ReflectionSessionSummary `json:"session,omitempty"`
	Records      []ReflectionRecord        `json:"records"`
	RecordsTotal int                       `json:"records_total"`
	// EventsRead reports that the event log of the session was read and held
	// events; false leaves FailedCalls empty because no log was available
	// here (a missing log and an empty one are the same to the port).
	EventsRead       bool                   `json:"events_read"`
	FailedCalls      []ReflectionFailedCall `json:"failed_calls"`
	FailedCallsTotal int                    `json:"failed_calls_total"`
	Commits          []ReflectionCommit     `json:"commits"`
	CommitsTotal     int                    `json:"commits_total"`
	DecisionLines    []string               `json:"decision_lines"`
	Rubric           string                 `json:"rubric"`
	RubricVersion    int                    `json:"rubric_version"`
	Schema           json.RawMessage        `json:"takeaway_schema"`
	Limits           ReflectionLimits       `json:"limits"`
}

// PrepareReflection builds the reflection pack of one session. It reads only
// stored data; free text from the event log and the journal passes through
// the ingest redaction again and is capped after it. reflection.mode off is
// refused with ReflectionCodeOff; without a takeaway store, domain.ErrUnsupported.
func (a *App) PrepareReflection(ctx context.Context, opts ReflectionPackOptions) (ReflectionPack, error) {
	if a.cfg.Reflection.EffectiveMode() == config.ReflectionModeOff {
		return ReflectionPack{}, takeawayOpError(ReflectionCodeOff, "reflection.mode",
			"reflection is off in brain.yaml (reflection.mode: off)")
	}
	pack := emptyReflectionPack(a.cfg.Reflection)
	session, found, err := a.reflectionSession(ctx, opts.ReflectionSessionRef)
	if err != nil || !found {
		return pack, err
	}
	pack.SessionFound = true
	pack.Session = reflectionSessionSummary(session)
	events, err := reflectionEvents(ctx, opts.Events, session.ID)
	if err != nil {
		return ReflectionPack{}, err
	}
	pack.EventsRead = len(events) > 0
	pack.FailedCalls, pack.FailedCallsTotal = reflectionFailedCalls(events)
	end := reflectionWindowEnd(session, lastEventAt(events))
	records, err := a.projectRecords(ctx, session.ProjectID)
	if err != nil {
		return ReflectionPack{}, fmt.Errorf("reflection pack: list records: %w", err)
	}
	pack.Records, pack.RecordsTotal = reflectionRecords(records, session, end)
	pack.DecisionLines = reflectionDecisionLines(session, records)
	commits, err := a.reflectionCommits(ctx, session, end)
	if err != nil {
		return ReflectionPack{}, err
	}
	pack.Commits, pack.CommitsTotal = commits, len(commits)
	if len(commits) > reflectionPackMaxCommits {
		pack.Commits = commits[:reflectionPackMaxCommits]
	}
	return pack, nil
}

func emptyReflectionPack(cfg config.ReflectionConfig) ReflectionPack {
	return ReflectionPack{
		Records:       []ReflectionRecord{},
		FailedCalls:   []ReflectionFailedCall{},
		Commits:       []ReflectionCommit{},
		DecisionLines: []string{},
		Rubric:        ReflectionRubric,
		RubricVersion: ReflectionRubricVersion,
		Schema:        json.RawMessage(TakeawayDraftSchema),
		Limits:        ReflectionLimits{MaxPerSession: cfg.EffectiveMaxPerSession()},
	}
}

// reflectionSession finds the session record of a reflection call. A brain
// session id is read directly in the project; any other id is the harness's
// own session id, resolved like the session hooks (SessionHooks.locate)
// without creating anything. found is false, with a nil error, when no
// record matches.
func (a *App) reflectionSession(ctx context.Context, ref ReflectionSessionRef) (domain.Session, bool, error) {
	id := strings.TrimSpace(ref.SessionID)
	if id == "" {
		return domain.Session{}, false, domain.NewValidationError("session.id", "is required")
	}
	selector := strings.TrimSpace(ref.ProjectID)
	if selector == "" || selector == "auto" {
		return domain.Session{}, false, domain.NewValidationError("session.project", "is required")
	}
	store, err := a.sessionStore()
	if err != nil {
		return domain.Session{}, false, err
	}
	project, err := a.reflectionProject(ctx, selector)
	if err != nil {
		return domain.Session{}, false, err
	}
	return a.sessionInProject(ctx, store, project.ID, ref)
}

// reflectionProject resolves the project selector of a reflection call: the
// one rule of prepare, due, submit and feedback. The selector is required (an
// id, alias or checkout path; "auto" is refused) and is resolved like an
// explicit idea project.
func (a *App) reflectionProject(ctx context.Context, selector string) (domain.Project, error) {
	selector = strings.TrimSpace(selector)
	if selector == "" || selector == "auto" {
		return domain.Project{}, domain.NewValidationError("session.project", "is required")
	}
	return a.explicitIdeaProject(ctx, selector)
}

// sessionInProject resolves ref.SessionID in an already resolved project; see
// reflectionSession. ref.ProjectID is not read.
func (a *App) sessionInProject(ctx context.Context, store ports.SessionStore, projectID string,
	ref ReflectionSessionRef) (domain.Session, bool, error) {
	id := strings.TrimSpace(ref.SessionID)
	if id == "" {
		return domain.Session{}, false, domain.NewValidationError("session.id", "is required")
	}
	if domain.IsSessionID(id) {
		return foundSession(store.GetSession(ctx, projectID, id))
	}
	slug, ok := SessionHarnessSlug(ref.Harness)
	if !ok {
		return domain.Session{}, false, domain.NewValidationError("session.harness",
			"is required to find a session by the harness's own session id")
	}
	if !validNativeID(id) {
		return domain.Session{}, false, domain.NewValidationError("session.id", "is not a session id")
	}
	resolve := ref.Machine
	if resolve == nil {
		resolve = defaultSessionMachine
	}
	machine, err := resolve(a.cfg.MachineID)
	if err != nil {
		return domain.Session{}, false, fmt.Errorf("reflection: resolve machine: %w", err)
	}
	if session, ok := pointedSession(ctx, ref.Pointers, store, projectID, slug, id, machine.ID); ok {
		return session, true, nil
	}
	return foundSession(store.FindSession(ctx, projectID, slug, domain.SessionKey(slug, id, machine.ID)))
}

// pointedSession reads the session the machine-local pointer names, when it
// belongs to the project, the native id and this machine.
func pointedSession(ctx context.Context, pointers ports.SessionPointerStore, store ports.SessionStore,
	projectID, harness, nativeID, machineID string) (domain.Session, bool) {
	if pointers == nil {
		return domain.Session{}, false
	}
	pointer, err := pointers.ReadSessionPointer(ctx, harness, nativeID)
	if err != nil || pointer.ProjectID != projectID {
		return domain.Session{}, false
	}
	session, err := store.GetSession(ctx, pointer.ProjectID, pointer.SessionID)
	if err != nil || session.NativeID != nativeID || session.MachineID != machineID {
		return domain.Session{}, false
	}
	return session, true
}

func foundSession(session domain.Session, err error) (domain.Session, bool, error) {
	if errors.Is(err, domain.ErrNotFound) {
		return domain.Session{}, false, nil
	}
	if err != nil {
		return domain.Session{}, false, err
	}
	return session, true, nil
}

func reflectionSessionSummary(session domain.Session) *ReflectionSessionSummary {
	return &ReflectionSessionSummary{
		ID: session.ID, ProjectID: session.ProjectID, Harness: session.Harness, NativeID: session.NativeID,
		Status: session.Status, StartedAt: session.StartedAt, EndedAt: session.EndedAt, Capture: session.Capture,
		Counters: session.Counters, Git: session.Git, Model: session.Model, Outcome: session.Outcome,
	}
}

// reflectionWindowEnd is the end of the session. An open session ends at its
// last activity: the later of its update time and its last event. With
// neither, the window is reflectionOpenWindow long.
func reflectionWindowEnd(session domain.Session, lastEvent time.Time) time.Time {
	if !session.EndedAt.IsZero() {
		return session.EndedAt
	}
	end := session.UpdatedAt
	if lastEvent.After(end) {
		end = lastEvent
	}
	if end.IsZero() {
		return session.StartedAt.Add(reflectionOpenWindow)
	}
	return end
}

// reflectionEvents reads the event log of the session; a nil log is none.
func reflectionEvents(ctx context.Context, log ports.SessionEventLog, sessionID string) ([]domain.SessionEvent, error) {
	if log == nil {
		return nil, nil
	}
	events, err := log.ReadSessionEvents(ctx, sessionID, domain.MaxSessionEvents)
	if err != nil {
		return nil, fmt.Errorf("reflection pack: read events of session %s: %w", sessionID, err)
	}
	return events, nil
}

func lastEventAt(events []domain.SessionEvent) time.Time {
	var last time.Time
	for _, event := range events {
		// A marker (the stop-hook ask, a feedback vote) is not session work.
		if !event.Kind.IsMarker() && event.At.After(last) {
			last = event.At
		}
	}
	return last
}

// reflectionAttributed reports a record whose attribution names the session:
// the harness's own session id and the same harness slug.
func reflectionAttributed(provenance domain.Provenance, session domain.Session) bool {
	if provenance.Session == "" || provenance.Session != session.NativeID {
		return false
	}
	slug, ok := SessionHarnessSlug(provenance.Harness)
	return ok && slug == session.Harness
}

// reflectionRecords lists the records written in the session: attributed
// ones, and records without any session attribution created inside the
// session window that are not quarantined (an unattributed unreviewed write
// is not evidence of this session). The list is in creation order, capped,
// with the total.
func reflectionRecords(records []Record, session domain.Session, end time.Time) ([]ReflectionRecord, int) {
	out := make([]ReflectionRecord, 0)
	for _, record := range records {
		summary := record.Summary()
		match := ""
		switch {
		case reflectionAttributed(summary.Provenance, session):
			match = ReflectionMatchSession
		case summary.Provenance.Session == "" && !summary.Provenance.Quarantined() &&
			inWindow(summary.CreatedAt, session.StartedAt, end):
			match = ReflectionMatchWindow
		default:
			continue
		}
		out = append(out, ReflectionRecord{
			Kind: summary.Kind, ID: summary.ID, Title: summary.Title, CreatedAt: summary.CreatedAt, Match: match,
		})
	}
	slices.SortFunc(out, func(x, y ReflectionRecord) int {
		if byTime := x.CreatedAt.Compare(y.CreatedAt); byTime != 0 {
			return byTime
		}
		return strings.Compare(x.ID, y.ID)
	})
	total := len(out)
	if total > reflectionPackMaxRecords {
		out = out[:reflectionPackMaxRecords]
	}
	return out, total
}

func inWindow(at, start, end time.Time) bool {
	return !at.Before(start) && !at.After(end)
}

// reflectionFailedCalls keeps the failed tool calls of the event log, with
// their free text redacted again and then capped.
func reflectionFailedCalls(events []domain.SessionEvent) ([]ReflectionFailedCall, int) {
	out := make([]ReflectionFailedCall, 0)
	total := 0
	for _, event := range events {
		if !event.Failed() {
			continue
		}
		total++
		if len(out) == reflectionPackMaxFailed {
			continue
		}
		out = append(out, ReflectionFailedCall{
			At: event.At, Tool: packText(event.Tool, reflectionNameRunes),
			Target: packText(event.Target, reflectionTargetRunes),
			Output: packText(event.Output, reflectionOutputRunes), DurationMS: event.DurationMS,
		})
	}
	return out, total
}

func redactPackText(text string) string {
	if text == "" {
		return ""
	}
	redacted, _ := RedactIngest(text)
	return redacted
}

// packText redacts text first and caps it after, so a cut never splits a
// secret the redaction would have caught.
func packText(text string, limit int) string {
	return truncateRunes(redactPackText(text), limit)
}

// reflectionCommits reads the commit events the journal holds for the
// project during the session, oldest first. No journal (server mode or no
// data directory) is no commits.
func (a *App) reflectionCommits(ctx context.Context, session domain.Session, end time.Time) ([]ReflectionCommit, error) {
	if a.deps.Journal == nil {
		return []ReflectionCommit{}, nil
	}
	entries, err := a.deps.Journal.Read(ctx, ports.JournalQuery{
		Project: session.ProjectID, Event: JournalCommit, Since: session.StartedAt,
	})
	if err != nil {
		return nil, fmt.Errorf("reflection pack: read commits: %w", err)
	}
	out := make([]ReflectionCommit, 0, len(entries))
	for _, entry := range entries {
		if !inWindow(entry.Time, session.StartedAt, end) || entry.Fields["head"] == "" {
			continue
		}
		out = append(out, ReflectionCommit{
			At: entry.Time, Head: entry.Fields["head"], Branch: packText(entry.Fields["branch"], reflectionNameRunes),
			Subject: SummarizeLine(redactPackText(entry.Fields["subject"]), promptLineRunes),
		})
	}
	slices.SortStableFunc(out, func(x, y ReflectionCommit) int { return x.At.Compare(y.At) })
	return out, nil
}

// reflectionDecisionLines collects the "Decision:" lines of the session
// summary and of the handoffs attributed to the session, including the
// "Decision lines so far" list of a compaction checkpoint. Duplicates are
// dropped; order is first appearance.
func reflectionDecisionLines(session domain.Session, records []Record) []string {
	texts := []string{session.Summary}
	handoffs := make([]domain.Handoff, 0)
	for _, record := range records {
		if record.Handoff != nil && reflectionAttributed(record.Handoff.Provenance, session) {
			handoffs = append(handoffs, *record.Handoff)
		}
	}
	slices.SortStableFunc(handoffs, func(x, y domain.Handoff) int { return x.CreatedAt.Compare(y.CreatedAt) })
	for _, handoff := range handoffs {
		texts = append(texts, handoff.Summary)
	}
	out := make([]string, 0)
	for _, text := range texts {
		for _, line := range decisionLinesOf(text) {
			if len(out) < reflectionPackMaxDecisions && !slices.Contains(out, line) {
				out = append(out, line)
			}
		}
	}
	return out
}

// decisionLinesOf returns the lines of text that start with "Decision:" (a
// list bullet in front is allowed) and the bullets under a checkpoint's
// "Decision lines so far:" heading.
func decisionLinesOf(text string) []string {
	var out []string
	inCheckpointList := false
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		bullet, isBullet := strings.CutPrefix(line, "- ")
		if !isBullet {
			bullet, isBullet = strings.CutPrefix(line, "* ")
		}
		bullet = strings.TrimSpace(bullet)
		switch {
		case strings.EqualFold(line, reflectionCheckpointList):
			inCheckpointList = true
			continue
		case hasFoldPrefix(bullet, reflectionDecisionPrefix):
			out = append(out, singleLineText(redactPackText(bullet), reflectionDecisionRunes))
		case inCheckpointList && isBullet && bullet != "":
			out = append(out, singleLineText(redactPackText(bullet), reflectionDecisionRunes))
			continue
		}
		inCheckpointList = inCheckpointList && isBullet
	}
	return out
}

func hasFoldPrefix(text, prefix string) bool {
	return len(text) >= len(prefix) && strings.EqualFold(text[:len(prefix)], prefix)
}

// ReflectionDueReason is the stable reason code of a reflection-due check.
type ReflectionDueReason string

const (
	// ReflectionDueNow: the session should reflect now.
	ReflectionDueNow ReflectionDueReason = "due"
	// ReflectionNotDueModeOff: reflection.mode is off or worker, so the
	// agent is never asked (spec S2 acceptance 5).
	ReflectionNotDueModeOff ReflectionDueReason = "mode_off"
	// ReflectionNotDueNoSession: no session record matches.
	ReflectionNotDueNoSession ReflectionDueReason = "no_session"
	// ReflectionNotDueHasOutcome: the session already has an outcome.
	ReflectionNotDueHasOutcome ReflectionDueReason = "has_outcome"
	// ReflectionNotDueBelowThreshold: fewer tool calls than
	// reflection.min_tool_calls.
	ReflectionNotDueBelowThreshold ReflectionDueReason = "below_threshold"
)

// ReflectionDueResult says whether the stop hook should ask the agent to
// reflect, and why not when it should not.
type ReflectionDueResult struct {
	Due          bool                  `json:"due"`
	Reason       ReflectionDueReason   `json:"reason"`
	Mode         config.ReflectionMode `json:"mode"`
	SessionID    string                `json:"session_id,omitempty"`
	ToolCalls    int                   `json:"tool_calls"`
	MinToolCalls int                   `json:"min_tool_calls"`
}

// ReflectionDue reports whether the session should reflect: reflection.mode
// is agent or both, the session record exists, has no outcome yet and has at
// least reflection.min_tool_calls tool calls. The counters are the stored
// ones, so the stop hook calls it after SessionHooks.Stop refreshed them.
// With mode off or worker it reads nothing and is never due. Asking at most
// once per session is the caller's concern.
func (a *App) ReflectionDue(ctx context.Context, ref ReflectionSessionRef) (ReflectionDueResult, error) {
	reflection := a.cfg.Reflection
	result := ReflectionDueResult{Mode: reflection.EffectiveMode(), MinToolCalls: reflection.EffectiveMinToolCalls()}
	if result.Mode != config.ReflectionModeAgent && result.Mode != config.ReflectionModeBoth {
		result.Reason = ReflectionNotDueModeOff
		return result, nil
	}
	session, found, err := a.reflectionSession(ctx, ref)
	if err != nil {
		return ReflectionDueResult{}, err
	}
	if !found {
		result.Reason = ReflectionNotDueNoSession
		return result, nil
	}
	result.SessionID, result.ToolCalls = session.ID, session.Counters.ToolCalls
	switch {
	case session.Outcome != "":
		result.Reason = ReflectionNotDueHasOutcome
	case session.Counters.ToolCalls < result.MinToolCalls:
		result.Reason = ReflectionNotDueBelowThreshold
	default:
		result.Due, result.Reason = true, ReflectionDueNow
	}
	return result, nil
}
