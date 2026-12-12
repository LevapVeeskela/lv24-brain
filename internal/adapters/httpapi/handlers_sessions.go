package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Work sessions (S4 §6.2). Writes come only from the machine that hosts a
// session: the machine is the one the API token is bound to
// (MachineFromContext), never a client-supplied value, and the owner is the
// token's user. Reads follow the visibility of S4 §5: a session is private by
// default, a member always lists only their own sessions, an admin reads
// other users' sessions through the private-read hook.

// Error codes of the session routes.
const (
	machineTokenRequiredCode    = "machine_token_required"
	sessionMachineMismatchCode  = "session_machine_mismatch"
	sessionStatusConflictCode   = "session_status_conflict"
	sessionStaleCode            = "session_stale"
	sessionNotOwnedCode         = "session_not_owned"
	captureLevelExceededCode    = "capture_level_exceeded"
	idempotencyKeyRequiredCode  = "idempotency_key_required"
	sessionEventTooLargeCode    = "event_too_large"
	sessionBatchTooLargeCode    = "batch_too_large"
	sessionRateLimitedCode      = "rate_limited"
	idempotencyConflictCode     = "idempotency_conflict"
	privateReadKindSession      = "session"
	defaultSessionEventsPage    = 500
	maxSessionRecordsListed     = 500
	sessionIDNotFoundMessage    = "session not found"
	sessionMachineMismatchError = "this session was started on another machine"
)

// requireMachine returns the machine of a machine-bound token, or writes 403
// machine_token_required.
func requireMachine(w http.ResponseWriter, r *http.Request) (string, bool) {
	machineID := MachineFromContext(r.Context())
	if machineID == "" {
		writeErrorCode(w, http.StatusForbidden, machineTokenRequiredCode,
			"session writes need the machine credential of brain login --server")
		return "", false
	}
	return machineID, true
}

// sessionPathID returns the validated session id of the path. A malformed id
// is 404: it cannot name a session.
func sessionPathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !domain.IsSessionID(id) {
		writeErrorCode(w, http.StatusNotFound, "not_found", sessionIDNotFoundMessage)
		return "", false
	}
	return id, true
}

// putSessionRequest is the PUT /v1/sessions/{id} body: the S1 session record
// plus the upsert options. updatedAt is ignored (the server sets it).
type putSessionRequest struct {
	domain.Session
	// Visibility is private (the default) or project; org is refused.
	Visibility string `json:"visibility,omitempty"`
	// ExpectedUpdatedAt makes the write a compare-and-swap.
	ExpectedUpdatedAt *time.Time `json:"expectedUpdatedAt,omitempty"`
	// CreateOnly returns an existing session unchanged.
	CreateOnly bool `json:"createOnly,omitempty"`
}

// putSessionResponse is the upsert result.
type putSessionResponse struct {
	Session ports.WorkSession `json:"session"`
	Created bool              `json:"created"`
}

// putSession is PUT /v1/sessions/{id}: the idempotent upsert of a session by
// its owning machine. It can never change the owner or the machine: another
// user's id is 404 and another machine of the same user is 409.
func (a *API) putSession(w http.ResponseWriter, r *http.Request) {
	machineID, ok := requireMachine(w, r)
	if !ok {
		return
	}
	id, ok := sessionPathID(w, r)
	if !ok {
		return
	}
	var body putSessionRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	put, ok := a.sessionPut(w, r, id, machineID, body)
	if !ok {
		return
	}
	if _, ok := a.requireProject(w, r, put.Session.ProjectID, levelWrite); !ok {
		return
	}
	stored, created, err := a.store.PutWorkSession(r.Context(), put)
	if err != nil {
		a.writeSessionError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, putSessionResponse{Session: stored, Created: created})
}

