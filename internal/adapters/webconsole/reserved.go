package webconsole

import "strings"

// Paths the console never answers. The HTTP API serves them itself (a real
// route) or answers the JSON 404, so a typo'd probe or API URL never gets the
// console's index.html with 200. The list is the single source of truth for
// the console (requestName), the HTTP API's dispatch and the OIDC return_to
// check; docs/deploy.md ("Web console") documents it.
var (
	// reservedExact are reserved as exact paths only.
	reservedExact = []string{
		"/v1", "/api", "/.well-known",
		"/health", "/ready", "/version",
		"/healthz", "/readyz", "/livez", "/metrics", "/status", "/ping",
	}
	// reservedPrefixes reserve every path that starts with them. "/openapi"
	// covers /openapi.json and any other spelling of the API document.
	reservedPrefixes = []string{
		"/v1/", "/api/", "/.well-known/",
		"/health/", "/ready/", "/version/", "/openapi",
	}
)

// ReservedPath reports a path the console never answers: the API namespace
// and probe-like names. The comparison ignores case and one trailing slash,
// so /Health and /healthz/ are reserved as well.
func ReservedPath(p string) bool {
	p = strings.ToLower(p)
	trimmed := p
	if len(trimmed) > 1 {
		trimmed = strings.TrimSuffix(trimmed, "/")
	}
	for _, exact := range reservedExact {
		if trimmed == exact {
			return true
		}
	}
	for _, prefix := range reservedPrefixes {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}
