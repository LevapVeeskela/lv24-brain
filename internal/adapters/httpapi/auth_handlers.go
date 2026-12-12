package httpapi

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

type sessionResponse struct {
	AccessToken  string      `json:"accessToken"`
	RefreshToken string      `json:"refreshToken"`
	ExpiresAt    time.Time   `json:"expiresAt"`
	User         domain.User `json:"user"`
}

func newSessionResponse(session ports.Session) sessionResponse {
	return sessionResponse{
		AccessToken:  session.AccessToken,
		RefreshToken: session.RefreshToken,
		ExpiresAt:    session.ExpiresAt,
		User:         session.User,
	}
}

type meResponse struct {
	User       domain.User `json:"user"`
	AuthSource string      `json:"authSource"`
	ExpiresAt  *time.Time  `json:"expiresAt,omitempty"`
	// TokenID and MachineID identify the API token of the request and the
	// machine it is bound to, so a CLI can revoke its own token on logout.
	TokenID   string `json:"tokenId,omitempty"`
	MachineID string `json:"machineId,omitempty"`
	// Capabilities are what the caller may do: the role's capability table
	// narrowed by the token's scopes. The console builds its menu from it.
	Capabilities []domain.Capability `json:"capabilities"`
}

// loginRequest is the POST /v1/auth/login body.
type loginRequest struct {
	Login    string `json:"login"`
	Password string `json:"password"`
	// Client "web" selects cookie mode (S5 §4.1).
	Client string `json:"client"`
}

func (a *API) login(w http.ResponseWriter, r *http.Request) {
	if !a.limit.allow(clientIP(r, a.cfg.TrustedProxies)) {
		writeLoginRateLimited(w)
		return
	}
	var body loginRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	web, ok := a.webClient(w, r, body.Client)
	if !ok {
		return
	}
	// A second budget per account stops one login being brute-forced from
	// many addresses.
	if !a.accountLimit.allow(strings.ToLower(strings.TrimSpace(body.Login))) {
		a.audit(r, strings.TrimSpace(body.Login), SecurityEvent{Action: AuditLoginRateLimited, EntityKind: auditEntityUser})
		writeLoginRateLimited(w)
		return
	}
	session, err := a.auth.Login(r.Context(), ports.Credentials{Login: body.Login, Password: body.Password})
	if err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			a.audit(r, strings.TrimSpace(body.Login), SecurityEvent{Action: AuditLoginFailed, EntityKind: auditEntityUser})
			writeErrorCode(w, http.StatusUnauthorized, "invalid_credentials", "invalid login or password")
			return
		}
		a.writeError(w, r, err)
		return
	}
	a.audit(r, session.User.Login, SecurityEvent{
		Action: AuditLoginSucceeded, EntityKind: auditEntityUser, EntityID: session.User.ID,
		Detail: map[string]any{"method": "password"},
	})
	if web {
		a.retireIncomingCookie(r)
	}
	a.writeSession(w, session, web)
}

// webClient validates the "client" field of a login: empty is the token
// mode of CLI clients, "web" the cookie mode of the console, which also
// needs the console header and Origin so a cross-site form cannot plant a
// session cookie (login CSRF). It writes the error and returns false.
func (a *API) webClient(w http.ResponseWriter, r *http.Request, client string) (bool, bool) {
	switch strings.TrimSpace(client) {
	case "":
		return false, true
	case clientWeb:
		if !a.consoleRequestAllowed(r) {
			refuseConsoleRequest(w)
			return false, false
		}
		return true, true
	default:
		a.writeError(w, r, domain.NewValidationError("client", "must be web or omitted"))
		return false, false
	}
}

// writeSession answers a new session: in cookie mode the refresh token goes
// into the cookie and is left out of the body.
func (a *API) writeSession(w http.ResponseWriter, session ports.Session, web bool) {
	if !web {
		writeJSON(w, http.StatusOK, newSessionResponse(session))
		return
	}
	a.setRefreshCookie(w, session.RefreshToken)
	writeJSON(w, http.StatusOK, webSessionResponse{AccessToken: session.AccessToken, ExpiresAt: session.ExpiresAt, User: session.User})
}

