package httpapi

import (
	"errors"
	"net/http"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// maxTakeawaySessionAliases bounds the work sessions one native id with a
// harness resolves to (one per machine and user that ran it); past it the
// newest 50 count, and older work-session ids of that native id are not
// matched (documented in the OpenAPI parameter and deploy.md).
const maxTakeawaySessionAliases = 50

// takeawaySessionAliases resolves the other stored forms of the session the
// takeaway listing filters by. A takeaway stores its first producing session
// as the work-session id when the engine knew the session, else as the
// harness's native id, so one session has two forms:
//   - a work-session id (ses-...) also matches the native id of that session
//     with its harness;
//   - a native id with harness also matches the work-session ids of the
//     sessions with that native id and harness.
//
// Only sessions the caller may read count, under the rules of
// GET /v1/sessions/{id}; an unreadable or unknown session adds nothing, so
// the answer does not tell them apart. Reading another user's private session
// writes its access-audit row (and needs X-Access-Reason like that read). It
// returns false after writing the error.
func (a *API) takeawaySessionAliases(w http.ResponseWriter, r *http.Request, filter *ports.ServerTakeawayFilter, view accessView) bool {
	if filter.Session == "" {
		return true
	}
	sessions, err := a.takeawayFilterSessions(r, *filter)
	if err != nil {
		a.writeError(w, r, err)
		return false
	}
	principal, _ := principalFrom(r.Context())
	readable := make([]ports.WorkSession, 0, len(sessions))
	for _, session := range sessions {
		if sessionReadable(view, principal.User.ID, session) {
			readable = append(readable, session)
		}
	}
	if len(readable) == 0 {
		return true
	}
	action := privateReadList
	if domain.IsSessionID(filter.Session) {
		action = privateReadDetail
	}
	if !notePrivateReads(a, w, r, action, privateReadKindSession, readable, sessionAccess) {
		return false
	}
	for _, session := range readable {
		if domain.IsSessionID(filter.Session) {
			filter.SessionAliases = append(filter.SessionAliases, ports.TakeawaySessionMatch{Session: session.NativeID, Harness: session.Harness})
			continue
		}
		filter.SessionAliases = append(filter.SessionAliases, ports.TakeawaySessionMatch{Session: session.ID, Harness: session.Harness})
	}
	return true
}

// takeawayFilterSessions loads the work sessions of the filter's session
// value through the reader's filter: the session of a work-session id, or the
// sessions of a native id with harness. A native id without harness names no
// session.
func (a *API) takeawayFilterSessions(r *http.Request, filter ports.ServerTakeawayFilter) ([]ports.WorkSession, error) {
	if domain.IsSessionID(filter.Session) {
		session, err := a.store.GetWorkSession(r.Context(), filter.Session)
		if errors.Is(err, domain.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if filter.Harness != "" && session.Harness != filter.Harness {
			return nil, nil
		}
		return []ports.WorkSession{session}, nil
	}
	if filter.Harness == "" || domain.ValidateSessionHarness(filter.Harness) != nil {
		return nil, nil
	}
	// Like the work-session id above, the sessions come through the reader's
	// visibility filter and the caller's project view (sessionReadable in the
	// caller): not only the caller's own, so both forms follow one rule.
	principal, _ := principalFrom(r.Context())
	sessionFilter := ports.WorkSessionFilter{
		NativeID: filter.Session, Harness: filter.Harness, Limit: maxTakeawaySessionAliases,
		HiddenProjects: filter.Unreadable, Viewer: principal.User.ID,
	}
	if grant := grantFrom(r.Context()); grant.projectLimited() {
		sessionFilter.AllowedProjects = append([]string{}, grant.projects...)
	}
	return a.store.ListWorkSessions(r.Context(), sessionFilter)
}
