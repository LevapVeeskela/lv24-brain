package httpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Work sessions in server mode (S4 §6.2): the client implements the S1
// session ports over /v1/sessions, so `brain session …`, the session hooks
// and the brain_session MCP tool work unchanged. Session writes need the
// machine-bound token of `brain login --server`; the server takes the owner
// and the machine from it.

var _ ports.SessionStore = (*Client)(nil)

const (
	// sessionListPage is the page size of a session listing; the server
	// caps a page at 500.
	sessionListPage = 500
	// sessionListMax bounds an unlimited listing (ports.SessionFilter.Limit
	// <= 0) so a doctor or graph run never pages without end.
	sessionListMax = 20 * sessionListPage
	// sessionMutateAttempts bounds the compare-and-swap retries of a
	// mutation without an expected revision.
	sessionMutateAttempts = 3
	// machineTokenRequiredCode is the server's answer to a session write
	// with a token that is not bound to an enrolled machine.
	machineTokenRequiredCode = "machine_token_required"
	sessionStaleCode         = "session_stale"
)

// workSessionBody is a session as the server sends it: the S1 record plus its
// owner and visibility.
type workSessionBody struct {
	domain.Session
	UserID     string `json:"userId,omitempty"`
	Visibility string `json:"visibility,omitempty"`
}

type putSessionBody struct {
	domain.Session
	ExpectedUpdatedAt *time.Time `json:"expectedUpdatedAt,omitempty"`
	CreateOnly        bool       `json:"createOnly,omitempty"`
}

type putSessionPayload struct {
	Session workSessionBody `json:"session"`
	Created bool            `json:"created"`
}

func sessionPath(id string) string {
	return "/v1/sessions/" + url.PathEscape(id)
}

// CreateSession writes a new open session create-only. A session of the same
// project, harness and key (any start date) is returned unchanged. When
// queueFailedCreates is enabled and the server fails with a retryable error,
// the PUT is queued in the outbox and the prepared session is returned with a
// *ports.QueuedError so the caller can write the session pointer and queue
// subsequent events after the PUT.
func (c *Client) CreateSession(ctx context.Context, session domain.Session) (domain.Session, bool, error) {
	session, err := prepareNewSession(session)
	if err != nil {
		return domain.Session{}, false, err
	}
	key := domain.SessionKey(session.Harness, session.NativeID, session.MachineID)
	existing, err := c.FindSession(ctx, session.ProjectID, session.Harness, key)
	if err == nil {
		return existing, false, nil
	}
	body := putSessionBody{Session: session, CreateOnly: true}
	if !errors.Is(err, domain.ErrNotFound) {
		if queuedErr, queued := c.enqueueSessionPut(body, err); queued {
			return session, true, queuedErr
		}
		return domain.Session{}, false, err
	}
	stored, created, err := c.putSession(ctx, body)
	if err != nil {
		if queuedErr, queued := c.enqueueSessionPut(body, err); queued {
			return session, true, queuedErr
		}
		return domain.Session{}, false, err
	}
	return stored, created, nil
}

// prepareNewSession applies the ports.SessionStore defaults of a create.
func prepareNewSession(session domain.Session) (domain.Session, error) {
	if session.StartedAt.IsZero() {
		session.StartedAt = time.Now()
	}
	session.StartedAt = session.StartedAt.UTC().Truncate(time.Second)
	if session.Status == "" {
		session.Status = domain.SessionOpen
	}
	if session.Status != domain.SessionOpen {
		return domain.Session{}, domain.NewValidationError("session.status", "a new session must be open")
	}
	if session.SchemaVersion == 0 {
		session.SchemaVersion = domain.SessionSchemaVersion
	}
	id, err := domain.NewSessionID(session.Harness, session.NativeID, session.MachineID, session.StartedAt)
	if err != nil {
		return domain.Session{}, err
	}
	if session.ID != "" && session.ID != id {
		return domain.Session{}, domain.NewValidationError("session.id", "does not match the harness, native id, machine and start date")
	}
	session.ID = id
	if session.UpdatedAt.Before(session.StartedAt) {
		session.UpdatedAt = session.StartedAt
	}
	return session, session.Validate()
}