func (a *API) refresh(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RefreshToken string `json:"refreshToken"`
	}
	cookie, hasCookie := a.refreshCookie(r)
	decode := a.decodeJSON
	if hasCookie {
		// The console may send no body: the cookie is the credential.
		decode = a.decodeOptionalJSON
	}
	if err := decode(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	// A body token wins and the cookie is ignored (never both sources).
	web := hasCookie && strings.TrimSpace(body.RefreshToken) == ""
	token := body.RefreshToken
	if web {
		if !a.consoleRequestAllowed(r) {
			refuseConsoleRequest(w)
			return
		}
		token = cookie
	}
	session, err := a.auth.Refresh(r.Context(), token)
	if err != nil {
		// Only credential failures are the caller's fault. Infrastructure
		// failures must not be reported as a bad refresh token.
		var reuse *auth.RefreshReuseError
		if errors.As(err, &reuse) {
			// Reuse of a rotated refresh token means it leaked; the auth
			// service revokes the family. Record it for admins.
			a.audit(r, "", SecurityEvent{Action: AuditRefreshReused, EntityKind: auditEntityUser, EntityID: reuse.UserID})
		}
		if isRefreshCredentialError(err) {
			if web {
				a.clearRefreshCookie(w)
			}
			writeErrorCode(w, http.StatusUnauthorized, "invalid_refresh", "refresh token is invalid")
			return
		}
		a.writeError(w, r, err)
		return
	}
	a.writeSession(w, session, web)
}

// isRefreshCredentialError reports whether a refresh failure is a bad
// credential rather than an unavailable backend.
func isRefreshCredentialError(err error) bool {
	return errors.Is(err, auth.ErrInvalidRefresh) ||
		errors.Is(err, auth.ErrRefreshReused)
}

