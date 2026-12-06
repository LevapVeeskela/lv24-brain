// Package providerhttp holds the endpoint and transport rules shared by the
// outbound HTTP adapters of model providers: the reflection text generator
// (internal/adapters/llm) and the embedder (internal/adapters/embedhttp).
//
// The rules are the same for both (spec S3 §6, decisions before WP5):
//
//   - a base URL is an absolute http or https root without credentials,
//     query or fragment; a non-loopback host is refused unless the caller
//     allows remote endpoints, and a remote endpoint must use https;
//   - the client never follows a redirect and never stores or sends cookies;
//   - without a supplied client the package builds its own transport and
//     never uses http.DefaultTransport;
//   - a loopback endpoint is dialled without a proxy and with a guard that
//     refuses any resolved address outside this machine;
//   - a 2xx body is read up to a cap the caller chooses; an error body is
//     never quoted, only a short machine token may be named.
//
// Every failure is an *Error with a Kind whose values equal the string
// values of ports.GeneratorErrorKind and ports.EmbedderErrorKind, so each
// adapter maps it onto its own port error without a table. The package
// depends on the standard library only.
package providerhttp

import "fmt"

// Kind classifies a failure by what the caller should do next.
type Kind string

const (
	KindUnavailable   Kind = "unavailable"
	KindUnauthorized  Kind = "unauthorized"
	KindMisconfigured Kind = "misconfigured"
	KindRefused       Kind = "refused"
	KindBadResponse   Kind = "bad_response"
	KindBlocked       Kind = "blocked"
)

// Error is the error of every failed request or refused configuration.
// Message is safe to log: it never holds the credential or request text.
type Error struct {
	Kind Kind
	// Status is the HTTP status, zero when no response arrived.
	Status  int
	Message string
	Err     error
}

func (e *Error) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("provider: %s (HTTP %d): %s", e.Kind, e.Status, e.Message)
	}
	return fmt.Sprintf("provider: %s: %s", e.Kind, e.Message)
}

func (e *Error) Unwrap() error { return e.Err }

// Blocked builds an error of KindBlocked.
func Blocked(message string) error { return &Error{Kind: KindBlocked, Message: message} }

// Unauthorized builds an error of KindUnauthorized.
func Unauthorized(message string) error { return &Error{Kind: KindUnauthorized, Message: message} }

// BadResponse builds an error of KindBadResponse for a 2xx answer.
func BadResponse(status int, message string) error {
	return &Error{Kind: KindBadResponse, Status: status, Message: message}
}
