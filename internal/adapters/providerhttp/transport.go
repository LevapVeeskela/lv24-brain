package providerhttp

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
	"syscall"
	"time"
)

// MaxErrorBodyBytes caps the body read from an error answer, which is only
// searched for a short machine token.
const MaxErrorBodyBytes = 64 << 10

// ErrNonLoopbackDial is returned by the dial guard of a loopback endpoint
// when the host name resolved to an address outside this machine.
var ErrNonLoopbackDial = errors.New("provider: refused to connect a loopback endpoint to a non-loopback address")

// providerToken is the only shape of a provider error code that may appear
// in an error message.
var providerToken = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)

// NewClient copies supplied (or builds a client), forbids redirects and
// cookies, applies timeout and, for a loopback endpoint, the dial guard and
// no proxy. Without a supplied transport it builds its own, so a replaced
// http.DefaultTransport cannot switch the guard off. A supplied transport
// that is not an *http.Transport cannot be guarded; only tests supply one.
func NewClient(supplied *http.Client, timeout time.Duration, loopback bool) *http.Client {
	client := &http.Client{}
	if supplied != nil {
		copied := *supplied
		client = &copied
	}
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Timeout = timeout
	client.Transport = GuardedTransport(client.Transport, loopback)
	return client
}

// GuardedTransport returns a transport for the endpoint: a fresh one when
// base is nil, a guarded clone of an *http.Transport, or base unchanged
// when it is another RoundTripper (tests only).
func GuardedTransport(base http.RoundTripper, loopback bool) http.RoundTripper {
	if base == nil {
		return NewTransport(loopback)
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

// NewTransport builds a transport with the usual client defaults. A remote
// endpoint honours the environment proxy; a loopback one is guarded.
func NewTransport(loopback bool) *http.Transport {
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
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: LoopbackOnly}
	transport.DialContext = dialer.DialContext
	transport.DialTLSContext = nil
	transport.DialTLS = nil
	transport.Dial = nil
}

// LoopbackOnly is a net.Dialer Control hook: it runs on the resolved
// address before the connection is made and refuses any non-loopback one.
func LoopbackOnly(_ string, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ErrNonLoopbackDial
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return ErrNonLoopbackDial
	}
	return nil
}

// Answer is a 2xx response: its status and capped body.
type Answer struct {
	Status int
	Body   []byte
}

// Request is one POST.
type Request struct {
	Target  string
	Headers http.Header
	Body    []byte
	// MaxBody caps the 2xx body; a larger body is KindBadResponse.
	MaxBody int64
	// TokenOf extracts a provider error code from an error body; it may
	// return "" and may be nil. A code not matching the safe token shape
	// is dropped.
	TokenOf func([]byte) string
}

// Post sends req with client and returns the 2xx answer. Every failure is
// an *Error.
func Post(ctx context.Context, client *http.Client, req Request) (Answer, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, req.Target, bytes.NewReader(req.Body))
	if err != nil {
		return Answer{}, Blocked("could not build the provider request")
	}
	httpReq.Header = req.Headers
	resp, err := client.Do(httpReq)
	if err != nil {
		return Answer{}, TransportError(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		data, err := ReadCapped(ctx, resp, req.MaxBody)
		return Answer{Status: resp.StatusCode, Body: data}, err
	}
	tokenOf := req.TokenOf
	if tokenOf == nil {
		tokenOf = func([]byte) string { return "" }
	}
	return Answer{}, StatusError(resp, tokenOf)
}

// ReadCapped reads at most limit bytes of a 2xx body; more is
// KindBadResponse, a read failure KindUnavailable.
func ReadCapped(ctx context.Context, resp *http.Response, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = errors.Join(ctxErr, err)
		}
		return nil, &Error{Kind: KindUnavailable, Status: resp.StatusCode,
			Message: "reading the provider response failed", Err: err}
	}
	if int64(len(data)) > limit {
		return nil, BadResponse(resp.StatusCode, fmt.Sprintf("response body exceeds %d bytes", limit))
	}
	return data, nil
}

// TransportError maps a failed request (no response) to unavailable, or to
// blocked when the dial guard refused the address. Err keeps the cause so
// errors.Is(err, context.Canceled) still works.
func TransportError(ctx context.Context, err error) error {
	message := "provider request failed"
	var netErr net.Error
	switch {
	case errors.Is(err, ErrNonLoopbackDial):
		return &Error{Kind: KindBlocked, Message: "loopback base_url resolved to a non-loopback address", Err: ErrNonLoopbackDial}
	case errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
		message = "provider request cancelled"
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()):
		message = "provider request timed out"
	}
	return &Error{Kind: KindUnavailable, Message: message, Err: err}
}

// StatusError maps a non-2xx answer. The body is never quoted; only a short
// machine token that matches the safe shape may be named.
func StatusError(resp *http.Response, tokenOf func([]byte) string) error {
	status := resp.StatusCode
	if status >= 300 && status < 400 {
		return &Error{Kind: KindBlocked, Status: status,
			Message: "provider answered with a redirect; redirects are never followed"}
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, MaxErrorBodyBytes))
	kind, message := StatusKind(status)
	if token := SafeToken(tokenOf(data)); token != "" {
		message += " (" + token + ")"
	}
	return &Error{Kind: kind, Status: status, Message: message}
}

// StatusKind classifies a non-2xx, non-3xx status.
func StatusKind(status int) (Kind, string) {
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return KindUnauthorized, "provider refused the credential"
	case status == http.StatusPaymentRequired:
		return KindMisconfigured, "provider requires payment or billing setup"
	case status == http.StatusNotFound:
		return KindMisconfigured, "provider does not know the model or the path"
	case status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500:
		return KindUnavailable, "provider is unavailable"
	case status >= 400:
		return KindRefused, "provider refused the request"
	default:
		return KindBadResponse, "provider answered with an unexpected status"
	}
}

// SafeToken returns token when it has the safe machine-token shape, else "".
func SafeToken(token string) string {
	if providerToken.MatchString(token) {
		return token
	}
	return ""
}

// StringToken returns raw as a string when it is a JSON string, else "".
func StringToken(raw json.RawMessage) string {
	var value string
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}
