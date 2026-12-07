package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/adapters/providerhttp"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	// maxResponseBytes caps the body read from a 2xx answer; a larger body
	// is GeneratorBadResponse.
	maxResponseBytes = 4 << 20
	// defaultMaxOutputTokens is used when TextRequest.MaxOutputTokens is 0.
	defaultMaxOutputTokens = 8192
)

// errNonLoopbackDial is the dial guard refusal of a loopback endpoint.
var errNonLoopbackDial = providerhttp.ErrNonLoopbackDial

// sender performs the single HTTP request of one Generate call.
type sender struct {
	client *http.Client
}

// newSender builds the guarded client of providerhttp.NewClient.
func newSender(cfg Config, loopback bool) sender {
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	return sender{client: providerhttp.NewClient(cfg.HTTPClient, timeout, loopback)}
}

// guardedTransport is providerhttp.GuardedTransport.
func guardedTransport(base http.RoundTripper, loopback bool) http.RoundTripper {
	return providerhttp.GuardedTransport(base, loopback)
}

// answer is a 2xx response: its status and capped body.
type answer struct {
	status int
	body   []byte
}

// post sends body to target with headers and returns the 2xx answer. Every
// failure is a *ports.GeneratorError; tokenOf extracts a provider error code
// from an error body, and a code that echoes the request text is dropped.
func (s sender) post(ctx context.Context, target string, headers http.Header, body []byte,
	tokenOf func([]byte) string, req ports.TextRequest) (answer, error) {
	got, err := providerhttp.Post(ctx, s.client, providerhttp.Request{
		Target: target, Headers: headers, Body: body, MaxBody: maxResponseBytes,
		TokenOf: func(data []byte) string { return unlessEchoed(tokenOf(data), req) },
	})
	if err != nil {
		return answer{}, generatorError(err)
	}
	return answer{status: got.Status, body: got.Body}, nil
}

// unlessEchoed drops a token that occurs in the request text, so an error
// code cannot carry a piece of the prompt into a message.
func unlessEchoed(token string, req ports.TextRequest) string {
	needle := strings.ToLower(token)
	if needle == "" || strings.Contains(strings.ToLower(req.Prompt), needle) ||
		strings.Contains(strings.ToLower(req.System), needle) {
		return ""
	}
	return token
}

// transportError maps a failed request (no response); see
// providerhttp.TransportError.
func transportError(ctx context.Context, err error) error {
	return generatorError(providerhttp.TransportError(ctx, err))
}

func safeToken(token string) string { return providerhttp.SafeToken(token) }

// stringToken returns raw as a string when it is a JSON string, else "".
func stringToken(raw json.RawMessage) string { return providerhttp.StringToken(raw) }

// refusedAnswer reports a 2xx answer the provider marked as filtered or
// refused.
func refusedAnswer(status int, message string) error {
	return &ports.GeneratorError{Kind: ports.GeneratorRefused, Status: status, Message: message}
}

func badResponse(status int, message string) error {
	return &ports.GeneratorError{Kind: ports.GeneratorBadResponse, Status: status, Message: message}
}

// outputLimit resolves TextRequest.MaxOutputTokens.
func outputLimit(requested int) int {
	if requested == 0 {
		return defaultMaxOutputTokens
	}
	return requested
}

// checkRequest refuses a request that must not be sent.
func checkRequest(req ports.TextRequest) error {
	if strings.TrimSpace(req.Prompt) == "" {
		return blocked("prompt is empty")
	}
	if req.MaxOutputTokens < 0 {
		return blocked("max output tokens must not be negative")
	}
	return nil
}
