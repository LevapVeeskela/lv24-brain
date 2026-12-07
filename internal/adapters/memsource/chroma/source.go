// Package chroma implements the chroma source: records of a local Chroma
// persistence directory (spec S3 §4.2), read from its chroma.sqlite3.
//
// Supported layout (checked 2026-12-06 against the Chroma repository, main
// branch: rust/sqlite/migrations/{metadb,sysdb}, rust/segment/src/
// sqlite_metadata.rs, chromadb/segment/impl/metadata/sqlite.py). The layout
// is identified by the "migrations" table, not by a release number:
//   - metadb migrations at version 5 or 6 (00005 stores max_seq_id as an
//     INTEGER; 00006 adds embedding_metadata_array), sysdb migrations at
//     most version 11. Older stores (metadb < 5, where seq_id could be a
//     big-endian BLOB) and newer ones (later migrations not yet checked) are
//     refused with ErrUnknownLayout.
//   - Tables read: collections(id, name), segments(id, collection),
//     embeddings(id, segment_id, embedding_id, seq_id) and
//     embedding_metadata(id, key, string_value, int_value, float_value).
//     The document text is the string_value under the key
//     "chroma:document". A store with a non-INTEGER embeddings.seq_id is
//     refused (checked on every page read, so a page is refused whole).
//   - Not read: records still waiting in Chroma's own write queue
//     (embeddings_queue, not yet applied to the metadata segment) and
//     array-valued metadata (metadb 00006 table embedding_metadata_array).
//
// Behavior contract:
//   - Settings: "path" (required, the absolute persistence directory that
//     holds chroma.sqlite3) and "collection" (optional: one collection by
//     name; default all). Only chroma.sqlite3 is opened, read-only through
//     memutil.OpenSQLite (refused while -wal/-shm/-journal files exist:
//     Chroma is running).
//   - Item: kind memory; external id "chroma:<collection name>:<embedding
//     id>" (an embedding id over 1 KiB is skipped and counted; ids never
//     enter the checkpoint, which holds only integers). Body is the document unchanged; a record without a document,
//     with a blank one or one over MaxTextBytes is skipped and counted.
//     Metadata keys are mapped through Mapping (DefaultMapping: title;
//     author or user; labels and tags as comma separated strings; url;
//     created_at and updated_at as RFC 3339 text or Unix numbers). Other
//     keys are ignored. embeddings.created_at is not used.
//   - Incremental: Chroma writes the record's log offset into seq_id on
//     add, update and upsert, so the source reads, per collection, the
//     records ordered by (seq_id, row id) after the checkpoint. Chroma
//     deletes records physically: deletes are never reported.
//   - Vectors: current Chroma keeps vectors in the HNSW segment files, not
//     in SQLite; this source does not parse them and does not implement
//     ports.VectorSource, so the sidecar re-embeds Chroma items.
//   - Limits: ReadRequest.Limit items per batch (default 100, at most 500),
//     at most MaxRowsPerRead records scanned per batch, MaxTextBytes per
//     document, MaxCollections collections.
package chroma

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/internal/memutil"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	// Name is the registered provider name.
	Name = "chroma"
	// DatabaseFile is the SQLite file of a persistence directory.
	DatabaseFile = "chroma.sqlite3"
	// MaxRowsPerRead bounds the records one batch scans.
	MaxRowsPerRead = 10000
	// MaxTextBytes bounds one document; longer records are skipped.
	MaxTextBytes = 1 << 20
	// MaxCollections bounds the collections of one store.
	MaxCollections = 1000
	// MaxMetadataBytes bounds one non-document metadata value.
	MaxMetadataBytes = 64 << 10

	checkpointVersion = 1
	pageSize          = 500
)

// Supported migration versions (see the package doc).
const (
	MinMetadbVersion = 5
	MaxMetadbVersion = 6
	MaxSysdbVersion  = 11
)

// ErrUnknownLayout marks a directory that is not a supported Chroma store.
var ErrUnknownLayout = errors.New("chroma: unknown layout")

// SupportedLayout names the supported layout in errors and docs.
const SupportedLayout = "supported: Chroma persistence with chroma.sqlite3 at migrations metadb 5-6 and sysdb up to 11 (integer seq_id)"

// Descriptor returns the static provider description.
func Descriptor() domain.SourceDescriptor {
	return domain.SourceDescriptor{
		Provider:    Name,
		DisplayName: "Chroma (local persistence)",
		Capabilities: domain.Capabilities{
			Backfill:    true,
			Incremental: true,
			AuthModes:   []domain.AuthMode{domain.AuthNone},
		},
		DefaultPublish: domain.PublishLocalOnly,
		ConfigFields: []domain.ConfigField{
			{Key: "path", Label: "Persistence directory", Required: true, Help: "Absolute path of the Chroma persistence directory (the folder holding chroma.sqlite3)."},
			{Key: "collection", Label: "Collection", Help: "Optional collection name; default all collections."},
		},
		Backends:     []domain.Backend{domain.BackendNative},
		PersonalData: true,
	}
}