// sessionPut validates the request before the store sees it, so a refusal
// never depends on whether the id exists.
func (a *API) sessionPut(w http.ResponseWriter, r *http.Request, id, machineID string, body putSessionRequest) (ports.WorkSessionPut, bool) {
	session := body.Session
	if session.ID == "" {
		session.ID = id
	}
	if session.ID != id {
		a.writeError(w, r, domain.NewValidationError("session.id", "must equal the id of the path"))
		return ports.WorkSessionPut{}, false
	}
	if session.MachineID != machineID {
		writeErrorCode(w, http.StatusConflict, sessionMachineMismatchCode, sessionMachineMismatchError)
		return ports.WorkSessionPut{}, false
	}
	visibility, err := domain.ParseVisibility("visibility", body.Visibility)
	if err != nil {
		a.writeError(w, r, err)
		return ports.WorkSessionPut{}, false
	}
	if visibility == domain.VisibilityOrg {
		a.writeError(w, r, domain.NewValidationError("visibility", "a session is private or project, never org"))
		return ports.WorkSessionPut{}, false
	}
	if session.SchemaVersion == 0 {
		session.SchemaVersion = domain.SessionSchemaVersion
	}
	session.StartedAt = session.StartedAt.UTC().Truncate(time.Second)
	if !session.EndedAt.IsZero() {
		session.EndedAt = session.EndedAt.UTC().Truncate(time.Second)
	}
	now := a.cfg.Now().UTC().Truncate(time.Second)
	session.UpdatedAt = now
	if now.Before(session.StartedAt) {
		session.UpdatedAt = session.StartedAt
	}
	principal, _ := principalFrom(r.Context())
	work := ports.WorkSession{Session: session, UserID: principal.User.ID, Visibility: visibility}
	check := work
	if check.Visibility == "" {
		check.Visibility = domain.VisibilityPrivate
	}
	if err := check.Validate(); err != nil {
		a.writeError(w, r, err)
		return ports.WorkSessionPut{}, false
	}
	put := ports.WorkSessionPut{Session: work, CreateOnly: body.CreateOnly, Now: now}
	if visibility == "" {
		// Applies only when the store creates the session; an update keeps
		// the stored visibility. An unreadable settings table must not fail
		// updates and heartbeats, so it falls back to private (narrowest).
		defaultVisibility, err := a.sessionVisibilityDefault(r.Context())
		if err != nil {
			a.logger.Warn("session default visibility unavailable; new sessions stay private",
				"request_id", requestIDFrom(r.Context()), "error", err)
		}
		put.DefaultVisibility = defaultVisibility
	}
	if body.ExpectedUpdatedAt != nil {
		put.ExpectedUpdatedAt = body.ExpectedUpdatedAt.UTC()
	}
	return put, true
}

// writeSessionError maps the session-specific store errors.
func (a *API) writeSessionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ports.ErrSessionMachineMismatch):
		writeErrorCode(w, http.StatusConflict, sessionMachineMismatchCode, sessionMachineMismatchError)
	case errors.Is(err, ports.ErrSessionStatusConflict):
		writeErrorCode(w, http.StatusConflict, sessionStatusConflictCode,
			"a closed or abandoned session cannot be reopened or moved to the other end state")
	case errors.Is(err, ports.ErrSessionStale):
		writeErrorCode(w, http.StatusConflict, sessionStaleCode, "the session changed since it was read; read it again")
	case errors.Is(err, domain.ErrNotFound):
		writeErrorCode(w, http.StatusNotFound, "not_found", sessionIDNotFoundMessage)
	default:
		a.writeError(w, r, err)
	}
}

// requireOwnedSession authorises a write to an existing session: another
// user's (or a missing) session is 404, another machine of the owner is 409.
func (a *API) requireOwnedSession(w http.ResponseWriter, r *http.Request, id, machineID string) bool {
	userID, owner, err := a.store.WorkSessionOwner(r.Context(), id)
	if err != nil {
		a.writeSessionError(w, r, err)
		return false
	}
	principal, _ := principalFrom(r.Context())
	if userID != principal.User.ID {
		writeErrorCode(w, http.StatusNotFound, "not_found", sessionIDNotFoundMessage)
		return false
	}
	if owner != machineID {
		writeErrorCode(w, http.StatusConflict, sessionMachineMismatchCode, sessionMachineMismatchError)
		return false
	}
	return true
}

// sessionEventsRequest is the POST /v1/sessions/{id}/events body.
type sessionEventsRequest struct {
	Events []ports.WorkSessionEvent `json:"events"`
}