func (a *API) logout(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFrom(r.Context())
	if !ok {
		writeAuthError(w)
		return
	}
	if principal.AuthSource == "jwt" {
		if err := a.auth.LogoutFamily(r.Context(), principal.FamilyID); err != nil {
			a.writeError(w, r, err)
			return
		}
		if err := a.auth.Logout(r.Context(), principal.SessionID); err != nil {
			a.writeError(w, r, err)
			return
		}
	}
	// The bearer session is over: audit it before the console cookie, whose
	// revocation failure must neither skip the audit row nor fail the logout.
	a.audit(r, "", SecurityEvent{Action: AuditLogout, EntityKind: auditEntityUser, EntityID: principal.User.ID})
	if err := a.endCookieSession(w, r); err != nil {
		a.logger.Error("revoking the console cookie during logout failed",
			"request_id", requestIDFrom(r.Context()), "user_id", principal.User.ID, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) me(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFrom(r.Context())
	if !ok {
		writeAuthError(w)
		return
	}
	grant := grantFrom(r.Context())
	response := meResponse{
		User: principal.User, AuthSource: principal.AuthSource,
		Capabilities: effectiveCapabilities(principal.User.Role, grant),
	}
	if grant != nil {
		response.TokenID = grant.tokenID
		response.MachineID = grant.machineID
	}
	if !principal.ExpiresAt.IsZero() {
		expires := principal.ExpiresAt
		response.ExpiresAt = &expires
	}
	writeJSON(w, http.StatusOK, response)
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// changePassword changes the caller's own local password, verifying the
// current one first. On success every refresh-token family of the user except
// the caller's current session is revoked; the current session and API tokens
// are left alone. Access JWTs of the revoked families stop working at once.
func (a *API) changePassword(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFrom(r.Context())
	if !ok || !requireLoginSession(w, principal) {
		return
	}
	var body changePasswordRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	record, err := a.store.GetUser(r.Context(), principal.User.ID)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if record.AuthSource != "local" || record.PasswordHash == "" {
		writeErrorCode(w, http.StatusForbidden, "forbidden", "password change is available only for local accounts")
		return
	}
	// The same per-account budget as login stops a stolen access token from
	// guessing the current password.
	if !a.accountLimit.allow(strings.ToLower(record.Login)) {
		writeLoginRateLimited(w)
		return
	}
	match, err := auth.VerifyPassword(record.PasswordHash, body.CurrentPassword)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !match {
		a.audit(r, record.Login, SecurityEvent{Action: AuditPasswordFailed, EntityKind: auditEntityUser, EntityID: record.ID})
		writeErrorCode(w, http.StatusForbidden, "invalid_current_password", "current password is incorrect")
		return
	}
	if err := auth.ValidatePassword(body.NewPassword); err != nil {
		a.writeError(w, r, domain.NewValidationError("new_password", err.Error()))
		return
	}
	if body.NewPassword == body.CurrentPassword {
		a.writeError(w, r, domain.NewValidationError("new_password", "must differ from the current password"))
		return
	}
	hash, err := auth.HashPassword(body.NewPassword, a.cfg.PasswordParams)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	revision, err := a.store.UpdateUserPasswordHash(r.Context(), record.ID, hash, 0)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.publish(revision, "user", record.ID, "update")
	revoked, err := a.store.RevokeUserSessions(r.Context(), record.ID, principal.FamilyID, a.cfg.Now().UTC())
	if err != nil {
		// The new password is already stored. Failing closed here keeps the
		// caller informed that other sessions may still be live.
		a.writeError(w, r, err)
		return
	}
	a.audit(r, record.Login, SecurityEvent{
		Action: AuditPasswordChanged, EntityKind: auditEntityUser, EntityID: record.ID,
		Detail: map[string]any{"families_revoked": revoked, "kept_current_session": principal.FamilyID != ""},
	})
	w.WriteHeader(http.StatusNoContent)
}

// revokeOwnSessions revokes every refresh-token family of the caller, the
// current session included. Its access JWT is rejected at once. API tokens are
// not affected.
func (a *API) revokeOwnSessions(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFrom(r.Context())
	if !ok || !requireLoginSession(w, principal) {
		return
	}
	a.revokeSessionsFor(w, r, principal.User.ID, "self")
}

// revokeUserSessions is the admin variant of revokeOwnSessions for another
// user. API tokens of that user are not affected. The account check runs in
// the store's transaction (AccountGuard), so a promotion of the target that
// lands first is seen and refused.
func (a *API) revokeUserSessions(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("id")
	var refused domain.Role
	revoked, err := a.store.RevokeUserSessionsGuarded(r.Context(), userID, a.cfg.Now().UTC(), func(role domain.Role, _ bool) bool {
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
	a.audit(r, "", SecurityEvent{
		Action: AuditSessionsRevoked, EntityKind: auditEntityUser, EntityID: userID,
		Detail: map[string]any{"families_revoked": revoked, "scope": "admin"},
	})
	w.WriteHeader(http.StatusNoContent)
}

// requireLoginSession refuses API-token callers on self-service account
// changes: a static token must not rotate a person's password or sign them
// out. It writes the error and returns false when the caller is not a login
// session.
func requireLoginSession(w http.ResponseWriter, principal auth.Principal) bool {
	if principal.AuthSource == "jwt" {
		return true
	}
	writeErrorCode(w, http.StatusForbidden, "forbidden", "this action requires a login session, not an API token")
	return false
}

func (a *API) revokeSessionsFor(w http.ResponseWriter, r *http.Request, userID, scope string) {
	revoked, err := a.store.RevokeUserSessions(r.Context(), userID, "", a.cfg.Now().UTC())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.audit(r, "", SecurityEvent{
		Action: AuditSessionsRevoked, EntityKind: auditEntityUser, EntityID: userID,
		Detail: map[string]any{"families_revoked": revoked, "scope": scope},
	})
	w.WriteHeader(http.StatusNoContent)
}

// oidcFlow is one in-flight authorization-code exchange.
type oidcFlow struct {
	Nonce     string
	Verifier  string
	CreatedAt time.Time
	// Web is set when the flow was started with client=web: the callback
	// answers with the refresh cookie and a redirect to ReturnTo. It is
	// bound to the state, so the callback's query cannot switch it.
	Web      bool
	ReturnTo string
	// RetireRefreshHash is the hash (auth.HashToken) of the console cookie
	// the browser sent to the web start, a same-site navigation where the
	// SameSite=Strict cookie is present. The callback, a cross-site
	// navigation from the provider, never sees that cookie, so it retires
	// the family by this hash after a successful exchange. The token itself
	// is never stored, and nothing of it goes into the state cookie or URL.
	RetireRefreshHash string
}

type flowStore struct {
	mu    sync.Mutex
	ttl   time.Duration
	max   int
	now   func() time.Time
	flows map[string]oidcFlow
}

func newFlowStore(now func() time.Time, ttl time.Duration, max int) *flowStore {
	if now == nil {
		now = time.Now
	}
	return &flowStore{ttl: ttl, max: max, now: now, flows: make(map[string]oidcFlow)}
}

func (f *flowStore) put(state string, flow oidcFlow) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	for key, existing := range f.flows {
		if now.Sub(existing.CreatedAt) > f.ttl {
			delete(f.flows, key)
		}
	}
	if len(f.flows) >= f.max {
		return errors.New("too many pending oidc flows")
	}
	f.flows[state] = flow
	return nil
}

func (f *flowStore) pop(state string) (oidcFlow, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	flow, ok := f.flows[state]
	if !ok {
		return oidcFlow{}, false
	}
	delete(f.flows, state)
	if f.now().Sub(flow.CreatedAt) > f.ttl {
		return oidcFlow{}, false
	}
	return flow, true
}

func (a *API) oidcLogin(w http.ResponseWriter, r *http.Request) {
	if a.cfg.OIDC == nil || a.flows == nil {
		writeErrorCode(w, http.StatusNotImplemented, "unsupported", "OIDC is not configured")
		return
	}
	web, returnTo, err := oidcWebFlow(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	state, err := auth.RandomToken(24)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	nonce, err := auth.RandomToken(24)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	verifier, err := auth.RandomToken(32)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	flow := oidcFlow{Nonce: nonce, Verifier: verifier, CreatedAt: a.cfg.Now(), Web: web, ReturnTo: returnTo}
	if raw, ok := a.refreshCookie(r); ok && web {
		flow.RetireRefreshHash = auth.HashToken(raw)
	}
	if err := a.flows.put(state, flow); err != nil {
		writeErrorCode(w, http.StatusTooManyRequests, "rate_limited", "too many pending OIDC logins")
		return
	}
	// Bind the flow to this browser so a callback URL carrying someone else's
	// state and code (login CSRF) is rejected.
	http.SetCookie(w, oidcStateCookie(r, state, int(oidcFlowTTL/time.Second)))
	http.Redirect(w, r, a.cfg.OIDC.AuthCodeURL(state, nonce, verifier), http.StatusFound)
}

func (a *API) oidcCallback(w http.ResponseWriter, r *http.Request) {
	if a.cfg.OIDC == nil || a.flows == nil {
		writeErrorCode(w, http.StatusNotImplemented, "unsupported", "OIDC is not configured")
		return
	}
	query := r.URL.Query()
	if providerError := query.Get("error"); providerError != "" {
		writeErrorCode(w, http.StatusBadRequest, "oidc_error", "authorization was not granted")
		return
	}
	state := strings.TrimSpace(query.Get("state"))
	code := strings.TrimSpace(query.Get("code"))
	if state == "" || code == "" {
		writeErrorCode(w, http.StatusBadRequest, "invalid_request", "state and code are required")
		return
	}
	bound, err := r.Cookie(oidcStateCookieName)
	if err != nil || subtle.ConstantTimeCompare([]byte(bound.Value), []byte(state)) != 1 {
		writeErrorCode(w, http.StatusBadRequest, "invalid_state", "authorization state does not belong to this browser")
		return
	}
	http.SetCookie(w, oidcStateCookie(r, "", -1))
	flow, ok := a.flows.pop(state)
	if !ok {
		writeErrorCode(w, http.StatusBadRequest, "invalid_state", "authorization state is unknown or expired")
		return
	}
	claims, err := a.cfg.OIDC.Exchange(r.Context(), code, flow.Verifier, flow.Nonce)
	if err != nil {
		a.logger.Warn("oidc exchange failed", "request_id", requestIDFrom(r.Context()), "error", err)
		writeErrorCode(w, http.StatusUnauthorized, "oidc_rejected", "identity provider rejected the login")
		return
	}
	user, err := a.resolveOIDCUser(r, claims)
	if errors.Is(err, auth.ErrAccountDisabled) {
		// The same answer as a provider refusal: the caller is not told the
		// account exists or is disabled (the audit row says so).
		writeErrorCode(w, http.StatusUnauthorized, "oidc_rejected", "identity provider rejected the login")
		return
	}
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	session, err := a.auth.IssueSessionForUser(r.Context(), user)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if flow.Web {
		// No token in the URL: the console reads the access token with a
		// cookie refresh after the redirect.
		a.retireRefreshHash(r, flow.RetireRefreshHash)
		a.setRefreshCookie(w, session.RefreshToken)
		http.Redirect(w, r, flow.ReturnTo, http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, newSessionResponse(session))
}

// oidcWebFlow reads client=web and return_to of an OIDC start. return_to is
// accepted only for web flows and only as a same-origin path; it defaults
// to "/".
func oidcWebFlow(r *http.Request) (bool, string, error) {
	query := r.URL.Query()
	returnTo := query.Get("return_to")
	switch strings.TrimSpace(query.Get("client")) {
	case "":
		if returnTo != "" {
			return false, "", domain.NewValidationError("return_to", "is accepted only with client=web")
		}
		return false, "", nil
	case clientWeb:
		if returnTo == "" {
			return true, "/", nil
		}
		if !validReturnTo(returnTo) {
			return false, "", domain.NewValidationError("return_to", "must be a path on this server starting with a single /")
		}
		return true, returnTo, nil
	default:
		return false, "", domain.NewValidationError("client", "must be web or omitted")
	}
}

func (a *API) resolveOIDCUser(r *http.Request, claims auth.OIDCClaims) (domain.User, error) {
	ctx := r.Context()
	oidcDetail := map[string]any{"issuer": claims.Issuer, "subject": claims.Subject}
	refuse := func(reason string, err error) (domain.User, error) {
		detail := map[string]any{"issuer": claims.Issuer, "subject": claims.Subject, "reason": reason}
		a.audit(r, claims.Login, SecurityEvent{Action: AuditOIDCRefused, EntityKind: auditEntityUser, Detail: detail})
		return domain.User{}, err
	}
	// refuseMatched refuses a sign-in whose login matches an unlinked local
	// account. The answer is the one an enabled account would get, so the
	// identity holder cannot tell a disabled account from an enabled one;
	// the audit row records the real reason.
	refuseMatched := func(record UserRecord, reason string, err error) (domain.User, error) {
		if !record.Disabled() {
			return refuse(reason, err)
		}
		detail := map[string]any{"issuer": claims.Issuer, "subject": claims.Subject, "reason": "account_disabled", "answeredAs": reason}
		a.audit(r, claims.Login, SecurityEvent{Action: AuditOIDCRefused, EntityKind: auditEntityUser, Detail: detail})
		return domain.User{}, err
	}
	if claims.Issuer == "" || claims.Subject == "" {
		return domain.User{}, domain.NewValidationError("oidc.subject", "issuer and subject are required")
	}
	record, err := a.store.GetUserByOIDC(ctx, claims.Issuer, claims.Subject)
	if err == nil && record.Disabled() {
		return refuse("account_disabled", auth.ErrAccountDisabled)
	}
	if err == nil {
		a.audit(r, record.User.Login, SecurityEvent{Action: AuditOIDCLogin, EntityKind: auditEntityUser, EntityID: record.ID, Detail: oidcDetail})
		return record.User, nil
	}
	if !errors.Is(err, domain.ErrNotFound) {
		return domain.User{}, err
	}
	record, err = a.store.GetUserByLogin(ctx, claims.Login)
	switch {
	case err == nil:
		if record.OIDCIssuer != "" || record.OIDCSubject != "" {
			return refuseMatched(record, "linked_to_other_identity", domain.NewValidationError("oidc.subject", "account is linked to another identity provider"))
		}
		// Auto-linking an existing local account is an account takeover risk:
		// only a provider-verified email that equals the login may link, and
		// admin accounts are never linked implicitly.
		if !claims.EmailVerified || claims.Email == "" || !strings.EqualFold(claims.Email, record.Login) {
			a.logger.Warn("oidc login matches an existing account without a verified email; refusing to link",
				"request_id", requestIDFrom(ctx), "user_id", record.ID)
			return refuseMatched(record, "unverified_email", auth.ErrForbidden)
		}
		if record.Role.IsAdmin() {
			a.logger.Warn("oidc login matches an admin account; refusing to link implicitly",
				"request_id", requestIDFrom(ctx), "user_id", record.ID)
			return refuseMatched(record, "admin_account", auth.ErrForbidden)
		}
		// The caller proved the email of this account; only now does a
		// disabled account answer as one (401 oidc_rejected), as it does
		// for the identity linked to it.
		if record.Disabled() {
			return refuse("account_disabled", auth.ErrAccountDisabled)
		}
		if _, err := a.store.SetUserOIDC(ctx, record.ID, claims.Issuer, claims.Subject); err != nil {
			return domain.User{}, err
		}
		a.audit(r, record.User.Login, SecurityEvent{Action: AuditOIDCLinked, EntityKind: auditEntityUser, EntityID: record.ID, Detail: oidcDetail})
		return record.User, nil
	case !errors.Is(err, domain.ErrNotFound):
		return domain.User{}, err
	}
	if !a.cfg.OIDCAllowSignup {
		return refuse("signup_disabled", auth.ErrForbidden)
	}
	role := claims.Role
	if !role.Valid() {
		role = domain.RoleViewer
	}
	// superadmin is never provisioned through an identity provider.
	if role == domain.RoleSuperadmin {
		role = domain.RoleAdmin
	}
	created, _, err := a.store.CreateUser(ctx, domain.User{
		Login:       claims.Login,
		DisplayName: claims.DisplayName,
		Role:        role,
		AuthSource:  "oidc",
	}, "")
	if err != nil {
		return domain.User{}, err
	}
	if _, err := a.store.SetUserOIDC(ctx, created.ID, claims.Issuer, claims.Subject); err != nil {
		return domain.User{}, err
	}
	a.audit(r, created.User.Login, SecurityEvent{Action: AuditOIDCSignup, EntityKind: auditEntityUser, EntityID: created.ID, Detail: oidcDetail})
	return created.User, nil
}

type createTokenRequest struct {
	Name   string      `json:"name"`
	Role   domain.Role `json:"role"`
	UserID string      `json:"userId"`
	// ExpiresInDays and ExpiresAt are optional and mutually exclusive. Neither
	// set means the token never expires.
	ExpiresInDays *int    `json:"expiresInDays,omitempty"`
	ExpiresAt     *string `json:"expiresAt,omitempty"`
	// Scopes (read, write, admin) and ProjectIDs are optional. Omitted means
	// unscoped / all projects, exactly like tokens minted before scopes.
	Scopes     []string `json:"scopes,omitempty"`
	ProjectIDs []string `json:"projectIds,omitempty"`
}

const (
	maxTokenExpiryDays  = 3650
	maxTokenExpiryYears = 10
)

// resolveTokenExpiry validates the optional expiry fields of a token request
// and returns the expiry instant, or nil for a token that never expires.
func resolveTokenExpiry(body createTokenRequest, now time.Time) (*time.Time, error) {
	if body.ExpiresInDays != nil && body.ExpiresAt != nil {
		return nil, domain.NewValidationError("token.expiresAt", "set either expiresInDays or expiresAt, not both")
	}
	if body.ExpiresInDays != nil {
		days := *body.ExpiresInDays
		if days < 1 || days > maxTokenExpiryDays {
			return nil, domain.NewValidationError("token.expiresInDays", "must be between 1 and 3650")
		}
		expiry := now.AddDate(0, 0, days)
		return &expiry, nil
	}
	if body.ExpiresAt != nil {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(*body.ExpiresAt))
		if err != nil {
			return nil, domain.NewValidationError("token.expiresAt", "must be an RFC 3339 timestamp")
		}
		expiry := parsed.UTC()
		if !expiry.After(now) {
			return nil, domain.NewValidationError("token.expiresAt", "must be in the future")
		}
		if expiry.After(now.AddDate(maxTokenExpiryYears, 0, 0)) {
			return nil, domain.NewValidationError("token.expiresAt", "must be at most 10 years from now")
		}
		return &expiry, nil
	}
	return nil, nil
}

type createTokenResponse struct {
	Token    string         `json:"token"`
	APIToken APITokenRecord `json:"apiToken"`
}

func (a *API) createToken(w http.ResponseWriter, r *http.Request) {
	// A machine-bound token cannot mint credentials: a token it created
	// would outlive the machine's revocation.
	if refuseMachineToken(w, r) {
		return
	}
	principal, _ := principalFrom(r.Context())
	var body createTokenRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	body.Name = strings.TrimSpace(body.Name)
	if body.Name == "" || len(body.Name) > 100 {
		a.writeError(w, r, domain.NewValidationError("token.name", "must be between 1 and 100 characters"))
		return
	}
	targetID := principal.User.ID
	forOther := body.UserID != "" && body.UserID != principal.User.ID
	if forOther {
		if !requireCapability(w, r, domain.CapManageUsers, "only admins can mint tokens for other users") {
			return
		}
		targetID = body.UserID
	}
	target, err := a.store.GetUser(r.Context(), targetID)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if forOther && !canManageAccount(r.Context(), target.Role) {
		refuseAccountChange(w, target.Role)
		return
	}
	if target.Disabled() {
		writeErrorCode(w, http.StatusConflict, userDisabledCode, "the account is disabled; enable it before minting a token for it")
		return
	}
	role := body.Role
	if role == "" {
		role = target.User.Role
	}
	if !role.Valid() {
		a.writeError(w, r, domain.NewValidationError("token.role", "unknown role"))
		return
	}
	if role.Rank() > principal.User.Role.Rank() {
		writeErrorCode(w, http.StatusForbidden, "forbidden", "token role exceeds your role")
		return
	}
	if role.Rank() > target.User.Role.Rank() {
		writeErrorCode(w, http.StatusForbidden, "forbidden", "token role exceeds the owner's role")
		return
	}
	now := a.cfg.Now().UTC()
	expiresAt, err := resolveTokenExpiry(body, now)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	scopes, projectIDs, err := a.resolveTokenLimits(r, body, role)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	expiresAt, ok := narrowTokenLimits(w, grantFrom(r.Context()), scopes, projectIDs, expiresAt)
	if !ok {
		return
	}
	raw, hash, display, err := auth.GenerateToken(a.cfg.TokenPrefix, 32)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	record, err := a.store.CreateAPIToken(r.Context(), APITokenRecord{
		UserID:     target.User.ID,
		Name:       body.Name,
		Role:       role,
		Prefix:     display,
		TokenHash:  hash,
		CreatedAt:  now,
		ExpiresAt:  expiresAt,
		Scopes:     scopes,
		ProjectIDs: projectIDs,
	})
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	var auditExpiry any
	if record.ExpiresAt != nil {
		auditExpiry = record.ExpiresAt.UTC().Format(time.RFC3339)
	}
	a.audit(r, "", SecurityEvent{
		Action: AuditAPITokenCreated, EntityKind: auditEntityAPIToken, EntityID: record.ID,
		Detail: map[string]any{
			"owner": record.UserID, "role": string(record.Role), "name": record.Name,
			"expires_at":  auditExpiry,
			"scopes":      auditScopes(record.Scopes),
			"project_ids": nonNilStrings(record.ProjectIDs),
		},
	})
	writeJSON(w, http.StatusCreated, createTokenResponse{Token: raw, APIToken: record})
}

func (a *API) listTokens(w http.ResponseWriter, r *http.Request) {
	principal, _ := principalFrom(r.Context())
	target := principal.User.ID
	if requested := queryString(r, "userId"); requested != "" && requested != principal.User.ID {
		if !requireCapability(w, r, domain.CapManageUsers, "only admins can list other users' tokens") {
			return
		}
		target = requested
	}
	// all=true is ignored for non-admin roles (as before); an admin's token
	// must carry the admin scope for it.
	if principal.User.Role.Can(domain.CapManageUsers) && queryString(r, "all") == "true" {
		if !requireCapability(w, r, domain.CapManageUsers, "only admins can list every token") {
			return
		}
		target = ""
	}
	tokens, err := a.store.ListAPITokens(r.Context(), target)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": tokens})
}

func (a *API) revokeToken(w http.ResponseWriter, r *http.Request) {
	// A machine-bound token may revoke only itself (brain logout).
	if grant := grantFrom(r.Context()); grant != nil && grant.machineID != "" && r.PathValue("id") != grant.tokenID {
		refuseMachineToken(w, r)
		return
	}
	principal, _ := principalFrom(r.Context())
	record, err := a.store.GetAPIToken(r.Context(), r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if record.UserID != principal.User.ID {
		if !requireCapability(w, r, domain.CapManageUsers, "only the owner or an admin can revoke this token") {
			return
		}
		// A token of an admin or superadmin is revoked only by a superadmin;
		// a token whose owner no longer exists stays revocable by any admin.
		// The check runs in the store's transaction with the owner locked.
		var refused domain.Role
		_, err := a.store.RevokeAPITokenGuarded(r.Context(), record.ID, a.cfg.Now().UTC(), func(role domain.Role, exists bool) bool {
			refused = role
			return !exists || canManageAccount(r.Context(), role)
		})
		if errors.Is(err, domain.ErrForbidden) {
			refuseAccountChange(w, refused)
			return
		}
		if err != nil {
			a.writeError(w, r, err)
			return
		}
	} else if err := a.store.RevokeAPIToken(r.Context(), record.ID, a.cfg.Now().UTC()); err != nil {
		a.writeError(w, r, err)
		return
	}
	a.audit(r, "", SecurityEvent{
		Action: AuditAPITokenRevoked, EntityKind: auditEntityAPIToken, EntityID: record.ID,
		Detail: map[string]any{"owner": record.UserID},
	})
	w.WriteHeader(http.StatusNoContent)
}

var _ = fmt.Sprintf

const (
	// oidcFlowTTL bounds how long an OIDC login may stay pending.
	oidcFlowTTL = 10 * time.Minute
	// oidcStateCookieName binds a pending OIDC flow to the browser that
	// started it.
	oidcStateCookieName = "brain_oidc_state"
)

// oidcStateCookie builds the flow-binding cookie; maxAge < 0 deletes it. The
// cookie is Secure when the request arrived over TLS directly or through a
// proxy that reports https.
func oidcStateCookie(r *http.Request, value string, maxAge int) *http.Cookie {
	secure := r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
	return &http.Cookie{
		Name:     oidcStateCookieName,
		Value:    value,
		Path:     "/v1/auth/oidc",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	}
}

func writeLoginRateLimited(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "60")
	writeErrorCode(w, http.StatusTooManyRequests, "rate_limited", "too many login attempts")
}
