package ports

import (
	"context"
	"errors"
	"fmt"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Embedder is the one outbound port to an embedding model (spec S3 §6.2).
//
// It turns texts into vectors of one space. The engine stays fully usable
// with no embedder configured: lexical search, writes and every other use
// case never depend on it, and a failed call degrades to lexical behaviour.
//
// An adapter sends exactly the texts it is given to the one endpoint it was
// built for. It never logs the texts, the vectors or the credential, and never
// includes them in an error. Choosing the texts, batching beyond one call and
// the fallback are the caller's job.
type Embedder interface {
	// Space reports the space of every vector Embed returns. The model and
	// the metric come from configuration. The dimension comes from
	// configuration or, when it is not configured, from one probe request the
	// adapter makes on the first call and remembers; that request is the only
	// reason Space takes a context and can fail (always with *EmbedderError).
	// The answer never changes during the life of the adapter.
	//
	// An adapter returns unit-length vectors and reports Normalised true: it
	// normalises what the provider sends, so the caller can compare by dot
	// product.
	Space(ctx context.Context) (domain.VectorSpace, error)

	// Embed returns one vector per text, in the order of texts. It makes at
	// most one HTTP request (no adapter-side retry) and honours ctx. texts
	// holds 1 to MaxEmbedBatch non-empty strings; anything else is an
	// EmbedderBlocked error and nothing is sent. Every returned vector has the
	// dimension of Space and finite values; an answer with another count,
	// another dimension, a non-finite value or a zero-length vector is an
	// EmbedderBadResponse error and no partial result is returned. Every
	// failure is a *EmbedderError.
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// MaxEmbedBatch bounds the number of texts of one Embed call.
const MaxEmbedBatch = 256

// EmbedderErrorKind classifies a failed embedder call by what the caller
// should do next. The kinds mean the same as the GeneratorErrorKind of the
// same name.
type EmbedderErrorKind string

const (
	// EmbedderUnavailable: the provider could not be reached or is overloaded
	// (network error, timeout, 408, 429, 5xx). Try again on a later run.
	EmbedderUnavailable EmbedderErrorKind = "unavailable"
	// EmbedderUnauthorized: the credential is missing or refused (401, 403).
	EmbedderUnauthorized EmbedderErrorKind = "unauthorized"
	// EmbedderMisconfigured: the configuration cannot work (402 billing, 404
	// unknown model or path, a configured dimension the provider does not
	// return). No request of this run can succeed.
	EmbedderMisconfigured EmbedderErrorKind = "misconfigured"
	// EmbedderRefused: the provider rejected this request (another 4xx: input
	// too long, a parameter it does not accept). Repeating it unchanged fails
	// again.
	EmbedderRefused EmbedderErrorKind = "refused"
	// EmbedderBadResponse: the provider answered 2xx with a body the adapter
	// could not read as vectors of the expected count and dimension.
	EmbedderBadResponse EmbedderErrorKind = "bad_response"
	// EmbedderBlocked: the adapter refused to go on (a remote endpoint without
	// permission, an empty or oversized batch, a redirect). Except for a
	// redirect, nothing left this machine.
	EmbedderBlocked EmbedderErrorKind = "blocked"
)

// EmbedderError is the error of every failed Embedder call. Message is safe
// to log: it never holds the credential, a text or a vector.
type EmbedderError struct {
	Kind EmbedderErrorKind
	// Status is the HTTP status, zero when no response arrived.
	Status  int
	Message string
	Err     error
}

func (e *EmbedderError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("embedder: %s (HTTP %d): %s", e.Kind, e.Status, e.Message)
	}
	return fmt.Sprintf("embedder: %s: %s", e.Kind, e.Message)
}

func (e *EmbedderError) Unwrap() error { return e.Err }

// EmbedderErrorKindOf returns the kind of err, or "" when err is not a
// *EmbedderError.
func EmbedderErrorKindOf(err error) EmbedderErrorKind {
	var target *EmbedderError
	if errors.As(err, &target) {
		return target.Kind
	}
	return ""
}
