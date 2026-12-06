package ports

import (
	"context"
	"errors"
	"fmt"
)

// TextGenerator is the one outbound port to a language model (spec S2 §6).
//
// It is reached only from the background reflection worker. No write use case
// (internal/app), no MCP tool, no local API route and no hook may reference
// this port: an import test guards it. The engine stays usable with no
// provider configured.
//
// An adapter sends exactly the System and Prompt it is given, to the one
// endpoint it was built for, and returns the model's text unchanged. It never
// logs the request text, the response text or the credential, and never
// includes them in an error. Redaction of the text, the input budget, the
// daily call budget and the validation of the answer are the caller's job.
type TextGenerator interface {
	// Generate asks for one completion. It makes at most one HTTP request
	// (no adapter-side retry) and honours ctx. Every failure is a
	// *GeneratorError.
	Generate(ctx context.Context, req TextRequest) (TextResponse, error)
}

// TextRequest is one completion request.
type TextRequest struct {
	// System is the instruction part. It is written by the engine and never
	// holds text taken from a session, a record or another outside source.
	System string
	// Prompt is the data part: the reflection pack and the redacted excerpt.
	// It must not be empty.
	Prompt string
	// JSON asks for an answer that is one JSON value. An adapter turns on
	// the provider's JSON mode when the provider has one; the caller still
	// parses and validates the answer.
	JSON bool
	// MaxOutputTokens caps the answer. Zero selects the adapter default.
	MaxOutputTokens int
}

// TextResponse is the answer to one TextRequest.
type TextResponse struct {
	// Text is the model's answer, exactly as returned; it may be empty.
	Text string
	// Model is the model name the provider reported, or the configured one
	// when the provider reports none.
	Model string
	// InputTokens and OutputTokens are the provider's usage figures, zero
	// when it reports none.
	InputTokens  int
	OutputTokens int
	// Truncated reports an answer cut at the output limit.
	Truncated bool
}

// GeneratorErrorKind classifies a failed Generate call by what the caller
// should do next.
type GeneratorErrorKind string

const (
	// GeneratorUnavailable: the provider could not be reached or is
	// overloaded (network error, timeout, 408, 429, 5xx). Nothing is wrong
	// with the request; try again on a later run.
	GeneratorUnavailable GeneratorErrorKind = "unavailable"
	// GeneratorUnauthorized: the credential is missing or refused (401,
	// 403). A configuration problem; no request of this run can succeed.
	GeneratorUnauthorized GeneratorErrorKind = "unauthorized"
	// GeneratorMisconfigured: the provider answered that the configuration
	// cannot work (402 billing, 404 unknown model or path). Like
	// GeneratorUnauthorized, no request of this run can succeed, and the
	// failure says nothing about the session that was sent.
	GeneratorMisconfigured GeneratorErrorKind = "misconfigured"
	// GeneratorRefused: the provider rejected this request (another 4xx: too
	// large, a parameter it does not accept, content policy; or a 2xx answer
	// it marked as filtered). Repeating it unchanged fails again. The cause
	// may be this request or the configuration: a caller should not hold one
	// refusal against the data it sent until another request got through.
	GeneratorRefused GeneratorErrorKind = "refused"
	// GeneratorBadResponse: the provider answered 2xx with a body the
	// adapter could not read as its response envelope.
	GeneratorBadResponse GeneratorErrorKind = "bad_response"
	// GeneratorBlocked: the adapter refused to go on. For a remote endpoint
	// without permission or an empty prompt nothing left this machine. For a
	// redirect (any 3xx) the configured host already received the request,
	// credential included; only the hop to another address was refused, so
	// the call still counts against a call budget.
	GeneratorBlocked GeneratorErrorKind = "blocked"
)

// GeneratorError is the error of every failed Generate call. Message is safe
// to log: it never holds the credential, the request text or the response
// body.
type GeneratorError struct {
	Kind GeneratorErrorKind
	// Status is the HTTP status, zero when no response arrived.
	Status  int
	Message string
	Err     error
}

func (e *GeneratorError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("text generator: %s (HTTP %d): %s", e.Kind, e.Status, e.Message)
	}
	return fmt.Sprintf("text generator: %s: %s", e.Kind, e.Message)
}

func (e *GeneratorError) Unwrap() error { return e.Err }

// GeneratorErrorKindOf returns the kind of err, or "" when err is not a
// *GeneratorError.
func GeneratorErrorKindOf(err error) GeneratorErrorKind {
	var target *GeneratorError
	if errors.As(err, &target) {
		return target.Kind
	}
	return ""
}
