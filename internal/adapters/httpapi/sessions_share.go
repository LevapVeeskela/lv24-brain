package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Sharing a work session (S4 §5): the share route of records, for sessions.
// The owner moves its own session between private and project; an admin
// (projects.manage) may set either on any session it can read, narrowing
// another user's included. Sessions are never org. Every change is audited
// with the old and new value.

// WorkSessionShareStore changes the visibility of a work session.
type WorkSessionShareStore interface {
	// ShareWorkSession applies ports.PlanWorkSessionShare under the
	// session's lock. It is not filtered by the reader: the HTTP layer
	// authorises first. A missing session is domain.ErrNotFound.
	ShareWorkSession(ctx context.Context, share ports.WorkSessionShare) (session ports.WorkSession, changed bool, err error)
}

// shareSessionRequest is the POST /v1/sessions/{id}/share body.
type shareSessionRequest struct {
	Visibility string `json:"visibility"`
	// ExpectedUpdatedAt makes the change a compare-and-swap.
	ExpectedUpdatedAt *time.Time `json:"expectedUpdatedAt,omitempty"`
}

// shareSessionResponse is the share result.
type shareSessionResponse struct {
	Session ports.WorkSession `json:"session"`
	Changed bool              `json:"changed"`
}

// shareSession is POST /v1/sessions/{id}/share. A session the caller cannot
// read is 404; one it can read but not share is 403.
func (a *API) shareSession(w http.ResponseWriter, r *http.Request) {
	id, ok := sessionPathID(w, r)
	if !ok {
		return
	}
	var body shareSessionRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	target, err := domain.ParseVisibility("visibility", body.Visibility)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if target != domain.VisibilityPrivate && target != domain.VisibilityProject {
		a.writeError(w, r, domain.NewValidationError("visibility", "is required: private or project (a session is never org)"))
		return
	}
	current, ok := a.loadShareableSession(w, r, id)
	if !ok || !a.allowSessionShare(w, r, current, target) {
		return
	}
	share := ports.WorkSessionShare{ID: id, Visibility: target, Now: a.cfg.Now().UTC()}
	if body.ExpectedUpdatedAt != nil {
		share.ExpectedUpdatedAt = body.ExpectedUpdatedAt.UTC()
	}
	stored, changed, err := a.store.ShareWorkSession(r.Context(), share)
	if err != nil {
		a.writeSessionError(w, r, err)
		return
	}
	if changed {
		from := current.Visibility.Effective()
		a.audit(r, "", SecurityEvent{
			Action:     AuditRecordVisibility,
			EntityKind: privateReadKindSession,
			EntityID:   id,
			Detail: map[string]any{
				"projectId": current.ProjectID, "ownerId": current.UserID,
				"from": string(from), "to": string(target), "widened": target.Wider(from),
			},
		})
	}
	// The caller read the session before the change: an admin's read of
	// another user's private session is audited as a write.
	if !notePrivateReads(a, w, r, privateReadWrite, privateReadKindSession, []ports.WorkSession{current}, sessionAccess) {
		return
	}
	writeJSON(w, http.StatusOK, shareSessionResponse{Session: stored, Changed: changed})
}

// loadShareableSession loads the session through the reader's filter and the
// project side of a read (sessionReadable); anything else is 404.
func (a *API) loadShareableSession(w http.ResponseWriter, r *http.Request, id string) (ports.WorkSession, bool) {
	session, err := a.store.GetWorkSession(r.Context(), id)
	if err != nil {
		a.writeSessionError(w, r, err)
		return ports.WorkSession{}, false
	}
	view, err := a.accessView(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return ports.WorkSession{}, false
	}
	principal, _ := principalFrom(r.Context())
	if !sessionReadable(view, principal.User.ID, session) {
		writeErrorCode(w, http.StatusNotFound, "not_found", sessionIDNotFoundMessage)
		return ports.WorkSession{}, false
	}
	return session, true
}

// allowSessionShare is allowShare of records for a session: an admin
// (projects.manage), or the owner with records.share_own and write access to
// the session's project. It writes 403 and returns false when refused.
func (a *API) allowSessionShare(w http.ResponseWriter, r *http.Request, current ports.WorkSession, target domain.Visibility) bool {
	ctx := r.Context()
	if !mayGiveVisibility(ctx, target) {
		writeErrorCode(w, http.StatusForbidden, "forbidden", "your role cannot give a session visibility "+string(target))
		return false
	}
	if callerCan(ctx, domain.CapManageProjects) {
		return true
	}
	principal, _ := principalFrom(ctx)
	if current.UserID != principal.User.ID {
		writeErrorCode(w, http.StatusForbidden, "forbidden", "only the session owner or an admin can change its visibility")
		return false
	}
	if !requireCapability(w, r, domain.CapShareOwn, "your role cannot share sessions") {
		return false
	}
	_, ok := a.requireProject(w, r, current.ProjectID, levelWrite)
	return ok
}
