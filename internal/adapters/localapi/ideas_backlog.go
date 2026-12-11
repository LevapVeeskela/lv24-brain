package localapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
)

// IdeaBacklogService is the backlog surface of the ideas routes (S9 WP4a):
// the plan view and the owner's start, release, confirm and accept. *app.App
// satisfies it; an IdeaService without it answers these routes as
// unavailable. The local API caller is the owner (S9 D8): every call runs
// with the zero app.IdeaActor, and no route accepts session fields.
type IdeaBacklogService interface {
	IdeaPlan(context.Context, app.IdeaPlanOptions) (app.IdeaPlan, error)
	StartIdea(context.Context, app.IdeaStartInput) (app.IdeaStartResult, error)
	ReleaseIdea(context.Context, app.IdeaReleaseInput) (domain.Idea, error)
	ConfirmIdeas(context.Context, app.IdeaOwnerBatchInput) (app.IdeaOwnerBatchResult, error)
	AcceptIdeas(context.Context, app.IdeaOwnerBatchInput) (app.IdeaOwnerBatchResult, error)
}

// The agent wires *app.App as the idea service; it must keep serving the
// backlog routes.
var _ IdeaBacklogService = (*app.App)(nil)

// ideaStartRequest is POST /v1/ideas/{id}/start. An unknown field (session_id,
// harness) is invalid_json: nobody acts as an agent through the local API.
type ideaStartRequest struct {
	TakeOver bool `json:"take_over"`
}

// ideaEmptyRequest is the body of release and the single confirm and accept:
// an empty object. Any field is invalid_json.
type ideaEmptyRequest struct{}

// ideaOwnerBatchRequest is POST /v1/ideas/confirm and /v1/ideas/accept: ids,
// or every eligible idea of one project with all.
type ideaOwnerBatchRequest struct {
	IDs     []string `json:"ids"`
	All     bool     `json:"all"`
	Project string   `json:"project"`
}

// ideaStartResponse is {idea, previous_claim}; previous_claim is the claim a
// take-over replaced, absent when there was none.
type ideaStartResponse struct {
	Idea          ideasview.Row    `json:"idea"`
	PreviousClaim *ideasview.Claim `json:"previous_claim,omitempty"`
}

func (h *Handler) ideaBacklog(w http.ResponseWriter) (IdeaBacklogService, bool) {
	if h.opts.Ideas == nil {
		unavailable(w)
		return nil, false
	}
	backlog, ok := h.opts.Ideas.(IdeaBacklogService)
	if !ok {
		unavailable(w)
		return nil, false
	}
	return backlog, true
}

// ideasPlan serves GET /v1/ideas/plan?project=: the `brain plan --json` view.
func (h *Handler) ideasPlan(w http.ResponseWriter, r *http.Request) {
	backlog, ok := h.ideaBacklog(w)
	if !ok || !method(w, r, http.MethodGet) {
		return
	}
	// The local API has no working directory: the project is required here.
	project := queryText(r, "project")
	if project == "" {
		writeError(w, http.StatusBadRequest, "validation", "project is required")
		return
	}
	plan, err := backlog.IdeaPlan(r.Context(), app.IdeaPlanOptions{ProjectID: project})
	if err != nil {
		h.writeIdeaBacklogError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ideasview.PlanOf(plan))
}

// startIdea is the owner taking an idea: an owner claim without a session.
// A live claim of an agent is 409 conflict naming the holder unless
// take_over is true.
func (h *Handler) startIdea(w http.ResponseWriter, r *http.Request, id string) {
	backlog, ok := h.ideaBacklog(w)
	if !ok {
		return
	}
	var body ideaStartRequest
	if !h.decode(w, r, &body) {
		return
	}
	result, err := backlog.StartIdea(r.Context(), app.IdeaStartInput{ID: id, TakeOver: body.TakeOver})
	if err != nil {
		h.writeIdeaBacklogError(w, err)
		return
	}
	response := ideaStartResponse{Idea: ideasview.RowOf(result.Idea, true)}
	if result.Previous != nil {
		response.PreviousClaim = ideasview.ClaimOf(result.Previous)
	}
	writeJSON(w, http.StatusOK, response)
}

// releaseIdea is the owner releasing any claim, also a live one; the status
// goes back to the claim's from (open or someday).
func (h *Handler) releaseIdea(w http.ResponseWriter, r *http.Request, id string) {
	backlog, ok := h.ideaBacklog(w)
	if !ok {
		return
	}
	var body ideaEmptyRequest
	if !h.decode(w, r, &body) {
		return
	}
	idea, err := backlog.ReleaseIdea(r.Context(), app.IdeaReleaseInput{ID: id})
	if err != nil {
		h.writeIdeaBacklogError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ideasview.Show{Idea: ideasview.RowOf(idea, true)})
}

