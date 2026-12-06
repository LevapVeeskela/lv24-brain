package llm

import (
	"errors"

	"github.com/levapveeskela/lv24-brain/internal/adapters/providerhttp"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// endpoint is a validated BaseURL (the shared rules of providerhttp).
type endpoint struct {
	base     providerhttp.Endpoint
	loopback bool
}

// parseEndpoint validates raw and applies the remote policy; see
// providerhttp.ParseEndpoint.
func parseEndpoint(raw string, allowRemote bool) (endpoint, error) {
	parsed, err := providerhttp.ParseEndpoint(raw, allowRemote, "session text")
	if err != nil {
		return endpoint{}, generatorError(err)
	}
	return endpoint{base: parsed, loopback: parsed.Loopback}, nil
}

// withPath returns the endpoint URL with suffix appended to its path.
func (e endpoint) withPath(suffix string) string { return e.base.WithPath(suffix) }

// generatorError maps a *providerhttp.Error onto *ports.GeneratorError; the
// kind strings are equal by construction. Other errors pass unchanged.
func generatorError(err error) error {
	var shared *providerhttp.Error
	if !errors.As(err, &shared) {
		return err
	}
	return &ports.GeneratorError{Kind: ports.GeneratorErrorKind(shared.Kind), Status: shared.Status,
		Message: shared.Message, Err: shared.Err}
}

func blocked(message string) error {
	return &ports.GeneratorError{Kind: ports.GeneratorBlocked, Message: message}
}

func unauthorized(message string) error {
	return &ports.GeneratorError{Kind: ports.GeneratorUnauthorized, Message: message}
}
