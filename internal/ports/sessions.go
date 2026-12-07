package ports

import (
	"context"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// RecordSession is the record kind of a hooked work session. It must equal
// domain.SessionKind (domain cannot import ports; a test guards it). Sessions
// are excluded from default retrieval, context packs and a default export: a
// plain search finds them only with an explicit kind filter.
const RecordSession = "session"

// SessionFilter narrows ListSessions. Every empty field keeps every value.
//
// ProjectID empty lists every registered project plus orphan
// projects/*/sessions directories; a non-empty id must be registered. Harness,
// MachineID and Status are exact matches. Since keeps sessions whose
// started_at is at or after it. Limit <= 0 means no store limit; it applies
// after every other predicate.
type SessionFilter struct {
	ProjectID string
	Harness   string
	MachineID string
	Status    domain.SessionStatus
	Since     time.Time
	Limit     int
}

// SessionStore is the optional persistence capability for session records:
// one file per session at projects/<project>/sessions/<id>.md, written only
// by the machine that hosts the session. Like MemoStore it is separate from
// Store; server mode has none and the app reports domain.ErrUnsupported.
//
// Every write validates the session with domain.Session.Validate, is atomic
// (temporary file and rename) and sets updated_at from the store clock, at
// least one second past the stored revision. Timestamps are stored in UTC
// with whole seconds.
type SessionStore interface {
	// CreateSession writes a new open session create-only. An empty ID is
	// derived with domain.NewSessionID; a supplied one must match it. A zero
	// StartedAt is the store clock, an empty Status is open, a zero
	// SchemaVersion is domain.SessionSchemaVersion; any other status is a
	// validation error. When the project already holds a session with the
	// same harness and key (any start date), that session is returned
	// unchanged with created false: a start hook may fire twice.
	CreateSession(ctx context.Context, session domain.Session) (stored domain.Session, created bool, err error)
	// GetSession reads one session by id. An empty projectID looks in every
	// project; an id stored in more than one project is then a
	// domain.ErrConflict naming them. A file that fails validation is a
	// domain.ProblemError with its path.
	GetSession(ctx context.Context, projectID, id string) (domain.Session, error)
	// FindSession returns the session of projectID whose file is
	// ses-*-<harness>-<key>.md, whatever its start date. A checkpoint or end
	// event does not know the start date, so it looks a session up by key
	// (domain.SessionKey), never by rebuilding the id. domain.ErrNotFound when
	// there is none.
	FindSession(ctx context.Context, projectID, harness, key string) (domain.Session, error)
	// MutateSession is the atomic read-modify-write of one session under the
	// interprocess lock of its file. A non-zero expectedUpdatedAt that
	// differs from the stored updated_at returns domain.RevisionConflictError
	// and writes nothing. A change of id, project, harness, native id,
	// machine id, start date or schema version is refused; a status change
	// must pass domain.ValidateSessionTransition. An error from mutate is
	// returned as is. A committed write that cannot be read back returns the
	// session as written together with the error; on every other error the
	// session is zero.
	MutateSession(ctx context.Context, projectID, id string, expectedUpdatedAt time.Time, mutate func(*domain.Session) error) (domain.Session, error)
	// ListSessions returns the sessions matching filter ordered by
	// started_at descending, then id ascending, and the files it skipped
	// because they could not be read as a valid session. Problem files are
	// never rewritten or deleted.
	ListSessions(ctx context.Context, filter SessionFilter) ([]domain.Session, []RecordProblem, error)
}
