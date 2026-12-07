// Package engram implements the engram memory source: the Engram store that
// `brain migrate --from engram` imports once, read as a repeatable source
// (spec S3 §4.2) so later pulls bring only what changed.
//
// Behavior contract:
//   - Settings: "path" (required): an absolute path to an Engram SQLite
//     database or an Engram JSON export. No credentials, no vectors.
//   - Layout: a SQLite database with an "observations" table holding at
//     least "id" and "content" (the other engram columns are read when
//     present, as `brain migrate` does), or a JSON export: an observations
//     array, or an object with "observations" at the top level or under
//     "tables". Anything else is refused with ErrUnknownLayout.
//   - The database is opened read-only through memutil.OpenSQLite: a
//     database with -wal/-shm/-journal side files (Engram is running) is
//     refused with advice to close Engram or copy the store.
//   - Item: kind memory; external id "engram:observations:<sync_id>", or
//     "engram:observations:local-<rowid>" for a row without a sync id (the
//     rule of `brain migrate`). Title is the observation title, else the
//     first content line (family rule); body is the content unchanged;
//     labels are type, scope, topic_key and project (in that order, empty
//     and repeated ones dropped) plus "superseded" when the row names a
//     superseding observation; times are created_at and updated_at (updated
//     falls back to created). No author or URL. ProjectID is set only when
//     the connection maps exactly one project.
//   - A row with deleted_at is a tombstone. Superseded rows stay live items
//     with the "superseded" label; the digest decides what to propose.
//   - Incremental: with an updated_at column the source reads rows whose
//     latest change (largest of created_at, updated_at, deleted_at, as text)
//     is after the checkpoint, ordered by (change, rowid). Engram writes
//     whole seconds, so a run resumed from the end of a pass starts at
//     change >= the last change: a row with a smaller rowid changed within
//     that same second is read; the items already emitted with that change
//     are recognised by a bounded set of fingerprints in the checkpoint and
//     not emitted again. A row whose updated_at is older than the cursor
//     when it arrives (Engram's own sync import keeps the remote times) is
//     not seen until it changes again. Without updated_at the source pages
//     by rowid and starts over after each completed pass (unchanged rows
//     keep their hash). A JSON export is always read whole, then filtered
//     by the same cursor.
//   - A change key longer than migrate.EngramMaxChangeKeyBytes is skipped
//     and counted as BadID (it never enters the checkpoint); so is a sync
//     id the external id rules refuse.
//   - Limits: ReadRequest.Limit items per batch (default 100, at most 500),
//     at most MaxRowsPerRead rows scanned per batch, content over
//     MaxContentBytes skipped and counted, exports over MaxExportBytes
//     refused.
package engram

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/internal/memutil"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/migrate"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	// Name is the registered provider name.
	Name = "engram"
	// Collection is the fixed collection of every engram item.
	Collection = "observations"
	// MaxRowsPerRead bounds the rows one batch scans.
	MaxRowsPerRead = 10000
	// MaxContentBytes bounds one observation's content.
	MaxContentBytes = 1 << 20
	// MaxExportBytes bounds a JSON export.
	MaxExportBytes = 256 << 20
	// SupersededLabel marks an observation another one supersedes.
	SupersededLabel = "superseded"

	checkpointVersion = 1
	pageSize          = 500
)

// ErrUnknownLayout marks a file that is not an Engram store.
var ErrUnknownLayout = errors.New("engram: unknown layout")

const supportedLayouts = "supported: engram SQLite (table observations with id and content) or engram JSON export (observations array)"

// Descriptor returns the static provider description.
func Descriptor() domain.SourceDescriptor {
	return domain.SourceDescriptor{
		Provider:    Name,
		DisplayName: "Engram memory",
		Capabilities: domain.Capabilities{
			Backfill:    true,
			Incremental: true,
			Deletes:     true,
			AuthModes:   []domain.AuthMode{domain.AuthNone},
		},
		DefaultPublish: domain.PublishLocalOnly,
		ConfigFields: []domain.ConfigField{
			{Key: "path", Label: "Engram store", Required: true, Help: "Absolute path to the Engram SQLite database or an Engram JSON export."},
		},
		Backends:     []domain.Backend{domain.BackendNative},
		PersonalData: true,
	}
}

