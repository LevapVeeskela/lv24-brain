package localapi

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
	"github.com/levapveeskela/lv24-brain/internal/sessionsview"
)

// Session route bounds. Lists and event pages are always bounded; a cursor
// binds to the query it was issued for.
const (
	sessionListDefaultLimit   = 50
	sessionListMaxLimit       = 200
	sessionCursorScope        = "sessions"
	sessionEventsDefaultLimit = 200
	sessionEventsMaxLimit     = 1000
	sessionEventsCursorScope  = "session-events"
)

// SessionService is the read-only session surface the local API serves. List
// and get are the app methods; SessionEvents is bound to the event log of the
// data directory by the composition layer.
type SessionService interface {
	ListSessions(context.Context, app.SessionListOptions) (app.SessionListResult, error)
	GetSession(context.Context, string, string) (domain.Session, error)
	SessionEvents(context.Context, app.SessionEventsOptions) (app.SessionEventsResult, error)
}

// sessionPage is the GET /v1/sessions response.
type sessionPage struct {
	Items      []sessionsview.Row  `json:"items"`
	Total      int                 `json:"total"`
	NextCursor string              `json:"next_cursor,omitempty"`
	Problems   []ideasview.Problem `json:"problems"`
}

// sessionEventPage is the GET /v1/sessions/{id}/events response. The items
// hold only what the capture level of the session stored, redacted.
type sessionEventPage struct {
	SessionID  string                  `json:"session_id"`
	Capture    string                  `json:"capture"`
	Items      []sessionsview.EventRow `json:"items"`
	Total      int                     `json:"total"`
	NextCursor string                  `json:"next_cursor,omitempty"`
}

// sessions serves GET /v1/sessions.
func (h *Handler) sessions(w http.ResponseWriter, r *http.Request) {
	if h.opts.Sessions == nil {
		unavailable(w)
		return
	}
	if !method(w, r, http.MethodGet) {
		return
	}
	h.listSessions(w, r)
}

// sessionRoute serves GET /v1/sessions/{id} and GET /v1/sessions/{id}/events.
// The id is checked with domain.IsSessionID before the service builds a path.
func (h *Handler) sessionRoute(w http.ResponseWriter, r *http.Request, rest string) {
	if h.opts.Sessions == nil {
		unavailable(w)
		return
	}
	parts, ok := pathParts(rest)
	if !ok || len(parts) == 0 || len(parts) > 2 || (len(parts) == 2 && parts[1] != "events") {
		writeError(w, http.StatusNotFound, "not_found", "endpoint not found")
		return
	}
	if !method(w, r, http.MethodGet) {
		return
	}
	if !domain.IsSessionID(parts[0]) {
		writeError(w, http.StatusBadRequest, "validation", "id is not a session id")
		return
	}
	if len(parts) == 2 {
		h.sessionEvents(w, r, parts[0])
		return
	}
	h.getSession(w, r, parts[0])
}

// listSessions maps the contract filters onto ListSessions.
func (h *Handler) listSessions(w http.ResponseWriter, r *http.Request) {
	limit, ok := h.queryLimit(w, r, sessionListDefaultLimit, sessionListMaxLimit)
	if !ok {
		return
	}
	since, ok := h.querySince(w, r, "since")
	if !ok {
		return
	}
	project, ok := h.sessionProject(w, r)
	if !ok {
		return
	}
	opts := app.SessionListOptions{
		ProjectID: project,
		Harness:   queryText(r, "harness"),
		Machine:   queryText(r, "machine"),
		Status:    domain.SessionStatus(strings.ToLower(queryText(r, "status"))),
		Since:     since,
		Limit:     limit,
	}
	filter := filterFingerprint(sessionCursorScope, opts.ProjectID, opts.Harness, opts.Machine,
		string(opts.Status), queryText(r, "since"))
	offset, ok := decodeCursor(sessionCursorScope, queryText(r, "cursor"), filter)
	if !ok {
		writeError(w, http.StatusBadRequest, "validation", "cursor is not a cursor issued for this query")
		return
	}
	if offset > 0 {
		opts.Cursor = strconv.Itoa(offset)
	}
	result, err := h.opts.Sessions.ListSessions(r.Context(), opts)
	if err != nil {
		h.writeRecordFileError(w, err, "session")
		return
	}
	page := sessionPage{
		Items:    sessionsview.Rows(result.Sessions),
		Total:    result.Total,
		Problems: ideasview.Problems(h.opts.DataDir, result.Problems),
	}
	if next, err := strconv.Atoi(result.NextCursor); err == nil && next > 0 {
		page.NextCursor = encodeCursor(sessionCursorScope, next, filter)
	}
	writeJSON(w, http.StatusOK, page)
}

