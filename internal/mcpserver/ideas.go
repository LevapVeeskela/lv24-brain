package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
)

// Idea action vocabulary and limits from the 0.28 contract (§10).
const (
	ideaDefaultListLimit = 50
	ideaMaxListLimit     = 200
	// ideaProposalMaxBodyBytes is the proposal section cap (256 KiB).
	ideaProposalMaxBodyBytes = 256 << 10
)

var (
	ideaActions = []string{
		"add", "list", "get", "update", "done", "reopen", "snooze", "drop", "rm", "restore", "brief", "review", "propose",
		"match", "start", "release", "defer", "confirm", "accept", "plan",
	}
	// ideaReadActions are the actions a read-only server keeps.
	ideaReadActions = []string{"list", "get", "brief", "review", "match", "plan"}
	// ideaWriteActions are the actions a read-only server refuses.
	ideaWriteActions = []string{
		"add", "update", "done", "reopen", "snooze", "drop", "rm", "restore", "propose",
		"start", "release", "defer", "confirm", "accept",
	}
	ideaStatusNames   = []string{"open", "doing", "done", "dropped", "someday"}
	ideaPriorityNames = []string{
		string(domain.IdeaPriorityLow), string(domain.IdeaPriorityNormal), string(domain.IdeaPriorityHigh),
	}
	ideaClearNames  = []string{"due", "reminder", "tags"}
	ideaScopes      = []string{app.IdeaBriefScopeCurrent, app.IdeaBriefScopeAll}
	ideaSourceTypes = []string{"session", "note", "decision", "commit", "manual", "desktop"}
)

// ideaSourceProp is the nested source object of add.
func ideaSourceProp() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": "Where the idea came from (add); optional, but type is required when the object is present.",
		"properties": map[string]any{
			"type":    enumProp("Source type; session/note/decision/commit need an id.", ideaSourceTypes),
			"id":      stringProp("Session id, note id, decision id or commit hash (at most 256 bytes)."),
			"harness": stringProp("Agent harness, for example opencode (at most 64 bytes)."),
		},
		"required":             []string{"type"},
		"additionalProperties": false,
	}
}

// IdeaAddInput is one brain_idea(action=add) request after argument parsing.
type IdeaAddInput struct {
	ProjectID           string
	Title               string
	Body                string
	Priority            string
	DueAt               *time.Time
	DueDate             string
	RemindBeforeMinutes *int
	Tags                []string
	Source              *domain.IdeaSource
	// ParseDue asks the engine to move a trailing natural-language date from
	// Title into the due when no due_at/due_date is set (K3).
	ParseDue bool
}

// IdeaProposeInput is one brain_idea(action=propose) request: an idea the
// agent proposes into the owner's Inbox. Due is a phrase, YYYY-MM-DD or RFC3339.
type IdeaProposeInput struct {
	ProjectID string
	Title     string
	Due       string
	Priority  string
	Body      string
}

// IdeaProposal is the stored Inbox proposal. Already reports that the same
// content was proposed before (a rejected proposal stays rejected).
type IdeaProposal struct {
	Proposal domain.Proposal
	Already  bool
}

// IdeaProposer is implemented by backends with an Inbox proposal queue. It is
// optional: a backend without it refuses propose as unsupported.
type IdeaProposer interface {
	ProposeIdea(ctx context.Context, in IdeaProposeInput) (IdeaProposal, error)
}

// IdeaUpdateInput is one brain_idea mutation of an existing idea. Nil means
// "unchanged"; the Clear flags are the only way to remove a value.
type IdeaUpdateInput struct {
	ID                  string
	ProjectID           string
	Title               *string
	Body                *string
	Status              *string
	Priority            *string
	DueAt               *time.Time
	DueDate             *string
	RemindBeforeMinutes *int
	Tags                *[]string
	ClearDue            bool
	ClearReminder       bool
	ClearTags           bool
	// Note is the completion note of done and the reason of drop.
	Note string
	// Actor is the MCP caller (always an agent); the app checks claims and
	// agent status edits with it under the store lock.
	Actor app.IdeaActor
}

// IdeaListQuery narrows brain_idea(action=list).
type IdeaListQuery struct {
	ProjectID string
	All       bool
	Statuses  []string
	Tags      []string
	DueBefore string
	DueAfter  string
	Query     string
	Limit     int
}

// IdeaBriefQuery selects the session-form brief.
type IdeaBriefQuery struct {
	ProjectID string
	Scope     string
	Max       int
}

// IdeaReviewQuery selects the weekly review. An empty ProjectID reviews every
// project; StaleDays 0 means the engine default.
type IdeaReviewQuery struct {
	ProjectID string
	StaleDays int
}

// IdeaReview is the weekly review: each idea in its first matching section.
type IdeaReview struct {
	StaleDays  int
	Overdue    []domain.Idea
	Stale      []domain.Idea
	Undated    []domain.Idea
	OldSomeday []domain.Idea
	Problems   []IdeaProblem
	// The backlog sections (S9), independent of the four above.
	FromAgents     []domain.Idea
	DropCandidates []domain.Idea
	Unconfirmed    []domain.Idea
	StuckClaims    []domain.Idea
}

// IdeaWrite is the result of a mutating action.
type IdeaWrite struct {
	Idea          domain.Idea
	ProjectSource string
}

// IdeaProblem is one idea file the store skipped.
type IdeaProblem = ideasview.Problem

// IdeaList is a filtered listing; Ideas is truncated to the requested limit and
// Total counts the matches before it.
type IdeaList struct {
	Ideas         []domain.Idea
	Problems      []IdeaProblem
	Total         int
	ProjectSource string
}

// IdeaBrief is the shared session block with the selected items and counts.
type IdeaBrief struct {
	Text     string
	Ideas    []domain.Idea
	Open     int
	DueToday int
	Muted    bool
}

// IdeaBackend is implemented by backends that serve the idea layer. It is
// separate from Backend so a server without the idea store keeps the rest of
// the surface intact.
type IdeaBackend interface {
	AddIdea(ctx context.Context, in IdeaAddInput) (IdeaWrite, error)
	ListIdeas(ctx context.Context, in IdeaListQuery) (IdeaList, error)
	GetIdea(ctx context.Context, id string) (domain.Idea, error)
	UpdateIdea(ctx context.Context, in IdeaUpdateInput) (IdeaWrite, error)
	TrashIdea(ctx context.Context, projectID, id string) (domain.Idea, error)
	RestoreIdea(ctx context.Context, projectID, id string) (domain.Idea, error)
	// SnoozeIdea moves the due of one live idea, keeping its all-day or timed
	// shape. A non-zero expected is the compare-and-swap revision.
	SnoozeIdea(ctx context.Context, id, until string, expected time.Time) (domain.Idea, error)
	IdeaBrief(ctx context.Context, in IdeaBriefQuery) (IdeaBrief, error)
	// IdeaReview is the read-only weekly review; it never changes a status.
	IdeaReview(ctx context.Context, in IdeaReviewQuery) (IdeaReview, error)
}