// Stats counts what the source read and skipped since it was created.
type Stats struct {
	Rows       int `json:"rows"`
	Items      int `json:"items"`
	Tombstones int `json:"tombstones"`
	NoText     int `json:"noText"`
	BadID      int `json:"badId"`
	TooLong    int `json:"tooLong"`
}

// cursor is the checkpoint payload.
type cursor struct {
	Keyed bool   `json:"keyed"`
	Key   string `json:"key,omitempty"`
	ID    int64  `json:"id"`
	// Done marks a completed pass of a store without a change marker; the
	// next read starts over.
	Done bool `json:"done,omitempty"`
	// End marks a keyed cursor written when a pass ran out of rows: the next
	// read starts at change >= Key.
	End bool `json:"end,omitempty"`
	// Seen holds the fingerprints (memutil.Fingerprint) of the items emitted
	// with change = Key.
	Seen string `json:"seen,omitempty"`
}

// Source reads one Engram store.
type Source struct {
	connection domain.Connection
	path       string
	stream     string

	mu    sync.Mutex
	stats Stats
	// relations caches the relation list of a JSON export (ReadRelations).
	relations        []migrate.EngramRelationRow
	relationsPresent bool
	relationsLoaded  bool
}

// NewSource validates the settings. The store is not opened here.
func NewSource(conn domain.Connection, _ func() time.Time) (*Source, error) {
	if err := Descriptor().ValidateConnection(conn); err != nil {
		return nil, err
	}
	path, err := memutil.AbsolutePath("engram.path", conn.Settings["path"], memutil.RegularFile)
	if err != nil {
		return nil, err
	}
	return &Source{connection: conn, path: path, stream: Name + "-" + memutil.ShortHash(path, 16)}, nil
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

// Check opens the store and verifies its layout. It reads no observation.
func (s *Source) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	isDB, err := memutil.IsSQLite(s.path)
	if err != nil {
		return fmt.Errorf("engram check: %w", err)
	}
	if !isDB {
		_, err := s.readExport()
		return err
	}
	db, err := memutil.OpenSQLite(ctx, s.path)
	if err != nil {
		return fmt.Errorf("engram check: %w", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := migrate.EngramHasChangeMarker(ctx, db.DB); err != nil {
		return s.layoutError(err)
	}
	return db.Stable()
}

func (s *Source) layoutError(err error) error {
	if errors.Is(err, migrate.ErrNotEngram) {
		return fmt.Errorf("%w: %q: %s", ErrUnknownLayout, filepath.Base(s.path), supportedLayouts)
	}
	return fmt.Errorf("engram read: %w", err)
}

// Read returns the next batch. See the package doc.
func (s *Source) Read(ctx context.Context, req ports.ReadRequest) (ports.ReadBatch, error) {
	if err := ctx.Err(); err != nil {
		return ports.ReadBatch{}, err
	}
	if req.Connection.ID != s.connection.ID || req.Connection.Provider != Name {
		return ports.ReadBatch{}, domain.NewValidationError("engram.connection", "does not match source connection")
	}
	var previous cursor
	found, err := memutil.DecodeCheckpoint(req.Checkpoints, s.stream, checkpointVersion, "engram.checkpoint", &previous)
	if err != nil {
		return ports.ReadBatch{}, err
	}
	start := previous
	if !found || previous.Done {
		start = cursor{}
	}
	pager, closePager, err := s.openPager(ctx)
	if err != nil {
		return ports.ReadBatch{}, err
	}
	defer closePager()
	return s.readPages(ctx, pager, start, previous, found, memutil.ReadLimit(req.Limit))
}

// openPager opens the store: a SQLite database read-only, else a JSON
// export decoded whole. The returned func releases it.
func (s *Source) openPager(ctx context.Context) (rowPager, func(), error) {
	isDB, err := memutil.IsSQLite(s.path)
	if err != nil {
		return nil, nil, fmt.Errorf("engram read: %w", err)
	}
	if !isDB {
		rows, err := s.readExport()
		if err != nil {
			return nil, nil, err
		}
		return &exportPager{rows: rows}, func() {}, nil
	}
	db, err := memutil.OpenSQLite(ctx, s.path)
	if err != nil {
		return nil, nil, fmt.Errorf("engram read: %w", err)
	}
	return sqlPager{db: db}, func() { _ = db.Close() }, nil
}

// pageOf turns a cursor into the page request of the next rows.
func pageOf(after cursor, fromKey bool, limit int) migrate.EngramPage {
	return migrate.EngramPage{AfterKey: after.Key, AfterID: after.ID, FromKey: fromKey, Limit: limit, MaxContentBytes: MaxContentBytes}
}

func (s *Source) readExport() ([]migrate.EngramObservation, error) {
	info, err := os.Lstat(s.path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("engram read: %q is not a regular file", filepath.Base(s.path))
	}
	rows, err := migrate.ReadEngramExport(s.path, MaxExportBytes, MaxContentBytes)
	if err != nil {
		return nil, s.layoutError(err)
	}
	return rows, nil
}

// rowPager returns the rows after a cursor.
type rowPager interface {
	page(ctx context.Context, request migrate.EngramPage) ([]migrate.EngramObservation, bool, error)
	stable() error
}

type sqlPager struct{ db *memutil.DB }

func (p sqlPager) page(ctx context.Context, request migrate.EngramPage) ([]migrate.EngramObservation, bool, error) {
	return migrate.ReadEngramObservations(ctx, p.db.DB, request)
}

func (p sqlPager) stable() error { return p.db.Stable() }

// exportPager pages over a decoded export (always keyed).
type exportPager struct{ rows []migrate.EngramObservation }

func (p *exportPager) page(_ context.Context, request migrate.EngramPage) ([]migrate.EngramObservation, bool, error) {
	var out []migrate.EngramObservation
	for _, row := range p.rows {
		next := row.ChangeKey > request.AfterKey || row.ChangeKey == request.AfterKey && row.RowID > request.AfterID
		if request.FromKey {
			next = row.ChangeKey >= request.AfterKey
		}
		if next {
			out = append(out, row)
			if len(out) == request.Limit {
				break
			}
		}
	}
	return out, true, nil
}

func (p *exportPager) stable() error { return nil }

func (s *Source) readPages(ctx context.Context, pager rowPager, start, previous cursor, found bool, limit int) (ports.ReadBatch, error) {
	position := start
	fromKey := position.End && position.Key != ""
	items := make([]domain.Item, 0, limit)
	scanned := 0
	more := false
	for {
		if err := ctx.Err(); err != nil {
			return ports.ReadBatch{}, err
		}
		rows, keyed, err := pager.page(ctx, pageOf(position, fromKey, min(pageSize, MaxRowsPerRead-scanned)))
		if err != nil {
			return ports.ReadBatch{}, s.layoutError(err)
		}
		if keyed != position.Keyed {
			// The store gained or lost its change marker: start over.
			if position != (cursor{}) {
				position, fromKey = cursor{Keyed: keyed}, false
				continue
			}
			position.Keyed = keyed
		}
		if len(rows) == 0 {
			break
		}
		fromKey = false
		for _, row := range rows {
			if len(items) == limit {
				more = true
				break
			}
			scanned++
			if item, ok := s.advance(&position, row); ok {
				items = append(items, item)
			}
		}
		if more || scanned >= MaxRowsPerRead {
			more = true
			break
		}
	}
	if err := pager.stable(); err != nil {
		return ports.ReadBatch{}, err
	}
	switch {
	case !more && position.Keyed:
		position.End = true
	case !more:
		position = cursor{Done: true}
	}
	batch := ports.ReadBatch{Items: items, More: more}
	if found && position == previous {
		return batch, nil
	}
	checkpoint, err := memutil.EncodeCheckpoint(s.stream, checkpointVersion, position)
	if err != nil {
		return ports.ReadBatch{}, err
	}
	batch.Checkpoints = []domain.Checkpoint{checkpoint}
	return batch, nil
}

// advance moves position to row and maps it. An item already emitted with
// the same change key and content (in Seen) is not emitted again.
func (s *Source) advance(position *cursor, row migrate.EngramObservation) (domain.Item, bool) {
	if row.ChangeKey != position.Key {
		position.Seen = ""
	}
	position.Key, position.ID, position.End = row.ChangeKey, row.RowID, false
	item, ok := s.mapRow(row)
	if !ok {
		return domain.Item{}, false
	}
	if position.Keyed {
		fingerprint := memutil.Fingerprint(item)
		if memutil.SeenHas(position.Seen, fingerprint) {
			return domain.Item{}, false
		}
		position.Seen = memutil.SeenAdd(position.Seen, fingerprint)
	}
	if item.Deleted {
		s.count(func(st *Stats) { st.Tombstones++ })
	} else {
		s.count(func(st *Stats) { st.Items++ })
	}
	return item, true
}

// skip is why Read skips an observation.
type skip int

const (
	skipNone skip = iota
	skipBadID
	skipTooLong
	skipNoText
)

// classify applies Read's rules to one observation without counting. A
// tombstone (deleted_at set) is never skipped for its content.
func classify(row migrate.EngramObservation) (externalID string, deleted bool, reason skip) {
	foreign := row.SyncID
	if strings.TrimSpace(foreign) == "" {
		foreign = "local-" + strconv.FormatInt(row.RowID, 10)
	}
	externalID, ok := memutil.ExternalID(Name, Collection, foreign)
	switch {
	case !ok || row.ChangeKeyTooLong:
		return "", false, skipBadID
	case strings.TrimSpace(row.DeletedAt) != "":
		return externalID, true, skipNone
	case row.ContentTooLong:
		return "", false, skipTooLong
	case !memutil.ValidText(row.Content):
		return "", false, skipNoText
	}
	return externalID, false, skipNone
}

// mapRow maps one observation to an item; false skips it (counted).
func (s *Source) mapRow(row migrate.EngramObservation) (domain.Item, bool) {
	s.count(func(st *Stats) { st.Rows++ })
	externalID, deleted, reason := classify(row)
	switch reason {
	case skipBadID:
		s.count(func(st *Stats) { st.BadID++ })
		return domain.Item{}, false
	case skipTooLong:
		s.count(func(st *Stats) { st.TooLong++ })
		return domain.Item{}, false
	case skipNoText:
		s.count(func(st *Stats) { st.NoText++ })
		return domain.Item{}, false
	}
	ref := domain.ItemRef{ConnectionID: s.connection.ID, ExternalID: externalID}
	if deleted {
		return domain.Item{Ref: ref, Deleted: true}, true
	}
	created := memutil.ParseTime(row.CreatedAt)
	updated := memutil.ParseTime(row.UpdatedAt)
	if updated.IsZero() {
		updated = created
	}
	labels := []string{row.Type, row.Scope, row.TopicKey, row.Project}
	if strings.TrimSpace(row.SupersededBy) != "" {
		labels = append(labels, SupersededLabel)
	}
	item := domain.Item{
		Ref: ref, Kind: domain.ItemMemory,
		Title:     memutil.Title(row.Title, row.Content),
		Body:      row.Content,
		Labels:    memutil.Labels(labels...),
		CreatedAt: created, UpdatedAt: updated,
	}
	if len(s.connection.Projects) == 1 {
		item.ProjectID = s.connection.Projects[0]
	}
	return item, true
}

var _ ports.Source = (*Source)(nil)
