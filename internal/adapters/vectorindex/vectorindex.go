// Package vectorindex is the embedding sidecar: ports.VectorIndex over a
// separate SQLite file, index/vectors.db (spec S3 §6.1).
//
// The file is derived data. It is created on the first write only, so a data
// directory with embeddings disabled never has one. A missing file reads as
// empty. A file that is damaged (SQLite CORRUPT or NOTADB) or of another
// sidecar schema version is reported by reads as unreadable and deleted and
// recreated by the next write; nothing else (cancellation, busy, I/O) ever
// deletes it. The main search index is a different file and never depends
// on this one.
//
// Vectors are int8-quantised: one byte per dimension and a per-row scale
// (max |v| / 127), so a 384-dimension vector takes 384 bytes. Cosine
// similarity is computed on the bytes directly; the scale cancels out.
// Nearest is a brute-force pass over the rows of one space.
package vectorindex

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// SchemaVersion is the sidecar schema. A write run recreates a file with
// another value; a read reports it as ports.ErrVectorIndexUnreadable.
const SchemaVersion = 2

// busyTimeout is how long one statement waits for another connection's lock.
var busyTimeout = 5 * time.Second

// chunkSize bounds the parameters of one IN (...) statement.
const chunkSize = 500

// SQLite primary result codes that mean "this file is not a usable
// database" (https://sqlite.org/rescode.html). Only these, and a schema
// version that was read and differs, make a write rebuild the file.
const (
	sqliteCorrupt = 11
	sqliteNotADB  = 26
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS meta(key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS spaces(
	id INTEGER PRIMARY KEY,
	model TEXT NOT NULL,
	dim INTEGER NOT NULL,
	metric TEXT NOT NULL,
	normalised INTEGER NOT NULL,
	UNIQUE(model, dim, metric, normalised)
);
CREATE TABLE IF NOT EXISTS vectors(
	doc_key TEXT NOT NULL,
	content_hash TEXT NOT NULL,
	space_id INTEGER NOT NULL REFERENCES spaces(id),
	project_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	vec BLOB NOT NULL,
	scale REAL NOT NULL,
	origin TEXT NOT NULL,
	PRIMARY KEY(doc_key, space_id)
);
CREATE INDEX IF NOT EXISTS vectors_space ON vectors(space_id);
CREATE TABLE IF NOT EXISTS failures(
	doc_key TEXT NOT NULL,
	space_id INTEGER NOT NULL REFERENCES spaces(id),
	content_hash TEXT NOT NULL,
	count INTEGER NOT NULL,
	failed_at INTEGER NOT NULL,
	PRIMARY KEY(doc_key, space_id)
);
`

// errSchemaMismatch marks a file whose schema version was read and differs.
var errSchemaMismatch = errors.New("vectorindex: sidecar schema version differs")

// ErrSchemaIncomplete is returned while the file has tables but no schema
// version row: another process is creating it. It is busy, not damage; the
// file is never deleted for it.
var ErrSchemaIncomplete = errors.New("vectorindex: sidecar schema is being created by another process; try again")

// errAbsent is a read of a file without tables: it answers empty.
var errAbsent = errors.New("vectorindex: sidecar has no schema")

// openMode says what handle may do to the file system.
type openMode int

const (
	// modeRead never creates, deletes or rewrites the file.
	modeRead openMode = iota
	// modeRepair opens an existing file and rebuilds it when damaged; a
	// missing file stays missing.
	modeRepair
	// modeCreate is modeRepair that also creates a missing file.
	modeCreate
)

// Store implements ports.VectorIndex. It is safe for concurrent use.
type Store struct {
	path string

	mu    sync.Mutex
	db    *sql.DB
	ident os.FileInfo
}

var _ ports.VectorIndex = (*Store)(nil)

// New returns a store for path without touching the file system.
func New(path string) *Store { return &Store{path: path} }

// Path is the sidecar file.
func (s *Store) Path() string { return s.path }

// Exists reports whether the sidecar file is present.
func (s *Store) Exists() bool {
	_, err := os.Stat(s.path)
	return err == nil
}

// Close releases the file. The next call opens it again.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closeLocked()
}

func (s *Store) closeLocked() error {
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db, s.ident = nil, nil
	return err
}

// handle returns the open database, or nil when there is no file (or, on a
// read, a file without tables): callers read that as empty. A cached handle
// is reused only while the path still names the file it was opened on, so a
// sidecar deleted or replaced while open is reopened (or read as absent).
//
// Only a classified condition makes a write mode delete and recreate the
// file: SQLite CORRUPT or NOTADB, or a schema version that was read and
// differs. A read reports that as ports.ErrVectorIndexUnreadable and leaves
// the bytes alone. Every other error (cancellation, deadline, busy, locked,
// I/O, permission) is returned unchanged and deletes nothing.
func (s *Store) handle(ctx context.Context, mode openMode) (*sql.DB, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, statErr := os.Stat(s.path)
	if s.db != nil {
		if statErr == nil && os.SameFile(s.ident, current) {
			return s.db, nil
		}
		_ = s.closeLocked()
	}
	if statErr != nil {
		if !errors.Is(statErr, os.ErrNotExist) {
			return nil, fmt.Errorf("vectorindex: stat sidecar: %w", statErr)
		}
		if mode != modeCreate {
			return nil, nil
		}
	}
	db, err := openValid(ctx, s.path, mode)
	if err != nil && isDamaged(err) {
		if mode == modeRead {
			return nil, fmt.Errorf("%w: %v", ports.ErrVectorIndexUnreadable, err)
		}
		if removeErr := removeFiles(s.path); removeErr != nil {
			return nil, fmt.Errorf("vectorindex: recreate damaged sidecar: %w", removeErr)
		}
		db, err = openValid(ctx, s.path, modeCreate)
	}
	if errors.Is(err, errAbsent) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ident, err := os.Stat(s.path)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("vectorindex: stat sidecar: %w", err)
	}
	s.db, s.ident = db, ident
	return db, nil
}

// isDamaged reports the conditions that justify rebuilding the file.
func isDamaged(err error) bool {
	if errors.Is(err, errSchemaMismatch) {
		return true
	}
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) {
		return false
	}
	switch sqliteErr.Code() & 0xff {
	case sqliteCorrupt, sqliteNotADB:
		return true
	default:
		return false
	}
}

// openValid opens path and checks the schema; a write mode also applies the
// journal mode and creates a missing schema. A read opens the file without
// the create flag, so a file deleted meanwhile is not recreated.
func openValid(ctx context.Context, path string, mode openMode) (*sql.DB, error) {
	fileMode := "rw"
	if mode != modeRead {
		fileMode = "rwc"
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return nil, fmt.Errorf("vectorindex: create directory: %w", err)
		}
	}
	dsn := "file:" + filepath.ToSlash(path) + "?mode=" + fileMode + "&_txlock=immediate&_pragma=busy_timeout(" +
		strconv.FormatInt(busyTimeout.Milliseconds(), 10) + ")"
	connector, err := sqlite.NewConnector(dsn)
	if err != nil {
		return nil, fmt.Errorf("vectorindex: open: %w", err)
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	if err := prepare(ctx, db, mode); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func prepare(ctx context.Context, db *sql.DB, mode openMode) error {
	if _, err := db.ExecContext(ctx, "PRAGMA synchronous=NORMAL"); err != nil {
		return fmt.Errorf("vectorindex: synchronous: %w", err)
	}
	if mode != modeRead {
		var journal string
		if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal); err != nil {
			return fmt.Errorf("vectorindex: journal mode: %w", err)
		}
	}
	tables, err := countTables(ctx, db)
	if err != nil {
		return err
	}
	if tables == 0 {
		if mode == modeRead {
			return errAbsent
		}
		if err := createSchema(ctx, db); err != nil {
			return err
		}
	}
	return checkVersion(ctx, db)
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func countTables(ctx context.Context, q rowQuerier) (int, error) {
	var tables int
	if err := q.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type = 'table'").Scan(&tables); err != nil {
		return 0, fmt.Errorf("vectorindex: read schema: %w", err)
	}
	return tables, nil
}

// createSchema creates the tables and the version row in one immediate
// transaction, so another reader sees either no tables or a complete schema.
func createSchema(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("vectorindex: create schema: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	tables, err := countTables(ctx, tx)
	if err != nil || tables > 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("vectorindex: create schema: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO meta(key, value) VALUES('schema_version', ?)", strconv.Itoa(SchemaVersion)); err != nil {
		return fmt.Errorf("vectorindex: create schema: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("vectorindex: create schema: %w", err)
	}
	return nil
}

// checkVersion reads the schema version. Tables without a version row are
// ErrSchemaIncomplete (busy); a version that was read and differs is damage.
func checkVersion(ctx context.Context, db *sql.DB) error {
	var hasMeta int
	if err := db.QueryRowContext(ctx,
		"SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'meta'").Scan(&hasMeta); err != nil {
		return fmt.Errorf("vectorindex: read schema: %w", err)
	}
	if hasMeta == 0 {
		return ErrSchemaIncomplete
	}
	var version string
	err := db.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = 'schema_version'").Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSchemaIncomplete
	}
	if err != nil {
		return fmt.Errorf("vectorindex: read schema version: %w", err)
	}
	if version != strconv.Itoa(SchemaVersion) {
		return fmt.Errorf("%w: %q, want %d", errSchemaMismatch, version, SchemaVersion)
	}
	return nil
}

// removeFiles deletes the sidecar and its WAL files; a missing file is fine.
func removeFiles(path string) error {
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func checkSpace(space domain.VectorSpace) error {
	if space.IsZero() {
		return domain.NewValidationError("vector_space", "is unknown")
	}
	return space.Validate()
}

// spaceID returns the id of space, or 0 when it is not stored.
func spaceID(ctx context.Context, q querier, space domain.VectorSpace) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx,
		"SELECT id FROM spaces WHERE model = ? AND dim = ? AND metric = ? AND normalised = ?",
		space.Model, space.Dim, string(space.Metric), boolInt(space.Normalised)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// Missing implements ports.VectorIndex.
func (s *Store) Missing(ctx context.Context, space domain.VectorSpace, want []ports.VectorKey) ([]ports.VectorKey, error) {
	if err := checkSpace(space); err != nil {
		return nil, err
	}
	if len(want) == 0 {
		return nil, nil
	}
	db, err := s.handle(ctx, modeRead)
	if err != nil || db == nil {
		return append([]ports.VectorKey(nil), want...), err
	}
	id, err := spaceID(ctx, db, space)
	if err != nil || id == 0 {
		return append([]ports.VectorKey(nil), want...), err
	}
	have := make(map[string]string, len(want))
	keys := make([]string, len(want))
	for i, key := range want {
		keys[i] = key.DocKey
	}
	for start := 0; start < len(keys); start += chunkSize {
		chunk := keys[start:min(start+chunkSize, len(keys))]
		args := append([]any{id}, stringArgs(chunk)...)
		rows, err := db.QueryContext(ctx, "SELECT doc_key, content_hash FROM vectors WHERE space_id = ? AND doc_key IN ("+
			placeholders(len(chunk))+")", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var key, hash string
			if err := rows.Scan(&key, &hash); err != nil {
				rows.Close()
				return nil, err
			}
			have[key] = hash
		}
		if err := finishRows(rows); err != nil {
			return nil, err
		}
	}
	var out []ports.VectorKey
	for _, key := range want {
		if hash, ok := have[key.DocKey]; !ok || hash != key.ContentHash {
			out = append(out, key)
		}
	}
	return out, nil
}

// Origins implements ports.VectorIndex.
func (s *Store) Origins(ctx context.Context, space domain.VectorSpace, want []ports.VectorKey) (map[string]string, error) {
	if err := checkSpace(space); err != nil {
		return nil, err
	}
	out := map[string]string{}
	if len(want) == 0 {
		return out, nil
	}
	db, err := s.handle(ctx, modeRead)
	if err != nil || db == nil {
		return out, err
	}
	id, err := spaceID(ctx, db, space)
	if err != nil || id == 0 {
		return out, err
	}
	hashes := make(map[string]string, len(want))
	keys := make([]string, 0, len(want))
	for _, key := range want {
		if _, seen := hashes[key.DocKey]; !seen {
			keys = append(keys, key.DocKey)
		}
		hashes[key.DocKey] = key.ContentHash
	}
	for start := 0; start < len(keys); start += chunkSize {
		chunk := keys[start:min(start+chunkSize, len(keys))]
		args := append([]any{id}, stringArgs(chunk)...)
		rows, err := db.QueryContext(ctx, "SELECT doc_key, content_hash, origin FROM vectors WHERE space_id = ? AND doc_key IN ("+
			placeholders(len(chunk))+")", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var key, hash, origin string
			if err := rows.Scan(&key, &hash, &origin); err != nil {
				rows.Close()
				return nil, err
			}
			if hashes[key] == hash {
				out[key] = origin
			}
		}
		if err := finishRows(rows); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// finishRows closes rows after a loop and reports an error that ended the
// iteration early (rows.Err), so a loop never returns a partial result as a
// complete one.
func finishRows(rows *sql.Rows) error {
	return errors.Join(rows.Err(), rows.Close())
}

// Upsert implements ports.VectorIndex.
func (s *Store) Upsert(ctx context.Context, space domain.VectorSpace, rows []ports.VectorRow) error {
	if err := checkSpace(space); err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	for _, row := range rows {
		if err := checkRow(space, row); err != nil {
			return err
		}
	}
	db, err := s.handle(ctx, modeCreate)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	id, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO vectors
		(doc_key, content_hash, space_id, project_id, kind, vec, scale, origin) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	clearFailure, err := tx.PrepareContext(ctx, "DELETE FROM failures WHERE doc_key = ? AND space_id = ?")
	if err != nil {
		return err
	}
	defer clearFailure.Close()
	for _, row := range rows {
		vec, scale := Quantise(row.Values)
		if _, err := stmt.ExecContext(ctx, row.DocKey, row.ContentHash, id, row.ProjectID, row.Kind, vec, scale, row.Origin); err != nil {
			return err
		}
		if _, err := clearFailure.ExecContext(ctx, row.DocKey, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func checkRow(space domain.VectorSpace, row ports.VectorRow) error {
	switch {
	case row.DocKey == "" || row.ContentHash == "":
		return domain.NewValidationError("vector.doc_key", "doc key and content hash are required")
	case row.Origin != ports.VectorOriginEmbedded && !(ports.IsForeignVectorOrigin(row.Origin) &&
		len(row.Origin) > len(ports.VectorOriginForeignPrefix)):
		return domain.NewValidationError("vector.origin", "must be embedded or foreign:<connection>")
	}
	return domain.ForeignVector{ExternalID: row.DocKey, Values: row.Values}.Validate(space)
}

// Delete implements ports.VectorIndex.
func (s *Store) Delete(ctx context.Context, docKeys []string) error {
	if len(docKeys) == 0 {
		return nil
	}
	db, err := s.handle(ctx, modeRepair)
	if err != nil || db == nil {
		return err
	}
	_, err = deleteKeys(ctx, db, docKeys)
	return err
}

// deleteKeys removes the vectors and failures of docKeys in one transaction
// and returns how many vectors it removed.
func deleteKeys(ctx context.Context, db *sql.DB, docKeys []string) (int, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	removed := 0
	for start := 0; start < len(docKeys); start += chunkSize {
		chunk := docKeys[start:min(start+chunkSize, len(docKeys))]
		result, err := tx.ExecContext(ctx, "DELETE FROM vectors WHERE doc_key IN ("+placeholders(len(chunk))+")",
			stringArgs(chunk)...)
		if err != nil {
			return 0, err
		}
		n, _ := result.RowsAffected()
		removed += int(n)
		if _, err := tx.ExecContext(ctx, "DELETE FROM failures WHERE doc_key IN ("+placeholders(len(chunk))+")",
			stringArgs(chunk)...); err != nil {
			return 0, err
		}
	}
	return removed, tx.Commit()
}

// Prune implements ports.VectorIndex.
func (s *Store) Prune(ctx context.Context, keep map[string]struct{}) (int, error) {
	db, err := s.handle(ctx, modeRepair)
	if err != nil || db == nil {
		return 0, err
	}
	rows, err := db.QueryContext(ctx, "SELECT doc_key FROM vectors UNION SELECT doc_key FROM failures")
	if err != nil {
		return 0, err
	}
	var gone []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return 0, err
		}
		if _, ok := keep[key]; !ok {
			gone = append(gone, key)
		}
	}
	if err := finishRows(rows); err != nil {
		return 0, err
	}
	if len(gone) == 0 {
		return 0, nil
	}
	return deleteKeys(ctx, db, gone)
}

// RecordFailure implements ports.VectorIndex.
func (s *Store) RecordFailure(ctx context.Context, space domain.VectorSpace, key ports.VectorKey, at time.Time) error {
	if err := checkSpace(space); err != nil {
		return err
	}
	if key.DocKey == "" || key.ContentHash == "" {
		return domain.NewValidationError("vector.doc_key", "doc key and content hash are required")
	}
	db, err := s.handle(ctx, modeCreate)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	id, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO failures(doc_key, space_id, content_hash, count, failed_at)
		VALUES(?, ?, ?, 1, ?)
		ON CONFLICT(doc_key, space_id) DO UPDATE SET
			count = CASE WHEN failures.content_hash = excluded.content_hash THEN failures.count + 1 ELSE 1 END,
			content_hash = excluded.content_hash,
			failed_at = excluded.failed_at`,
		key.DocKey, id, key.ContentHash, at.UTC().Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// Failures implements ports.VectorIndex.
func (s *Store) Failures(ctx context.Context, space domain.VectorSpace) ([]ports.VectorFailure, error) {
	if err := checkSpace(space); err != nil {
		return nil, err
	}
	db, err := s.handle(ctx, modeRead)
	if err != nil || db == nil {
		return nil, err
	}
	id, err := spaceID(ctx, db, space)
	if err != nil || id == 0 {
		return nil, err
	}
	rows, err := db.QueryContext(ctx,
		"SELECT doc_key, content_hash, count, failed_at FROM failures WHERE space_id = ? ORDER BY doc_key", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ports.VectorFailure
	for rows.Next() {
		var failure ports.VectorFailure
		var at int64
		if err := rows.Scan(&failure.DocKey, &failure.ContentHash, &failure.Count, &at); err != nil {
			return nil, err
		}
		failure.FailedAt = time.Unix(at, 0).UTC()
		out = append(out, failure)
	}
	return out, rows.Err()
}

// ensureSpace stores space when it is new and returns its id.
func ensureSpace(ctx context.Context, tx *sql.Tx, space domain.VectorSpace) (int64, error) {
	if _, err := tx.ExecContext(ctx,
		"INSERT OR IGNORE INTO spaces(model, dim, metric, normalised) VALUES(?, ?, ?, ?)",
		space.Model, space.Dim, string(space.Metric), boolInt(space.Normalised)); err != nil {
		return 0, err
	}
	return spaceID(ctx, tx, space)
}

// Stats implements ports.VectorIndex.
func (s *Store) Stats(ctx context.Context) ([]ports.VectorSpaceStats, error) {
	db, err := s.handle(ctx, modeRead)
	if err != nil || db == nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT s.model, s.dim, s.metric, s.normalised, v.origin, count(*)
		FROM vectors v JOIN spaces s ON s.id = v.space_id
		GROUP BY s.id, v.origin ORDER BY s.model, s.dim, s.metric, s.normalised, v.origin`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ports.VectorSpaceStats
	for rows.Next() {
		var space domain.VectorSpace
		var metric, origin string
		var normalised, count int
		if err := rows.Scan(&space.Model, &space.Dim, &metric, &normalised, &origin, &count); err != nil {
			return nil, err
		}
		space.Metric = domain.VectorMetric(metric)
		space.Normalised = normalised != 0
		if len(out) == 0 || out[len(out)-1].Space != space {
			out = append(out, ports.VectorSpaceStats{Space: space, ByOrigin: map[string]int{}})
		}
		out[len(out)-1].ByOrigin[origin] = count
	}
	return out, rows.Err()
}

// Nearest implements ports.VectorIndex: one brute-force pass over the rows
// of space that pass filter.
func (s *Store) Nearest(ctx context.Context, space domain.VectorSpace, query []float32, limit int,
	filter ports.VectorFilter) ([]ports.VectorHit, error) {
	if err := checkSpace(space); err != nil {
		return nil, err
	}
	if limit < 1 || limit > ports.MaxNearestLimit {
		return nil, domain.NewValidationError("limit", fmt.Sprintf("must be between 1 and %d", ports.MaxNearestLimit))
	}
	if err := (domain.ForeignVector{ExternalID: "query", Values: query}).Validate(space); err != nil {
		return nil, err
	}
	unit, ok := unitQuery(query)
	if !ok {
		return nil, nil
	}
	db, err := s.handle(ctx, modeRead)
	if err != nil || db == nil {
		return nil, err
	}
	id, err := spaceID(ctx, db, space)
	if err != nil || id == 0 {
		return nil, err
	}
	statement, args := nearestQuery(id, filter)
	rows, err := db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hits := make([]ports.VectorHit, 0, 1024)
	var vec []byte
	for rows.Next() {
		var key string
		if err := rows.Scan(&key, &vec); err != nil {
			return nil, err
		}
		if len(vec) != len(unit) {
			continue
		}
		if score, ok := cosineInt8(vec, unit); ok {
			hits = append(hits, ports.VectorHit{DocKey: key, Score: score})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].DocKey < hits[j].DocKey
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

func nearestQuery(id int64, filter ports.VectorFilter) (string, []any) {
	var b strings.Builder
	b.WriteString("SELECT doc_key, vec FROM vectors WHERE space_id = ?")
	args := []any{id}
	if len(filter.ProjectIDs) > 0 {
		b.WriteString(" AND project_id IN (" + placeholders(len(filter.ProjectIDs)) + ")")
		args = append(args, stringArgs(filter.ProjectIDs)...)
	}
	if len(filter.Kinds) > 0 {
		b.WriteString(" AND kind IN (" + placeholders(len(filter.Kinds)) + ")")
		args = append(args, stringArgs(filter.Kinds)...)
	}
	return b.String(), args
}

func unitQuery(query []float32) ([]float32, bool) {
	var sum float64
	for _, v := range query {
		sum += float64(v) * float64(v)
	}
	if sum == 0 {
		return nil, false
	}
	norm := math.Sqrt(sum)
	out := make([]float32, len(query))
	for i, v := range query {
		out[i] = float32(float64(v) / norm)
	}
	return out, true
}

// cosineInt8 is the cosine of the quantised vector vec (bytes as int8) and
// the unit query.
func cosineInt8(vec []byte, unit []float32) (float64, bool) {
	var dot float32
	var squares int32
	for i, b := range vec {
		q := int8(b)
		dot += float32(q) * unit[i]
		squares += int32(q) * int32(q)
	}
	if squares == 0 {
		return 0, false
	}
	return float64(dot) / math.Sqrt(float64(squares)), true
}

// Quantise maps values to int8 bytes with scale = max|v| / 127, so
// value ≈ int8(byte) * scale. A zero vector has scale 0.
func Quantise(values []float32) ([]byte, float64) {
	var maxAbs float64
	for _, v := range values {
		maxAbs = math.Max(maxAbs, math.Abs(float64(v)))
	}
	out := make([]byte, len(values))
	if maxAbs == 0 {
		return out, 0
	}
	scale := maxAbs / 127
	for i, v := range values {
		q := math.Round(float64(v) / scale)
		q = math.Max(-127, math.Min(127, q))
		out[i] = byte(int8(q))
	}
	return out, scale
}

// Dequantise reverses Quantise.
func Dequantise(vec []byte, scale float64) []float32 {
	out := make([]float32, len(vec))
	for i, b := range vec {
		out[i] = float32(float64(int8(b)) * scale)
	}
	return out
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func stringArgs(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