// ideaArgs is one brain_idea request. Pointer fields distinguish "omitted"
// from an explicit empty value on update.
type ideaArgs struct {
	Action              string          `json:"action"`
	ID                  string          `json:"id"`
	Title               *string         `json:"title"`
	Body                *string         `json:"body"`
	Project             *string         `json:"project"`
	All                 bool            `json:"all"`
	Status              *string         `json:"status"`
	Priority            *string         `json:"priority"`
	DueAt               *string         `json:"due_at"`
	DueDate             *string         `json:"due_date"`
	RemindBeforeMinutes *int            `json:"remind_before_minutes"`
	Tags                []string        `json:"tags"`
	Source              *ideaSourceArgs `json:"source"`
	Note                *string         `json:"note"`
	Reason              *string         `json:"reason"`
	Statuses            []string        `json:"statuses"`
	DueBefore           *string         `json:"due_before"`
	DueAfter            *string         `json:"due_after"`
	Query               *string         `json:"query"`
	Limit               int             `json:"limit"`
	Max                 int             `json:"max"`
	StaleDays           *int            `json:"stale_days"`
	Scope               *string         `json:"scope"`
	Clear               []string        `json:"clear"`
	ParseDue            bool            `json:"parse_due"`
	Until               *string         `json:"until"`
	ExpectedUpdatedAt   *string         `json:"expected_updated_at"`
	Due                 *string         `json:"due"`
	// SessionID and Harness are the optional session-start pair of a write
	// action (0.29): validated like a record write's, never required.
	SessionID *string `json:"session_id"`
	Harness   *string `json:"harness"`
	// Backlog arguments (S9): commit of done, take_over of start, why of
	// defer, ids of confirm and accept.
	Commit   *string  `json:"commit"`
	TakeOver bool     `json:"take_over"`
	Why      *string  `json:"why"`
	IDs      []string `json:"ids"`
}

// ideaSourceArgs is the small source value object of an idea.
type ideaSourceArgs struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Harness string `json:"harness"`
}

// ideaAnnotations describes brain_idea: mixed reads and writes that are
// reversible (rm is a trash move, restore undoes it).
func ideaAnnotations(title string) Annotations {
	return Annotations{Title: title, ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: false, OpenWorldHint: false}
}

func (s *Server) ideaTool() tool {
	return tool{
		Name:        "brain_idea",
		Annotations: ideaAnnotations("Manage ideas (agent-first TODO layer)"),
		Description: "The project backlog (agent-first TODO layer). Rules: (1) once the task is known, `match` it against the backlog. " +
			"(2) An item in scope: `start` it, do it with the task, `done` it with the commit (an agent may complete only what it started); " +
			"out of scope: leave it, mention it once if overdue or high. (3) Real, not urgent work outside the task: `defer` it with one line of why " +
			"(not work you do now, vague wishes or what the owner declined; at most 5 per session). (4) Never `add`, `accept`, `confirm` or mark done " +
			"on the owner's behalf: `add` only on explicit intent (\"remember this idea\", \"add a todo\"); never invent a project; never defer secrets or personal data. " +
			"Actions: add, list, get, update, done, reopen, snooze, drop, rm, restore, brief, review, propose, match, start, release, defer, confirm, accept, plan. " +
			"`snooze` moves the due; `rm` is trash, `restore` undoes it. `propose` puts an idea into the owner's Inbox. " +
			"Every MCP call is an agent: `start`, `release` and `defer` need session_id; a status edit to doing or done is refused (use start/done). " +
			"A claim older than 3 days blocks nobody; `release` gives a claim up; another session's live claim is not stripped by update, drop, reopen, rm or snooze. " +
			"`confirm`/`accept` are owner actions, refused over MCP.",
		InputSchema: objectSchema([]string{"action"}, withIdeaAttribution(map[string]any{
			"action":                enumProp("Action to run.", ideaActions),
			"id":                    stringProp("Globally unique idea id (get, update, done, reopen, snooze, drop, rm, restore)."),
			"title":                 stringProp("Idea title, 1..200 code points (add, update, propose)."),
			"body":                  stringProp("Markdown body, at most 1 MiB (add, update; 256 KiB for propose)."),
			"project":               stringProp("Project id, alias or checkout path (add, propose, list, brief; optional for restore). add/propose: target; list: scope, omit to resolve the working directory then personal; brief: ordering project, or the scope with scope=current; review: one project, omit for every project (a limited server narrows to its single allowed project)."),
			"all":                   boolProp("List every registered project (list); default false. Refused on a server limited to named projects."),
			"status":                enumProp("New status (update).", ideaStatusNames),
			"priority":              enumProp("Priority (add, update, propose).", ideaPriorityNames),
			"due_at":                stringProp("RFC3339 with an offset; mutually exclusive with due_date (add, update)."),
			"due_date":              stringProp("YYYY-MM-DD all-day due; mutually exclusive with due_at (add, update)."),
			"remind_before_minutes": intProp("Reminder lead in minutes, 0..10080 (add, update).", 0),
			"tags":                  stringArrayProp("Tags, at most 10; on add/update replaces the list, on list an exact case-insensitive AND filter."),
			"source":                ideaSourceProp(),
			"note":                  stringProp("Completion note (done)."),
			"reason":                stringProp("Why the idea was dropped (drop); stored in completion_note."),
			"statuses":              enumArrayProp("Keep only these statuses (list); empty keeps every status.", ideaStatusNames),
			"due_before":            stringProp("RFC3339 exclusive upper bound (list)."),
			"due_after":             stringProp("RFC3339 inclusive lower bound (list)."),
			"query":                 stringProp("Case-insensitive substring filter (list)."),
			"limit":                 intProp("Page size for list, default 50, max 200.", 0),
			"max":                   intProp("Maximum brief items, default 3, range 1..10 (brief).", 0),
			"stale_days":            intProp("Days without an update before an open or doing idea is stale, default 14, range 1..365 (review).", 14),
			"scope":                 enumProp("Brief scope: current or all (default all) (brief).", ideaScopes),
			"due":                   stringProp("Proposed due (propose): a phrase (tomorrow, fri 9:00, next week, in 3 days, завтра), YYYY-MM-DD or RFC3339; resolved when proposed."),
			"until":                 stringProp("New due (snooze): a phrase (tomorrow, fri 9:00, next week, in 3 days, завтра), YYYY-MM-DD or RFC3339. An all-day idea stays all-day; a timed idea keeps its time of day when until has none."),
			"expected_updated_at":   stringProp("RFC3339 updated_at the caller read (snooze); a stale value is refused and writes nothing."),
			"clear":                 enumArrayProp("Update only: remove due, reminder or tags. Omitted fields are unchanged.", ideaClearNames),
			"commit":                stringProp("Commit hash, 7-64 hex (done)."),
			"take_over":             boolProp("Take a live claim of another session over (start)."),
			"why":                   stringProp("One line, at most 200 characters: why the deferred work matters (defer; required)."),
			"ids":                   stringArrayProp("Idea ids (confirm, accept); or all=true with project."),
			"parse_due":             boolProp("Add only: move a trailing date phrase from the title into the due when no due_at/due_date is sent (\"Call Bob fri 9:00\" -> \"Call Bob\" due Fri 09:00; en + ru: today, tomorrow, weekdays, next week, in N d|h|w, через N дн|ч|нед, optional HH:MM or H). Only a trailing phrase; an ambiguous or date-only title stays unchanged with no due."),
		}, "Agent harness printed by the session-start context (write actions; at most 64 bytes); sent with session_id on start, release and defer. On add with a source it fills source.harness; a different source.harness is refused.")),
		OutputSchema: ideaOutputSchema(),
		Limits: map[string]int{
			"list_limit":            ideaMaxListLimit,
			"brief_max":             app.MaxIdeaBriefMax,
			"title_chars":           domain.MaxIdeaTitleChars,
			"body_bytes":            1 << 20,
			"tags":                  domain.MaxIdeaTags,
			"remind_before_minutes": domain.MaxIdeaRemindBeforeMinutes,
		},
		ReadActions:  ideaReadActions,
		WriteActions: ideaWriteActions,
		run:          s.idea,
	}
}

