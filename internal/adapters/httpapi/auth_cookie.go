package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/webconsole"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Browser sign-in (S5 §4.1). The console keeps its access token in memory
// and its rotating refresh token in an HttpOnly cookie that only
// POST /v1/auth/refresh and POST /v1/auth/logout read, and only on requests
// that carry the console header and the server's own Origin.
const (
	// RefreshCookieName is the console's refresh cookie. The __Host- prefix
	// makes the browser require Secure, Path=/ and no Domain.
	RefreshCookieName = "__Host-brain_rt"
	// InsecureRefreshCookieName replaces it on a loopback test stand
	// (Config.ConsoleInsecureCookies): __Host- cookies need Secure.
	InsecureRefreshCookieName = "brain_rt"
	// ConsoleHeader must be "1" on every cookie-authenticated request.
	ConsoleHeader = "X-Brain-Console"
	// clientWeb is the "client" value that selects cookie mode.
	clientWeb = "web"
	// consoleCheckFailedCode answers a cookie request without the console
	// header or with a foreign Origin; the cookie is left untouched.
	consoleCheckFailedCode = "console_check_failed"
	// defaultOIDCDisplayName names the identity provider when the operator
	// did not.
	defaultOIDCDisplayName = "Single sign-on"
	oidcLoginPath          = "/v1/auth/oidc/login"
	maxReturnToLength      = 2048
)

// webSessionResponse is the cookie-mode session: the refresh token is in the
// Set-Cookie header, never in the body.
type webSessionResponse struct {
	AccessToken string      `json:"accessToken"`
	ExpiresAt   time.Time   `json:"expiresAt"`
	User        domain.User `json:"user"`
}

func (a *API) refreshCookieName() string {
	if a.cfg.ConsoleInsecureCookies {
		return InsecureRefreshCookieName
	}
	return RefreshCookieName
}

// setRefreshCookie stores a refresh token for the browser. Its lifetime is
// the refresh token's: every rotation issues a token valid for RefreshTTL.
func (a *API) setRefreshCookie(w http.ResponseWriter, value string) {
	http.SetCookie(w, a.refreshCookieWith(value, int(a.cfg.RefreshTTL/time.Second)))
}

// clearRefreshCookie expires the cookie with the same attributes.
func (a *API) clearRefreshCookie(w http.ResponseWriter) {
	http.SetCookie(w, a.refreshCookieWith("", -1))
}

func (a *API) refreshCookieWith(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     a.refreshCookieName(),
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   !a.cfg.ConsoleInsecureCookies,
		SameSite: http.SameSiteStrictMode,
	}
}

// refreshCookie returns the console's refresh cookie of the request.
func (a *API) refreshCookie(r *http.Request) (string, bool) {
	cookie, err := r.Cookie(a.refreshCookieName())
	if err != nil {
		return "", false
	}
	value := strings.TrimSpace(cookie.Value)
	return value, value != ""
}

// consoleRequestAllowed is the cross-site request check of every cookie
// request: a form or a script on another site can send the cookie but can
// neither add a custom header without a CORS preflight (which the server
// never grants) nor forge the browser's Origin.
func (a *API) consoleRequestAllowed(r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get(ConsoleHeader)) != "1" {
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) != 1 {
		return false
	}
	return sameOrigin(origins[0], a.publicOrigin(r))
}

// refuseConsoleRequest answers a cookie request that failed the check.
func refuseConsoleRequest(w http.ResponseWriter) {
	writeErrorCode(w, http.StatusForbidden, consoleCheckFailedCode,
		"cookie requests need the "+ConsoleHeader+": 1 header and the server's own Origin")
}

// sameOrigin compares two origins by scheme, host and effective port.
// "null", paths, credentials and anything unparsable never match.
func sameOrigin(got, want string) bool {
	left, ok := parseOrigin(got)
	if !ok {
		return false
	}
	right, ok := parseOrigin(want)
	return ok && left == right
}

func parseOrigin(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
		(parsed.Path != "" && parsed.Path != "/") {
		return "", false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	host := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[scheme]
	}
	return scheme + "://" + host + ":" + port, true
}

