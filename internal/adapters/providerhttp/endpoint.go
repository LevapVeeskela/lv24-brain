package providerhttp

import (
	"net"
	"net/url"
	"strings"
)

// Endpoint is a validated base URL.
type Endpoint struct {
	// Base is the parsed root; callers treat it as read-only.
	Base *url.URL
	// Loopback reports a localhost or loopback IP literal host.
	Loopback bool
}

// ParseEndpoint validates raw as an absolute http or https endpoint root
// without credentials, query or fragment, and applies the remote policy.
// payload names what the adapter sends ("session text", "record text") in
// the refusal of a remote host. Messages never echo raw: a pasted URL may
// carry a credential.
func ParseEndpoint(raw string, allowRemote bool, payload string) (Endpoint, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return Endpoint{}, Blocked("base_url is not a valid URL")
	}
	if err := CheckURLShape(parsed); err != nil {
		return Endpoint{}, err
	}
	loopback := IsLoopbackHost(parsed.Hostname())
	if !loopback && !allowRemote {
		return Endpoint{}, Blocked("base_url is not a loopback host; set allow_remote to send " + payload + " off this machine")
	}
	if parsed.Scheme == "http" && !loopback {
		return Endpoint{}, Blocked("a remote base_url must use https")
	}
	return Endpoint{Base: parsed, Loopback: loopback}, nil
}

// CheckURLShape refuses a URL that is not an absolute http or https root
// without credentials, query or fragment. It lower-cases the scheme.
func CheckURLShape(parsed *url.URL) error {
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	switch {
	case parsed.Scheme != "http" && parsed.Scheme != "https":
		return Blocked("base_url must be an absolute http or https URL")
	case parsed.Opaque != "" || parsed.Hostname() == "":
		return Blocked("base_url must name a host")
	case parsed.User != nil:
		return Blocked("base_url must not carry credentials")
	case parsed.RawQuery != "" || parsed.ForceQuery:
		return Blocked("base_url must not carry a query")
	case parsed.Fragment != "" || parsed.RawFragment != "":
		return Blocked("base_url must not carry a fragment")
	}
	return nil
}

// IsLoopbackHost reports whether host is localhost or a loopback IP literal.
// Any other name counts as remote, whatever it resolves to.
func IsLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// WithPath returns the endpoint URL with suffix appended to its path; a
// trailing slash of the configured root is ignored.
func (e Endpoint) WithPath(suffix string) string {
	target := *e.Base
	target.Path = strings.TrimRight(target.Path, "/") + suffix
	target.RawPath = ""
	return target.String()
}