// getSession returns one session with its summary and counters, never event
// text.
func (h *Handler) getSession(w http.ResponseWriter, r *http.Request, id string) {
	project, ok := h.sessionProject(w, r)
	if !ok {
		return
	}
	session, err := h.opts.Sessions.GetSession(r.Context(), project, id)
	if err != nil {
		h.writeRecordFileError(w, err, "session")
		return
	}
	if !h.projectAllowed(session.ProjectID) {
		writeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	writeJSON(w, http.StatusOK, sessionsview.Write{Session: sessionsview.RowOf(session, true)})
}

// sessionEvents pages the machine-local event log of one session in append
// order.
func (h *Handler) sessionEvents(w http.ResponseWriter, r *http.Request, id string) {
	limit, ok := h.queryLimit(w, r, sessionEventsDefaultLimit, sessionEventsMaxLimit)
	if !ok {
		return
	}
	project, ok := h.sessionProject(w, r)
	if !ok {
		return
	}
	filter := filterFingerprint(sessionEventsCursorScope, id, project)
	offset, ok := decodeCursor(sessionEventsCursorScope, queryText(r, "cursor"), filter)
	if !ok {
		writeError(w, http.StatusBadRequest, "validation", "cursor is not a cursor issued for this query")
		return
	}
	result, err := h.opts.Sessions.SessionEvents(r.Context(), app.SessionEventsOptions{ProjectID: project, ID: id})
	if err != nil {
		h.writeRecordFileError(w, err, "session")
		return
	}
	if !h.projectAllowed(result.Session.ProjectID) {
		writeError(w, http.StatusNotFound, "not_found", "session not found")
		return
	}
	page := sessionEventPage{
		SessionID: result.Session.ID,
		Capture:   string(result.Session.Capture),
		Items:     []sessionsview.EventRow{},
		Total:     len(result.Events),
	}
	if offset < len(result.Events) {
		end := min(offset+limit, len(result.Events))
		page.Items = sessionsview.EventRows(result.Events[offset:end])
		if end < len(result.Events) {
			page.NextCursor = encodeCursor(sessionEventsCursorScope, end, filter)
		}
	}
	writeJSON(w, http.StatusOK, page)
}

// sessionProject resolves the optional project selector under the API's
// project allowlist. Without an allowlist the selector passes through (the
// app resolves it); a one-project allowlist binds to that project; a wider
// one requires an explicit, allowed project.
func (h *Handler) sessionProject(w http.ResponseWriter, r *http.Request) (string, bool) {
	project := queryText(r, "project")
	if len(h.opts.ProjectAllowlist) == 0 {
		return project, true
	}
	if project == "" {
		if len(h.opts.ProjectAllowlist) == 1 {
			return h.opts.ProjectAllowlist[0], true
		}
		writeError(w, http.StatusBadRequest, "validation",
			"project is required: this API is limited to several projects, so an all-projects read is not allowed")
		return "", false
	}
	if h.opts.Memory != nil {
		return h.resolveProjectID(w, r, project)
	}
	if !h.projectAllowed(project) {
		writeError(w, http.StatusBadRequest, "validation", "project is outside this API's allowed projects")
		return "", false
	}
	return project, true
}
