package ports

import (
	"context"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// SessionEventLog is the machine-local, append-only event log of hooked
// sessions. It is never synced and never indexed. Every method validates the
// session id with domain.IsSessionID before it touches a file.
type SessionEventLog interface {
	// AppendSessionEvent appends one event, already reduced, redacted and
	// capped by the caller. Past the per-session limits the event detail is
	// dropped but the event still counts.
	AppendSessionEvent(ctx context.Context, sessionID string, event domain.SessionEvent) error
	// ReadSessionEvents returns the stored events in append order. When more
	// than limit are stored, the most recent limit are returned; limit <= 0
	// means domain.MaxSessionEvents. A missing log returns no events.
	ReadSessionEvents(ctx context.Context, sessionID string, limit int) ([]domain.SessionEvent, error)
	// SessionEventCounters counts every appended event, including those past
	// the limits. FilesTouched and RecordsWritten are left zero.
	SessionEventCounters(ctx context.Context, sessionID string) (domain.SessionCounters, error)
	// PruneSessionLogs removes the logs whose last modification is before
	// cutoff and reports how many sessions were removed.
	PruneSessionLogs(ctx context.Context, cutoff time.Time) (int, error)
	// DeleteSessionLog removes the log of one session; a missing log is not
	// an error.
	DeleteSessionLog(ctx context.Context, sessionID string) error
}

// SessionPointer maps a harness session to its session record: the session
// id and the project it belongs to. The per-prompt and per-tool hooks do not
// know the start date in the session id and must not resolve the project
// through the store, so session start leaves this pointer behind.
type SessionPointer struct {
	SessionID string `json:"session_id"`
	ProjectID string `json:"project_id"`
}

// SessionPointerStore keeps machine-local session pointers next to the event
// logs, keyed by harness and native session id. Pointers are pruned with the
// logs.
type SessionPointerStore interface {
	// WriteSessionPointer stores the pointer atomically, replacing any
	// earlier one for the same harness and native id.
	WriteSessionPointer(ctx context.Context, harness, nativeID string, pointer SessionPointer) error
	// ReadSessionPointer returns domain.ErrNotFound when there is no usable
	// pointer (missing, unreadable or holding an invalid session id).
	ReadSessionPointer(ctx context.Context, harness, nativeID string) (SessionPointer, error)
}
