package ports

import (
	"fmt"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Work sessions on the server (S4 §6.2). A work session is the S1 session
// record owned by one user and one enrolled machine; its events are the
// metadata of the machine-local event log the capture policy lets the client
// upload. These types are shared by the HTTP layer, its stores and the
// client so the wire and the store keep one shape.

// Server limits of the session routes (S1 §4.3, S4 §12).
const (
	// MaxWorkSessionEvents is the number of events the server stores per
	// session (S1 §4.3); later events are accepted and dropped.
	MaxWorkSessionEvents = domain.MaxSessionEvents
	// MaxWorkSessionEventBytes bounds the stored event data of one session
	// (S1 §4.3: 2 MiB); later events are accepted and dropped.
	MaxWorkSessionEventBytes = domain.MaxSessionLogBytes
	// MaxWorkSessionEventBatch is the most events one upload may carry.
	MaxWorkSessionEventBatch = 100
	// MaxWorkSessionEventBatchBytes bounds the JSON body of one upload.
	MaxWorkSessionEventBatchBytes = 2 << 20
	// WorkSessionEventRateLimit is the number of events one machine may
	// upload per minute (S4 §12).
	WorkSessionEventRateLimit = 600
	// MaxTranscriptCompressedBytes bounds a gzip transcript upload (S4 §6.2).
	MaxTranscriptCompressedBytes = 20 << 20
	// MaxTranscriptDecompressedBytes bounds what a transcript may inflate
	// to; past it the upload is refused, so a gzip bomb never fills the disk.
	MaxTranscriptDecompressedBytes = 200 << 20
)

// Errors of a session upsert. Both wrap a domain sentinel so a generic
// mapping still answers with the right class.
var (
	// ErrSessionMachineMismatch: the session belongs to the caller but was
	// started on another machine.
	ErrSessionMachineMismatch = fmt.Errorf("session belongs to another machine: %w", domain.ErrConflict)
	// ErrSessionStatusConflict: the upsert would move the status backwards
	// (closed or abandoned to open, or between the two end states).
	ErrSessionStatusConflict = fmt.Errorf("session status cannot change this way: %w", domain.ErrConflict)
	// ErrSessionStale: expectedUpdatedAt does not match the stored session.
	ErrSessionStale = fmt.Errorf("session was changed since it was read: %w", domain.ErrConflict)
)

// WorkSession is a session record as the server stores it: the S1 record plus
// its owner and visibility. The owner (UserID) and the machine are fixed at
// the first write and never change.
type WorkSession struct {
	domain.Session
	UserID     string            `json:"userId"`
	Visibility domain.Visibility `json:"visibility"`
}

// WorkSessionFilter narrows a session listing. Empty fields keep every value.
// Key keeps sessions whose id ends with -<harness>-<key> (S1: a checkpoint
// finds its session by key, whatever the start date); it needs Harness.
// AllowedProjects, when non-empty, restricts results to those project IDs
// before LIMIT/OFFSET are applied.
type WorkSessionFilter struct {
	UserID          string
	MachineID       string
	ProjectID       string
	AllowedProjects []string
	// HiddenProjects drops the sessions of these projects unless Viewer
	// owns them: the projects a caller may not read (a restricted project
	// without membership). The store applies it before LIMIT, so a page
	// holds only sessions the caller gets. Empty keeps all.
	HiddenProjects []string
	// Viewer is the caller HiddenProjects exempts.
	Viewer       string
	Harness      string
	Key          string
	Status       domain.SessionStatus
	Since        time.Time
	Until        time.Time // started at or before; zero keeps all
	UpdatedSince time.Time // updated at or after; zero keeps all
	// Outcome keeps sessions with this reflection outcome; "" keeps all.
	Outcome domain.SessionOutcome
	// NativeID keeps the sessions with this harness-native session id; ""
	// keeps all. It is used with Harness.
	NativeID string
	Limit    int
	Offset   int
}

// WorkSessionEvent is one uploaded event: the event of the S1 log plus the
// client's sequence number. Seq is unique per session; a repeated seq is a
// no-op. Gaps are allowed and reads order by seq.
type WorkSessionEvent struct {
	Seq int64 `json:"seq"`
	domain.SessionEvent
}

// WorkSessionPut is one idempotent upsert of a session by its owning machine.
type WorkSessionPut struct {
	// Session carries the owner (UserID, taken from the credential) and the
	// machine (Session.MachineID, equal to the credential's machine).
	Session WorkSession
	// ExpectedUpdatedAt, when non-zero, must equal the stored updated_at
	// (compare-and-swap); otherwise ErrSessionStale.
	ExpectedUpdatedAt time.Time
	// CreateOnly returns an existing session unchanged (created false).
	CreateOnly bool
	// Now is the server clock; updated_at becomes Now, at least one second
	// past the stored value.
	Now time.Time
	// DefaultVisibility is the visibility of a new session that names none
	// (the setting visibility.sessions); empty means private. An existing
	// session keeps its visibility.
	DefaultVisibility domain.Visibility
}

// WorkSessionAppend is the outcome of an event upload.
type WorkSessionAppend struct {
	// Inserted events were new.
	Inserted int `json:"inserted"`
	// Duplicates repeated a stored seq and were ignored.
	Duplicates int `json:"duplicates"`
	// Dropped were new but past the per-session limits.
	Dropped int `json:"dropped"`
}

// SessionRecordRef names one knowledge record attributed to a session.
type SessionRecordRef struct {
	Kind       string            `json:"kind"`
	ID         string            `json:"id"`
	ProjectID  string            `json:"projectId"`
	Title      string            `json:"title"`
	Visibility domain.Visibility `json:"visibility"`
	CreatedBy  string            `json:"createdBy,omitempty"`
}

// PlanWorkSessionPut decides what an upsert writes. stored is nil when the id
// is new. It applies, in order: the owner rule (another user's session is
// domain.ErrNotFound, so its existence never leaks), the machine rule
// (ErrSessionMachineMismatch), the compare-and-swap, create-only, the fixed
// identity fields, the status rule and domain validation. write is false when
// the stored session is returned unchanged. Both stores call it inside their
// transaction, so the rules hold under concurrent writers.
func PlanWorkSessionPut(stored *WorkSession, put WorkSessionPut) (result WorkSession, write bool, err error) {
	incoming := put.Session
	if stored == nil {
		if incoming.Visibility == "" {
			incoming.Visibility = put.DefaultVisibility
		}
		return planWorkSessionCreate(incoming, put.Now)
	}
	if stored.UserID != incoming.UserID {
		return WorkSession{}, false, fmt.Errorf("session %s: %w", incoming.ID, domain.ErrNotFound)
	}
	if stored.MachineID != incoming.MachineID {
		return WorkSession{}, false, ErrSessionMachineMismatch
	}
	if !put.ExpectedUpdatedAt.IsZero() && !put.ExpectedUpdatedAt.Equal(stored.UpdatedAt) {
		return WorkSession{}, false, ErrSessionStale
	}
	if put.CreateOnly {
		return *stored, false, nil
	}
	if err := checkFixedSessionFields(stored.Session, incoming.Session); err != nil {
		return WorkSession{}, false, err
	}
	if incoming.Status != stored.Status && !stored.Status.CanTransitionTo(incoming.Status) {
		return WorkSession{}, false, ErrSessionStatusConflict
	}
	next := incoming
	if next.Visibility != "" && next.Visibility != stored.Visibility {
		return WorkSession{}, false, domain.NewValidationError("session.visibility", "visibility cannot be changed by PUT; use the share route")
	}
	next.Visibility = stored.Visibility
	next.UpdatedAt = nextSessionUpdate(stored.UpdatedAt, put.Now)
	if err := next.Validate(); err != nil {
		return WorkSession{}, false, err
	}
	return next, true, nil
}

func planWorkSessionCreate(incoming WorkSession, now time.Time) (WorkSession, bool, error) {
	if incoming.Visibility == "" {
		incoming.Visibility = domain.VisibilityPrivate
	}
	incoming.UpdatedAt = nextSessionUpdate(time.Time{}, now)
	if incoming.UpdatedAt.Before(incoming.StartedAt) {
		incoming.UpdatedAt = incoming.StartedAt
	}
	if err := incoming.Validate(); err != nil {
		return WorkSession{}, false, err
	}
	return incoming, true, nil
}

// Validate checks a work session: the S1 record rules, an owner and a
// visibility that is private or project (S4 §5: sessions are never org).
func (s WorkSession) Validate() error {
	if s.UserID == "" {
		return domain.NewValidationError("session.userId", "is required")
	}
	if s.Visibility != domain.VisibilityPrivate && s.Visibility != domain.VisibilityProject {
		return domain.NewValidationError("session.visibility", "must be private or project")
	}
	return s.Session.Validate()
}

func checkFixedSessionFields(stored, incoming domain.Session) error {
	switch {
	case stored.ProjectID != incoming.ProjectID:
		return domain.NewValidationError("session.projectId", "cannot change")
	case stored.Harness != incoming.Harness, stored.NativeID != incoming.NativeID:
		return domain.NewValidationError("session.harness", "harness and native id cannot change")
	case !stored.StartedAt.Equal(incoming.StartedAt):
		return domain.NewValidationError("session.startedAt", "cannot change")
	}
	return nil
}

// nextSessionUpdate is updated_at of a write at now: whole UTC seconds, at
// least one second past previous (the S1 store rule).
func nextSessionUpdate(previous, now time.Time) time.Time {
	next := now.UTC().Truncate(time.Second)
	if !previous.IsZero() && !next.After(previous) {
		next = previous.Add(time.Second)
	}
	return next
}

// SessionRecordTitle is the listed title of a handoff, which has no title:
// the first line of its summary, cut to 120 bytes on a rune boundary.
func SessionRecordTitle(summary string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(summary), "\n")
	return domain.TruncateSessionBytes(strings.TrimSpace(line), 120)
}