// ideaOutputSchema is the envelope of every action. One typed group is present
// under the key its action promises, so no two actions disagree about a field.
func ideaOutputSchema() map[string]any {
	row := objectProp("Idea row in the contract snake_case shape; list rows omit the body.")
	return outputObject(map[string]any{
		"idea":            row,
		"project_source":  stringProp("How the write chose the project: explicit, cwd or default."),
		"ideas":           arrayProp("Idea rows, without bodies.", row),
		"problems":        arrayProp("Idea files the store skipped (path, kind, reason).", objectProp("One problem row.")),
		"text":            stringProp("The shared session block (brief)."),
		"open":            intProp("Open and doing ideas (brief).", 0),
		"due_today":       intProp("Open ideas due today (brief).", 0),
		"muted":           boolProp("The greeting is muted (brief)."),
		"stale_days":      intProp("The stale window used (review).", 14),
		"overdue":         arrayProp("Overdue open or doing ideas, oldest due first (review).", row),
		"stale":           arrayProp("Open or doing ideas untouched for stale_days, oldest first (review).", row),
		"undated":         arrayProp("Open or doing ideas without a due (review).", row),
		"old_someday":     arrayProp("Someday ideas untouched for 30 days (review).", row),
		"total":           intProp("Matches before the list limit.", 0),
		"id":              stringProp("Idea id."),
		"trashed":         boolProp("The idea moved to trash."),
		"proposal":        objectProp("The Inbox proposal (propose): id, project_id, kind idea, title, status and sections."),
		"already":         boolProp("The same content was proposed before; the stored proposal is returned (propose)."),
		"project_id":      stringProp("The project match ranked (match)."),
		"matches":         arrayProp("Ranked open, doing and someday ideas (match): id, title, status, score, claim_holder, deferred, unreviewed.", objectProp("One match.")),
		"note":            stringProp("Why match returned nothing although ideas exist (an unusable index)."),
		"previous_claim":  objectProp("The claim start took over (start), or null."),
		"duplicate":       boolProp("defer found an existing idea and wrote no new one (defer)."),
		"changed":         arrayProp("Ideas confirm or accept changed.", row),
		"skipped":         arrayProp("Ids confirm or accept left unchanged, with the reason.", objectProp("id and reason.")),
		"plan":            objectProp("The backlog view of one project (plan)."),
		"from_agents":     arrayProp("Deferred ideas the owner has not accepted (review).", row),
		"drop_candidates": arrayProp("Unreviewed deferred ideas untouched for 30 days (review).", row),
		"unconfirmed":     arrayProp("Done ideas an agent completed, not yet confirmed (review).", row),
		"stuck_claims":    arrayProp("Doing ideas whose claim is older than 3 days (review).", row),
	})
}

