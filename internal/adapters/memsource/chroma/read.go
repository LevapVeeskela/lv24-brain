package chroma

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/internal/memutil"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// cursor is the per-collection checkpoint payload: the last (seq_id, row
// id) read.
type cursor struct {
	Started bool  `json:"started,omitempty"`
	Seq     int64 `json:"seq"`
	Row     int64 `json:"row"`
}

// record is one embeddings row of a page.
type record struct {
	row, seq int64
	id       string
}

func (s *Source) streamFor(c collection) string {
	return Name + "-" + memutil.ShortHash(s.dir+"\x00"+c.id, 16)
}

// Read returns the next batch across the selected collections, in name
// order. See the package doc.
func (s *Source) Read(ctx context.Context, req ports.ReadRequest) (ports.ReadBatch, error) {
	if err := ctx.Err(); err != nil {
		return ports.ReadBatch{}, err
	}
	if req.Connection.ID != s.connection.ID || req.Connection.Provider != Name {
		return ports.ReadBatch{}, domain.NewValidationError("chroma.connection", "does not match source connection")
	}
	db, err := s.open(ctx)
	if err != nil {
		return ports.ReadBatch{}, err
	}
	defer func() { _ = db.Close() }()
	collections, err := s.collections(ctx, db)
	if err != nil {
		return ports.ReadBatch{}, err
	}
	if err := s.checkDocuments(ctx, db, collections); err != nil {
		return ports.ReadBatch{}, err
	}
	budget := &budget{limit: memutil.ReadLimit(req.Limit)}
	var checkpoints []domain.Checkpoint
	more := false
	for _, c := range collections {
		if budget.exhausted() {
			more = true
			break
		}
		checkpoint, stopped, err := s.readCollection(ctx, db, c, req.Checkpoints, budget)
		if err != nil {
			return ports.ReadBatch{}, err
		}
		if checkpoint != nil {
			checkpoints = append(checkpoints, *checkpoint)
		}
		if stopped {
			more = true
			break
		}
	}
	if err := db.Stable(); err != nil {
		return ports.ReadBatch{}, err
	}
	sort.Slice(checkpoints, func(i, j int) bool { return checkpoints[i].Stream < checkpoints[j].Stream })
	return ports.ReadBatch{Items: budget.items, Checkpoints: checkpoints, More: more}, nil
}

type budget struct {
	limit   int
	scanned int
	items   []domain.Item
}

func (b *budget) exhausted() bool { return len(b.items) >= b.limit || b.scanned >= MaxRowsPerRead }

// readCollection reads one collection from its cursor; stopped reports that
// the budget ended before the collection did.
func (s *Source) readCollection(ctx context.Context, db *memutil.DB, c collection, stored map[string]domain.Checkpoint, b *budget) (*domain.Checkpoint, bool, error) {
	stream := s.streamFor(c)
	var previous cursor
	found, err := memutil.DecodeCheckpoint(stored, stream, checkpointVersion, "chroma.checkpoint", &previous)
	if err != nil {
		return nil, false, err
	}
	position := previous
	stopped := false
	for !stopped {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		records, err := s.page(ctx, db.DB, c, position, min(pageSize, MaxRowsPerRead-b.scanned))
		if err != nil {
			return nil, false, err
		}
		if len(records) == 0 {
			break
		}
		meta, err := s.metadata(ctx, db.DB, records)
		if err != nil {
			return nil, false, err
		}
		for _, r := range records {
			if b.exhausted() {
				stopped = true
				break
			}
			b.scanned++
			position = cursor{Started: true, Seq: r.seq, Row: r.row}
			if item, ok := s.mapRecord(c, r, meta[r.row]); ok {
				b.items = append(b.items, item)
			}
		}
		if b.exhausted() {
			stopped = true
		}
	}
	if found && position == previous {
		return nil, stopped, nil
	}
	if !position.Started {
		return nil, stopped, nil
	}
	checkpoint, err := memutil.EncodeCheckpoint(stream, checkpointVersion, position)
	if err != nil {
		return nil, false, err
	}
	return &checkpoint, stopped, nil
}