// GetSession reads one session. A session of another project is not found.
func (c *Client) GetSession(ctx context.Context, projectID, id string) (domain.Session, error) {
	if !domain.IsSessionID(id) {
		return domain.Session{}, fmt.Errorf("session %s: %w", id, domain.ErrNotFound)
	}
	var body workSessionBody
	if err := c.do(ctx, http.MethodGet, sessionPath(id), nil, nil, &body); err != nil {
		return domain.Session{}, err
	}
	if projectID != "" && body.ProjectID != projectID {
		return domain.Session{}, fmt.Errorf("session %s: %w", id, domain.ErrNotFound)
	}
	return body.Session, nil
}

// FindSession returns the session of projectID with harness and key.
func (c *Client) FindSession(ctx context.Context, projectID, harness, key string) (domain.Session, error) {
	query := url.Values{"harness": {harness}, "key": {key}, "limit": {"1"}}
	if projectID != "" {
		query.Set("project", projectID)
	}
	sessions, err := c.listSessionPage(ctx, query)
	if err != nil {
		return domain.Session{}, err
	}
	if len(sessions) == 0 {
		return domain.Session{}, fmt.Errorf("session %s-%s: %w", harness, key, domain.ErrNotFound)
	}
	return sessions[0], nil
}

// MutateSession reads the session, applies mutate and writes it back as a
// compare-and-swap on the revision read. Without expectedUpdatedAt a lost
// race is retried; with it the conflict is returned.
func (c *Client) MutateSession(ctx context.Context, projectID, id string, expectedUpdatedAt time.Time, mutate func(*domain.Session) error) (domain.Session, error) {
	for attempt := 1; ; attempt++ {
		current, err := c.GetSession(ctx, projectID, id)
		if err != nil {
			return domain.Session{}, err
		}
		if !expectedUpdatedAt.IsZero() && !expectedUpdatedAt.Equal(current.UpdatedAt) {
			return domain.Session{}, domain.NewRevisionConflictError(ports.RecordSession, id, current.UpdatedAt)
		}
		next := current
		if err := mutate(&next); err != nil {
			return domain.Session{}, err
		}
		if err := checkSessionMutation(current, next); err != nil {
			return domain.Session{}, err
		}
		revision := current.UpdatedAt
		body := putSessionBody{Session: next, ExpectedUpdatedAt: &revision}
		stored, _, err := c.putSession(ctx, body)
		if err == nil {
			return stored, nil
		}
		if ErrorCode(err) != sessionStaleCode {
			if queuedErr, queued := c.enqueueSessionPut(body, err); queued {
				return next, queuedErr
			}
			return domain.Session{}, err
		}
		if !expectedUpdatedAt.IsZero() || attempt >= sessionMutateAttempts {
			return domain.Session{}, domain.NewRevisionConflictError(ports.RecordSession, id, revision)
		}
	}
}

// checkSessionMutation refuses the identity changes ports.SessionStore
// refuses, before anything is sent.
func checkSessionMutation(current, next domain.Session) error {
	switch {
	case next.ID != current.ID, next.ProjectID != current.ProjectID, next.Harness != current.Harness,
		next.NativeID != current.NativeID, next.MachineID != current.MachineID,
		!next.StartedAt.Equal(current.StartedAt), next.SchemaVersion != current.SchemaVersion:
		return domain.NewValidationError("session", "id, project, harness, native id, machine, start and schema version cannot change")
	}
	return domain.ValidateSessionTransition(current.Status, next.Status)
}

// ListSessions returns the sessions the server lets this user read, newest
// start first. The server never reports problem files.
func (c *Client) ListSessions(ctx context.Context, filter ports.SessionFilter) ([]domain.Session, []ports.RecordProblem, error) {
	query := url.Values{}
	for name, value := range map[string]string{
		"project": filter.ProjectID, "harness": filter.Harness, "machine": filter.MachineID, "status": string(filter.Status),
	} {
		if value != "" {
			query.Set(name, value)
		}
	}
	if !filter.Since.IsZero() {
		query.Set("since", filter.Since.UTC().Format(time.RFC3339))
	}
	want := filter.Limit
	if want <= 0 || want > sessionListMax {
		want = sessionListMax
	}
	out := []domain.Session{}
	for offset := 0; len(out) < want; offset += sessionListPage {
		size := min(sessionListPage, want-len(out))
		query.Set("limit", strconv.Itoa(size))
		query.Set("offset", strconv.Itoa(offset))
		page, err := c.listSessionPage(ctx, query)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, page...)
		if len(page) < size {
			break
		}
	}
	return out, nil, nil
}