// idea dispatches one brain_idea call.
func (s *Server) idea(ctx context.Context, raw json.RawMessage) (toolResult, error) {
	var args ideaArgs
	if err := decodeArgs(raw, &args); err != nil {
		return toolResult{}, err
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	if action == "" {
		return toolResult{}, refusalInvalid("action is required (" + strings.Join(ideaActions, ", ") + ")")
	}
	backend, ok := s.backend.(IdeaBackend)
	if !ok {
		return toolResult{}, unsupportedBackend("brain_idea", "brain idea in a shell")
	}
	handler, known := ideaDispatch[action]
	if !known {
		return toolResult{}, refusalInvalidf("unknown action %q (%s)", action, strings.Join(ideaActions, ", "))
	}
	if args.ParseDue && action != "add" {
		return toolResult{}, refusalInvalid("parse_due is only for add")
	}
	if (args.Until != nil || args.ExpectedUpdatedAt != nil) && action != "snooze" {
		return toolResult{}, refusalInvalid("until and expected_updated_at are only for snooze")
	}
	if args.StaleDays != nil && action != "review" {
		return toolResult{}, refusalInvalid("stale_days is only for review")
	}
	if args.Due != nil && action != "propose" {
		return toolResult{}, refusalInvalid("due is only for propose; add takes due_at or due_date")
	}
	if err := checkIdeaBacklogArgs(action, args); err != nil {
		return toolResult{}, err
	}
	if _, _, err := optionalAttribution("brain_idea", action, slices.Contains(ideaWriteActions, action), args.SessionID, args.Harness); err != nil {
		return toolResult{}, err
	}
	return handler(s, ctx, backend, args)
}

// ideaHandler runs one brain_idea action.
type ideaHandler func(s *Server, ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error)

// ideaDispatch is the single action table of brain_idea. Every key must be in
// ideaReadActions or ideaWriteActions (TestEveryDispatchedActionIsListed), so a
// read-only server cannot miss a mutating action.
var ideaDispatch = map[string]ideaHandler{
	"add":    (*Server).ideaAdd,
	"list":   (*Server).ideaList,
	"get":    (*Server).ideaGet,
	"update": (*Server).ideaUpdate,
	"done":   (*Server).ideaDone,
	"reopen": func(s *Server, ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
		return s.ideaSetStatus(ctx, backend, args, string(domain.IdeaOpen), false)
	},
	"drop": func(s *Server, ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
		return s.ideaSetStatus(ctx, backend, args, string(domain.IdeaDropped), true)
	},
	"snooze":  (*Server).ideaSnooze,
	"rm":      (*Server).ideaTrash,
	"restore": (*Server).ideaRestore,
	"brief":   (*Server).ideaBrief,
	"review":  (*Server).ideaReview,
	"propose": (*Server).ideaPropose,
	"match":   (*Server).ideaMatch,
	"start":   (*Server).ideaStart,
	"release": (*Server).ideaRelease,
	"defer":   (*Server).ideaDefer,
	"confirm": (*Server).ideaConfirm,
	"accept":  (*Server).ideaAccept,
	"plan":    (*Server).ideaPlan,
}

func (s *Server) ideaAdd(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	title := ""
	if args.Title != nil {
		title = strings.TrimSpace(*args.Title)
	}
	if title == "" {
		return toolResult{}, refusalInvalid("title is required")
	}
	if args.Status != nil {
		return toolResult{}, refusalInvalid("status is not accepted by add: add an open idea, then update its status")
	}
	if len(args.Clear) > 0 {
		return toolResult{}, refusalInvalid("clear is only for update")
	}
	dueAt, dueDate, err := ideaDue(args.DueAt, args.DueDate)
	if err != nil {
		return toolResult{}, err
	}
	if err := checkIdeaPriority(args.Priority); err != nil {
		return toolResult{}, err
	}
	source, err := ideaSourceWithHarness(ideaSource(args.Source), optionalString(args.Harness))
	if err != nil {
		return toolResult{}, err
	}
	projectID, err := s.ideaAddProject(ctx, optionalString(args.Project))
	if err != nil {
		return toolResult{}, err
	}
	result, err := backend.AddIdea(ctx, IdeaAddInput{
		ProjectID:           projectID,
		Title:               title,
		Body:                optionalRaw(args.Body),
		Priority:            optionalString(args.Priority),
		DueAt:               dueAt,
		DueDate:             dueDate,
		RemindBeforeMinutes: args.RemindBeforeMinutes,
		Tags:                args.Tags,
		Source:              source,
		ParseDue:            args.ParseDue,
	})
	if err != nil {
		return toolResult{}, ideaError(err)
	}
	return ideaWriteResult(result), nil
}

// ideaPropose writes an idea proposal into the Inbox. It never creates an
// idea: the owner accepts or rejects it. Every section is validated here, so
// an invalid proposal is refused before it reaches the queue.
func (s *Server) ideaPropose(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	proposer, ok := backend.(IdeaProposer)
	if !ok {
		return toolResult{}, unsupportedBackend("brain_idea(action=propose)", "brain_idea(action=add) when the user asked for the idea")
	}
	if err := checkIdeaProposeArgs(args); err != nil {
		return toolResult{}, err
	}
	due := optionalString(args.Due)
	if due != "" {
		if _, err := domain.ParseIdeaUntil(due, time.Now(), time.Local); err != nil {
			return toolResult{}, refusalInvalidf("due %q: want a phrase (tomorrow, fri 9:00), YYYY-MM-DD or RFC3339", due)
		}
	}
	if err := checkIdeaPriority(args.Priority); err != nil {
		return toolResult{}, err
	}
	projectID, err := s.ideaAddProject(ctx, optionalString(args.Project))
	if err != nil {
		return toolResult{}, err
	}
	result, err := proposer.ProposeIdea(ctx, IdeaProposeInput{
		ProjectID: projectID,
		Title:     optionalString(args.Title),
		Due:       due,
		Priority:  strings.ToLower(optionalString(args.Priority)),
		Body:      optionalRaw(args.Body),
	})
	if err != nil {
		return toolResult{}, ideaError(err)
	}
	return ideaProposalResult(result), nil
}

// checkIdeaProposeArgs refuses a missing or oversized title, an oversized body
// and every argument propose does not take.
func checkIdeaProposeArgs(args ideaArgs) error {
	title := optionalString(args.Title)
	if title == "" {
		return refusalInvalid("title is required")
	}
	if utf8.RuneCountInString(title) > domain.MaxIdeaTitleChars {
		return refusalInvalidf("title must be at most %d characters", domain.MaxIdeaTitleChars)
	}
	if len(title) > domain.MaxProposalTitleBytes {
		return refusalInvalidf("title must be at most %d bytes in UTF-8 for propose", domain.MaxProposalTitleBytes)
	}
	if len(optionalRaw(args.Body)) > ideaProposalMaxBodyBytes {
		return refusalInvalidf("body must be at most %d bytes for propose", ideaProposalMaxBodyBytes)
	}
	if args.ID != "" || args.Status != nil || args.DueAt != nil || args.DueDate != nil ||
		args.RemindBeforeMinutes != nil || args.Tags != nil || args.Source != nil || args.Note != nil ||
		args.Reason != nil || len(args.Clear) > 0 || args.All || args.Statuses != nil ||
		args.Query != nil || args.Limit != 0 || args.Max != 0 || args.Scope != nil || args.StaleDays != nil ||
		args.DueBefore != nil || args.DueAfter != nil || args.ParseDue ||
		args.Until != nil || args.ExpectedUpdatedAt != nil {
		return refusalInvalid("propose takes only title, due, priority, body and project (plus the optional session_id and harness)")
	}
	return nil
}

// ideaProposalResult renders a propose: the Inbox proposal, never an idea row.
func ideaProposalResult(result IdeaProposal) toolResult {
	proposal := result.Proposal
	sections := make([]map[string]any, 0, len(proposal.Sections))
	for _, section := range proposal.Sections {
		sections = append(sections, map[string]any{"heading": section.Heading, "body": section.Body})
	}
	row := map[string]any{
		"id":         proposal.ID,
		"project_id": proposal.ProjectID,
		"kind":       string(proposal.Kind),
		"title":      proposal.Title,
		"status":     string(proposal.StatusOrPending()),
		"sections":   sections,
	}
	verb := "Proposed"
	if result.Already {
		verb = "Already proposed"
	}
	return toolResult{
		Text: fmt.Sprintf("%s idea %q to the Inbox of %s as %s (%s); the owner accepts or rejects it.",
			verb, proposal.Title, proposal.ProjectID, proposal.ID, proposal.StatusOrPending()),
		Structured: map[string]any{"proposal": row, "already": result.Already},
	}
}

func (s *Server) ideaList(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	statuses, err := ideaStatuses(args.Statuses)
	if err != nil {
		return toolResult{}, err
	}
	limit := args.Limit
	if limit == 0 {
		limit = ideaDefaultListLimit
	}
	if limit < 0 || limit > ideaMaxListLimit {
		return toolResult{}, refusalInvalidf("limit must be between 1 and %d", ideaMaxListLimit)
	}
	// A read must respect the project allowlist. all=true is a global read and
	// is refused on a limited server; an omitted project follows the same
	// resolution as brain_record (cwd, the single allowed project, or a
	// refusal when several are allowed).
	projectID := ""
	if args.All {
		if optionalString(args.Project) != "" {
			return toolResult{}, refusalInvalid("pass either project or all=true, not both")
		}
		projectID, err = s.scopedReadProject(ctx, "", true, "ideas")
		if err != nil {
			return toolResult{}, err
		}
	} else {
		projectID, err = s.optionalProject(ctx, optionalString(args.Project))
		if err != nil {
			return toolResult{}, err
		}
	}
	list, err := backend.ListIdeas(ctx, IdeaListQuery{
		ProjectID: projectID,
		All:       args.All,
		Statuses:  statuses,
		Tags:      args.Tags,
		DueBefore: optionalString(args.DueBefore),
		DueAfter:  optionalString(args.DueAfter),
		Query:     optionalString(args.Query),
		Limit:     0,
	})
	if err != nil {
		return toolResult{}, ideaError(err)
	}
	total := list.Total
	if total == 0 {
		total = len(list.Ideas)
	}
	ideas := list.Ideas
	if len(ideas) > limit {
		ideas = ideas[:limit]
	}
	rows := ideasview.Rows(ideas, false)
	problems := list.Problems
	if problems == nil {
		problems = []IdeaProblem{}
	}
	text := fmt.Sprintf("%d idea(s)", total)
	if len(rows) > 0 {
		var lines []string
		for _, idea := range ideas {
			lines = append(lines, ideaLine(idea, time.Now()))
		}
		text += "\n" + strings.Join(lines, "\n")
	}
	if len(problems) > 0 {
		text += fmt.Sprintf("\nproblems: %d (resolve in git)", len(problems))
	}
	return toolResult{
		Text: text,
		Structured: ideaListOutput{
			Ideas:    rows,
			Problems: problems,
			Total:    total,
		},
	}, nil
}

func (s *Server) ideaGet(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	id, err := requireText("id", args.ID)
	if err != nil {
		return toolResult{}, err
	}
	idea, err := backend.GetIdea(ctx, id)
	if err != nil {
		return toolResult{}, ideaError(err)
	}
	// The id is global, so the stored project, not a selector, is what the
	// read policy must check.
	if err := s.policy.checkProject(idea.ProjectID); err != nil {
		return toolResult{}, err
	}
	return toolResult{
		Text:       ideaText(idea, true),
		Structured: ideaGetOutput{Idea: ideasview.RowOf(idea, true)},
	}, nil
}

func (s *Server) ideaUpdate(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	id, err := requireText("id", args.ID)
	if err != nil {
		return toolResult{}, err
	}
	if err := checkIdeaStatus(args.Status); err != nil {
		return toolResult{}, err
	}
	if err := checkAgentStatusEdit(args); err != nil {
		return toolResult{}, err
	}
	if err := checkIdeaPriority(args.Priority); err != nil {
		return toolResult{}, err
	}
	dueAt, dueDate, clearDue, err := ideaUpdateDue(args)
	if err != nil {
		return toolResult{}, err
	}
	_, clearReminder, clearTags, err := ideaClear(args.Clear)
	if err != nil {
		return toolResult{}, err
	}
	if _, err := s.checkIdeaLiveWrite(ctx, backend, id); err != nil {
		return toolResult{}, err
	}
	if args.Status != nil || optionalString(args.Project) != "" {
		if err := guardIdeaClaim(ctx, backend, args, id, "update"); err != nil {
			return toolResult{}, err
		}
	}
	if move := optionalString(args.Project); move != "" {
		if _, err := s.writeTarget(ctx, move); err != nil {
			return toolResult{}, err
		}
	}
	in := IdeaUpdateInput{
		ID:                  id,
		ProjectID:           optionalString(args.Project),
		Title:               args.Title,
		Body:                args.Body,
		Status:              args.Status,
		Priority:            args.Priority,
		DueAt:               dueAt,
		DueDate:             dueDate,
		RemindBeforeMinutes: args.RemindBeforeMinutes,
		Tags:                ideaTags(args.Tags),
		ClearDue:            clearDue,
		ClearReminder:       clearReminder,
		ClearTags:           clearTags,
		Note:                optionalString(args.Note),
		Actor:               ideaActor(args),
	}
	result, err := backend.UpdateIdea(ctx, in)
	if err != nil {
		return toolResult{}, ideaError(err)
	}
	return ideaWriteResult(result), nil
}

func (s *Server) ideaSetStatus(ctx context.Context, backend IdeaBackend, args ideaArgs, status string, dropped bool) (toolResult, error) {
	id, err := requireText("id", args.ID)
	if err != nil {
		return toolResult{}, err
	}
	note := optionalString(args.Note)
	if dropped {
		note = optionalString(args.Reason)
	}
	if _, err := s.checkIdeaLiveWrite(ctx, backend, id); err != nil {
		return toolResult{}, err
	}
	if status != string(domain.IdeaDone) {
		action := "reopen"
		if dropped {
			action = "drop"
		}
		if err := guardIdeaClaim(ctx, backend, args, id, action); err != nil {
			return toolResult{}, err
		}
	}
	result, err := backend.UpdateIdea(ctx, IdeaUpdateInput{ID: id, Status: &status, Note: note, Actor: ideaActor(args)})
	if err != nil {
		return toolResult{}, ideaError(err)
	}
	return ideaWriteResult(result), nil
}

func (s *Server) ideaSnooze(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	id, err := requireText("id", args.ID)
	if err != nil {
		return toolResult{}, err
	}
	until, err := requireText("until", optionalString(args.Until))
	if err != nil {
		return toolResult{}, err
	}
	var expected time.Time
	if raw := strings.TrimSpace(optionalString(args.ExpectedUpdatedAt)); raw != "" {
		expected, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return toolResult{}, refusalInvalid("expected_updated_at must be an RFC3339 timestamp")
		}
	}
	if _, err := s.checkIdeaLiveWrite(ctx, backend, id); err != nil {
		return toolResult{}, err
	}
	if err := guardIdeaClaim(ctx, backend, args, id, "snooze"); err != nil {
		return toolResult{}, err
	}
	idea, err := backend.SnoozeIdea(ctx, id, until, expected)
	if err != nil {
		return toolResult{}, ideaError(err)
	}
	return ideaWriteResult(IdeaWrite{Idea: idea}), nil
}

