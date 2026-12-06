package llm

import (
	"net"
	"net/url"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// endpoint is a validated BaseURL.
type endpoint struct {
	base     *url.URL
	loopback bool
}

// parseEndpoint validates raw as an absolute http or https endpoint root
// without credentials, query or fragment, and applies the remote policy.
// Messages never echo raw: a pasted URL may carry a credential.
func parseEndpoint(raw string, allowRemote bool) (endpoint, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return endpoint{}, blocked("base_url is not a valid URL")
	}
	if err := checkURLShape(parsed); err != nil {
		return endpoint{}, err
	}
	loopback := isLoopbackHost(parsed.Hostname())
	if !loopback && !allowRemote {
		return endpoint{}, blocked("base_url is not a loopback host; set allow_remote to send session text off this machine")
	}
	if parsed.Scheme == "http" && !loopback {
		return endpoint{}, blocked("a remote base_url must use https")
	}
	return endpoint{base: parsed, loopback: loopback}, nil
}

func checkURLShape(parsed *url.URL) error {
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	switch {
	case parsed.Scheme != "http" && parsed.Scheme != "https":
		return blocked("base_url must be an absolute http or https URL")
	case parsed.Opaque != "" || parsed.Hostname() == "":
		return blocked("base_url must name a host")
	case parsed.User != nil:
		return blocked("base_url must not carry credentials")
	case parsed.RawQuery != "" || parsed.ForceQuery:
		return blocked("base_url must not carry a query")
	case parsed.Fragment != "" || parsed.RawFragment != "":
		return blocked("base_url must not carry a fragment")
	}
	return nil
}

// isLoopbackHost reports whether host is localhost or a loopback IP literal.
// Any other name counts as remote, whatever it resolves to.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// withPath returns the endpoint URL with suffix appended to its path; a
// trailing slash of the configured root is ignored.
func (e endpoint) withPath(suffix string) string {
	target := *e.base
	target.Path = strings.TrimRight(target.Path, "/") + suffix
	target.RawPath = ""
	return target.String()
}

func blocked(message string) error {
	return &ports.GeneratorError{Kind: ports.GeneratorBlocked, Message: message}
}

func unauthorized(message string) error {
	return &ports.GeneratorError{Kind: ports.GeneratorUnauthorized, Message: message}
}