// page reads the records of c after position, ordered by (seq_id, row id).
func (s *Source) page(ctx context.Context, db *sql.DB, c collection, position cursor, limit int) ([]record, error) {
	query := `SELECT e.id, CASE WHEN typeof(e.seq_id) = 'integer' THEN e.seq_id ELSE 0 END, typeof(e.seq_id),
			CASE WHEN length(CAST(e.embedding_id AS BLOB)) <= ? THEN e.embedding_id END
		FROM embeddings e JOIN segments s ON s.id = e.segment_id
		WHERE s.collection = ?`
	args := []any{memutil.MaxKeyBytes, c.id}
	if position.Started {
		query += " AND (e.seq_id > ? OR (e.seq_id = ? AND e.id > ?))"
		args = append(args, position.Seq, position.Seq, position.Row)
	}
	query += " ORDER BY e.seq_id, e.id LIMIT ?"
	rows, err := db.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("chroma: read records: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []record
	for rows.Next() {
		var r record
		var id sql.NullString
		var seqType string
		if err := rows.Scan(&r.row, &r.seq, &seqType, &id); err != nil {
			return nil, fmt.Errorf("chroma: read record: %w", err)
		}
		if seqType != "integer" {
			return nil, s.errSeqType()
		}
		r.id = id.String
		out = append(out, r)
	}
	return out, rows.Err()
}

// metadata reads the mapped keys of the page's records, keyed by row id.
// String values over MaxTextBytes are not loaded, only flagged.
func (s *Source) metadata(ctx context.Context, db *sql.DB, records []record) (map[int64]map[string]metaValue, error) {
	keys := s.mapping.keys()
	args := make([]any, 0, 2+len(records)+len(keys))
	args = append(args, MaxTextBytes, MaxTextBytes)
	for _, r := range records {
		args = append(args, r.row)
	}
	for _, key := range keys {
		args = append(args, key)
	}
	query := `SELECT id, key,
			CASE WHEN length(CAST(string_value AS BLOB)) > ? THEN NULL ELSE string_value END,
			COALESCE(length(CAST(string_value AS BLOB)) > ?, 0),
			int_value, float_value
		FROM embedding_metadata WHERE id IN (` + placeholders(len(records)) + `) AND key IN (` + placeholders(len(keys)) + `)`
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("chroma: read metadata: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]map[string]metaValue{}
	for rows.Next() {
		var (
			row     int64
			key     string
			text    sql.NullString
			tooLong bool
			integer sql.NullInt64
			float   sql.NullFloat64
		)
		if err := rows.Scan(&row, &key, &text, &tooLong, &integer, &float); err != nil {
			return nil, fmt.Errorf("chroma: read metadata value: %w", err)
		}
		value := metaValue{tooLong: tooLong}
		switch {
		case text.Valid:
			value.text, value.isText = text.String, true
		case integer.Valid:
			value.number, value.isNum = float64(integer.Int64), true
		case float.Valid:
			value.number, value.isNum = float.Float64, true
		}
		if key != s.mapping.DocumentKey && value.isText && len(value.text) > MaxMetadataBytes {
			continue
		}
		if out[row] == nil {
			out[row] = map[string]metaValue{}
		}
		out[row][key] = value
	}
	return out, rows.Err()
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

// skip is why Read skips a record.
type skip int

const (
	skipNone skip = iota
	skipBadID
	skipTooLong
	skipNoText
)

// classify applies Read's rules to one record without counting.
func (s *Source) classify(c collection, r record, meta map[string]metaValue) (string, skip) {
	externalID, ok := memutil.ExternalID(s.provider, c.name, r.id)
	if !ok {
		return "", skipBadID
	}
	document := meta[s.mapping.DocumentKey]
	if document.tooLong {
		return "", skipTooLong
	}
	if !document.isText || !memutil.ValidText(document.text) {
		return "", skipNoText
	}
	return externalID, skipNone
}

// mapRecord maps one record; false skips it (counted).
func (s *Source) mapRecord(c collection, r record, meta map[string]metaValue) (domain.Item, bool) {
	s.count(func(st *Stats) { st.Records++ })
	externalID, reason := s.classify(c, r, meta)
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
	document := meta[s.mapping.DocumentKey]
	item := domain.Item{
		Ref:  domain.ItemRef{ConnectionID: s.connection.ID, ExternalID: externalID},
		Kind: domain.ItemMemory,
		Body: document.text,
	}
	s.mapping.apply(&item, meta)
	if len(s.connection.Projects) == 1 {
		item.ProjectID = s.connection.Projects[0]
	}
	s.count(func(st *Stats) { st.Items++ })
	return item, true
}