func (s *Server) ideaTrash(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	id, err := requireText("id", args.ID)
	if err != nil {
		return toolResult{}, err
	}
	idea, err := s.checkIdeaLiveWrite(ctx, backend, id)
	if err != nil {
		return toolResult{}, err
	}
	if err := guardIdeaClaim(ctx, backend, args, id, "rm"); err != nil {
		return toolResult{}, err
	}
	if _, err := backend.TrashIdea(ctx, idea.ProjectID, id); err != nil {
		return toolResult{}, ideaError(err)
	}
	return toolResult{
		Text:       "trashed " + id,
		Structured: ideaTrashOutput{ID: id, Trashed: true},
	}, nil
}

func (s *Server) ideaRestore(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	id, err := requireText("id", args.ID)
	if err != nil {
		return toolResult{}, err
	}
	projectID, err := s.restoreProject(ctx, optionalString(args.Project), "brain_idea(action=restore)")
	if err != nil {
		return toolResult{}, err
	}
	idea, err := backend.RestoreIdea(ctx, projectID, id)
	if err != nil {
		return toolResult{}, ideaError(err)
	}
	return ideaWriteResult(IdeaWrite{Idea: idea, ProjectSource: app.IdeaProjectExplicit}), nil
}

// restoreProject resolves where a restore of a trashed idea or memo may look. A trashed idea has no
// live project to read, so the project must come from the request, the single
// allowed project, or the default project; a non-empty allowlist never permits
// a global (empty) restore. AllowWrite widens the write scope but does not make
// the allowlist global.
func (s *Server) restoreProject(ctx context.Context, selector, label string) (string, error) {
	if selector != "" {
		target, err := s.writeTarget(ctx, selector)
		if err != nil {
			return "", err
		}
		return target.ID, nil
	}
	if len(s.policy.Projects) > 0 {
		if len(s.policy.Projects) != 1 {
			return "", refusalInvalidf(
				"project is required for restore: this server is limited to %s",
				s.policy.projectList())
		}
		target, err := s.resolveTarget(ctx, s.policy.Projects[0])
		if err != nil {
			return "", err
		}
		if err := s.policy.checkWrite(target.ID); err != nil {
			return "", err
		}
		return target.ID, nil
	}
	if s.policy.RestrictWrites && !s.policy.AllowWrite {
		defaultProject := strings.TrimSpace(s.policy.DefaultProject)
		if defaultProject == "" {
			return "", unsupportedBackend(label,
				"start the server in the project checkout, or pass --allow-write")
		}
		target, err := s.resolveTarget(ctx, defaultProject)
		if err != nil {
			return "", err
		}
		if err := s.policy.checkWrite(target.ID); err != nil {
			return "", err
		}
		return target.ID, nil
	}
	return "", nil
}