// postSessionEvents is POST /v1/sessions/{id}/events: one batch of events
// with an Idempotency-Key. A replayed batch or seq is a no-op answered 200.
func (a *API) postSessionEvents(w http.ResponseWriter, r *http.Request) {
	machineID, ok := requireMachine(w, r)
	if !ok {
		return
	}
	id, ok := sessionPathID(w, r)
	if !ok {
		return
	}
	key, ok := requestIdempotencyKey(w, r)
	if !ok {
		return
	}
	if key == "" {
		writeErrorCode(w, http.StatusBadRequest, idempotencyKeyRequiredCode, "an event upload needs an Idempotency-Key header")
		return
	}
	if !a.requireOwnedSession(w, r, id, machineID) {
		return
	}
	rawBody, err := readBodyCapped(w, r, ports.MaxWorkSessionEventBatchBytes)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	principal, _ := principalFrom(r.Context())
	cacheKey := sessionEventIdempotencyKey{userID: principal.User.ID, sessionID: id, key: key}
	bodyHash := sha256.Sum256(rawBody)
	if status, cached, hit, conflict := a.sessionEventIdempotency.lookup(cacheKey, bodyHash); conflict {
		writeErrorCode(w, http.StatusConflict, idempotencyConflictCode, "Idempotency-Key was already used with a different request body")
		return
	} else if hit {
		w.Header().Set(IdempotentReplayHeader, "true")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(cached)
		return
	}
	var body sessionEventsRequest
	if err := decodeJSONBytes(rawBody, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	events, ok := a.checkSessionEvents(w, r, body.Events)
	if !ok {
		return
	}
	if allowed, wait := a.sessionEvents.take(machineID, len(events)); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Max(1, math.Ceil(wait.Seconds())))))
		writeErrorCode(w, http.StatusTooManyRequests, sessionRateLimitedCode, "too many session events from this machine; retry later")
		return
	}
	result, err := a.store.AppendWorkSessionEvents(r.Context(), id, events)
	if err != nil {
		a.writeSessionError(w, r, err)
		return
	}
	result.Duplicates += len(body.Events) - len(events)
	respBytes, err := json.Marshal(result)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	respBytes = append(respBytes, '\n')
	a.sessionEventIdempotency.store(cacheKey, bodyHash, http.StatusOK, respBytes)
	if result.Inserted == 0 && result.Dropped == 0 {
		w.Header().Set(IdempotentReplayHeader, "true")
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(respBytes)
}

// checkSessionEvents validates a batch against the S1 limits and the capture
// policy, drops repeated seqs within the batch and returns the events to
// store. It writes the error and returns false when the batch is refused.
func (a *API) checkSessionEvents(w http.ResponseWriter, r *http.Request, events []ports.WorkSessionEvent) ([]ports.WorkSessionEvent, bool) {
	if len(events) == 0 {
		a.writeError(w, r, domain.NewValidationError("events", "is required"))
		return nil, false
	}
	if len(events) > ports.MaxWorkSessionEventBatch {
		writeErrorCode(w, http.StatusRequestEntityTooLarge, sessionBatchTooLargeCode,
			"at most "+strconv.Itoa(ports.MaxWorkSessionEventBatch)+" events per upload")
		return nil, false
	}
	level := a.capturePolicy(r).Level
	seen := make(map[int64]bool, len(events))
	out := make([]ports.WorkSessionEvent, 0, len(events))
	for _, event := range events {
		if event.Seq <= 0 {
			a.writeError(w, r, domain.NewValidationError("events.seq", "must be a positive integer"))
			return nil, false
		}
		if err := event.Validate(); err != nil {
			a.writeError(w, r, err)
			return nil, false
		}
		if !domain.SessionEventFitsCaps(event.SessionEvent) {
			writeErrorCode(w, http.StatusBadRequest, sessionEventTooLargeCode, "an event field exceeds its size limit")
			return nil, false
		}
		if err := domain.ValidateSessionEventUpload(event.SessionEvent); err != nil {
			a.writeError(w, r, err)
			return nil, false
		}
		if !domain.SessionEventWithinLevel(event.SessionEvent, level) {
			writeErrorCode(w, http.StatusBadRequest, captureLevelExceededCode,
				"an event carries more than the server capture level "+string(level)+" allows")
			return nil, false
		}
		if seen[event.Seq] {
			continue
		}
		seen[event.Seq] = true
		event.SessionEvent = domain.CapSessionEvent(event.SessionEvent)
		event.At = event.At.UTC()
		out = append(out, event)
	}
	return out, true
}

// readBodyCapped reads a request body bounded to limit bytes.
func readBodyCapped(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, errBodyTooLarge
		}
		return nil, domain.NewValidationError("body", "invalid JSON")
	}
	return raw, nil
}

// decodeJSONBytes decodes a single JSON object rejecting unknown fields.
func decodeJSONBytes(raw []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return domain.NewValidationError("body", "is required")
		}
		return domain.NewValidationError("body", "invalid JSON")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return domain.NewValidationError("body", "must contain a single JSON object")
	}
	return nil
}

