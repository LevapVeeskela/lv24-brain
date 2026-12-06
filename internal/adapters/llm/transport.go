package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	// maxResponseBytes caps the body read from a 2xx answer; a larger body
	// is GeneratorBadResponse.
	maxResponseBytes = 4 << 20
	// maxErrorBodyBytes caps the body read from an error answer, which is
	// only searched for a short machine token.
	maxErrorBodyBytes = 64 << 10
	// defaultMaxOutputTokens is used when TextRequest.MaxOutputTokens is 0.
	defaultMaxOutputTokens = 8192
)

// errNonLoopbackDial is returned by the dial guard of a loopback endpoint
// when the host name resolved to an address outside this machine.
var errNonLoopbackDial = errors.New("llm: refused to connect a loopback endpoint to a non-loopback address")

// providerToken is the only shape of a provider error code that may appear
// in an error message.
var providerToken = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)

// sender performs the single HTTP request of one Generate call.
type sender struct {
	client *http.Client
}

// newSender copies the configured client (or builds one), forbids redirects
// and cookies, applies the timeout and, for a loopback endpoint, the dial
// guard and no proxy. Without a supplied transport it builds its own, so a
// replaced http.DefaultTransport cannot switch the guard off. A supplied
// transport that is not an *http.Transport cannot be guarded; only tests
// supply one.
func newSender(cfg Config, loopback bool) sender {
	client := &http.Client{}
	if cfg.HTTPClient != nil {
		copied := *cfg.HTTPClient
		client = &copied
	}
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Timeout = cfg.Timeout
	if client.Timeout == 0 {
		client.Timeout = DefaultTimeout
	}
	client.Transport = guardedTransport(client.Transport, loopback)
	return sender{client: client}
}

func guardedTransport(base http.RoundTripper, loopback bool) http.RoundTripper {
	if base == nil {
		return newTransport(loopback)
	}
	transport, ok := base.(*http.Transport)
	if !ok {
		return base
	}
	transport = transport.Clone()
	if loopback {
		guardLoopback(transport)
	}
	return transport
}

// newTransport builds a transport with the usual client defaults. A remote
// endpoint honours the environment proxy; a loopback one is guarded.
func newTransport(loopback bool) *http.Transport {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	if loopback {
		guardLoopback(transport)
	}
	return transport
}

// guardLoopback removes the proxy and installs the loopback-only dialler,
// clearing every dial hook that could bypass it.
func guardLoopback(transport *http.Transport) {
	transport.Proxy = nil
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: loopbackOnly}
	transport.DialContext = dialer.DialContext
	transport.DialTLSContext = nil
	transport.DialTLS = nil
	transport.Dial = nil
}

// loopbackOnly is a net.Dialer Control hook: it runs on the resolved
// address before the connection is made and refuses any non-loopback one.
func loopbackOnly(_ string, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return errNonLoopbackDial
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errNonLoopbackDial
	}
	return nil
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
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return answer{}, blocked("could not build the provider request")
	}
	httpReq.Header = headers
	resp, err := s.client.Do(httpReq)
	if err != nil {
		return answer{}, transportError(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		data, err := readCapped(ctx, resp)
		return answer{status: resp.StatusCode, body: data}, err
	}
	return answer{}, statusError(resp, func(data []byte) string {
		return unlessEchoed(tokenOf(data), req)
	})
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

func readCapped(ctx context.Context, resp *http.Response) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = errors.Join(ctxErr, err)
		}
		return nil, &ports.GeneratorError{Kind: ports.GeneratorUnavailable, Status: resp.StatusCode,
			Message: "reading the provider response failed", Err: err}
	}
	if len(data) > maxResponseBytes {
		return nil, badResponse(resp.StatusCode, fmt.Sprintf("response body exceeds %d bytes", maxResponseBytes))
	}
	return data, nil
}

// transportError maps a failed request (no response) to unavailable, or to
// blocked when the dial guard refused the address. Err keeps the cause so
// errors.Is(err, context.Canceled) still works.
func transportError(ctx context.Context, err error) error {
	message := "provider request failed"
	var netErr net.Error
	switch {
	case errors.Is(err, errNonLoopbackDial):
		return &ports.GeneratorError{Kind: ports.GeneratorBlocked,
			Message: "loopback base_url resolved to a non-loopback address", Err: errNonLoopbackDial}
	case errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
		message = "provider request cancelled"
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()):
		message = "provider request timed out"
	}
	return &ports.GeneratorError{Kind: ports.GeneratorUnavailable, Message: message, Err: err}
}

// statusError maps a non-2xx answer. The body is never quoted; only a short
// machine token that matches providerToken may be named.
func statusError(resp *http.Response, tokenOf func([]byte) string) error {
	status := resp.StatusCode
	if status >= 300 && status < 400 {
		return &ports.GeneratorError{Kind: ports.GeneratorBlocked, Status: status,
			Message: "provider answered with a redirect; redirects are never followed"}
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	kind, message := statusKind(status)
	if token := safeToken(tokenOf(data)); token != "" {
		message += " (" + token + ")"
	}
	return &ports.GeneratorError{Kind: kind, Status: status, Message: message}
}

func statusKind(status int) (ports.GeneratorErrorKind, string) {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return ports.GeneratorUnauthorized, "provider refused the credential"
	case status == http.StatusPaymentRequired:
		return ports.GeneratorMisconfigured, "provider requires payment or billing setup"
	case status == http.StatusNotFound:
		return ports.GeneratorMisconfigured, "provider does not know the model or the path"
	case status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500:
		return ports.GeneratorUnavailable, "provider is unavailable"
	case status >= 400:
		return ports.GeneratorRefused, "provider refused the request"
	default:
		return ports.GeneratorBadResponse, "provider answered with an unexpected status"
	}
}

func safeToken(token string) string {
	if providerToken.MatchString(token) {
		return token
	}
	return ""
}

// stringToken returns raw as a string when it is a JSON string, else "".
func stringToken(raw json.RawMessage) string {
	var value string
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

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