func (s *Server) ideaBrief(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	scope := strings.ToLower(strings.TrimSpace(optionalString(args.Scope)))
	switch scope {
	case "":
		scope = app.IdeaBriefScopeAll
	case app.IdeaBriefScopeCurrent, app.IdeaBriefScopeAll:
	default:
		return toolResult{}, refusalInvalidf("unknown scope %q (current or all)", optionalString(args.Scope))
	}
	max := args.Max
	if max == 0 {
		max = app.DefaultIdeaBriefMax
	}
	if max < 1 || max > app.MaxIdeaBriefMax {
		return toolResult{}, refusalInvalidf("max must be between 1 and %d", app.MaxIdeaBriefMax)
	}
	projectID, scope, err := s.ideaBriefScope(ctx, optionalString(args.Project), scope)
	if err != nil {
		return toolResult{}, err
	}
	brief, err := backend.IdeaBrief(ctx, IdeaBriefQuery{
		ProjectID: projectID,
		Scope:     scope,
		Max:       max,
	})
	if err != nil {
		return toolResult{}, ideaError(err)
	}
	rows := ideasview.Rows(brief.Ideas, false)
	return toolResult{
		Text: brief.Text,
		Structured: ideaBriefOutput{
			Text: brief.Text, Ideas: rows, Open: brief.Open, DueToday: brief.DueToday, Muted: brief.Muted,
		},
	}, nil
}

// ideaReview serves the read-only weekly review. A named project is resolved
// under the read policy; an omitted one reviews every project, except on a
// limited server where it narrows to the single allowed project.
func (s *Server) ideaReview(ctx context.Context, backend IdeaBackend, args ideaArgs) (toolResult, error) {
	staleDays := 0
	if args.StaleDays != nil {
		staleDays = *args.StaleDays
		if staleDays < app.MinIdeaReviewStaleDays || staleDays > app.MaxIdeaReviewStaleDays {
			return toolResult{}, refusalInvalidf("stale_days must be between %d and %d",
				app.MinIdeaReviewStaleDays, app.MaxIdeaReviewStaleDays)
		}
	}
	projectID, err := s.optionalProject(ctx, optionalString(args.Project))
	if err != nil {
		return toolResult{}, err
	}
	review, err := backend.IdeaReview(ctx, IdeaReviewQuery{ProjectID: projectID, StaleDays: staleDays})
	if err != nil {
		return toolResult{}, ideaError(err)
	}
	problems := review.Problems
	if problems == nil {
		problems = []IdeaProblem{}
	}
	out := ideasview.BacklogReview{
		WeeklyReview: ideasview.WeeklyReview{
			StaleDays:  review.StaleDays,
			Overdue:    ideasview.Rows(review.Overdue, false),
			Stale:      ideasview.Rows(review.Stale, false),
			Undated:    ideasview.Rows(review.Undated, false),
			OldSomeday: ideasview.Rows(review.OldSomeday, false),
			Problems:   problems,
		},
		FromAgents:     ideasview.Rows(review.FromAgents, false),
		DropCandidates: ideasview.Rows(review.DropCandidates, false),
		Unconfirmed:    ideasview.Rows(review.Unconfirmed, false),
		StuckClaims:    ideasview.Rows(review.StuckClaims, false),
	}
	return toolResult{Text: ideaReviewText(review), Structured: out}, nil
}

