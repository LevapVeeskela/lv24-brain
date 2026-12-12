package httpapi

import (
	"errors"
	"net/http"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Error codes of disabling and enabling an account.
const (
	// cannotDisableSelfCode: an account never disables itself.
	cannotDisableSelfCode = "cannot_disable_self"
	// userDisabledCode: the target account is disabled, so the action
	// (minting a token for it) would produce a credential that refuses.
	userDisabledCode = "user_disabled"
)

// userStateRequest is the optional body of POST /v1/users/{id}/disable and
// /enable: revision pins the account revision the caller saw (zero or
// absent pins the revision the authorisation was decided on). A
// ?revision= query parameter, as on DELETE /v1/users/{id}, is the same.
type userStateRequest struct {
	Revision int64 `json:"revision"`
}

// disableUser serves POST /v1/users/{id}/disable.
func (a *API) disableUser(w http.ResponseWriter, r *http.Request) {
	a.setUserDisabled(w, r, true)
}

// enableUser serves POST /v1/users/{id}/enable.
func (a *API) enableUser(w http.ResponseWriter, r *http.Request) {
	a.setUserDisabled(w, r, false)
}

// setUserDisabled disables or enables the account in the path. The rule is
// the one of a role change of that account (canManageAccount: an admin
// manages members and viewers, a superadmin everyone), checked by the store
// with the account locked. Nobody changes their own state; the last enabled
// admin or superadmin cannot be disabled (409 last_admin / last_superadmin).
// The answer is the account; asking for its current state is a no-op 200.
func (a *API) setUserDisabled(w http.ResponseWriter, r *http.Request, disabled bool) {
	var body userStateRequest
	if err := a.decodeOptionalJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	principal, _ := principalFrom(r.Context())
	id := r.PathValue("id")
	if id == principal.User.ID {
		writeErrorCode(w, http.StatusForbidden, cannotDisableSelfCode, "you cannot disable or enable your own account")
		return
	}
	target, err := a.store.GetUser(r.Context(), id)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	var refused domain.Role
	if body.Revision == 0 {
		body.Revision = queryInt64(r, "revision")
	}
	result, err := a.store.SetUserDisabled(r.Context(), id, disabled, pinnedRevision(body.Revision, target.Revision),
		func(role domain.Role, _ bool) bool {
			refused = role
			return canManageAccount(r.Context(), role)
		})
	if errors.Is(err, domain.ErrForbidden) {
		refuseAccountChange(w, refused)
		return
	}
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if result.Changed {
		action := "enable"
		if disabled {
			action = "disable"
		}
		a.publish(result.Revision, "user", id, action)
	}
	writeJSON(w, http.StatusOK, result.User)
}