// validReturnTo accepts a console path for the redirect after an OIDC web
// login: one leading slash, no scheme or authority, no backslash, no control
// characters, no encoded dot, slash or backslash, a path equal to its
// path.Clean form (no "." or ".." segment, no empty segment, no trailing
// slash), and neither a reserved path (the API namespace, probes,
// /openapi.json: webconsole.ReservedPath) nor a build file under /assets/.
// The redirect and the browser clean the path, so it is checked clean.
func validReturnTo(value string) bool {
	if value == "" || len(value) > maxReturnToLength || value[0] != '/' || strings.HasPrefix(value, "//") {
		return false
	}
	for _, r := range value {
		if r == '\\' || r < 0x20 || r == 0x7f {
			return false
		}
	}
	// The raw path (before any query or fragment) must not hide a dot or a
	// separator behind percent-encoding.
	rawPath, _, _ := strings.Cut(value, "?")
	rawPath, _, _ = strings.Cut(rawPath, "#")
	rawPath = strings.ToLower(rawPath)
	for _, encoded := range []string{"%2e", "%2f", "%5c"} {
		if strings.Contains(rawPath, encoded) {
			return false
		}
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.User != nil ||
		!strings.HasPrefix(parsed.Path, "/") || path.Clean(parsed.Path) != parsed.Path {
		return false
	}
	lower := strings.ToLower(parsed.Path)
	return !webconsole.ReservedPath(parsed.Path) && lower != "/assets" && !strings.HasPrefix(lower, "/assets/")
}

// cookieLogout signs a browser out by its refresh cookie when it has no
// access token left: the cookie's family is revoked and the cookie cleared.
func (a *API) cookieLogout(w http.ResponseWriter, r *http.Request) {
	if !a.consoleRequestAllowed(r) {
		refuseConsoleRequest(w)
		return
	}
	raw, _ := a.refreshCookie(r)
	userID, err := a.auth.LogoutRefresh(r.Context(), raw)
	if err != nil && !isRefreshCredentialError(err) {
		a.writeError(w, r, err)
		return
	}
	a.clearRefreshCookie(w)
	if errors.Is(err, auth.ErrRefreshReused) {
		a.audit(r, "", SecurityEvent{Action: AuditRefreshReused, EntityKind: auditEntityUser, EntityID: userID})
	}
	if err == nil {
		a.audit(r, "", SecurityEvent{Action: AuditLogout, EntityKind: auditEntityUser, EntityID: userID,
			Detail: map[string]any{"method": "cookie"}})
	}
	// An unknown or already revoked cookie is signed out already.
	w.WriteHeader(http.StatusNoContent)
}

// endCookieSession revokes the console cookie's family during a bearer
// logout. Without the console header and Origin the cookie is ignored. The
// cookie is cleared even when the revocation fails: the browser is signed
// out either way, and the error is returned for the caller to log.
func (a *API) endCookieSession(w http.ResponseWriter, r *http.Request) error {
	raw, ok := a.refreshCookie(r)
	if !ok || !a.consoleRequestAllowed(r) {
		return nil
	}
	a.clearRefreshCookie(w)
	if _, err := a.auth.LogoutRefresh(r.Context(), raw); err != nil && !isRefreshCredentialError(err) {
		return err
	}
	return nil
}

// retireIncomingCookie revokes the family of a console cookie the request
// still carries before a new web sign-in replaces it, so the old family does
// not stay usable beside the new one. Best effort: a dead cookie is ignored
// and a store failure is logged without the token; the sign-in goes on.
func (a *API) retireIncomingCookie(r *http.Request) {
	if raw, ok := a.refreshCookie(r); ok {
		a.retireRefreshHash(r, auth.HashToken(raw))
	}
}

// retireRefreshHash revokes the family of a refresh token known by its hash,
// best effort like retireIncomingCookie. An empty hash does nothing.
func (a *API) retireRefreshHash(r *http.Request, tokenHash string) {
	if tokenHash == "" {
		return
	}
	if _, err := a.auth.LogoutRefreshHash(r.Context(), tokenHash); err != nil && !isRefreshCredentialError(err) {
		a.logger.Warn("revoking the previous console cookie failed",
			"request_id", requestIDFrom(r.Context()), "error", err)
	}
}

type signInMethodsResponse struct {
	// Password is true: the local login route is always served.
	Password bool              `json:"password"`
	OIDC     *oidcMethodDetail `json:"oidc,omitempty"`
}

type oidcMethodDetail struct {
	DisplayName string `json:"displayName"`
	LoginPath   string `json:"loginPath"`
}

// signInMethods tells the console's sign-in page which methods exist. It is
// public and names nothing but the methods and the provider's display name.
func (a *API) signInMethods(w http.ResponseWriter, _ *http.Request) {
	response := signInMethodsResponse{Password: true}
	if a.cfg.OIDC != nil {
		name := strings.TrimSpace(a.cfg.OIDCDisplayName)
		if name == "" {
			name = defaultOIDCDisplayName
		}
		response.OIDC = &oidcMethodDetail{DisplayName: name, LoginPath: oidcLoginPath}
	}
	writeJSON(w, http.StatusOK, response)
}

// effectiveCapabilities lists what the caller may do: the role's table
// narrowed by the scopes of an API token.
func effectiveCapabilities(role domain.Role, grant *tokenGrant) []domain.Capability {
	out := []domain.Capability{}
	for _, capability := range role.Capabilities() {
		if grant == nil || grant.allowsScope(capability.Scope()) {
			out = append(out, capability)
		}
	}
	return out
}
