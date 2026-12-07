// Package sqlitevec implements the sqlite-vec source: memories in a mapped
// table of a SQLite file, with vectors stored the way sqlite-vec stores
// them (spec S3 §4.2).
//
// Behavior contract:
//   - Settings: "path" (absolute SQLite file), "table" and "textcolumn"
//     (required); "idcolumn" (default the rowid), "titlecolumn",
//     "authorcolumn", "labelscolumn", "urlcolumn", "createdcolumn",
//     "updatedcolumn", "vectorcolumn"; "model", "metric", "normalised"
//     describe the vectors. Names must match [A-Za-z_][A-Za-z0-9_]* (at most
//     64 bytes); they are always quoted and nothing else is ever put into
//     SQL text: values are bound. There is no free-text filter.
//   - Layout: the table must be an ordinary table (a view or a virtual
//     table is refused; a sqlite-vec "vec0" virtual table is refused with
//     advice: its storage needs the extension, which this engine cannot
//     load), every named column must exist, the id column must be the
//     single-column primary key or carry a single-column unique index, and
//     without idcolumn the table needs an INTEGER PRIMARY KEY (an alias of
//     the rowid; other rowids may be renumbered by VACUUM). Anything else is
//     ErrUnknownLayout.
//   - The file is opened through memutil.OpenSQLite: read-only, refused while
//     it has -wal/-shm/-journal side files.
//   - Item: kind memory; external id "sqlite-vec:<table>:<id>" (integer ids
//     in decimal, text ids as stored; blob ids are skipped). Body is the text
//     column unchanged (rows whose text is not TEXT, is blank, holds NUL or
//     exceeds MaxTextBytes are skipped and counted). Title column, else the
//     first body line. Labels column: a JSON array of strings, or a comma
//     separated list. URL column: http(s) only. Times: RFC 3339 or SQLite
//     "YYYY-MM-DD HH:MM:SS" text, or Unix seconds/milliseconds numbers;
//     updated falls back to created.
//   - Incremental: with "updatedcolumn" the source reads rows ordered by
//     (updated, id) after the checkpoint, so a row whose updated value grows
//     is read again; rows with a NULL updated value are read in the first
//     pass only. A run resumed from the end of a pass starts at updated >=
//     the last value, so a row with a smaller id that changed within that
//     same value (one second, for second-resolution times) is read; the
//     rows already emitted with that value are recognised by a bounded set
//     of fingerprints in the checkpoint and not emitted again. Without it
//     the source pages by id and starts over after each completed pass
//     (unchanged rows keep their hash). Deletes are never reported: a
//     deleted row simply stops appearing.
//   - Ids and updated values longer than memutil.MaxKeyBytes (1 KiB), and
//     NULL ids, are skipped and counted as BadID: they never enter the
//     checkpoint, so no row can push it over its size limit.
//   - Vectors (ports.VectorSource): the vector column holds either a BLOB of
//     little-endian float32 (4 bytes per dimension; what sqlite-vec's
//     vec_f32() and its client serialisers write) or JSON text "[0.1, ...]"
//     (the other input sqlite-vec accepts). int8 and bit vectors are not
//     read. The space is the configured model with the one dimension found
//     in the column; no model, no vectors or mixed dimensions report the
//     zero space. The dimension is cached by file size and modification
//     time. Vectors looks the asked ids up by key.
//   - Limits: ReadRequest.Limit items per batch (default 100, at most 500),
//     at most MaxRowsPerRead rows scanned per batch, MaxTextBytes per text.
package sqlitevec

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/internal/memutil"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	// Name is the registered provider name.
	Name = "sqlite-vec"
	// MaxRowsPerRead bounds the rows one batch scans.
	MaxRowsPerRead = 10000
	// MaxTextBytes bounds one text value; longer rows are skipped.
	MaxTextBytes = 1 << 20
	// maxSideBytes bounds title, author, labels and url values.
	maxSideBytes = 64 << 10

	checkpointVersion = 1
	pageSize          = 500
	maxIdentBytes     = 64
)

// ErrUnknownLayout marks a database or table this source cannot map.
var ErrUnknownLayout = errors.New("sqlite-vec: unknown layout")

const supportedLayout = "supported: an ordinary SQLite table with the mapped columns, a unique id column (or rowid), " +
	"vectors as little-endian float32 BLOBs or JSON arrays"

var identPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// columnSettings maps setting keys to mapping roles.
var columnSettings = []string{"idcolumn", "textcolumn", "titlecolumn", "authorcolumn", "labelscolumn", "urlcolumn", "createdcolumn", "updatedcolumn", "vectorcolumn"}

