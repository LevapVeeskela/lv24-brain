// Package dataset builds training datasets from a brain (spec S6): it reads a
// filtered, consented snapshot of the records, runs one recipe over it,
// scrubs every example with internal/scrub, applies the quality rules, splits
// the examples by group, renders one format and writes the data files, the
// scrub report, a dataset card and a manifest through a Writer. Inspect reads
// a produced dataset back and verifies it.
//
// The package depends on ports and domain only. It reads the store through
// its list methods and never writes into the data directory: building a
// dataset is read-only for the brain. It makes no network and no model call.
//
// A build is deterministic: the same snapshot, recipe, filters, format, seed
// and options give byte-identical files. The only wall-clock value is the
// manifest creation time, which the caller injects (zero leaves it out).
package dataset

import (
	"context"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// RecordSource is the read side of the store a build needs: projects and the
// four curated record kinds. fsstore, the eval corpus view and the server
// client satisfy it. Only these methods are called.
type RecordSource interface {
	ListProjects(ctx context.Context) ([]domain.Project, error)
	ListNotes(ctx context.Context, projectID string) ([]domain.Note, error)
	ListDecisions(ctx context.Context, projectID string) ([]domain.Decision, error)
	ListAttempts(ctx context.Context, projectID string) ([]domain.Attempt, error)
	ListHandoffs(ctx context.Context, projectID string) ([]domain.Handoff, error)
}

// TakeawayLister is the optional takeaway read capability (S2). A source
// without it yields no takeaways.
type TakeawayLister interface {
	ListTakeaways(ctx context.Context, filter ports.TakeawayFilter) ([]domain.Takeaway, []ports.RecordProblem, error)
}

// SessionLister is the optional session read capability (S1). A source
// without it yields no sessions, and a model filter then selects no curated
// record (their model is known only through their session).
type SessionLister interface {
	ListSessions(ctx context.Context, filter ports.SessionFilter) ([]domain.Session, []ports.RecordProblem, error)
}

// RevisionReader is the optional capability that names the data revision a
// build read; the manifest records it.
type RevisionReader interface {
	CurrentRevision(ctx context.Context) (domain.SyncRevision, error)
}

// Ownership is the owner and visibility of one record, as plain strings (a
// server user id and its visibility value). Empty means unknown.
type Ownership struct {
	Owner      string
	Visibility string
}

// OwnershipLister is the optional capability of a source that knows who owns
// each record (server mode). It returns the ownership of the records of one
// project keyed by domain.DatasetSourceRef.Key(); a record missing from the
// map is unknown. Consent.AllowRecord sees these values.
type OwnershipLister interface {
	ListOwnership(ctx context.Context, projectID string) (map[string]Ownership, error)
}

// EventReader reads the event log of one session (S1). Recipes reach it only
// through Snapshot.SessionEvents, which refuses sessions outside the snapshot.
type EventReader interface {
	ReadSessionEvents(ctx context.Context, sessionID string, limit int) ([]domain.SessionEvent, error)
}
