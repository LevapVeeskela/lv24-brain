package httpclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Outbox delivery (spec S1 §6.6): record creates carry an Idempotency-Key
// once an outbox is attached, a retryable failure queues the request, and
// queued requests are replayed with their original key.

const (
	idempotencyKeyHeader = "Idempotency-Key"
	// idempotencyKeyPrefix marks keys this client generated.
	idempotencyKeyPrefix = "ob-"
)

var (
	_ ports.OutboxSender = (*Client)(nil)
	_ ports.RecordQueue  = (*Client)(nil)
)

// NewIdempotencyKey returns a fresh key: a prefix and a ULID.
func NewIdempotencyKey() (string, error) {
	id, err := domain.NewULID(time.Now())
	if err != nil {
		return "", err
	}
	return idempotencyKeyPrefix + id, nil
}

// SetOutbox attaches the outbox that QueueHandoff and QueueDecision write
// to. With queueFailedCreates, record creates are also sent with an
// Idempotency-Key and a retryable failure queues them: the create then
// returns a *ports.QueuedError instead of the transport error.
func (c *Client) SetOutbox(outbox ports.Outbox, queueFailedCreates bool) {
	if c != nil {
		c.outbox = outbox
		c.queueFailedCreates = queueFailedCreates && outbox != nil
	}
}

// OutboxServer identifies this client's server in queued entries: a digest
// of the normalized base URL, so the queue file never names the host.
func (c *Client) OutboxServer() string {
	sum := sha256.Sum256([]byte(c.baseURL))
	return "sha256:" + hex.EncodeToString(sum[:16])
}

// create posts a record create. Without an outbox it is a plain request.
// With one, the request carries a key generated before the first attempt; a
// retryable failure stores the exact request in the outbox.
func (c *Client) create(ctx context.Context, kind ports.OutboxKind, path string, body, out any) error {
	if !c.queueFailedCreates {
		return c.do(ctx, http.MethodPost, path, nil, body, out)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("httpclient: encode request: %w", err)
	}
	key, err := NewIdempotencyKey()
	if err != nil {
		return err
	}
	err = c.doKeyed(ctx, http.MethodPost, path, json.RawMessage(raw), out, key)
	if err == nil {
		return nil
	}
	failure := c.DeliveryFailure(err)
	if !failure.Retry {
		return err
	}
	dropped, queueErr := c.outbox.Enqueue(ports.OutboxEntry{
		Server: c.OutboxServer(), Method: http.MethodPost, Path: path, Body: raw,
		IdempotencyKey: key, Kind: kind, Attempts: 1, LastError: failure.Class,
	})
	if queueErr != nil {
		return fmt.Errorf("%w (the outbox could not store it: %v)", err, queueErr)
	}
	return &ports.QueuedError{Kind: kind, Class: failure.Class, Dropped: dropped}
}

// QueueHandoff stores a handoff create in the outbox without sending it.
func (c *Client) QueueHandoff(handoff domain.Handoff) (int, error) {
	if err := handoff.Validate(); err != nil {
		return 0, err
	}
	return c.queue(ports.OutboxHandoff, projectPath(handoff.ProjectID, "handoffs"), handoffBody(handoff))
}

// QueueDecision stores a decision create in the outbox without sending it.
func (c *Client) QueueDecision(decision domain.Decision) (int, error) {
	if err := decision.Validate(); err != nil {
		return 0, err
	}
	return c.queue(ports.OutboxDecision, projectPath(decision.ProjectID, "decisions"), decisionBody(decision))
}

func (c *Client) queue(kind ports.OutboxKind, path string, body any) (int, error) {
	if c.outbox == nil {
		return 0, fmt.Errorf("httpclient: no outbox attached: %w", domain.ErrUnsupported)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, fmt.Errorf("httpclient: encode request: %w", err)
	}
	key, err := NewIdempotencyKey()
	if err != nil {
		return 0, err
	}
	return c.outbox.Enqueue(ports.OutboxEntry{
		Server: c.OutboxServer(), Method: http.MethodPost, Path: path, Body: raw,
		IdempotencyKey: key, Kind: kind,
	})
}

// SendOutbox sends one queued request with its original key. An entry of
// another server is never sent.
func (c *Client) SendOutbox(ctx context.Context, entry ports.OutboxEntry) error {
	if entry.Server != c.OutboxServer() {
		return &ports.DeliveryError{Retry: true, Class: "other_server"}
	}
	if err := ports.ValidateOutboxRequest(entry.Method, entry.Path, entry.Kind); err != nil {
		return &ports.DeliveryError{Class: ports.OutboxClassNotAllowed, Err: err}
	}
	err := c.doKeyed(ctx, entry.Method, entry.Path, json.RawMessage(entry.Body), nil, entry.IdempotencyKey)
	if err == nil {
		return nil
	}
	failure := c.DeliveryFailure(err)
	return &failure
}

// DeliveryFailure classifies an error of this client. Retryable: no HTTP
// answer (unreachable, timeout), 401 (auth), 408, 429 and 5xx. Every other 4xx, and a
// request the client itself finds invalid, is a rejection.
func (c *Client) DeliveryFailure(err error) ports.DeliveryError {
	var transport *transportFailure
	var conflict *ConflictError
	var api *APIError
	var delivery *ports.DeliveryError
	switch {
	case errors.As(err, &delivery):
		return *delivery
	case errors.Is(err, ErrTimeout), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return ports.DeliveryError{Retry: true, Class: ports.OutboxClassTimeout, Err: err}
	case errors.As(err, &transport):
		return ports.DeliveryError{Retry: true, Class: ports.OutboxClassUnreachable, Err: err}
	case errors.Is(err, ErrUnauthorized):
		return ports.DeliveryError{Retry: true, Class: ports.OutboxClassAuth, Err: err}
	case errors.Is(err, ErrForbidden):
		return ports.DeliveryError{Class: "http_403", Err: err}
	case errors.Is(err, domain.ErrNotFound):
		return ports.DeliveryError{Class: "http_404", Err: err}
	case errors.As(err, &conflict):
		return ports.DeliveryError{Class: "http_409", Err: err}
	case errors.Is(err, domain.ErrValidation):
		return ports.DeliveryError{Class: "invalid", Err: err}
	case errors.As(err, &api):
		return ports.DeliveryError{Retry: retryableStatus(api.StatusCode), Class: "http_" + strconv.Itoa(api.StatusCode), Err: err}
	default:
		// Not a delivery failure (a local error, a duplicate, a decode
		// error): never queued.
		return ports.DeliveryError{Class: "client", Err: err}
	}
}

func retryableStatus(status int) bool {
	return status >= 500 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status == http.StatusUnauthorized
}
