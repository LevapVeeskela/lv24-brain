package httpapi

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// WorkSessionStore persists work sessions and their events (S4 §6.2,
// migration 0015).
//
// Visibility: GetWorkSession, ListWorkSessions and ListSessionRecords apply
// ports.RecordReaderFromContext like every knowledge read, so another user's
// private session is absent (domain.ErrNotFound for a get). The owner and
// machine lookups used to authorise writes (WorkSessionOwner,
// WorkSessionUsers) are not filtered: they return ids only.
type WorkSessionStore interface {
	// PutWorkSession applies ports.PlanWorkSessionPut atomically and stores
	// the result. created is true for a new session.
	PutWorkSession(ctx context.Context, put ports.WorkSessionPut) (session ports.WorkSession, created bool, err error)
	// GetWorkSession loads one session through the reader's filter.
	GetWorkSession(ctx context.Context, id string) (ports.WorkSession, error)
	// WorkSessionOwner returns the owner and machine of a session, unfiltered.
	WorkSessionOwner(ctx context.Context, id string) (userID, machineID string, err error)
	// ListWorkSessions returns sessions newest start first through the
	// reader's filter.
	ListWorkSessions(ctx context.Context, filter ports.WorkSessionFilter) ([]ports.WorkSession, error)
	// AppendWorkSessionEvents stores new events; a stored seq is a no-op.
	// Past ports.MaxWorkSessionEvents or ports.MaxWorkSessionEventBytes per
	// session new events are dropped. A missing session is ErrNotFound.
	AppendWorkSessionEvents(ctx context.Context, sessionID string, events []ports.WorkSessionEvent) (ports.WorkSessionAppend, error)
	// ListWorkSessionEvents returns events with seq > afterSeq, ascending.
	ListWorkSessionEvents(ctx context.Context, sessionID string, afterSeq int64, limit int) ([]ports.WorkSessionEvent, error)
	// WorkSessionUsers returns the distinct owners of the sessions whose id
	// or native id equals ref within projectID (or project-less sessions),
	// unfiltered.
	WorkSessionUsers(ctx context.Context, ref, projectID string) ([]string, error)
	// ListSessionRecords returns the knowledge records whose session
	// attribution is one of refs for ownerID (and projectID when non-empty),
	// through the reader's filter.
	ListSessionRecords(ctx context.Context, refs []string, ownerID, projectID string, limit int) ([]ports.SessionRecordRef, error)
}

// CapturePolicy is what the server lets clients capture (S4 §7): the level of
// uploaded events and whether full transcripts may be uploaded.
type CapturePolicy struct {
	Level            domain.CaptureLevel
	TranscriptUpload bool
}

// defaultCapturePolicy is metadata only, no transcripts: what the server
// applies when the settings cannot be read (it fails closed).
var defaultCapturePolicy = CapturePolicy{Level: domain.CaptureMetadata}

// capturePolicy returns the capture policy for a request.
func (a *API) capturePolicy(r *http.Request) CapturePolicy {
	if a.capturePolicyHook == nil {
		return defaultCapturePolicy
	}
	return a.capturePolicyHook(r)
}

// eventLimiter is a fixed-window counter of uploaded events per machine
// (S4 §12: 600 events per minute per machine).
type eventLimiter struct {
	mu          sync.Mutex
	max         int
	window      time.Duration
	now         func() time.Time
	windowStart time.Time
	counts      map[string]int
}

func newEventLimiter(max int, window time.Duration, now func() time.Time) *eventLimiter {
	return &eventLimiter{max: max, window: window, now: now, windowStart: now(), counts: map[string]int{}}
}

// take admits n events for key, or returns how long to wait before the
// window resets.
func (l *eventLimiter) take(key string, n int) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if elapsed := now.Sub(l.windowStart); elapsed >= l.window || elapsed < 0 {
		l.windowStart = now
		l.counts = map[string]int{}
	}
	if l.counts[key]+n > l.max {
		return false, l.window - now.Sub(l.windowStart)
	}
	l.counts[key] += n
	return true, 0
}

const (
	sessionEventIdempotencyMaxEntries = 4096
	sessionEventIdempotencyTTL        = 15 * time.Minute
)

type sessionEventIdempotencyKey struct {
	userID    string
	sessionID string
	key       string
}

type sessionEventIdempotencyEntry struct {
	bodySHA256 [32]byte
	status     int
	response   []byte
	expiresAt  time.Time
}

type sessionEventIdempotencyCache struct {
	mu      sync.Mutex
	max     int
	ttl     time.Duration
	now     func() time.Time
	entries map[sessionEventIdempotencyKey]sessionEventIdempotencyEntry
	order   []sessionEventIdempotencyKey
}

func newSessionEventIdempotencyCache(now func() time.Time) *sessionEventIdempotencyCache {
	if now == nil {
		now = time.Now
	}
	return &sessionEventIdempotencyCache{
		max:     sessionEventIdempotencyMaxEntries,
		ttl:     sessionEventIdempotencyTTL,
		now:     now,
		entries: map[sessionEventIdempotencyKey]sessionEventIdempotencyEntry{},
	}
}

func (c *sessionEventIdempotencyCache) lookup(k sessionEventIdempotencyKey, bodyHash [32]byte) (status int, response []byte, hit, conflict bool) {
	if c == nil {
		return 0, nil, false, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	entry, ok := c.entries[k]
	if !ok {
		return 0, nil, false, false
	}
	if !now.Before(entry.expiresAt) {
		delete(c.entries, k)
		return 0, nil, false, false
	}
	if entry.bodySHA256 != bodyHash {
		return 0, nil, false, true
	}
	return entry.status, slices.Clone(entry.response), true, false
}

func (c *sessionEventIdempotencyCache) store(k sessionEventIdempotencyKey, bodyHash [32]byte, status int, response []byte) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.purgeExpiredLocked(now)
	entry := sessionEventIdempotencyEntry{
		bodySHA256: bodyHash,
		status:     status,
		response:   slices.Clone(response),
		expiresAt:  now.Add(c.ttl),
	}
	if _, exists := c.entries[k]; exists {
		c.entries[k] = entry
		return
	}
	for len(c.entries) >= c.max && len(c.order) > 0 {
		oldest := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, oldest)
	}
	c.entries[k] = entry
	c.order = append(c.order, k)
}

func (c *sessionEventIdempotencyCache) purgeExpiredLocked(now time.Time) {
	for len(c.order) > 0 {
		oldest := c.order[0]
		entry, ok := c.entries[oldest]
		if !ok {
			c.order = c.order[1:]
			continue
		}
		if now.Before(entry.expiresAt) {
			break
		}
		delete(c.entries, oldest)
		c.order = c.order[1:]
	}
}
