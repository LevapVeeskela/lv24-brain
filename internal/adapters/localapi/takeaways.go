package localapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
	"github.com/levapveeskela/lv24-brain/internal/takeawaysview"
)

// TakeawayService is the takeaway review surface the local API serves (spec
// S2 §7). The composition layer binds TakeawayFeedback to the machine-local
// session log so the voting session is resolved like the hooks resolve it.
type TakeawayService interface {
	ListTakeaways(context.Context, app.TakeawayListOptions) (app.TakeawayListResult, error)
	SetTakeawayStatus(context.Context, app.TakeawayStatusOptions) (app.TakeawayStatusResult, error)
	TakeawayFeedback(context.Context, app.TakeawayFeedbackOptions) (app.TakeawayFeedbackResult, error)
}

// takeawayStatusRequest is the POST /v1/takeaways/{id}/status body. The
// reviewer is never read from the body: the local API caller is a person.
type takeawayStatusRequest struct {
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Project string `json:"project"`
}

// takeawayFeedbackRequest is the POST /v1/takeaways/{id}/feedback body.
type takeawayFeedbackRequest struct {
	Helpful   *bool  `json:"helpful"`
	SessionID string `json:"session_id"`
	Harness   string `json:"harness"`
	Project   string `json:"project"`
}

// takeaways serves GET /v1/takeaways.
func (h *Handler) takeaways(w http.ResponseWriter, r *http.Request) {
	if h.opts.Takeaways == nil {
		unavailable(w)
		return
	}
	if !method(w, r, http.MethodGet) {
		return
	}
	limit, ok := h.queryLimit(w, r, app.DefaultTakeawayListLimit, app.MaxTakeawayListLimit)
	if !ok {
		return
	}
	includeGlobal, ok := h.queryFlag(w, r, "include_global")
	if !ok {
		return
	}
	project, ok := h.takeawayProject(w, r, queryText(r, "project"), false)
	if !ok {
		return
	}
	opts := app.TakeawayListOptions{ProjectID: project, IncludeGlobal: includeGlobal, Limit: limit}
	opts.Polarity, opts.Status, opts.Scope = takeawaysview.Filters(queryText(r, "polarity"),
		queryText(r, "status"), queryText(r, "scope"))
	result, err := h.opts.Takeaways.ListTakeaways(r.Context(), opts)
	if err != nil {
		h.writeTakeawayError(w, err)
		return
	}
	served := make([]domain.Takeaway, 0, len(result.Takeaways))
	for _, takeaway := range result.Takeaways {
		if takeaway.ProjectID == "" || h.projectAllowed(takeaway.ProjectID) {
			served = append(served, takeaway)
		}
	}
	writeJSON(w, http.StatusOK, takeawaysview.List{
		Takeaways: takeawaysview.Rows(served),
		Problems:  ideasview.Problems(h.opts.DataDir, result.Problems),
	})
}

// takeawayRoute serves POST /v1/takeaways/{id}/status and
// POST /v1/takeaways/{id}/feedback.
func (h *Handler) takeawayRoute(w http.ResponseWriter, r *http.Request, rest string) {
	if h.opts.Takeaways == nil {
		unavailable(w)
		return
	}
	parts, ok := pathParts(rest)
	if !ok || len(parts) != 2 || (parts[1] != "status" && parts[1] != "feedback") {
		writeError(w, http.StatusNotFound, "not_found", "endpoint not found")
		return
	}
	if !method(w, r, http.MethodPost) {
		return
	}
	if !domain.IsTakeawayID(parts[0]) {
		writeError(w, http.StatusBadRequest, "validation", "id is not a takeaway id")
		return
	}
	if parts[1] == "status" {
		h.takeawayStatus(w, r, parts[0])
		return
	}
	h.takeawayFeedback(w, r, parts[0])
}