// Descriptor returns the static provider description.
func Descriptor() domain.SourceDescriptor {
	fields := []domain.ConfigField{
		{Key: "path", Label: "SQLite file", Required: true, Help: "Absolute path to the SQLite database."},
		{Key: "table", Label: "Table", Required: true, Help: "Table holding the memories (an ordinary table, not a vec0 virtual table)."},
		{Key: "idcolumn", Label: "Id column", Help: "Unique id column; may be empty only when the table has an INTEGER PRIMARY KEY."},
		{Key: "textcolumn", Label: "Text column", Required: true, Help: "Column holding the memory text."},
		{Key: "titlecolumn", Label: "Title column", Help: "Optional title column."},
		{Key: "authorcolumn", Label: "Author column", Help: "Optional author column."},
		{Key: "labelscolumn", Label: "Labels column", Help: "Optional labels column: a JSON array of strings or a comma separated list."},
		{Key: "urlcolumn", Label: "URL column", Help: "Optional http(s) link column."},
		{Key: "createdcolumn", Label: "Created column", Help: "Optional creation time column (RFC 3339 / SQLite text or Unix time)."},
		{Key: "updatedcolumn", Label: "Updated column", Help: "Optional update time column; enables reading only changed rows."},
		{Key: "vectorcolumn", Label: "Vector column", Help: "Optional vector column: float32 BLOB or JSON array."},
		{Key: "model", Label: "Vector model", Help: "Embedding model of the stored vectors; empty means the vector space is unknown."},
		{Key: "metric", Label: "Vector metric", Help: "cosine, dot or l2 (default cosine)."},
		{Key: "normalised", Label: "Unit vectors", Help: "true when the vectors are unit length (default false)."},
	}
	return domain.SourceDescriptor{
		Provider:    Name,
		DisplayName: "Memory (SQLite table / sqlite-vec)",
		Capabilities: domain.Capabilities{
			Backfill:    true,
			Incremental: true,
			AuthModes:   []domain.AuthMode{domain.AuthNone},
		},
		DefaultPublish: domain.PublishLocalOnly,
		ConfigFields:   fields,
		Backends:       []domain.Backend{domain.BackendNative},
		PersonalData:   true,
	}
}

// Stats counts what the source read and skipped since it was created.
type Stats struct {
	Rows    int `json:"rows"`
	Items   int `json:"items"`
	NoText  int `json:"noText"`
	BadID   int `json:"badId"`
	TooLong int `json:"tooLong"`
}

// mapping is the validated column mapping; empty means not mapped.
type mapping struct {
	table, id, text, title, author, labels, url, created, updated, vector string
}

// Source reads one mapped table.
type Source struct {
	connection domain.Connection
	path       string
	columns    mapping
	space      domain.VectorSpace
	stream     string

	mu    sync.Mutex
	stats Stats
	dim   dimCache
}

type dimCache struct {
	size    int64
	modTime time.Time
	space   domain.VectorSpace
	valid   bool
}

