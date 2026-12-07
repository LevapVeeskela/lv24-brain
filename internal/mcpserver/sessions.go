package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
	"github.com/levapveeskela/lv24-brain/internal/sessionsview"
)

// Session list limits of the MCP surface. One answer stays small and the
// caller follows next_cursor.
const (
	sessionDefaultListLimit = 20
	sessionMaxListLimit     = 100
)

// sessionActions are the actions of brain_session; all of them read.
var sessionActions = []string{"list", "get", "current"}

// SessionListQuery narrows brain_session(action=list). ProjectID is resolved
// and allowlist-checked; empty lists every project the policy serves.
type SessionListQuery struct {
	ProjectID string
	Harness   string
	Machine   string
	Status    string
	Since     time.Time
	Limit     int
	Cursor    string
}

// SessionProblem is one session file the store skipped.
type SessionProblem = ideasview.Problem

// SessionList is one page of sessions. Total counts every match before paging.
type SessionList struct {
	Sessions   []domain.Session
	Problems   []SessionProblem
	Total      int
	NextCursor string
}

// SessionBackend is implemented by backends that serve session records. It
// never returns event text: the event log is not part of the MCP surface.
type SessionBackend interface {
	ListSessions(ctx context.Context, in SessionListQuery) (SessionList, error)
	GetSession(ctx context.Context, id string) (domain.Session, error)
	// CurrentSession returns the latest open session of the project on this
	// machine; found is false when there is none.
	CurrentSession(ctx context.Context, projectID string) (session domain.Session, found bool, err error)
}

// sessionArgs is one brain_session request.
type sessionArgs struct {
	Action  string `json:"action"`
	ID      string `json:"id"`
	Project string `json:"project"`
	Harness string `json:"harness"`
	Machine string `json:"machine"`
	Status  string `json:"status"`
	Since   string `json:"since"`
	Limit   int    `json:"limit"`
	Cursor  string `json:"cursor"`
}

func (s *Server) sessionTool() tool {
	return tool{
		Name:        "brain_session",
		Annotations: readOnlyAnnotations("Read work sessions"),
		Description: "Hooked work sessions recorded by brain session hooks: harness, machine, time range, git range, " +
			"counters and end reason. Actions: list (filters: project, harness, machine, status, since), get (one " +
			"session by id, with its summary), current (the open session of the project on this machine; " +
			"empty when there is none). Read-only; never returns prompt or tool text from the event log.",
		InputSchema: objectSchema([]string{"action"}, map[string]any{
			"action":  enumProp("Action to run.", sessionActions),
			"id":      stringProp("Session id, ses-YYYY-MM-DD-<harness>-<key> (get)."),
			"project": stringProp("Project id, alias or checkout path (list, current). current defaults to the project of the working directory."),
			"harness": stringProp("Keep sessions of this harness, for example claude (list)."),
			"machine": stringProp("Keep sessions of this machine id or machine name (list)."),
			"status":  enumProp("Keep sessions with this status (list).", []string{"open", "closed", "abandoned"}),
			"since":   stringProp("Keep sessions started since: a duration (24h, 7d), a date or an RFC3339 time (list)."),
			"limit":   intProp("Page size for list, default 20, max 100.", 0),
			"cursor":  stringProp("next_cursor of the previous list page (list)."),
		}),
		OutputSchema: sessionOutputSchema(),
		Limits:       map[string]int{"list_limit": sessionMaxListLimit},
		run:          s.session,
	}
}

// sessionOutputSchema is the envelope of every action.
func sessionOutputSchema() map[string]any {
	row := objectProp("Session row in the snake_case shape; list rows omit the summary.")
	return outputObject(map[string]any{
		"session":     row,
		"sessions":    arrayProp("Session rows, without summaries.", row),
		"found":       boolProp("current: whether an open session exists."),
		"problems":    arrayProp("Session files the store skipped (path, kind, reason).", objectProp("One problem row.")),
		"total":       intProp("Matches before paging.", 0),
		"next_cursor": stringProp("Pass as cursor for the next page; empty on the last page."),
	})
}

