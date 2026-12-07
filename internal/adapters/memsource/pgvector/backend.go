package pgvector

import (
	"context"
	"encoding/json"
	"time"
)

// Backend runs the read queries of one source. The production backend is a
// verified read-only PostgreSQL session per call; tests use an in-memory
// backend (pgvectorfake) with the same semantics.
type Backend interface {
	// Ping verifies that a read-only session can be opened.
	Ping(ctx context.Context) error
	// Columns returns the live columns of schema.table in column order, or
	// none when the relation does not exist.
	Columns(ctx context.Context, schema, table string) ([]Column, error)
	// Rows returns at most limit rows with a non-NULL id that sort strictly
	// after `after` (nil = from the start): ordered by (Key, ID) when
	// q.Updated is set, else by ID, both in the id column's type order.
	// Row.Text is nil when the text is NULL or over q.MaxTextBytes
	// (TextBytes then holds its length).
	Rows(ctx context.Context, q Query, after *Cursor, limit int) ([]Row, error)
	// Vectors returns the id and vector text of the rows whose id is one of
	// ids, whose vector is not NULL and whose text is non-blank and at most
	// q.MaxTextBytes.
	Vectors(ctx context.Context, q Query, ids []string) ([]VectorRow, error)
}

// Counter is implemented by backends that can count the mapped table in one
// read-only query. It is optional: a source over a backend without it
// reports domain.ErrUnsupported from CountMemories.
type Counter interface {
	// Count returns every row of the table (Since is ignored) and the rows
	// Read certainly skips: a NULL, empty, overlong or space-padded id, one
	// with a control character or whose external id (idPrefix + id) exceeds
	// MaxIDBytes, a missing text, a text over q.MaxTextBytes or one of only
	// ASCII whitespace.
	Count(ctx context.Context, q Query, idPrefix string) (RowCount, error)
}

// RowCount is the answer of Counter.Count.
type RowCount struct {
	Total   int
	Skipped int
}

// Column is one column as the catalog reports it: the pg_type name (int8,
// uuid, text, _text, jsonb, vector, ...) and the type modifier (the
// dimension of vector(N), -1 when unspecified).
type Column struct {
	Name    string
	Type    string
	TypeMod int32
}

// Query is the validated mapping of one source. Names are lower-case
// identifiers that matched the identifier pattern; IDType is one of the
// supported id types.
type Query struct {
	Schema string
	Table  string
	ID     string
	IDType string
	// Text is the text column (column mode).
	Text string
	// Payload is the JSON column of payload mode; TextKey is the payload key
	// of the text and Keys every payload key whose value Row.Payload holds.
	Payload string
	TextKey string
	Keys    []string
	// Optional mapped columns (column mode).
	Title   string
	Author  string
	URL     string
	Labels  string
	Created string
	Updated string
	// Vector is the vector column ("" = none).
	Vector       string
	MaxTextBytes int
	// Since, in updated mode, is the highest updated key of the previous
	// pass: a new pass reads rows whose updated time is NULL or at least
	// Since minus UpdatedOverlap. Empty reads every row.
	Since string
}

// UpdatedOverlap is how far before the previous pass's highest updated time
// a new pass starts, so rows updated in the boundary instant or committed
// late are still read. Rows inside the window are emitted again unchanged.
const UpdatedOverlap = 5 * time.Minute

// MaxIDBytes bounds the text form of a row id; longer ids are skipped by the
// query itself so a cursor never holds one.
const MaxIDBytes = 1024

// Cursor is the keyset position: Key is the text of the updated column
// (updated mode only) and ID the text of the id.
type Cursor struct {
	Key string `json:"key,omitempty"`
	ID  string `json:"id"`
}

// Row is one row as read. Labels is JSON text (an array); Payload maps each
// present payload key to its JSON value.
type Row struct {
	ID        string
	Text      *string
	TextBytes int
	Title     *string
	Author    *string
	URL       *string
	Labels    *string
	Created   time.Time
	Updated   time.Time
	Key       string
	Payload   map[string]json.RawMessage
}

// VectorRow is the id and the pgvector text form ("[1,2,3]") of one vector.
type VectorRow struct {
	ID     string
	Vector string
}