// NewSource validates the settings. The database is not opened here.
func NewSource(conn domain.Connection, _ func() time.Time) (*Source, error) {
	if err := Descriptor().ValidateConnection(conn); err != nil {
		return nil, err
	}
	path, err := memutil.AbsolutePath("sqlite-vec.path", conn.Settings["path"], memutil.RegularFile)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, key := range append([]string{"table"}, columnSettings...) {
		value := strings.TrimSpace(conn.Settings[key])
		if value != "" && (len(value) > maxIdentBytes || !identPattern.MatchString(value)) {
			return nil, domain.NewValidationError("sqlite-vec."+key, "must match [A-Za-z_][A-Za-z0-9_]* (at most 64 bytes)")
		}
		names[key] = value
	}
	space, err := memutil.ParseSpace(Name, conn.Settings)
	if err != nil {
		return nil, err
	}
	if !space.IsZero() && names["vectorcolumn"] == "" {
		return nil, domain.NewValidationError("sqlite-vec.model", "needs vectorcolumn")
	}
	columns := mapping{
		table: names["table"], id: names["idcolumn"], text: names["textcolumn"], title: names["titlecolumn"],
		author: names["authorcolumn"], labels: names["labelscolumn"], url: names["urlcolumn"],
		created: names["createdcolumn"], updated: names["updatedcolumn"], vector: names["vectorcolumn"],
	}
	return &Source{
		connection: conn, path: path, columns: columns, space: space,
		stream: Name + "-" + memutil.ShortHash(path+"\x00"+columns.table, 16),
	}, nil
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

// open opens the database read-only and verifies the mapped layout.
func (s *Source) open(ctx context.Context) (*memutil.DB, error) {
	db, err := memutil.OpenSQLite(ctx, s.path)
	if err != nil {
		if errors.Is(err, memutil.ErrNotSQLite) {
			return nil, fmt.Errorf("%w: %v; %s", ErrUnknownLayout, err, supportedLayout)
		}
		return nil, fmt.Errorf("sqlite-vec: %w", err)
	}
	if err := s.probe(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// Check opens the database and verifies the mapping. It reads no row.
func (s *Source) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	db, err := s.open(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return db.Stable()
}

func (s *Source) layoutError(format string, args ...any) error {
	return fmt.Errorf("%w: %q: %s; %s", ErrUnknownLayout, filepath.Base(s.path), fmt.Sprintf(format, args...), supportedLayout)
}

// probe verifies the table, the columns and the id key.
func (s *Source) probe(ctx context.Context, db *memutil.DB) error {
	var kind, ddl string
	err := db.QueryRowContext(ctx,
		"SELECT type, COALESCE(sql, '') FROM sqlite_master WHERE type IN ('table', 'view') AND name = ? COLLATE NOCASE", s.columns.table).Scan(&kind, &ddl)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return s.layoutError("table %q not found", s.columns.table)
	}
	normalised := strings.ToLower(strings.Join(strings.Fields(ddl), " "))
	switch {
	case kind != "table":
		return s.layoutError("%q is a %s, not a table", s.columns.table, kind)
	case strings.HasPrefix(normalised, "create virtual table") && strings.Contains(normalised, "using vec0"):
		return s.layoutError("%q is a sqlite-vec vec0 virtual table, which needs the sqlite-vec extension to read; "+
			"map an ordinary table that holds the vectors (vec_f32 BLOBs) or export the memories to JSON Lines (memory-jsonl)", s.columns.table)
	case strings.HasPrefix(normalised, "create virtual table"):
		return s.layoutError("%q is a virtual table", s.columns.table)
	case s.columns.id == "" && strings.Contains(normalised, "without rowid"):
		return s.layoutError("%q is a WITHOUT ROWID table; set idcolumn", s.columns.table)
	}
	columns, err := memutil.TableColumns(ctx, db.DB, s.columns.table)
	if err != nil {
		return fmt.Errorf("sqlite-vec: inspect table: %w", err)
	}
	for _, name := range []string{s.columns.id, s.columns.text, s.columns.title, s.columns.author, s.columns.labels, s.columns.url, s.columns.created, s.columns.updated, s.columns.vector} {
		if name != "" {
			if _, ok := columns[strings.ToLower(name)]; !ok {
				return s.layoutError("table %q has no column %q", s.columns.table, name)
			}
		}
	}
	if s.columns.id == "" {
		return s.probeRowidAlias(columns)
	}
	return s.probeUniqueID(ctx, db, columns)
}

// probeRowidAlias allows the rowid as the id only when the table has an
// INTEGER PRIMARY KEY, which is the rowid and keeps its values: the rowids
// of any other table may be renumbered by VACUUM, which would give every
// memory a new id.
func (s *Source) probeRowidAlias(columns map[string]memutil.Column) error {
	var pk []memutil.Column
	for _, column := range columns {
		if column.PK > 0 {
			pk = append(pk, column)
		}
	}
	if len(pk) == 1 && strings.EqualFold(strings.TrimSpace(pk[0].Type), "INTEGER") {
		return nil
	}
	return s.layoutError("%q has no INTEGER PRIMARY KEY, so its rowids can change on VACUUM; set idcolumn to a unique column", s.columns.table)
}

// probeUniqueID requires the id column to be the single-column primary key
// or to carry a single-column unique index.
func (s *Source) probeUniqueID(ctx context.Context, db *memutil.DB, columns map[string]memutil.Column) error {
	pkColumns := 0
	for _, column := range columns {
		if column.PK > 0 {
			pkColumns++
		}
	}
	if pkColumns == 1 && columns[strings.ToLower(s.columns.id)].PK == 1 {
		return nil
	}
	var unique int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_index_list(?) AS il
		WHERE il."unique" = 1
		  AND (SELECT COUNT(*) FROM pragma_index_info(il.name)) = 1
		  AND (SELECT name FROM pragma_index_info(il.name)) = ? COLLATE NOCASE`, s.columns.table, s.columns.id).Scan(&unique)
	if err != nil {
		return fmt.Errorf("sqlite-vec: inspect indexes: %w", err)
	}
	if unique == 0 {
		return s.layoutError("id column %q is neither the primary key nor unique", s.columns.id)
	}
	return nil
}

var _ ports.Source = (*Source)(nil)