// listSessions is GET /v1/sessions. A caller who cannot read other users'
// private records (a member, or an admin token without the admin scope) is
// always filtered to their own sessions, whatever user= says (S4 §13 item 3).
// A project-limited token restricts the store listing before LIMIT is applied.
func (a *API) listSessions(w http.ResponseWriter, r *http.Request) {
	filter, err := sessionFilterFromQuery(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	principal, _ := principalFrom(r.Context())
	if filter.UserID == createdByMe {
		filter.UserID = principal.User.ID
	}
	createdBy, ok := createdByFilter(w, r)
	if !ok {
		return
	}
	if createdBy != "" {
		if filter.UserID != "" && filter.UserID != createdBy {
			a.writeError(w, r, domain.NewValidationError("createdBy", "names another user than user"))
			return
		}
		filter.UserID = createdBy
	}
	if !ports.RecordReaderFromContext(r.Context()).OthersPrivate {
		filter.UserID = principal.User.ID
	}
	if grant := grantFrom(r.Context()); grant.projectLimited() {
		filter.AllowedProjects = slices.Clone(grant.projects)
	}
	view, err := a.accessView(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	// The store drops what the caller cannot read before LIMIT, so limit and
	// offset count the sessions the caller gets; the check below stays as a
	// second line of defence.
	filter.HiddenProjects, filter.Viewer = view.unreadable(), principal.User.ID
	sessions, err := a.store.ListWorkSessions(r.Context(), filter)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	items := make([]ports.WorkSession, 0, len(sessions))
	for _, session := range sessions {
		if sessionReadable(view, principal.User.ID, session) {
			items = append(items, session)
		}
	}
	if !notePrivateReads(a, w, r, privateReadList, privateReadKindSession, items, sessionAccess) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// sessionFilterFromQuery parses the list filters: user, machine, project,
// harness, key, status, since (RFC 3339), limit and offset.
func sessionFilterFromQuery(r *http.Request) (ports.WorkSessionFilter, error) {
	limit, offset := limitOffset(r)
	filter := ports.WorkSessionFilter{
		UserID:    queryString(r, "user"),
		MachineID: strings.ToLower(queryString(r, "machine")),
		ProjectID: queryString(r, "project"),
		Harness:   strings.ToLower(queryString(r, "harness")),
		Key:       strings.ToLower(queryString(r, "key")),
		Status:    domain.SessionStatus(queryString(r, "status")),
		Limit:     limit,
		Offset:    offset,
	}
	if filter.Status != "" && !filter.Status.Valid() {
		return filter, domain.NewValidationError("status", "must be open, closed or abandoned")
	}
	if filter.Harness != "" {
		if err := domain.ValidateSessionHarness(filter.Harness); err != nil {
			return filter, err
		}
	}
	if filter.Key != "" && (filter.Harness == "" || len(filter.Key) != domain.SessionKeyLength) {
		return filter, domain.NewValidationError("key", "needs harness and 16 hex characters")
	}
	if raw := queryString(r, "since"); raw != "" {
		since, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return filter, domain.NewValidationError("since", "must be an RFC 3339 time")
		}
		filter.Since = since.UTC()
	}
	if raw := queryString(r, "until"); raw != "" {
		until, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return filter, domain.NewValidationError("until", "must be an RFC 3339 time")
		}
		filter.Until = until.UTC()
	}
	if raw := queryString(r, "outcome"); raw != "" {
		filter.Outcome = domain.SessionOutcome(raw)
		if !filter.Outcome.Valid() {
			return filter, domain.NewValidationError("outcome", "must be success, partial, failed or abandoned")
		}
	}
	return filter, nil
}

// sessionReadable applies the project side of a session read: the owner
// always reads their sessions; a project session needs read access to its
// project; another user's private session (the store let an admin see it)
// needs only the token's project allow-list.
func sessionReadable(view accessView, callerID string, session ports.WorkSession) bool {
	if session.UserID == callerID {
		return true
	}
	if session.Visibility.Effective() == domain.VisibilityPrivate {
		return view.grant.allowsProject(session.ProjectID)
	}
	return view.project(session.ProjectID).level >= levelRead
}

func sessionAccess(session ports.WorkSession) (string, domain.Visibility, string) {
	return session.ID, session.Visibility, session.UserID
}

// loadReadableSession loads the session of the path for a read; a session the
// caller may not read is 404. It records the private read of an admin.
func (a *API) loadReadableSession(w http.ResponseWriter, r *http.Request) (ports.WorkSession, bool) {
	id, ok := sessionPathID(w, r)
	if !ok {
		return ports.WorkSession{}, false
	}
	session, err := a.store.GetWorkSession(r.Context(), id)
	if err != nil {
		a.writeSessionError(w, r, err)
		return ports.WorkSession{}, false
	}
	view, err := a.accessView(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return ports.WorkSession{}, false
	}
	principal, _ := principalFrom(r.Context())
	if !sessionReadable(view, principal.User.ID, session) {
		writeErrorCode(w, http.StatusNotFound, "not_found", sessionIDNotFoundMessage)
		return ports.WorkSession{}, false
	}
	if !notePrivateReads(a, w, r, privateReadDetail, privateReadKindSession, []ports.WorkSession{session}, sessionAccess) {
		return ports.WorkSession{}, false
	}
	return session, true
}

// getSession is GET /v1/sessions/{id}.
func (a *API) getSession(w http.ResponseWriter, r *http.Request) {
	session, ok := a.loadReadableSession(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, session)
}

// listSessionEvents is GET /v1/sessions/{id}/events: events ordered by seq;
// after= pages past a seq.
func (a *API) listSessionEvents(w http.ResponseWriter, r *http.Request) {
	session, ok := a.loadReadableSession(w, r)
	if !ok {
		return
	}
	limit := queryInt(r, "limit")
	if limit <= 0 {
		limit = defaultSessionEventsPage
	}
	limit = min(limit, ports.MaxWorkSessionEvents)
	events, err := a.store.ListWorkSessionEvents(r.Context(), session.ID, max(queryInt64(r, "after"), 0), limit)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if events == nil {
		events = []ports.WorkSessionEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": events})
}

// listSessionRecords is GET /v1/sessions/{id}/records: the knowledge records
// whose session attribution names this session (its id or the harness's
// native id, which is what record attribution stores), through the caller's
// normal visibility and project access.
func (a *API) listSessionRecords(w http.ResponseWriter, r *http.Request) {
	session, ok := a.loadReadableSession(w, r)
	if !ok {
		return
	}
	refs := []string{session.ID}
	if session.NativeID != "" && session.NativeID != session.ID {
		refs = append(refs, session.NativeID)
	}
	records, err := a.store.ListSessionRecords(r.Context(), refs, session.UserID, session.ProjectID, maxSessionRecordsListed)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	view, err := a.accessView(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	items := make([]ports.SessionRecordRef, 0, len(records))
	for _, record := range records {
		if recordRefReadable(view, record) {
			items = append(items, record)
		}
	}
	reader := ports.RecordReaderFromContext(r.Context())
	var reads []privateRead
	for _, record := range items {
		if reader.ReadsOthersPrivate(record.Visibility, record.CreatedBy) {
			reads = append(reads, privateRead{Kind: record.Kind, ID: record.ID, OwnerID: record.CreatedBy})
		}
	}
	if !a.allowPrivateReads(w, r, privateReadList, reads) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// recordRefReadable is requireRecordRead for a listed record: the project ACL,
// or for an org record only the token's project allow-list.
func recordRefReadable(view accessView, record ports.SessionRecordRef) bool {
	if record.Visibility.Effective() == domain.VisibilityOrg {
		return view.grant.allowsProject(record.ProjectID)
	}
	return view.project(record.ProjectID).level >= levelRead
}

// requireSessionAttribution enforces S4 §6.2 on a record write: a write whose
// session attribution names a session the server knows in the same project
// (or without a project) must come from that session's user (403
// session_not_owned). Sessions in other projects are ignored so a caller
// cannot probe private sessions across projects; a session unknown to the
// server is accepted (its upload may still sit in the client's outbox).
func (a *API) requireSessionAttribution(w http.ResponseWriter, r *http.Request, projectID string, provenance domain.Provenance) bool {
	ref := strings.TrimSpace(provenance.Session)
	if ref == "" {
		return true
	}
	users, err := a.store.WorkSessionUsers(r.Context(), ref, projectID)
	if err != nil {
		a.writeError(w, r, err)
		return false
	}
	principal, _ := principalFrom(r.Context())
	if len(users) == 0 || slices.Contains(users, principal.User.ID) {
		return true
	}
	writeErrorCode(w, http.StatusForbidden, sessionNotOwnedCode, "the session named by this record belongs to another user")
	return false
}
