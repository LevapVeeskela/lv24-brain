package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Download links of exports and of the audit CSV (0.34): the same
// single-use, short-lived, same-origin links as dataset downloads
// (datasets_links.go). The mint route is an ordinary bearer route that runs
// the checks of the direct route and keeps the request's query and access
// reason; the download route takes only ?link= and replays that request,
// as GET, through the same handler with the minting account's current
// role, so every check of the direct route runs again at download time.

const (
	exportLinkTarget   = "export"
	auditCSVLinkTarget = "audit_csv"
)

// linkAnswer is the answer of a mint route.
type linkAnswer struct {
	// URL is same-origin: the path and ?link=.
	URL       string    `json:"url"`
	Link      string    `json:"link"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// mintLink issues a link for target that replays r and answers 201. A
// machine-bound token gets none (downloads are user actions).
func (a *API) mintLink(w http.ResponseWriter, r *http.Request, prefix, target, path string) {
	if MachineFromContext(r.Context()) != "" {
		writeErrorCode(w, http.StatusForbidden, machineTokenForbiddenCode,
			"a machine-bound token cannot mint a download link; use a login session or an API token that is not bound to a machine")
		return
	}
	principal, _ := principalFrom(r.Context())
	replay := linkReplay{
		query: r.URL.RawQuery, reason: r.Header.Get(AccessReasonHeader), reasonEncoded: r.Header.Get(AccessReasonEncodedHeader),
	}
	link, expires, err := a.links.issueLink(prefix, principal, grantFrom(r.Context()), target, replay)
	if errors.Is(err, errTooManyDatasetLinks) {
		writeErrorCode(w, http.StatusTooManyRequests, "rate_limited", err.Error())
		return
	}
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, linkAnswer{URL: path + "?link=" + link, Link: link, ExpiresAt: expires.UTC()})
}

// linkRoute registers GET pattern whose only credential is a link minted
// with prefix for target. Every refusal is 404 and consumes the link:
// unknown, used, expired, for another target, an Authorization header of
// another account or of a machine, a minting credential revoked or expired
// since, an account disabled or deleted since, or a current role (or
// token) without capability. HEAD is 405 and leaves the link alone.
func (a *API) linkRoute(pattern, prefix, target string, capability domain.Capability, handler http.HandlerFunc) {
	a.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeErrorCode(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
			return
		}
		link := strings.TrimSpace(r.URL.Query().Get("link"))
		if !strings.HasPrefix(link, prefix) {
			writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
			return
		}
		entry, ok := a.links.redeem(link, target)
		if !ok {
			writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
			return
		}
		replayed, ok := a.redeemedLinkRequest(r, entry, capability)
		if !ok {
			writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
			return
		}
		handler(w, replayed)
	})
}

// redeemedLinkRequest re-checks a redeemed link and rebuilds the minting
// request: the account as it is now, the role it holds now (narrowed by the
// minting token), the grant, the query and the access-reason headers.
func (a *API) redeemedLinkRequest(r *http.Request, entry downloadLink, capability domain.Capability) (*http.Request, bool) {
	if bearerToken(r) != "" {
		principal, grant, err := a.authenticate(r)
		if err != nil || principal.User.ID != entry.principal.User.ID || (grant != nil && grant.machineID != "") {
			return nil, false
		}
	}
	role, err := a.credentialRole(r, entry.principal, entry.grant)
	if err != nil {
		return nil, false
	}
	owner, err := a.store.GetUser(r.Context(), entry.principal.User.ID)
	if err != nil || owner.Disabled() {
		return nil, false
	}
	check := func(role domain.Role) bool { return role.Can(capability) }
	if !entry.grant.allowsScope(capability.Scope()) || !check(role) {
		return nil, false
	}
	principal := entry.principal
	principal.User = owner.User
	principal.User.Role = role
	replayed := r.Clone(authContext(r.Context(), principal, entry.grant, check))
	replayed.URL.RawQuery = entry.replay.query
	replayed.Header.Del("Authorization")
	replayed.Header.Del(AccessReasonHeader)
	replayed.Header.Del(AccessReasonEncodedHeader)
	if entry.replay.reason != "" {
		replayed.Header.Set(AccessReasonHeader, entry.replay.reason)
	}
	if entry.replay.reasonEncoded != "" {
		replayed.Header.Set(AccessReasonEncodedHeader, entry.replay.reasonEncoded)
	}
	return replayed, true
}

// createExportLink serves POST /v1/export/link: the query of POST
// /v1/export and every check of it that can refuse, as a JSON answer now
// (scope capability, readable projects, and for an export that holds other
// users' private records the size limits and the access reason), then a
// link to GET /v1/export/download, which runs all of them again and writes
// the audit rows. The mint writes no access-audit row.
func (a *API) createExportLink(w http.ResponseWriter, r *http.Request) {
	params, projects, ok := a.exportPrecheck(w, r)
	if !ok {
		return
	}
	principal, _ := principalFrom(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), exportTimeout)
	defer cancel()
	probe := r.WithContext(ctx)
	if auditor := a.newExportAuditor(probe, params, principal.User.ID); auditor != nil {
		auditor.probe = true
		if !a.exportUpFront(w, probe, params, projects, auditor) {
			return
		}
	}
	a.mintLink(w, r, exportLinkPrefix, exportLinkTarget, "/v1/export/download")
}
