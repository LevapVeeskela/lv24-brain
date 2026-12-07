package ports

import (
	"context"
	"errors"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Ingestion contracts (contracts-v1): item-level sources and the stores the
// host uses to persist their output. Sources only read; the host owns
// validation, policy, persistence and checkpoints.

// ReadRequest asks a source for the next batch of one connection.
type ReadRequest struct {
	// Connection is the validated connection being read.
	Connection domain.Connection
	// Checkpoints are the last persisted checkpoints keyed by stream. A
	// missing stream means "start from the beginning" (backfill). Sources
	// must not mutate the map or the Data slices.
	Checkpoints map[string]domain.Checkpoint
	// Since is an optional lower bound on provider update time. It narrows
	// what is read; it never means that unseen items were deleted.
	Since *time.Time
	// Limit caps the number of items in this batch; 0 selects the source
	// default. The host bounds the whole run separately.
	Limit int
}

// ReadBatch is one page of source output.
type ReadBatch struct {
	// Items are upserts and tombstones (Item.Deleted) in source order; for a
	// repeated Ref within one batch the last entry wins. Every Ref must carry
	// the request's Connection.ID.
	Items []domain.Item
	// Checkpoints are the next cursors for the streams this batch advanced;
	// streams not listed keep their previous checkpoint. A checkpoint must
	// only cover positions whose items are in this batch or an earlier one.
	Checkpoints []domain.Checkpoint
	// More is true when the source has more data right now; the host calls
	// Read again with the newly persisted checkpoints.
	More bool
}

// Source is an item-level, read-only integration (native API client, MCP
// client or external process).
//
// Host contract, per batch:
//  1. call Read with the persisted checkpoints;
//  2. on error discard the whole batch (items and checkpoints);
//  3. validate and persist every item (ItemStore.Upsert/Delete);
//  4. only after all items are durable, persist the batch checkpoints
//     (CheckpointStore.Put);
//  5. repeat while More and the run budget allows.
//
// A crash between 3 and 4 replays the batch from the old checkpoints. Sources
// must therefore be deterministic per checkpoint and items idempotent by Ref
// (same Ref + same content = same Hash = no-op), which makes replay harmless.
// Deletions are explicit tombstones only; the host never infers a deletion
// from an item missing in a filtered or partial read.
type Source interface {
	// Descriptor returns the static provider description.
	Descriptor() domain.SourceDescriptor
	// Check verifies configuration and credentials with the cheapest call
	// the provider allows. It reads no items and writes nothing.
	Check(ctx context.Context) error
	// Read returns the next batch. It must honor ctx cancellation.
	Read(ctx context.Context, req ReadRequest) (ReadBatch, error)
}

// UpsertOutcome says what an ItemStore.Upsert changed.
type UpsertOutcome string

const (
	UpsertCreated   UpsertOutcome = "created"
	UpsertUpdated   UpsertOutcome = "updated"
	UpsertUnchanged UpsertOutcome = "unchanged"
)

// ItemListOptions pages one connection's items.
type ItemListOptions struct {
	// Cursor is an opaque NextCursor from a previous page; empty starts.
	Cursor string
	// Limit caps the page; 0 selects the adapter default.
	Limit int
	// IncludeDeleted also returns tombstones.
	IncludeDeleted bool
}

// ItemPage is one page of items ordered by Item.Key().
type ItemPage struct {
	Items []domain.Item
	// NextCursor is empty on the last page.
	NextCursor string
}

// ItemStore is the raw zone: normalized external items keyed by
// Item.Key(). It never holds curated records.
type ItemStore interface {
	// Upsert stores item (Hash already set by the host). Equal Hash on an
	// existing live item is UpsertUnchanged and does not rewrite it. Upsert
	// of a tombstoned key revives it.
	Upsert(ctx context.Context, item domain.Item) (UpsertOutcome, error)
	// Delete replaces the item with a tombstone observed at at. It reports
	// whether a live item existed; deleting an unknown ref records the
	// tombstone and returns false.
	Delete(ctx context.Context, ref domain.ItemRef, at time.Time) (bool, error)
	// Get returns domain.ErrNotFound for an unknown ref; tombstones are
	// returned with Deleted set.
	Get(ctx context.Context, ref domain.ItemRef) (domain.Item, error)
	// List pages the items of one connection.
	List(ctx context.Context, connectionID string, opts ItemListOptions) (ItemPage, error)
	// Purge removes every item and tombstone of a connection.
	Purge(ctx context.Context, connectionID string) error
	// Apply stores one batch in order: upserts for live items, tombstones
	// for Deleted ones (at Item.ObservedAt). Transactional backends apply it
	// all-or-nothing; others apply in order and may stop midway. Either is
	// safe because the host advances checkpoints only after Apply succeeds,
	// so a partial batch is replayed. Outcomes align with items.
	Apply(ctx context.Context, items []domain.Item) ([]UpsertOutcome, error)
}

// CheckpointStore keeps opaque per-(connection, stream) checkpoints.
type CheckpointStore interface {
	// Get returns domain.ErrNotFound when the stream has no checkpoint.
	Get(ctx context.Context, connectionID, stream string) (domain.Checkpoint, error)
	// List returns every checkpoint of a connection ordered by stream.
	List(ctx context.Context, connectionID string) ([]domain.Checkpoint, error)
	// Put replaces one checkpoint atomically: after a crash the old or the
	// new value is visible, never a mix. Data is stored byte-for-byte.
	Put(ctx context.Context, connectionID string, checkpoint domain.Checkpoint) error
	// Delete removes one stream's checkpoint (forces a re-read); an empty
	// stream removes all of the connection's checkpoints.
	Delete(ctx context.Context, connectionID, stream string) error
}

// ConnectionStore persists connections (never secrets).
type ConnectionStore interface {
	// List returns connections ordered by ID.
	List(ctx context.Context) ([]domain.Connection, error)
	// Get returns domain.ErrNotFound for an unknown ID.
	Get(ctx context.Context, id string) (domain.Connection, error)
	// Create returns domain.ErrConflict when the ID or the
	// Connection.Identity() is already used in this data directory.
	Create(ctx context.Context, connection domain.Connection) error
	// Update replaces a connection. Identity (provider, base URL, account)
	// is immutable: changing it returns domain.ErrConflict; create a new
	// connection instead. Unknown IDs return domain.ErrNotFound.
	Update(ctx context.Context, connection domain.Connection) error
	// Patch atomically mutates the connection with the given ID. The store
	// holds its write lock while mutate runs, so concurrent readers cannot
	// observe and later overwrite a stale value. mutate receives the stored
	// connection and may change mutable fields in place; returning an error
	// aborts the write. ID and Identity are immutable (domain.ErrConflict).
	// Unknown IDs return domain.ErrNotFound; read-only catalogues return
	// domain.ErrUnsupported.
	Patch(ctx context.Context, id string, mutate func(*domain.Connection) error) (domain.Connection, error)
	// Delete removes a connection; callers purge its items, checkpoints and
	// credentials separately. Unknown IDs return domain.ErrNotFound.
	Delete(ctx context.Context, id string) error
}

// ConnectionRecreator is implemented by stores that reserve some ids for new
// connections only. Recreate is Create for an id that already existed: it
// keeps every Create check (shape, duplicate id and identity) but skips the
// new-id reservation, so a delete-and-recreate rewrite of a legacy connection
// (identity migration and its rollback) cannot lose that connection.
type ConnectionRecreator interface {
	Recreate(ctx context.Context, connection domain.Connection) error
}

// ConnectionLocker serializes runs of one connection across processes (agent,
// CLI, MCP server). TryLock returns domain.ErrConflict while another holder
// runs the connection; release is idempotent. A crashed holder's lock must
// expire or be recoverable (stale-lock detection is the adapter's job).
type ConnectionLocker interface {
	TryLock(ctx context.Context, connectionID string) (release func() error, err error)
}

// CredentialStore also writes connection credentials (token entry in the UI,
// OAuth token rotation). Writers must persist a rotated refresh token before
// using the new access token.
type CredentialStore interface {
	CredentialProvider
	Set(ctx context.Context, connectionID, field, value string) error
	Delete(ctx context.Context, connectionID, field string) error
}

// CredentialProvider resolves secret connection fields from the credential
// store under domain.CredentialKey(connectionID, field), i.e.
// conn/<id>/<field>. Missing values return domain.ErrNotFound. Values must
// never be logged or stored on items, runs or connections.
type CredentialProvider interface {
	Get(ctx context.Context, connectionID, field string) (string, error)
}

// VectorSource is implemented by sources that can return the vectors another
// store keeps for its items (spec S3 §4.1). It is optional and discovered by
// type assertion on a ports.Source.
//
// The host calls it only when the embedding sidecar is enabled, after Read
// persisted the items, and only when VectorSpace equals the active space; a
// source whose space is unknown or different is never asked, and its items
// are embedded locally instead. A source never returns a vector of another
// space than the one it reports.
type VectorSource interface {
	// VectorSpace reports the one space of the vectors this connection
	// reads. A source may read its files or call its store to learn the
	// dimension, so it honours ctx. The zero space with a nil error means the
	// source cannot name it (no model in the configuration, no vectors, or
	// mixed dimensions in the store); an error means the space could not be
	// determined now and the caller should treat the source as unknown for
	// this run.
	VectorSpace(ctx context.Context) (domain.VectorSpace, error)
	// Vectors returns the stored vectors of the given items, addressed by
	// domain.ItemRef.ExternalID of this connection. An id without a vector
	// is simply absent from the result; order is not significant. Every
	// returned vector satisfies ForeignVector.Validate for VectorSpace. The
	// call is read-only and bounded: at most MaxVectorBatch ids per call.
	Vectors(ctx context.Context, externalIDs []string) ([]domain.ForeignVector, error)
}

// MaxVectorBatch bounds the ids of one VectorSource.Vectors call.
const MaxVectorBatch = 256

// SourceCount is what a store holds now, seen with the same collection,
// mapping and filters as Read.
type SourceCount struct {
	// Live counts every live candidate memory, including rows Read skips by
	// rule (bad id, empty text); those are not subtracted.
	Live int
	// Deleted counts tombstones of stores that mark deletes.
	Deleted int
	// Skipped is the part of Live that Read skips by rule. It is meaningful
	// only when SkipsCounted is true; a source that cannot tell leaves both
	// zero.
	Skipped      int
	SkipsCounted bool
	// Rescans is true when every run of the source reads the whole store
	// again (no change marker), so a row the host rejects is rejected on
	// every run; false when runs resume from checkpoints and a rejected row
	// is not read again until it changes.
	Rescans bool
}

// ErrUnreadPart marks a store with a part that Read skips as a whole (for
// example a file over the size limit or a symlinked file): its memories are
// neither read nor counted, so no count can be compared. Wrap it with
// UnreadPartError to name the part.
var ErrUnreadPart = errors.New("the store has a part that a run skips whole")

// ErrStoreInUse marks a store that cannot be fingerprinted now because a
// program holds it open (for example SQLite side files exist).
var ErrStoreInUse = errors.New("the store is in use")

// UnreadPartError names the part (a base name, never a full path) that Read
// skips whole. It matches ErrUnreadPart.
type UnreadPartError struct {
	Part string
}

func (e *UnreadPartError) Error() string { return ErrUnreadPart.Error() + ": " + e.Part }

// Is reports whether target is ErrUnreadPart.
func (e *UnreadPartError) Is(target error) bool { return target == ErrUnreadPart }

// SourceCounter is implemented by memory sources that can count their store
// without reading the items. It is optional and discovered by type assertion
// on a ports.Source. The call is read-only, bounded and honours ctx; a source
// that cannot count cheaply returns an error wrapping domain.ErrUnsupported,
// and a store with a part Read skips whole returns an *UnreadPartError, never
// ErrUnsupported (a whole part was not imported, so the count must fail).
type SourceCounter interface {
	CountMemories(ctx context.Context) (SourceCount, error)
}

// SourceFingerprinter is implemented by file-backed memory sources. The
// fingerprint is a lower-case hex SHA-256 over the store's files: names
// sorted, then for each its relative name, size and content. A SQLite store
// hashes its main database file only and refuses while side files exist. The
// call is read-only; a source without files returns an error wrapping
// domain.ErrUnsupported, and a store held open returns one wrapping
// ErrStoreInUse.
type SourceFingerprinter interface {
	Fingerprint(ctx context.Context) (string, error)
}

// ForeignRelation is one relation between two memories as a foreign store
// keeps it (spec S8 WP3). The ends are item external ids in exactly the form
// the connection's items carry (<provider>:<collection>:<foreign id>), so the
// identity map resolves them; an end the source cannot express in that form
// is empty. Verb and JudgmentStatus are the stored values, unmapped. Reason
// is bounded by the source (MaxForeignRelationReasonRunes) but not redacted:
// the host redacts it like any imported text.
type ForeignRelation struct {
	// ID is the store's own id of the relation.
	ID               string
	SourceExternalID string
	TargetExternalID string
	// Verb is the stored verb as the store wrote it.
	Verb string
	// Kind is the brain verb the source maps Verb to with its own alias
	// table; empty when Verb has no brain verb (including a verbless
	// candidate).
	Kind domain.RelationKind
	// JudgmentStatus is the stored judgment state.
	JudgmentStatus string
	// JudgedBy is who gave the stored judgment, mapped by the source: human
	// or agent.
	JudgedBy domain.VerdictBy
	Reason   string
	// Confidence is the stored confidence; zero when the store has none.
	Confidence float64
	// CreatedAt and UpdatedAt are zero when the store has no usable time.
	CreatedAt time.Time
	UpdatedAt time.Time
	// Superseded is true when the store marks the relation as replaced by
	// a later one.
	Superseded bool
}

// MaxForeignRelationReasonRunes bounds ForeignRelation.Reason.
const MaxForeignRelationReasonRunes = 2000

// MaxRelationPage bounds one RelationSource.ReadRelations page.
const MaxRelationPage = 500

// RelationPageRequest asks for the relations after a cursor.
type RelationPageRequest struct {
	// Cursor is an opaque NextCursor of the previous page; empty starts.
	Cursor string
	// Limit caps the page; 0 or more than MaxRelationPage selects
	// MaxRelationPage.
	Limit int
}

// RelationPage is one page of foreign relations in store order.
type RelationPage struct {
	Relations []ForeignRelation
	// NextCursor is empty on the last page.
	NextCursor string
	// Absent is true when the store has no relations at all (an older store
	// without the relation table, or an export without the relation list).
	// It is a result, not an error; Relations is then empty.
	Absent bool
}

// RelationSource is implemented by memory sources whose store keeps
// relations between memories. It is optional and discovered by type
// assertion on a ports.Source. The call is read-only and bounded, honours
// ctx, and refuses a relation layout it does not know with an error naming
// the supported one.
type RelationSource interface {
	ReadRelations(ctx context.Context, req RelationPageRequest) (RelationPage, error)
}

// SourceLookup builds the read-only source of a configured connection. ok is
// false when the connection does not exist. Building reads configuration only;
// nothing is fetched until the caller asks.
type SourceLookup interface {
	Source(ctx context.Context, connectionID string) (source Source, ok bool, err error)
}
