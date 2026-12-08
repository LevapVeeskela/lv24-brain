package ports

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The outbox keeps server-mode hook writes that could not reach the server
// (spec S1 §6.6). One entry is one HTTP request, replayed later in creation
// order with the idempotency key it was first sent with, so a write that
// reached the server but whose answer was lost is never applied twice.

// OutboxKind names what a queued request creates.
type OutboxKind string

const (
	OutboxHandoff  OutboxKind = "handoff"
	OutboxDecision OutboxKind = "decision"
	OutboxNote     OutboxKind = "note"
	OutboxAttempt  OutboxKind = "attempt"
	// OutboxEvents is a session event batch (S4 §6.2): a POST to
	// /v1/sessions/<id>/events. It is the first kind dropped when the queue
	// is full.
	OutboxEvents OutboxKind = "events"
	// OutboxSessionPut is a work-session upsert (S4 §6.2): a PUT to
	// /v1/sessions/<id>. It is kept longer than OutboxEvents when full.
	OutboxSessionPut OutboxKind = "session_put"
)

// Valid reports whether k is a known kind.
func (k OutboxKind) Valid() bool {
	switch k {
	case OutboxHandoff, OutboxDecision, OutboxNote, OutboxAttempt, OutboxEvents, OutboxSessionPut:
		return true
	}
	return false
}

// outboxCollections maps each record kind to the API collection its create
// posts to. OutboxEvents posts to a session instead (outboxEventsPattern).
var outboxCollections = map[OutboxKind]string{
	OutboxHandoff: "handoffs", OutboxDecision: "decisions", OutboxNote: "notes", OutboxAttempt: "attempts",
}

var outboxPathPattern = regexp.MustCompile(`^/v1/projects/([^/?#\\\s]+)/(notes|decisions|attempts|handoffs)$`)

// outboxEventsPattern is the only path an OutboxEvents entry may post to; the
// segment must also be a session id (domain.IsSessionID).
var outboxEventsPattern = regexp.MustCompile(`^/v1/sessions/([^/]+)/events$`)

// outboxSessionPutPattern is the only path an OutboxSessionPut entry may put to;
// the segment must also be a session id (domain.IsSessionID).
var outboxSessionPutPattern = regexp.MustCompile(`^/v1/sessions/([^/]+)$`)

// ErrOutboxRequest marks a queued request that is not a record create this
// client may send: it is never sent.
var ErrOutboxRequest = errors.New("outbox: not an allowed record create")

// ValidateOutboxRequest is the allow-list of what an outbox entry may send: a
// POST to /v1/projects/<project>/<collection>, where the collection matches
// kind and the project segment is one escaped path segment (no "." or "..",
// no encoded "/" or "\"); for OutboxEvents, a POST to
// /v1/sessions/<session id>/events; or for OutboxSessionPut, a PUT to
// /v1/sessions/<session id>. Enqueue and replay both apply it, so a tampered
// file can never send anything else.
func ValidateOutboxRequest(method, path string, kind OutboxKind) error {
	if kind == OutboxSessionPut {
		if method != "PUT" {
			return fmt.Errorf("%w: method %q", ErrOutboxRequest, method)
		}
		session := outboxSessionPutPattern.FindStringSubmatch(path)
		if session == nil || !domain.IsSessionID(session[1]) {
			return fmt.Errorf("%w: path is not a session upsert", ErrOutboxRequest)
		}
		return nil
	}
	if method != "POST" {
		return fmt.Errorf("%w: method %q", ErrOutboxRequest, method)
	}
	if kind == OutboxEvents {
		events := outboxEventsPattern.FindStringSubmatch(path)
		if events == nil || !domain.IsSessionID(events[1]) {
			return fmt.Errorf("%w: path is not a session event upload", ErrOutboxRequest)
		}
		return nil
	}
	match := outboxPathPattern.FindStringSubmatch(path)
	if match == nil {
		return fmt.Errorf("%w: path is not a project record collection", ErrOutboxRequest)
	}
	if collection, ok := outboxCollections[kind]; !ok || collection != match[2] {
		return fmt.Errorf("%w: kind %q does not match the path", ErrOutboxRequest, kind)
	}
	project, err := url.PathUnescape(match[1])
	if err != nil || project == "." || project == ".." || strings.ContainsAny(project, "/\\") || strings.TrimSpace(project) == "" {
		return fmt.Errorf("%w: project segment is not one path segment", ErrOutboxRequest)
	}
	return nil
}

