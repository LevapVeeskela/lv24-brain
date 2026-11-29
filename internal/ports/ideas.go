package ports

import (
	"context"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// RecordIdea is the record kind of an idea. Ideas are deliberately not part of
// recordKinds or RecordEditor: their trash and restore have dedicated verbs
// (`brain idea rm|restore`), so the generic record commands never move one.
const RecordIdea = "idea"

// IdeaFilter narrows ListIdeas.
//
// ProjectID empty lists every registered project plus orphan
// projects/*/ideas directories (an idea of a removed project stays readable).
// Statuses empty lists all five statuses. Tags keeps only ideas that carry
// every listed tag (case-insensitive exact match; empty keeps all). DueAfter is
// an inclusive lower bound and DueBefore an exclusive upper bound; an undated
// idea is excluded when either is set. Query is a case-insensitive substring
// over title, body and tags. Limit <= 0 means no store limit; the caller caps.
// The store applies Tags and every other predicate before Limit.
type IdeaFilter struct {
	ProjectID string
	Statuses  []domain.IdeaStatus
	Tags      []string
	DueBefore time.Time
	DueAfter  time.Time
	Query     string
	Limit     int
}

// IdeaStore is the optional persistence capability for ideas. It is separate
// from Store so server clients keep satisfying Store; the app type-asserts it
// and reports ErrUnsupported for a store without ideas.
//
// Project resolution (id/alias/path, cwd default, the personal fallback) lives
// in internal/app. A store only accepts a concrete registered project id and
// never invents or registers a project.
type IdeaStore interface {
	// AppendIdea writes one new idea file. It sets created_at/updated_at when
	// zero, defaults status to open and priority to normal, normalizes
	// provenance, allocates an id with domain.NewIdeaID(createdAt, title) when
	// empty, and refuses a non-empty id that is not IsRecordID("idea", id) or
	// an existing id (domain.ErrTargetExists). It never resolves a project
	// selector, registers a project or falls back to personal: ProjectID is an
	// already resolved, concrete registered id.
	AppendIdea(ctx context.Context, idea domain.Idea) (domain.SyncRevision, error)
	// ListIdeas scans the idea directories of registered projects and, when
	// ProjectID is empty, orphan projects/*/ideas directories, and returns a
	// deterministic order: open, doing, someday, done, dropped; dated before
	// undated; due ascending; high, normal, low; updated_at descending; id
	// ascending. Unparsable files are skipped and reported by ProblemReporter.
	ListIdeas(ctx context.Context, filter IdeaFilter) ([]domain.Idea, error)
	// GetIdea finds an idea by its globally unique id across registered
	// projects and orphan projects/*/ideas directories. A problem file returns
	// a domain.ProblemError instead of a zero idea.
	GetIdea(ctx context.Context, id string) (domain.Idea, error)
	// UpdateIdea rewrites the stored idea in place, preserving created_at and
	// the id, and moves the file when ProjectID changes. A known problem file
	// is never overwritten. It is MutateIdea with no revision check and a
	// mutation that replaces the whole stored idea.
	UpdateIdea(ctx context.Context, idea domain.Idea) error
	// MutateIdea is the atomic read-modify-write of one idea. Under the
	// interprocess lock of the idea's current file it re-reads the stored
	// idea, compares expectedUpdatedAt with the stored updated_at (zero skips
	// the check) and returns domain.RevisionConflictError on a mismatch, calls
	// mutate on the fresh copy, validates, advances updated_at and writes the
	// result in place or moves it when ProjectID changed. It returns the idea
	// as stored. An error from mutate aborts the write and is returned as is.
	// When the write committed but the file cannot be read back, it returns
	// the idea as written together with the error, so the caller can still
	// refresh derived state; on every other error the idea is zero.
	MutateIdea(ctx context.Context, id string, expectedUpdatedAt time.Time, mutate func(*domain.Idea) error) (domain.Idea, error)
	// TrashIdea moves a live idea to projects/<project>/trash/ideas/. The
	// project directory must exist; an orphan idea is trashable through its
	// stored project, but it is never re-registered.
	TrashIdea(ctx context.Context, projectID, id string) error
	// RestoreIdea moves a trashed idea back. The project must be registered.
	// ErrNotFound when the trash has no such idea; ErrConflict when a live
	// file already uses the id. A trash file that is not a valid idea, or an
	// id live in another project, is a domain.ProblemError and nothing moves.
	RestoreIdea(ctx context.Context, projectID, id string) error
}
