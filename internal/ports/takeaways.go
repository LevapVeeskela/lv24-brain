package ports

import (
	"context"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// RecordTakeaway is the record kind of a takeaway: a positive or negative
// lesson drawn from a session. It must equal domain.TakeawayKind (domain
// cannot import ports; a test guards it).
const RecordTakeaway = "takeaway"

// TakeawayFilter narrows ListTakeaways. Every empty field keeps every value.
//
// ProjectID empty lists every registered project, orphan
// projects/*/takeaways directories and global/takeaways; a non-empty id must
// be registered and lists that project only, plus global/takeaways when
// IncludeGlobal is set. Scope, Polarity and Status are exact matches; Scope
// global with an empty ProjectID lists global/takeaways only. Limit <= 0
// means no store limit; it applies after every other predicate.
type TakeawayFilter struct {
	ProjectID     string
	IncludeGlobal bool
	Scope         domain.TakeawayScope
	Polarity      domain.TakeawayPolarity
	Status        domain.TakeawayStatus
	Limit         int
}

// TakeawayStore is the optional persistence capability for takeaways: one
// file per takeaway at projects/<project>/takeaways/<id>.md, or
// global/takeaways/<id>.md for scope global (empty project id). Like
// SessionStore it is separate from Store; server mode has none and the app
// reports domain.ErrUnsupported.
//
// Every write normalises the takeaway with domain.NormalizeTakeaway,
// validates it with domain.Takeaway.Validate, is atomic (temporary file and
// rename) and stores timestamps in UTC with whole seconds. A read normalises
// too, so a file written by an older version is repaired in memory, never
// refused for a stale fingerprint or a low seen counter. Unlike a session
// file, a takeaway file can be written by more than one machine: the git
// merge driver lv24-takeaways merges two versions with
// domain.MergeTakeaways.
type TakeawayStore interface {
	// CreateTakeaway writes a new takeaway create-only. The id must already
	// be set (domain.NewTakeaway builds it from redacted text); an existing
	// file with that id is a domain.ErrConflict and nothing is written. A
	// zero created_at or updated_at is the store clock.
	CreateTakeaway(ctx context.Context, takeaway domain.Takeaway) (domain.Takeaway, error)
	// GetTakeaway reads one takeaway by id. An empty projectID looks in
	// every project and in global/takeaways; an id stored in more than one
	// place is then a domain.ErrConflict naming them. A file that fails
	// validation is a domain.ProblemError with its path.
	GetTakeaway(ctx context.Context, projectID, id string) (domain.Takeaway, error)
	// MutateTakeaway is the atomic read-modify-write of one takeaway under
	// the interprocess lock of its file. A non-zero expectedUpdatedAt that
	// differs from the stored updated_at returns
	// domain.RevisionConflictError and writes nothing. A change of id,
	// project, scope, origin, first producer (session, harness) or
	// created_at is refused. updated_at is whatever mutate left when it is
	// later than the stored value, otherwise the store clock, at least one
	// second past the stored revision. An error from mutate is returned as
	// is. A committed write that cannot be read back returns the takeaway
	// as written together with the error; on every other error the takeaway
	// is zero.
	MutateTakeaway(ctx context.Context, projectID, id string, expectedUpdatedAt time.Time, mutate func(*domain.Takeaway) error) (domain.Takeaway, error)
	// ListTakeaways returns the takeaways matching filter ordered by
	// updated_at descending, then id ascending, and the files it skipped
	// because they could not be read as a valid takeaway. Problem files are
	// never rewritten or deleted.
	ListTakeaways(ctx context.Context, filter TakeawayFilter) ([]domain.Takeaway, []RecordProblem, error)
}

// TakeawaySearcher is implemented by a takeaway store that searches takeaway
// text itself: the server client (GET /v1/takeaways?query=), where the
// search index holds no takeaways. query uses websearch syntax: words are
// ANDed, a bare "or" separates alternatives. The filter's project, global,
// status and limit rules are those of ListTakeaways; the result is newest
// updated first.
type TakeawaySearcher interface {
	SearchTakeaways(ctx context.Context, filter TakeawayFilter, query string) ([]domain.Takeaway, error)
}