// session dispatches one brain_session call.
func (s *Server) session(ctx context.Context, raw json.RawMessage) (toolResult, error) {
	var args sessionArgs
	if err := decodeArgs(raw, &args); err != nil {
		return toolResult{}, err
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	if action == "" {
		return toolResult{}, refusalInvalid("action is required (" + strings.Join(sessionActions, ", ") + ")")
	}
	backend, ok := s.backend.(SessionBackend)
	if !ok {
		return toolResult{}, unsupportedBackend("brain_session", "brain session list in a shell")
	}
	switch action {
	case "list":
		return s.sessionList(ctx, backend, args)
	case "get":
		return s.sessionGet(ctx, backend, args)
	case "current":
		return s.sessionCurrent(ctx, backend, args)
	default:
		return toolResult{}, refusalInvalidf("unknown action %q (%s)", action, strings.Join(sessionActions, ", "))
	}
}

func (s *Server) sessionList(ctx context.Context, backend SessionBackend, args sessionArgs) (toolResult, error) {
	limit := args.Limit
	if limit == 0 {
		limit = sessionDefaultListLimit
	}
	if limit < 0 || limit > sessionMaxListLimit {
		return toolResult{}, refusalInvalidf("limit must be between 1 and %d", sessionMaxListLimit)
	}
	status := strings.ToLower(strings.TrimSpace(args.Status))
	if status != "" && !domain.SessionStatus(status).Valid() {
		return toolResult{}, refusalInvalidf("status must be open, closed or abandoned, got %q", status)
	}
	since, err := domain.ParseSince(args.Since, time.Now())
	if err != nil {
		return toolResult{}, refusalInvalid(err.Error())
	}
	projectID, err := s.optionalProject(ctx, args.Project)
	if err != nil {
		return toolResult{}, err
	}
	list, err := backend.ListSessions(ctx, SessionListQuery{
		ProjectID: projectID, Harness: strings.TrimSpace(args.Harness), Machine: strings.TrimSpace(args.Machine),
		Status: status, Since: since, Limit: limit, Cursor: strings.TrimSpace(args.Cursor),
	})
	if err != nil {
		return toolResult{}, sessionError(err)
	}
	sessions := list.Sessions
	if len(sessions) > limit {
		sessions = sessions[:limit]
	}
	problems := list.Problems
	if problems == nil {
		problems = []SessionProblem{}
	}
	text := fmt.Sprintf("%d session(s)", list.Total)
	for _, session := range sessions {
		text += "\n" + sessionLine(session)
	}
	if len(problems) > 0 {
		text += fmt.Sprintf("\nproblems: %d (resolve in git)", len(problems))
	}
	return toolResult{Text: text, Structured: sessionListOutput{
		Sessions: sessionsview.Rows(sessions), Problems: problems, Total: list.Total, NextCursor: list.NextCursor,
	}}, nil
}

func (s *Server) sessionGet(ctx context.Context, backend SessionBackend, args sessionArgs) (toolResult, error) {
	id, err := requireText("id", args.ID)
	if err != nil {
		return toolResult{}, err
	}
	if !domain.IsSessionID(id) {
		return toolResult{}, refusalInvalidf("%q is not a session id (ses-YYYY-MM-DD-<harness>-<key>)", id)
	}
	session, err := backend.GetSession(ctx, id)
	if err != nil {
		return toolResult{}, sessionError(err)
	}
	// The id is global, so the stored project is what the read policy checks.
	if err := s.policy.checkProject(session.ProjectID); err != nil {
		return toolResult{}, err
	}
	return sessionDetailResult(session), nil
}

func (s *Server) sessionCurrent(ctx context.Context, backend SessionBackend, args sessionArgs) (toolResult, error) {
	selector := strings.TrimSpace(args.Project)
	if selector == "" {
		selector = strings.TrimSpace(s.policy.DefaultProject)
	}
	projectID, err := s.optionalProject(ctx, selector)
	if err != nil {
		return toolResult{}, err
	}
	if projectID == "" {
		return toolResult{}, refusalInvalid("project is required: pass project, or start the server in a project checkout")
	}
	session, found, err := backend.CurrentSession(ctx, projectID)
	if err != nil {
		return toolResult{}, sessionError(err)
	}
	if !found {
		return toolResult{Text: "no open session of " + projectID + " on this machine",
			Structured: sessionCurrentOutput{Found: false}}, nil
	}
	row := sessionsview.RowOf(session, true)
	return toolResult{Text: sessionLine(session), Structured: sessionCurrentOutput{Found: true, Session: &row}}, nil
}

// sessionDetailResult renders one session with its summary and counters.
func sessionDetailResult(session domain.Session) toolResult {
	text := sessionLine(session)
	if session.Outcome != "" {
		text += "\noutcome: " + session.Outcome
	}
	if session.OutcomeNote != "" {
		text += "\noutcome note: " + session.OutcomeNote
	}
	if strings.TrimSpace(session.Summary) != "" {
		text += "\n" + session.Summary
	}
	return toolResult{Text: text, Structured: sessionsview.Write{Session: sessionsview.RowOf(session, true)}}
}

// sessionLine renders id, status, harness, machine, start and counters.
func sessionLine(session domain.Session) string {
	return fmt.Sprintf("%s [%s] %s on %s, started %s (%s; prompts %d, tools %d, errors %d)",
		session.ID, session.Status, session.Harness, session.Machine,
		session.StartedAt.UTC().Format(time.RFC3339), session.ProjectID,
		session.Counters.Prompts, session.Counters.ToolCalls, session.Counters.ToolErrors)
}

// sessionListOutput is one page of sessions.
type sessionListOutput struct {
	Sessions   []sessionsview.Row `json:"sessions"`
	Problems   []SessionProblem   `json:"problems"`
	Total      int                `json:"total"`
	NextCursor string             `json:"next_cursor"`
}

// sessionCurrentOutput is the current-session answer; session is absent when
// found is false.
type sessionCurrentOutput struct {
	Found   bool              `json:"found"`
	Session *sessionsview.Row `json:"session,omitempty"`
}

// sessionError adds the next step to a not-found; server mode's
// ErrUnsupported and every other error keep the shared mapping.
func sessionError(err error) error {
	if errors.Is(err, domain.ErrNotFound) {
		return &RefusalError{Refusal: Refusal{
			Code:       RefusalNotFound,
			Message:    err.Error(),
			TryInstead: "brain_session(action=list) shows session ids",
		}}
	}
	return err
}