// takeawayStatus accepts, rejects or retires a takeaway as a person.
func (h *Handler) takeawayStatus(w http.ResponseWriter, r *http.Request, id string) {
	var body takeawayStatusRequest
	if !h.decode(w, r, &body) {
		return
	}
	status := domain.TakeawayStatus(strings.ToLower(strings.TrimSpace(body.Status)))
	if status == "" {
		writeError(w, http.StatusBadRequest, "validation", "status is required: accepted, rejected or retired")
		return
	}
	project, ok := h.takeawayProject(w, r, body.Project, false)
	if !ok {
		return
	}
	result, err := h.opts.Takeaways.SetTakeawayStatus(r.Context(), app.TakeawayStatusOptions{
		ProjectID: project, ID: id, Status: status, Reason: body.Reason,
		// Trusted: the local API treats its caller as a person, like the
		// memo writes and the quarantine review of the desktop.
		Reviewer: domain.TakeawayReviewerHuman,
	})
	if err != nil && result.Takeaway.ID == "" {
		h.writeTakeawayError(w, err)
		return
	}
	out := takeawaysview.StatusOf(result)
	if err != nil {
		// The change is stored; a later step (the journal line) failed.
		out.Warning = h.redact("the status is stored but a later step failed: " + err.Error())
	}
	writeJSON(w, http.StatusOK, out)
}

// takeawayFeedback records one helpful or unhelpful vote.
func (h *Handler) takeawayFeedback(w http.ResponseWriter, r *http.Request, id string) {
	var body takeawayFeedbackRequest
	if !h.decode(w, r, &body) {
		return
	}
	if body.Helpful == nil {
		writeError(w, http.StatusBadRequest, "validation", "helpful is required: true or false")
		return
	}
	// The caller is a person, so the session pair is optional here; a vote
	// without it is not bounded by the per-session rule (agents vote through
	// brain_reflect or brain reflect feedback, which require the pair).
	session, harness := strings.TrimSpace(body.SessionID), strings.TrimSpace(body.Harness)
	if (session == "") != (harness == "") {
		writeError(w, http.StatusBadRequest, "validation", "pass session_id and harness together, or neither")
		return
	}
	project, ok := h.takeawayProject(w, r, body.Project, true)
	if !ok {
		return
	}
	result, err := h.opts.Takeaways.TakeawayFeedback(r.Context(), app.TakeawayFeedbackOptions{
		ReflectionSessionRef: app.ReflectionSessionRef{ProjectID: project, SessionID: session, Harness: harness},
		ID:                   id, Helpful: *body.Helpful,
	})
	if err != nil {
		h.writeTakeawayError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, takeawaysview.FeedbackOf(result))
}

// takeawayProject applies the project allowlist to a takeaway route's
// selector. Without an allowlist the selector passes through (the app
// resolves it); required refuses an empty one. A one-project allowlist binds
// an empty selector to that project; a wider one requires an allowed project.
func (h *Handler) takeawayProject(w http.ResponseWriter, r *http.Request, selector string, required bool) (string, bool) {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		switch {
		case len(h.opts.ProjectAllowlist) == 1:
			return h.opts.ProjectAllowlist[0], true
		case len(h.opts.ProjectAllowlist) > 1:
			writeError(w, http.StatusBadRequest, "validation",
				"project is required: this API is limited to several projects")
			return "", false
		case required:
			writeError(w, http.StatusBadRequest, "validation", "project is required")
			return "", false
		}
		return "", true
	}
	if len(h.opts.ProjectAllowlist) == 0 {
		return selector, true
	}
	if h.opts.Memory != nil {
		return h.resolveProjectID(w, r, selector)
	}
	if !h.projectAllowed(selector) {
		writeError(w, http.StatusBadRequest, "validation", "project is outside this API's allowed projects")
		return "", false
	}
	return selector, true
}

// writeTakeawayError maps the takeaway use-case errors onto the envelope. A
// stable takeaway or reflection code (invalid_transition, invalid_reviewer,
// not_accepted …) is a 400 validation error with the code in the additive
// reason field and at the start of the message; everything else maps like
// the other one-file-per-record routes.
func (h *Handler) writeTakeawayError(w http.ResponseWriter, err error) {
	if code, message, ok := takeawaysview.CodedMessage(err); ok && !errors.Is(err, domain.ErrNotFound) {
		writeJSON(w, http.StatusBadRequest, errorEnvelope{Error: apiError{
			Code: "validation", Reason: code, Message: h.redact(code + ": " + message),
		}})
		return
	}
	h.writeRecordFileError(w, err, "takeaway")
}