// ownerAction is confirm or accept: the batch use case, and the state a
// single route treats as already done (idempotent 200).
type ownerAction struct {
	run  func(IdeaBacklogService, context.Context, app.IdeaOwnerBatchInput) (app.IdeaOwnerBatchResult, error)
	done func(domain.Idea) bool
}

var ideaOwnerActions = map[string]ownerAction{
	"confirm": {
		run: IdeaBacklogService.ConfirmIdeas,
		// A done idea with no agent completion to confirm, or one already
		// confirmed, is the target state.
		done: func(idea domain.Idea) bool {
			return idea.Status == domain.IdeaDone && !idea.AwaitingConfirmation()
		},
	},
	"accept": {
		run: IdeaBacklogService.AcceptIdeas,
		// A reviewed idea (or one the owner wrote) has nothing to accept.
		done: func(idea domain.Idea) bool { return !idea.Provenance.NeedsReview() },
	},
}

// ideaSkipProtected is the bulk skip reason of an idea in a protected project.
const ideaSkipProtected = "protected"

// ownerIdea serves POST /v1/ideas/{id}/confirm|accept: one id. A second call
// on an idea already in the target state is 200 with the idea unchanged; an
// idea that cannot reach it (confirm of an idea that is not done, accept of a
// done or dropped one) is 400 validation with the reason; an idea of a
// protected project is 403 forbidden.
func (h *Handler) ownerIdea(w http.ResponseWriter, r *http.Request, id, name string) {
	backlog, ok := h.ideaBacklog(w)
	if !ok {
		return
	}
	var body ideaEmptyRequest
	if !h.decode(w, r, &body) {
		return
	}
	action := ideaOwnerActions[name]
	result, err := action.run(backlog, r.Context(), app.IdeaOwnerBatchInput{IDs: []string{id}})
	if err != nil {
		h.writeIdeaBacklogError(w, err)
		return
	}
	if len(result.Changed) == 1 {
		writeJSON(w, http.StatusOK, ideasview.Show{Idea: ideasview.RowOf(result.Changed[0], true)})
		return
	}
	idea, err := h.opts.Ideas.GetIdea(r.Context(), id)
	if err != nil {
		h.writeIdeaBacklogError(w, err)
		return
	}
	if !action.done(idea) {
		reason := "not eligible"
		if len(result.Skipped) == 1 {
			reason = result.Skipped[0].Reason
		}
		// The bulk use case skips a protected idea; one id stays a refusal.
		if reason == ideaSkipProtected {
			h.writeIdeaBacklogError(w, domain.NewProtectedProjectError(idea.ProjectID))
			return
		}
		writeError(w, http.StatusBadRequest, "validation", h.redact("idea "+idea.ID+": "+reason))
		return
	}
	writeJSON(w, http.StatusOK, ideasview.Show{Idea: ideasview.RowOf(idea, true)})
}

// ownerIdeas serves POST /v1/ideas/confirm|accept: {ids} or {project, all}.
// The call is not all-or-nothing: ineligible, unknown and protected ids are
// listed under skipped with the reason; all over a protected project is 403
// before anything is written.
func (h *Handler) ownerIdeas(w http.ResponseWriter, r *http.Request, name string) {
	backlog, ok := h.ideaBacklog(w)
	if !ok || !method(w, r, http.MethodPost) {
		return
	}
	var body ideaOwnerBatchRequest
	if !h.decode(w, r, &body) {
		return
	}
	if body.All && len(body.IDs) > 0 || !body.All && len(body.IDs) == 0 {
		writeError(w, http.StatusBadRequest, "validation", name+" takes ids or {project, all: true}, not both and not neither")
		return
	}
	if !body.All && body.Project != "" {
		writeError(w, http.StatusBadRequest, "validation", "project goes with all: true; ids are global")
		return
	}
	result, err := ideaOwnerActions[name].run(backlog, r.Context(), app.IdeaOwnerBatchInput{
		IDs: body.IDs, All: body.All, ProjectID: body.Project,
	})
	if err != nil {
		h.writeIdeaBacklogError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ideasview.OwnerBatchOf(result))
}

// writeIdeaBacklogError adds the claim conflict, whose message names the
// holder, to the idea error mapping.
func (h *Handler) writeIdeaBacklogError(w http.ResponseWriter, err error) {
	var conflict *app.IdeaClaimConflictError
	if errors.As(err, &conflict) {
		writeError(w, http.StatusConflict, "conflict", h.redact(err.Error()))
		return
	}
	h.writeIdeaError(w, err)
}