// Stats counts what the source read and skipped since it was created.
type Stats struct {
	Records int `json:"records"`
	Items   int `json:"items"`
	NoText  int `json:"noText"`
	BadID   int `json:"badId"`
	TooLong int `json:"tooLong"`
}

// Source reads one Chroma persistence directory.
type Source struct {
	connection domain.Connection
	dir        string
	collection string
	mapping    Mapping
	// provider is the first part of the item ids (Name, or a preset's).
	provider string
	// requireDocument refuses a collection whose first ProbeRecords records
	// carry no text under the mapping's document key (a preset's layout
	// check).
	requireDocument bool

	mu    sync.Mutex
	stats Stats
}

// NewSource validates the settings with DefaultMapping.
func NewSource(conn domain.Connection, now func() time.Time) (*Source, error) {
	return NewSourceWithMapping(conn, now, DefaultMapping())
}

// NewSourceWithMapping validates the settings and binds a metadata mapping
// (a preset such as mem0 over Chroma supplies its own). The store is not
// opened here.
func NewSourceWithMapping(conn domain.Connection, _ func() time.Time, mapping Mapping) (*Source, error) {
	if err := Descriptor().ValidateConnection(conn); err != nil {
		return nil, err
	}
	if err := mapping.Validate(); err != nil {
		return nil, err
	}
	dir, err := memutil.AbsolutePath("chroma.path", conn.Settings["path"], memutil.Directory)
	if err != nil {
		return nil, err
	}
	collection := strings.TrimSpace(conn.Settings["collection"])
	if collection != "" {
		if _, ok := memutil.ExternalID(Name, collection, "x"); !ok || strings.Contains(collection, ":") {
			return nil, domain.NewValidationError("chroma.collection", "must be a Chroma collection name without ':' or control characters")
		}
	}
	return &Source{connection: conn, dir: dir, collection: collection, mapping: mapping, provider: Name}, nil
}

// ProbeRecords is the number of records per collection a preset with
// RequireDocument inspects: when none of them carries a text under the
// document key, the collection is refused as an unknown layout.
const ProbeRecords = 20

// Preset fixes the metadata mapping and the provider name of the item ids of
// a store another product writes into Chroma (the mem0 preset). Provider must
// be a registered provider name; RequireDocument turns a collection without
// the mapped document key into ErrUnknownLayout instead of skipped records.
type Preset struct {
	Provider        string
	Mapping         Mapping
	RequireDocument bool
}

// NewPreset binds a source over conn (provider "chroma") whose mapping, item
// provider and layout check come from preset.
func NewPreset(conn domain.Connection, now func() time.Time, preset Preset) (*Source, error) {
	if err := domain.ValidateProvider("chroma.preset.provider", preset.Provider); err != nil {
		return nil, err
	}
	source, err := NewSourceWithMapping(conn, now, preset.Mapping)
	if err != nil {
		return nil, err
	}
	source.provider = preset.Provider
	source.requireDocument = preset.RequireDocument
	return source, nil
}

// Descriptor returns the provider description.
func (s *Source) Descriptor() domain.SourceDescriptor { return Descriptor() }

// Stats returns a copy of the counters.
func (s *Source) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

func (s *Source) count(update func(*Stats)) {
	s.mu.Lock()
	update(&s.stats)
	s.mu.Unlock()
}

func (s *Source) layoutError(format string, args ...any) error {
	return fmt.Errorf("%w: %q: %s; %s", ErrUnknownLayout, filepath.Base(s.dir), fmt.Sprintf(format, args...), SupportedLayout)
}