// Delivery failure classes kept in an entry and reported by a replay.
const (
	// OutboxClassAuth: the server answered 401; a login is required.
	OutboxClassAuth = "auth"
	// OutboxClassUnreachable: no HTTP answer (connection refused, reset).
	OutboxClassUnreachable = "unreachable"
	// OutboxClassTimeout: the request or the replay budget timed out.
	OutboxClassTimeout = "timeout"
	// OutboxClassNotAllowed: the entry is not an allowed record create.
	OutboxClassNotAllowed = "not_allowed"
)

// OutboxEntry is one queued request. Body is the JSON request body exactly as
// it is sent; it never contains a credential. Server identifies the server
// the entry belongs to (a digest of its base URL), so a queue is never
// replayed to another server. LastError is a short failure class such as
// "unreachable" or "http_503", never response text.
type OutboxEntry struct {
	ID             string
	CreatedAt      time.Time
	Server         string
	Method         string
	Path           string
	Body           []byte
	IdempotencyKey string
	Kind           OutboxKind
	Attempts       int
	LastError      string
}

// OutboxProblem is a queue file that could not be read as an entry. It is
// skipped and reported, never sent and never fatal.
type OutboxProblem struct {
	Name   string
	Reason string
}

// ErrOutboxBusy reports that another process is replaying the queue.
var ErrOutboxBusy = errors.New("outbox: another replay is running")

// Outbox stores queued requests. Enqueue applies the size limits and returns
// how many older entries it dropped to make room. List returns the entries
// in creation order. Lock serializes replays across processes; Enqueue does
// not need it.
type Outbox interface {
	Enqueue(entry OutboxEntry) (dropped int, err error)
	// Pending reports whether any queue file exists, without reading one.
	Pending() (bool, error)
	List() ([]OutboxEntry, []OutboxProblem, error)
	Update(entry OutboxEntry) error
	Remove(id string) error
	// Reject moves an entry the server refused to the rejected area and
	// returns how many older rejected entries it removed to stay in bounds.
	Reject(entry OutboxEntry) (removed int, err error)
	Lock() (release func(), err error)
}

// OutboxProjects remembers which project a checkout resolved to while the
// server was reachable, so a hook can still queue a write for the right
// project when the server is not. Paths are this machine's checkout paths.
type OutboxProjects interface {
	RememberProject(server, path, projectID string) error
	// Projects returns path -> project id for one server.
	Projects(server string) (map[string]string, error)
}

// OutboxSender sends queued requests to the configured server.
type OutboxSender interface {
	// OutboxServer is the Server value of entries meant for this server.
	OutboxServer() string
	// SendOutbox sends one entry with its idempotency key. nil means a 2xx
	// answer (an idempotent replay included); any failure is a
	// *DeliveryError.
	SendOutbox(ctx context.Context, entry OutboxEntry) error
	// DeliveryFailure classifies any error of this server's client: Retry is
	// true for a failure worth queueing (unreachable, timeout, 401, 408, 429, 5xx).
	DeliveryFailure(err error) DeliveryError
}

// RecordQueue turns record creates into queued requests without sending them;
// it is used when the server is already known to be unreachable. Each call
// returns how many older entries the queue dropped to make room.
type RecordQueue interface {
	QueueHandoff(handoff domain.Handoff) (dropped int, err error)
	QueueDecision(decision domain.Decision) (dropped int, err error)
}

// DeliveryError classifies a failed delivery. Class is a short token for logs
// and the entry ("unreachable", "timeout", "auth", "http_503", "http_400").
type DeliveryError struct {
	Retry bool
	Class string
	Err   error
}

func (e *DeliveryError) Error() string {
	verdict := "rejected"
	if e.Retry {
		verdict = "retryable"
	}
	if e.Err == nil {
		return fmt.Sprintf("delivery %s (%s)", verdict, e.Class)
	}
	return fmt.Sprintf("delivery %s (%s): %v", verdict, e.Class, e.Err)
}

func (e *DeliveryError) Unwrap() error { return e.Err }

// ErrQueued marks a write that was not sent now but stored in the outbox.
var ErrQueued = errors.New("write queued in the outbox for a later replay")

// QueuedError reports a queued write: the kind, the failure class that queued
// it and how many older entries the queue dropped to make room.
type QueuedError struct {
	Kind    OutboxKind
	Class   string
	Dropped int
}

func (e *QueuedError) Error() string {
	return fmt.Sprintf("%s: %s queued after %s", ErrQueued.Error(), e.Kind, e.Class)
}

func (e *QueuedError) Unwrap() error { return ErrQueued }