func (c *Client) listSessionPage(ctx context.Context, query url.Values) ([]domain.Session, error) {
	var payload struct {
		Items []workSessionBody `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/sessions", query, nil, &payload); err != nil {
		return nil, err
	}
	sessions := make([]domain.Session, 0, len(payload.Items))
	for _, item := range payload.Items {
		sessions = append(sessions, item.Session)
	}
	return sessions, nil
}

func (c *Client) putSession(ctx context.Context, body putSessionBody) (domain.Session, bool, error) {
	var payload putSessionPayload
	if err := c.do(ctx, http.MethodPut, sessionPath(body.ID), nil, body, &payload); err != nil {
		return domain.Session{}, false, err
	}
	return payload.Session.Session, payload.Created, nil
}

func (c *Client) enqueueSessionPut(body putSessionBody, cause error) (error, bool) {
	failure := c.DeliveryFailure(cause)
	if !failure.Retry || !c.queueFailedCreates || c.outbox == nil {
		return cause, false
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("httpclient: encode session put: %w", err), true
	}
	key, err := NewIdempotencyKey()
	if err != nil {
		return err, true
	}
	dropped, queueErr := c.outbox.Enqueue(ports.OutboxEntry{
		Server: c.OutboxServer(), Method: http.MethodPut, Path: sessionPath(body.ID), Body: raw,
		IdempotencyKey: key, Kind: ports.OutboxSessionPut, Attempts: 1, LastError: failure.Class,
	})
	if queueErr != nil {
		return fmt.Errorf("%w (the outbox could not store it: %v)", cause, queueErr), true
	}
	return &ports.QueuedError{Kind: ports.OutboxSessionPut, Class: failure.Class, Dropped: dropped}, true
}

// QueueSessionPut stores a session PUT in the outbox after a retryable failure
// (for example, closing a session while the server is offline).
func (c *Client) QueueSessionPut(session domain.Session, cause error) error {
	if c.outbox == nil {
		return cause
	}
	if err := session.Validate(); err != nil {
		return err
	}
	class := ports.OutboxClassUnreachable
	if cause != nil {
		failure := c.DeliveryFailure(cause)
		if !failure.Retry {
			return cause
		}
		class = failure.Class
	}
	raw, err := json.Marshal(putSessionBody{Session: session})
	if err != nil {
		return fmt.Errorf("httpclient: encode session put: %w", err)
	}
	key, err := NewIdempotencyKey()
	if err != nil {
		return err
	}
	dropped, queueErr := c.outbox.Enqueue(ports.OutboxEntry{
		Server: c.OutboxServer(), Method: http.MethodPut, Path: sessionPath(session.ID), Body: raw,
		IdempotencyKey: key, Kind: ports.OutboxSessionPut, Attempts: 1, LastError: class,
	})
	if queueErr != nil {
		return fmt.Errorf("%w (the outbox could not store it: %v)", cause, queueErr)
	}
	return &ports.QueuedError{Kind: ports.OutboxSessionPut, Class: class, Dropped: dropped}
}

// EnrolledMachineID returns the machine the stored login credential is bound
// to, or "" for a plain login, a static token or no credential. Session
// records need a machine-bound credential (S4 §6.2).
func (a *Auth) EnrolledMachineID(ctx context.Context) string {
	if a == nil {
		return ""
	}
	bundle, err := a.readBundle(ctx)
	if err != nil || bundle == nil || a.checkBundleServer(bundle) != nil {
		return ""
	}
	return bundle.MachineID
}

// SessionEventUploader is the server-mode session event log: every event is
// appended to the machine-local log (counters, reflection markers and
// `brain session show --events` read it) and each hook event is uploaded to
// the server at the upload level. A retryable failure (unreachable, timeout,
// 401, 408, 429, 5xx) is queued in the outbox as an events entry; any other
// failure (a 403 machine_token_required included) is returned and never
// queued, so a credential that cannot upload never fills the queue.
type SessionEventUploader struct {
	client  *Client
	local   ports.SessionEventLog
	level   domain.CaptureLevel
	now     func() time.Time
	mu      sync.Mutex
	lastSeq map[string]int64
}

var _ ports.SessionEventLog = (*SessionEventUploader)(nil)

// NewSessionEventUploader wraps local. level is the most an uploaded event
// may carry; until the server publishes its capture policy (S4 WP6) callers
// pass domain.CaptureMetadata. The outbox is the client's (SetOutbox).
func NewSessionEventUploader(client *Client, local ports.SessionEventLog, level domain.CaptureLevel) *SessionEventUploader {
	return &SessionEventUploader{
		client:  client,
		local:   local,
		level:   level,
		now:     time.Now,
		lastSeq: map[string]int64{},
	}
}

// SetLastSeq seeds the highest sequence number already used for sessionID,
// ensuring subsequent uploads across process boundaries receive strictly
// increasing seq values.
func (u *SessionEventUploader) SetLastSeq(sessionID string, seq int64) {
	if u == nil || seq <= 0 || sessionID == "" {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.lastSeq == nil {
		u.lastSeq = map[string]int64{}
	}
	if seq > u.lastSeq[sessionID] {
		u.lastSeq[sessionID] = seq
	}
}

// LastSeq returns the highest sequence number generated for sessionID.
func (u *SessionEventUploader) LastSeq(sessionID string) int64 {
	if u == nil || sessionID == "" {
		return 0
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.lastSeq[sessionID]
}

type sessionEventsBody struct {
	Events []ports.WorkSessionEvent `json:"events"`
}

// AppendSessionEvent appends locally, then uploads a hook event. A queued
// upload returns a *ports.QueuedError; the local append is kept either way.
func (u *SessionEventUploader) AppendSessionEvent(ctx context.Context, sessionID string, event domain.SessionEvent) error {
	localErr := u.local.AppendSessionEvent(ctx, sessionID, event)
	if !event.Kind.IsHookEvent() {
		return localErr
	}
	return errors.Join(localErr, u.upload(ctx, sessionID, event))
}

func (u *SessionEventUploader) upload(ctx context.Context, sessionID string, event domain.SessionEvent) error {
	limited, ok := domain.LimitSessionEvent(event, u.level)
	if !ok {
		return nil
	}
	if limited.At.IsZero() {
		limited.At = u.now()
	}
	limited.At = limited.At.UTC()
	u.mu.Lock()
	if u.lastSeq == nil {
		u.lastSeq = map[string]int64{}
	}
	seq := limited.At.UnixMicro()
	if prev := u.lastSeq[sessionID]; seq <= prev {
		seq = prev + 1
	}
	u.lastSeq[sessionID] = seq
	u.mu.Unlock()
	body := sessionEventsBody{Events: []ports.WorkSessionEvent{{Seq: seq, SessionEvent: limited}}}
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("httpclient: encode session events: %w", err)
	}
	key, err := NewIdempotencyKey()
	if err != nil {
		return err
	}
	path := sessionPath(sessionID) + "/events"
	err = u.client.doKeyed(ctx, http.MethodPost, path, json.RawMessage(raw), nil, key)
	if err == nil {
		return nil
	}
	failure := u.client.DeliveryFailure(err)
	if !failure.Retry || u.client.outbox == nil {
		return err
	}
	dropped, queueErr := u.client.outbox.Enqueue(ports.OutboxEntry{
		Server: u.client.OutboxServer(), Method: http.MethodPost, Path: path, Body: raw,
		IdempotencyKey: key, Kind: ports.OutboxEvents, Attempts: 1, LastError: failure.Class,
	})
	if queueErr != nil {
		return fmt.Errorf("%w (the outbox could not store it: %v)", err, queueErr)
	}
	return &ports.QueuedError{Kind: ports.OutboxEvents, Class: failure.Class, Dropped: dropped}
}

// ReadSessionEvents reads the machine-local log.
func (u *SessionEventUploader) ReadSessionEvents(ctx context.Context, sessionID string, limit int) ([]domain.SessionEvent, error) {
	return u.local.ReadSessionEvents(ctx, sessionID, limit)
}

// SessionEventCounters reads the machine-local counters.
func (u *SessionEventUploader) SessionEventCounters(ctx context.Context, sessionID string) (domain.SessionCounters, error) {
	return u.local.SessionEventCounters(ctx, sessionID)
}

// PruneSessionLogs prunes the machine-local logs only; the server keeps its
// copy under its own retention.
func (u *SessionEventUploader) PruneSessionLogs(ctx context.Context, cutoff time.Time) (int, error) {
	return u.local.PruneSessionLogs(ctx, cutoff)
}

// DeleteSessionLog deletes the machine-local log only.
func (u *SessionEventUploader) DeleteSessionLog(ctx context.Context, sessionID string) error {
	return u.local.DeleteSessionLog(ctx, sessionID)
}

// IsMachineTokenRequired reports whether err is the server refusing a
// session write because the credential is not bound to a machine.
func IsMachineTokenRequired(err error) bool {
	return errors.Is(err, ErrForbidden) && strings.EqualFold(ErrorCode(err), machineTokenRequiredCode)
}