// open opens chroma.sqlite3 and verifies the layout.
func (s *Source) open(ctx context.Context) (*memutil.DB, error) {
	path := filepath.Join(s.dir, DatabaseFile)
	if _, err := memutil.AbsolutePath("chroma.path", path, memutil.RegularFile); err != nil {
		return nil, s.layoutError("no regular %s file", DatabaseFile)
	}
	db, err := memutil.OpenSQLite(ctx, path)
	if err != nil {
		if errors.Is(err, memutil.ErrNotSQLite) {
			return nil, s.layoutError("%s is not a SQLite database", DatabaseFile)
		}
		return nil, fmt.Errorf("chroma: %w", err)
	}
	if err := s.probe(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// requiredColumns are the tables and columns this source reads.
var requiredColumns = map[string][]string{
	"migrations":         {"dir", "version"},
	"collections":        {"id", "name"},
	"segments":           {"id", "collection"},
	"embeddings":         {"id", "segment_id", "embedding_id", "seq_id"},
	"embedding_metadata": {"id", "key", "string_value", "int_value", "float_value"},
}

// probe checks the migration versions, the tables and columns. The seq_id
// type is checked per page as the records are read (and over the whole
// table by Check), so a read never scans the whole table for it.
func (s *Source) probe(ctx context.Context, db *memutil.DB) error {
	tables := make([]string, 0, len(requiredColumns))
	for table := range requiredColumns {
		tables = append(tables, table)
	}
	sort.Strings(tables)
	for _, table := range tables {
		columns, err := memutil.TableColumns(ctx, db.DB, table)
		if err != nil {
			return fmt.Errorf("chroma: inspect schema: %w", err)
		}
		if len(columns) == 0 {
			return s.layoutError("table %s is missing", table)
		}
		for _, column := range requiredColumns[table] {
			if _, ok := columns[column]; !ok {
				return s.layoutError("table %s has no column %s", table, column)
			}
		}
	}
	versions := map[string]int{}
	rows, err := db.QueryContext(ctx, "SELECT dir, MAX(version) FROM migrations GROUP BY dir")
	if err != nil {
		return fmt.Errorf("chroma: read migrations: %w", err)
	}
	for rows.Next() {
		var dir string
		var version int
		if err := rows.Scan(&dir, &version); err != nil {
			_ = rows.Close()
			return fmt.Errorf("chroma: read migrations: %w", err)
		}
		versions[dir] = version
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("chroma: read migrations: %w", err)
	}
	metadb, sysdb := versions["metadb"], versions["sysdb"]
	if metadb < MinMetadbVersion || metadb > MaxMetadbVersion || sysdb < 1 || sysdb > MaxSysdbVersion {
		return s.layoutError("migrations metadb %d, sysdb %d", metadb, sysdb)
	}
	return nil
}

// errSeqType is the layout error of a non-INTEGER seq_id.
func (s *Source) errSeqType() error {
	return s.layoutError("embeddings.seq_id holds non-integer values (a store written by an older Chroma)")
}

// Check opens the store and verifies its layout. It reads no record.
func (s *Source) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	db, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	collections, err := s.collections(ctx, db)
	if err != nil {
		return err
	}
	if err := s.checkDocuments(ctx, db, collections); err != nil {
		return err
	}
	var other int
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM embeddings WHERE typeof(seq_id) <> 'integer')").Scan(&other); err != nil {
		return fmt.Errorf("chroma: inspect seq_id: %w", err)
	}
	if other != 0 {
		return s.errSeqType()
	}
	return db.Stable()
}

// collection is one Chroma collection.
type collection struct{ id, name string }

// collections lists the collections to read, sorted by name. A name used
// by two collections (two databases of one store) is refused: the item ids
// would collide.
func (s *Source) collections(ctx context.Context, db *memutil.DB) ([]collection, error) {
	rows, err := db.QueryContext(ctx, "SELECT id, name FROM collections ORDER BY name, id LIMIT ?", MaxCollections+1)
	if err != nil {
		return nil, fmt.Errorf("chroma: read collections: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []collection
	seen := map[string]bool{}
	for rows.Next() {
		var c collection
		if err := rows.Scan(&c.id, &c.name); err != nil {
			return nil, fmt.Errorf("chroma: read collections: %w", err)
		}
		if seen[c.name] {
			return nil, fmt.Errorf("chroma: collection name %q is used twice in this store; item ids would collide", c.name)
		}
		seen[c.name] = true
		if s.collection == "" || s.collection == c.name {
			out = append(out, c)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("chroma: read collections: %w", err)
	}
	if len(seen) > MaxCollections {
		return nil, fmt.Errorf("chroma: the store has more than %d collections", MaxCollections)
	}
	if s.collection != "" && len(out) == 0 {
		return nil, domain.NewValidationError("chroma.collection", fmt.Sprintf("collection %q not found", s.collection))
	}
	return out, nil
}

// checkDocuments refuses, for a preset with RequireDocument, a collection
// that has records but none with a text under the document key among its
// first ProbeRecords records (by seq_id, row id).
func (s *Source) checkDocuments(ctx context.Context, db *memutil.DB, collections []collection) error {
	if !s.requireDocument {
		return nil
	}
	for _, c := range collections {
		var total, withText int
		err := db.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(m.id) FROM (
				SELECT e.id FROM embeddings e JOIN segments s ON s.id = e.segment_id
				WHERE s.collection = ? ORDER BY e.seq_id, e.id LIMIT ?) r
			LEFT JOIN embedding_metadata m ON m.id = r.id AND m.key = ? AND m.string_value IS NOT NULL`,
			c.id, ProbeRecords, s.mapping.DocumentKey).Scan(&total, &withText)
		if err != nil {
			return fmt.Errorf("chroma: inspect documents: %w", err)
		}
		if total > 0 && withText == 0 {
			return s.layoutError("collection %q: none of the first %d records has a text under the metadata key %q",
				c.name, total, s.mapping.DocumentKey)
		}
	}
	return nil
}

var _ ports.Source = (*Source)(nil)