// ideaReviewText is the compact text form: one heading per non-empty section.
// The labels are the CLI's (`brain idea review`) in lower case.
func ideaReviewText(review IdeaReview) string {
	sections := []struct {
		label string
		ideas []domain.Idea
	}{
		{"overdue", review.Overdue},
		{fmt.Sprintf("stale %d+ days", review.StaleDays), review.Stale},
		{"undated", review.Undated},
		{fmt.Sprintf("old someday %d+ days", app.IdeaReviewSomedayDays), review.OldSomeday},
		{"from agents, to accept or drop", review.FromAgents},
		{fmt.Sprintf("drop candidates, untouched %d+ days", app.IdeaDeferredDropDays), review.DropCandidates},
		{"done by agents, unconfirmed", review.Unconfirmed},
		{"stuck claims", review.StuckClaims},
	}
	var lines []string
	for _, section := range sections {
		if len(section.ideas) == 0 {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s (%d)", section.label, len(section.ideas)))
		for _, idea := range section.ideas {
			lines = append(lines, ideaLine(idea, time.Now()))
		}
	}
	if len(review.Problems) > 0 {
		lines = append(lines, fmt.Sprintf("problems: %d (resolve in git)", len(review.Problems)))
	}
	if len(lines) == 0 {
		return "nothing to review"
	}
	return strings.Join(lines, "\n")
}

// ideaWriteResult renders a mutating action: the idea row with its body and how
// the project was chosen. An id-addressed write reports explicit, matching the
// CLI.
func ideaWriteResult(result IdeaWrite) toolResult {
	source := result.ProjectSource
	if source == "" {
		source = app.IdeaProjectExplicit
	}
	return toolResult{
		Text:       ideaText(result.Idea, true),
		Structured: ideaWriteOutput{Idea: ideasview.RowOf(result.Idea, true), ProjectSource: source},
	}
}

// ideaGetOutput is one idea with its body.
type ideaGetOutput struct {
	Idea ideasview.Row `json:"idea"`
}

// ideaWriteOutput is a mutated idea plus how its project was chosen.
type ideaWriteOutput struct {
	Idea          ideasview.Row `json:"idea"`
	ProjectSource string        `json:"project_source"`
}

// ideaListOutput is a filtered listing.
type ideaListOutput struct {
	Ideas    []ideasview.Row `json:"ideas"`
	Problems []IdeaProblem   `json:"problems"`
	Total    int             `json:"total"`
}

// ideaBriefOutput is the shared session block.
type ideaBriefOutput struct {
	Text     string          `json:"text"`
	Ideas    []ideasview.Row `json:"ideas"`
	Open     int             `json:"open"`
	DueToday int             `json:"due_today"`
	Muted    bool            `json:"muted"`
}

// ideaTrashOutput is the reversible remove result.
type ideaTrashOutput struct {
	ID      string `json:"id"`
	Trashed bool   `json:"trashed"`
}

// ideaText renders one idea for the text channel. The body is included where
// the contract includes it.
func ideaText(idea domain.Idea, withBody bool) string {
	text := ideaLine(idea, time.Now())
	if withBody && strings.TrimSpace(idea.Body) != "" {
		text += "\n" + idea.Body
	}
	return text
}

// ideaLine renders marker, due or priority chip, title and project through the
// shared app formatter.
func ideaLine(idea domain.Idea, now time.Time) string {
	return app.IdeaItemLine(idea, now)
}

// ideaDue parses the mutually exclusive due arguments of add.
func ideaDue(dueAt, dueDate *string) (*time.Time, string, error) {
	if dueAt != nil && strings.TrimSpace(*dueAt) == "" {
		return nil, "", refusalInvalid("due_at must not be empty; omit it for no due")
	}
	if dueDate != nil && strings.TrimSpace(*dueDate) == "" {
		return nil, "", refusalInvalid("due_date must not be empty; omit it for no due")
	}
	atText := optionalString(dueAt)
	dateText := optionalString(dueDate)
	if atText != "" && dateText != "" {
		return nil, "", refusalInvalid("due_at and due_date are mutually exclusive")
	}
	at, err := parseIdeaInstant("due_at", atText)
	if err != nil {
		return nil, "", err
	}
	if dateText != "" {
		if err := validateIdeaDate(dateText); err != nil {
			return nil, "", err
		}
	}
	return at, dateText, nil
}

// ideaUpdateDue parses the due fields of update. clear:["due"] is the only way
// to remove a due; setting one replaces the other in the app.
func ideaUpdateDue(args ideaArgs) (*time.Time, *string, bool, error) {
	clearDue, _, _, err := ideaClear(args.Clear)
	if err != nil {
		return nil, nil, false, err
	}
	if args.DueAt != nil && strings.TrimSpace(*args.DueAt) == "" {
		return nil, nil, false, refusalInvalid("due_at must not be empty; use clear:[\"due\"]")
	}
	if args.DueDate != nil && strings.TrimSpace(*args.DueDate) == "" {
		return nil, nil, false, refusalInvalid("due_date must not be empty; use clear:[\"due\"]")
	}
	atText := optionalString(args.DueAt)
	dateText := optionalString(args.DueDate)
	if atText != "" && dateText != "" {
		return nil, nil, false, refusalInvalid("due_at and due_date are mutually exclusive")
	}
	if clearDue && (atText != "" || dateText != "") {
		return nil, nil, false, refusalInvalid("clear \"due\" and due_at/due_date are mutually exclusive")
	}
	at, err := parseIdeaInstant("due_at", atText)
	if err != nil {
		return nil, nil, false, err
	}
	var date *string
	if dateText != "" {
		if err := validateIdeaDate(dateText); err != nil {
			return nil, nil, false, err
		}
		date = &dateText
	}
	return at, date, clearDue, nil
}

// ideaClear validates the clear list and returns its three flags.
func ideaClear(values []string) (due, reminder, tags bool, err error) {
	for _, value := range values {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "due":
			due = true
		case "reminder":
			reminder = true
		case "tags":
			tags = true
		default:
			return false, false, false, refusalInvalidf("unknown clear %q (due, reminder, tags)", value)
		}
	}
	return due, reminder, tags, nil
}

