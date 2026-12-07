package ports

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Vector origins stored in the sidecar (spec S3 §6.1).
const (
	// VectorOriginEmbedded marks a vector the local embedder produced.
	VectorOriginEmbedded = "embedded"
	// VectorOriginForeignPrefix starts the origin of a vector taken from a
	// connection's store: "foreign:<connection id>".
	VectorOriginForeignPrefix = "foreign:"
)

// ForeignVectorOrigin returns the origin of a vector read from connectionID.
func ForeignVectorOrigin(connectionID string) string {
	return VectorOriginForeignPrefix + connectionID
}

// IsForeignVectorOrigin reports a foreign origin.
func IsForeignVectorOrigin(origin string) bool {
	return strings.HasPrefix(origin, VectorOriginForeignPrefix)
}

// MaxNearestLimit bounds the results of one VectorIndex.Nearest call.
const MaxNearestLimit = 1000

// VectorKey addresses one record's projection: the index document key
// (projectID + "/" + recordID) and the content hash of the index projection.
// A vector is current for a record only while both match.
type VectorKey struct {
	DocKey      string
	ContentHash string
}

// VectorRow is one vector to store. Values are unit length for a normalised
// space; the store quantises them.
type VectorRow struct {
	VectorKey
	ProjectID string
	Kind      string
	Values    []float32
	// Origin is VectorOriginEmbedded or ForeignVectorOrigin(connection).
	Origin string
}

// VectorFilter narrows Nearest. Empty fields do not filter.
type VectorFilter struct {
	ProjectIDs []string
	Kinds      []string
}

// VectorHit is one Nearest result.
type VectorHit struct {
	DocKey string
	Score  float64
}

// VectorSpaceStats is the content of one space.
type VectorSpaceStats struct {
	Space domain.VectorSpace
	// ByOrigin counts vectors per origin ("embedded", "foreign:<id>").
	ByOrigin map[string]int
}

// ErrVectorIndexUnreadable is returned by a read of a sidecar file that is
// damaged or of another schema version. A read never deletes or rewrites the
// file; the next write (Upsert, RecordFailure, Delete, Prune) rebuilds it.
var ErrVectorIndexUnreadable = errors.New("vector index is unreadable; the next embedding run rebuilds it")

// VectorFailure is a record whose text the embedder refused or answered
// unreadably, in one space, for one content hash.
type VectorFailure struct {
	VectorKey
	// Count is the number of consecutive failures of this content hash.
	Count    int
	FailedAt time.Time
}

// VectorIndex is the embedding sidecar (index/vectors.db): derived data,
// removable at any time, never consulted by lexical search. An adapter
// creates its file only on the first Upsert or RecordFailure; reads of a
// missing file answer empty. A file that is damaged or of another schema
// version is reported by reads as ErrVectorIndexUnreadable and rebuilt by the
// next write; a cancelled context, a busy or locked file and I/O errors are
// returned as errors and never delete anything.
type VectorIndex interface {
	// Missing returns the keys of want that have no vector with the same
	// content hash in space. It never creates the file.
	Missing(ctx context.Context, space domain.VectorSpace, want []VectorKey) ([]VectorKey, error)
	// Origins returns, by doc key, the origin of the current vector (same
	// content hash) of each key of want in space; a key without one is
	// absent. It never creates the file; a missing file answers empty.
	Origins(ctx context.Context, space domain.VectorSpace, want []VectorKey) (map[string]string, error)
	// Upsert stores rows in space in one transaction, replacing the vector
	// of the same doc key and clearing its failure. It creates the file and
	// the space on first use.
	Upsert(ctx context.Context, space domain.VectorSpace, rows []VectorRow) error
	// Delete removes every vector and failure of the doc keys, in every space.
	Delete(ctx context.Context, docKeys []string) error
	// Prune removes every vector and failure whose doc key is not in keep, in
	// every space, and returns how many vectors it removed. It never creates
	// a missing file.
	Prune(ctx context.Context, keep map[string]struct{}) (int, error)
	// RecordFailure counts one failure of key in space at at: the count grows
	// while the content hash stays the same and restarts at 1 when it
	// changed. It creates the file and the space on first use.
	RecordFailure(ctx context.Context, space domain.VectorSpace, key VectorKey, at time.Time) error
	// Failures lists the recorded failures of space; empty without a file.
	Failures(ctx context.Context, space domain.VectorSpace) ([]VectorFailure, error)
	// Stats reports the vectors per space and origin; empty without a file.
	Stats(ctx context.Context) ([]VectorSpaceStats, error)
	// Nearest returns up to limit (1..MaxNearestLimit) doc keys of space by
	// cosine similarity to query, best first, ties by doc key. query has the
	// space dimension; it need not be unit length.
	Nearest(ctx context.Context, space domain.VectorSpace, query []float32, limit int, filter VectorFilter) ([]VectorHit, error)
	// Close releases the file.
	Close() error
}

// VectorSourceLookup returns the VectorSource of a configured connection.
// ok is false when the connection does not exist, is disabled, or its source
// does not implement VectorSource. The returned source is read-only.
type VectorSourceLookup interface {
	VectorSource(ctx context.Context, connectionID string) (source VectorSource, ok bool, err error)
}