// ideaStatuses validates a list status filter.
func ideaStatuses(values []string) ([]string, error) {
	out := make([]string, 0, len(values))
	for _, value := range values {
		status := strings.ToLower(strings.TrimSpace(value))
		if status == "" {
			continue
		}
		if !domain.IdeaStatus(status).Valid() {
			return nil, refusalInvalidf("unknown status %q (%s)", value, strings.Join(ideaStatusNames, ", "))
		}
		out = append(out, status)
	}
	return out, nil
}

func checkIdeaStatus(status *string) error {
	value := optionalString(status)
	if value == "" {
		return nil
	}
	if !domain.IdeaStatus(strings.ToLower(value)).Valid() {
		return refusalInvalidf("unknown status %q (%s)", value, strings.Join(ideaStatusNames, ", "))
	}
	return nil
}

func checkIdeaPriority(priority *string) error {
	value := optionalString(priority)
	if value == "" {
		return nil
	}
	if !domain.IdeaPriority(strings.ToLower(value)).Valid() {
		return refusalInvalidf("unknown priority %q (%s)", value, strings.Join(ideaPriorityNames, ", "))
	}
	return nil
}

// ideaTags distinguishes an omitted tags property from an explicit empty list.
func ideaTags(values []string) *[]string {
	if values == nil {
		return nil
	}
	tags := append([]string(nil), values...)
	return &tags
}

// ideaSource maps the source object of add.
func ideaSource(source *ideaSourceArgs) *domain.IdeaSource {
	if source == nil {
		return nil
	}
	return &domain.IdeaSource{Type: source.Type, ID: source.ID, Harness: source.Harness}
}

// ideaSourceWithHarness maps the optional top-level harness of add onto the
// idea source. It only fills a source the caller sent: an idea without a source
// stays without one, and a source.harness that disagrees is refused rather than
// silently overwritten.
func ideaSourceWithHarness(source *domain.IdeaSource, harness string) (*domain.IdeaSource, error) {
	if source == nil || harness == "" {
		return source, nil
	}
	if source.Harness != "" && source.Harness != harness {
		return nil, refusalInvalidf("harness %q and source.harness %q disagree; send one of them", harness, source.Harness)
	}
	source.Harness = harness
	return source, nil
}

// optionalString dereferences an optional argument; nil and empty both mean
// "not provided".
func optionalString(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

// optionalRaw dereferences an optional text field without trimming it: a body
// keeps its leading and trailing whitespace.
func optionalRaw(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// parseIdeaInstant parses an RFC3339 timestamp with an offset.
func parseIdeaInstant(field, value string) (*time.Time, error) {
	if value == "" {
		return nil, nil
	}
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil, refusalInvalid(field + " must be RFC3339 with an offset, for example 2026-11-27T18:00:00+03:00")
	}
	return &at, nil
}

func validateIdeaDate(value string) error {
	if _, err := time.Parse(domain.IdeaDateLayout, value); err != nil {
		return refusalInvalidf("due_date %q is not a %s date", value, domain.IdeaDateLayout)
	}
	return nil
}

// ideaBriefScope resolves the brief scope under the read policy. A limited
// server may not answer a global brief (scope=all), because the global counts
// would name projects the caller cannot read; it must ask for one project with
// scope=current. selector is resolved and checked like any other read.
func (s *Server) ideaBriefScope(ctx context.Context, selector, scope string) (string, string, error) {
	if scope == app.IdeaBriefScopeCurrent {
		projectID, err := s.optionalProject(ctx, selector)
		if err != nil {
			return "", "", err
		}
		return projectID, app.IdeaBriefScopeCurrent, nil
	}
	if len(s.policy.Projects) > 0 {
		return "", "", refusalInvalidf(
			"scope=all is not available: this server is limited to %s; pass scope=current (and optionally project)",
			s.policy.projectList())
	}
	if selector != "" {
		target, err := s.resolveTarget(ctx, selector)
		if err != nil {
			return "", "", err
		}
		return target.ID, app.IdeaBriefScopeAll, nil
	}
	return "", app.IdeaBriefScopeAll, nil
}

// ideaAddProject resolves the project an add will actually write and enforces
// both the allowlist and the write scope on it. The resolved id is passed to
// the backend, so the app never falls back to a project the policy did not see:
// an explicit selector resolves itself; an omitted selector uses the server's
// default project; without one, the app's personal fallback is resolved first.
func (s *Server) ideaAddProject(ctx context.Context, selector string) (string, error) {
	if selector != "" {
		target, err := s.writeTarget(ctx, selector)
		if err != nil {
			return "", err
		}
		return target.ID, nil
	}
	if defaultProject := strings.TrimSpace(s.policy.DefaultProject); defaultProject != "" {
		target, err := s.resolveTarget(ctx, defaultProject)
		if err != nil {
			return "", err
		}
		if err := s.policy.checkWrite(target.ID); err != nil {
			return "", err
		}
		return target.ID, nil
	}
	target, err := s.resolveTarget(ctx, "personal")
	if err != nil {
		return "", err
	}
	if err := s.policy.checkWrite(target.ID); err != nil {
		return "", err
	}
	return target.ID, nil
}

// checkIdeaLiveWrite resolves the idea first and enforces both the read
// allowlist and the write scope on its stored project. The id is global, so
// the idea itself supplies the project a selector would otherwise name.
func (s *Server) checkIdeaLiveWrite(ctx context.Context, backend IdeaBackend, id string) (domain.Idea, error) {
	idea, err := backend.GetIdea(ctx, id)
	if err != nil {
		return domain.Idea{}, ideaError(err)
	}
	if err := s.policy.checkProject(idea.ProjectID); err != nil {
		return domain.Idea{}, err
	}
	if err := s.policy.checkWrite(idea.ProjectID); err != nil {
		return domain.Idea{}, err
	}
	return idea, nil
}

// ideaError maps idea failures to the documented refusals. An unknown id is a
// NOT_FOUND that points at brain_idea, never a silent empty result.
func ideaError(err error) error {
	if errors.Is(err, domain.ErrNotFound) {
		return &RefusalError{Refusal: Refusal{
			Code:       RefusalNotFound,
			Message:    err.Error(),
			TryInstead: "brain_idea(action=list) shows ids; brain_idea(action=add) captures a new one",
		}}
	}
	return err
}

// withIdeaAttribution documents session_id and harness of brain_idea: start,
// release and defer require session_id; the other write actions accept it.
func withIdeaAttribution(properties map[string]any, harnessDescription string) map[string]any {
	properties = withOptionalAttribution(properties, harnessDescription)
	properties["session_id"] = stringProp("Session id printed by the session-start context (write actions; at most 256 bytes). Required for start, release and defer; accepted and validated on the other write actions.")
	return properties
}
