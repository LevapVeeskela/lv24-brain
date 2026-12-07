package sqlitevec

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/internal/memutil"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// value is a typed SQLite value kept in the checkpoint so a cursor binds
// with the type it was read with.
type value struct {
	Type string  `json:"t"` // null, int, real, text, blob
	Int  int64   `json:"i,omitempty"`
	Real float64 `json:"f,omitempty"`
	Text string  `json:"s,omitempty"`
}

func toValue(raw any) value {
	switch v := raw.(type) {
	case int64:
		return value{Type: "int", Int: v}
	case float64:
		return value{Type: "real", Real: v}
	case string:
		return value{Type: "text", Text: v}
	case []byte:
		return value{Type: "blob", Text: base64.StdEncoding.EncodeToString(v)}
	case time.Time:
		return value{Type: "text", Text: v.UTC().Format(time.RFC3339Nano)}
	case bool:
		if v {
			return value{Type: "int", Int: 1}
		}
		return value{Type: "int", Int: 0}
	}
	return value{Type: "null"}
}

func (v value) bind() any {
	switch v.Type {
	case "int":
		return v.Int
	case "real":
		return v.Real
	case "text":
		return v.Text
	case "blob":
		data, _ := base64.StdEncoding.DecodeString(v.Text)
		return data
	}
	return nil
}

// cursor is the checkpoint payload. Key and ID hold values of at most
// memutil.MaxKeyBytes bytes (longer ones never reach the cursor), so the
// checkpoint stays far below its size limit whatever the rows hold.
type cursor struct {
	Keyed bool  `json:"keyed"`
	Key   value `json:"key"`
	ID    value `json:"id"`
	// Started is set once a row was read in the current pass.
	Started bool `json:"started,omitempty"`
	// Done marks a completed pass without a change marker.
	Done bool `json:"done,omitempty"`
	// End marks a keyed cursor written when a pass ran out of rows: the next
	// read starts at updated >= Key, so a row with a smaller id that changed
	// within the same updated value is not missed.
	End bool `json:"end,omitempty"`
	// Seen holds the fingerprints (memutil.Fingerprint) of the items emitted
	// with updated = Key, so the re-read of that value emits only changes.
	Seen string `json:"seen,omitempty"`
}

// row is one mapped row.
type row struct {
	id, key                  any
	keyTooLong               bool
	text                     *string
	textType                 string
	textBytes                int64
	title, author, labels    *string
	url                      *string
	created, updated, vector any
}

func (s *Source) idExpr() string {
	if s.columns.id == "" {
		return "rowid"
	}
	return memutil.QuoteIdent(s.columns.id)
}

// keyExpr is the change key: the updated column, NULL when its value is
// longer than memutil.MaxKeyBytes (such a row is skipped, see keyTooLong).
// CASE has no declared type, so the driver returns the stored value as is
// (no date parsing): cursors bind exactly what was read.
func (s *Source) keyExpr() string {
	if s.columns.updated == "" {
		return "NULL"
	}
	key := memutil.QuoteIdent(s.columns.updated)
	return fmt.Sprintf("CASE WHEN length(CAST(%s AS BLOB)) > %d THEN NULL ELSE %s END", key, memutil.MaxKeyBytes, key)
}

// keyTooLongExpr is 1 when the updated value exceeds memutil.MaxKeyBytes.
func (s *Source) keyTooLongExpr() string {
	if s.columns.updated == "" {
		return "0"
	}
	return fmt.Sprintf("COALESCE(length(CAST(%s AS BLOB)) > %d, 0)", memutil.QuoteIdent(s.columns.updated), memutil.MaxKeyBytes)
}

// idOK selects the rows whose id can be a cursor position: not NULL and at
// most memutil.MaxKeyBytes long. Other rows are skipped and counted once
// per run (countBadIDs).
func (s *Source) idOK() string {
	id := s.idExpr()
	return fmt.Sprintf("(%s IS NOT NULL AND length(CAST(%s AS BLOB)) <= %d)", id, id, memutil.MaxKeyBytes)
}

func optional(column string, capped bool) string {
	if column == "" {
		return "NULL"
	}
	quoted := memutil.QuoteIdent(column)
	if capped {
		return fmt.Sprintf("substr(CAST(%s AS TEXT), 1, %d)", quoted, maxSideBytes)
	}
	return quoted
}

// selectList is the shared column list of Read and Vectors.
func (s *Source) selectList(withVector bool) string {
	text := memutil.QuoteIdent(s.columns.text)
	vector := "NULL"
	if withVector {
		vector = optional(s.columns.vector, false)
	}
	// CASE WHEN 1 THEN x END has no declared type, so the driver returns the
	// stored value as is (no date parsing): cursors bind exactly what was read.
	return strings.Join([]string{
		"CASE WHEN 1 THEN " + s.idExpr() + " END",
		s.keyExpr(),
		s.keyTooLongExpr(),
		fmt.Sprintf("CASE WHEN typeof(%s) = 'text' AND length(CAST(%s AS BLOB)) <= %d THEN %s END", text, text, MaxTextBytes, text),
		"typeof(" + text + ")",
		"COALESCE(length(CAST(" + text + " AS BLOB)), 0)",
		optional(s.columns.title, true),
		optional(s.columns.author, true),
		optional(s.columns.labels, true),
		optional(s.columns.url, true),
		optional(s.columns.created, false),
		optional(s.columns.updated, false),
		vector,
	}, ", ")
}

func scanRow(scan func(...any) error) (row, error) {
	var r row
	err := scan(&r.id, &r.key, &r.keyTooLong, &r.text, &r.textType, &r.textBytes, &r.title, &r.author, &r.labels, &r.url, &r.created, &r.updated, &r.vector)
	return r, err
}

// after is the condition of the rows after position. inclusive (a keyed
// cursor with a non-NULL key that ended a pass) selects updated >= Key.
func (s *Source) after(position cursor, inclusive bool) (string, []any) {
	id := s.idExpr()
	if !position.Keyed {
		if !position.Started {
			return "1", nil
		}
		return id + " > ?", []any{position.ID.bind()}
	}
	key := s.keyExpr()
	switch {
	case !position.Started:
		return "1", nil
	case position.Key.Type == "null":
		return fmt.Sprintf("((%s IS NULL AND %s > ?) OR %s IS NOT NULL)", key, id, key), []any{position.ID.bind()}
	case inclusive:
		return key + " >= ?", []any{position.Key.bind()}
	}
	return fmt.Sprintf("(%s > ? OR (%s = ? AND %s > ?))", key, key, id),
		[]any{position.Key.bind(), position.Key.bind(), position.ID.bind()}
}

// page reads up to limit rows after position.
func (s *Source) page(ctx context.Context, db *memutil.DB, position cursor, inclusive bool, limit int) ([]row, error) {
	condition, args := s.after(position, inclusive)
	query := "SELECT " + s.selectList(false) + " FROM " + memutil.QuoteIdent(s.columns.table) +
		" WHERE " + s.idOK() + " AND " + condition
	if position.Keyed {
		query += fmt.Sprintf(" ORDER BY %s, %s LIMIT ?", s.keyExpr(), s.idExpr())
	} else {
		query += fmt.Sprintf(" ORDER BY %s LIMIT ?", s.idExpr())
	}
	rows, err := db.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("sqlite-vec: read rows: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []row
	for rows.Next() {
		r, err := scanRow(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("sqlite-vec: read row: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// countBadIDs counts, once per run, the rows the run will not read because
// their id is NULL or longer than memutil.MaxKeyBytes.
func (s *Source) countBadIDs(ctx context.Context, db *memutil.DB, start cursor, inclusive bool) error {
	condition, args := s.after(start, inclusive)
	if start.Keyed && start.Started && start.Key.Type == "null" {
		condition, args = s.keyExpr()+" IS NOT NULL", nil
	}
	var bad int
	query := "SELECT COUNT(*) FROM " + memutil.QuoteIdent(s.columns.table) + " WHERE NOT " + s.idOK() + " AND COALESCE(" + condition + ", 0)"
	if err := db.QueryRowContext(ctx, query, args...).Scan(&bad); err != nil {
		return fmt.Errorf("sqlite-vec: count rows with bad ids: %w", err)
	}
	s.count(func(st *Stats) { st.Rows += bad; st.BadID += bad })
	return nil
}

// Read returns the next batch. See the package doc.
func (s *Source) Read(ctx context.Context, req ports.ReadRequest) (ports.ReadBatch, error) {
	if err := ctx.Err(); err != nil {
		return ports.ReadBatch{}, err
	}
	if req.Connection.ID != s.connection.ID || req.Connection.Provider != Name {
		return ports.ReadBatch{}, domain.NewValidationError("sqlite-vec.connection", "does not match source connection")
	}
	var previous cursor
	found, err := memutil.DecodeCheckpoint(req.Checkpoints, s.stream, checkpointVersion, "sqlite-vec.checkpoint", &previous)
	if err != nil {
		return ports.ReadBatch{}, err
	}
	keyed := s.columns.updated != ""
	position := previous
	if !found || previous.Done || previous.Keyed != keyed {
		position = cursor{Keyed: keyed}
	}
	runStart := !position.Started || position.End
	inclusive := position.End && position.Key.Type != "null"
	db, err := s.open(ctx)
	if err != nil {
		return ports.ReadBatch{}, err
	}
	defer func() { _ = db.Close() }()
	if runStart {
		if err := s.countBadIDs(ctx, db, position, inclusive); err != nil {
			return ports.ReadBatch{}, err
		}
	}
	limit := memutil.ReadLimit(req.Limit)
	items := make([]domain.Item, 0, limit)
	scanned, more := 0, false
	for !more {
		if err := ctx.Err(); err != nil {
			return ports.ReadBatch{}, err
		}
		rows, err := s.page(ctx, db, position, inclusive, min(pageSize, MaxRowsPerRead-scanned))
		if err != nil {
			return ports.ReadBatch{}, err
		}
		if len(rows) == 0 {
			break
		}
		inclusive = false
		for _, r := range rows {
			if len(items) == limit {
				more = true
				break
			}
			scanned++
			if item, ok := s.advance(&position, r); ok {
				items = append(items, item)
			}
		}
		if scanned >= MaxRowsPerRead {
			more = true
		}
	}
	if err := afterScan(); err != nil {
		return ports.ReadBatch{}, err
	}
	if err := db.Stable(); err != nil {
		return ports.ReadBatch{}, err
	}
	switch {
	case !more && keyed:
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

// afterScan runs after the rows of a batch were read, before the store is
// checked for changes; tests replace it to change the store mid-read.
var afterScan = func() error { return nil }

// advance moves position to r and maps it. An item already emitted with the
// same updated value and content (in Seen) is not emitted again.
func (s *Source) advance(position *cursor, r row) (domain.Item, bool) {
	key := toValue(r.key)
	if !position.Started || key != position.Key {
		position.Seen = ""
	}
	position.Started, position.End, position.Key, position.ID = true, false, key, toValue(r.id)
	item, ok := s.mapRow(r)
	if !ok {
		return domain.Item{}, false
	}
	if position.Keyed && key.Type != "null" {
		fingerprint := memutil.Fingerprint(item)
		if memutil.SeenHas(position.Seen, fingerprint) {
			return domain.Item{}, false
		}
		position.Seen = memutil.SeenAdd(position.Seen, fingerprint)
	}
	s.count(func(st *Stats) { st.Items++ })
	return item, true
}

// foreignID renders a row id; blob, null and non-finite ids are refused.
func foreignID(raw any) (string, bool) {
	switch v := raw.(type) {
	case int64:
		return strconv.FormatInt(v, 10), true
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64), true
	case string:
		return v, true
	}
	return "", false
}

func (s *Source) externalID(raw any) (string, bool) {
	foreign, ok := foreignID(raw)
	if !ok {
		return "", false
	}
	return memutil.ExternalID(Name, s.columns.table, foreign)
}

// skip is why Read skips a row.
type skip int

const (
	skipNone skip = iota
	skipBadID
	skipTooLong
	skipNoText
)

// classify applies Read's rules to one row without counting.
func (s *Source) classify(r row) (string, skip) {
	externalID, ok := s.externalID(r.id)
	switch {
	case !ok || r.keyTooLong:
		return "", skipBadID
	case r.textType == "text" && r.textBytes > MaxTextBytes:
		return "", skipTooLong
	case r.text == nil || !memutil.ValidText(*r.text):
		return "", skipNoText
	}
	return externalID, skipNone
}

// mapRow maps one row; false skips it (counted).
func (s *Source) mapRow(r row) (domain.Item, bool) {
	s.count(func(st *Stats) { st.Rows++ })
	externalID, reason := s.classify(r)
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
	created, updated := timeOf(r.created), timeOf(r.updated)
	if updated.IsZero() {
		updated = created
	}
	item := domain.Item{
		Ref:       domain.ItemRef{ConnectionID: s.connection.ID, ExternalID: externalID},
		Kind:      domain.ItemMemory,
		Title:     memutil.Title(deref(r.title), *r.text),
		Body:      *r.text,
		Author:    memutil.Author(deref(r.author)),
		Labels:    memutil.Labels(parseLabels(deref(r.labels))...),
		URL:       memutil.URL(deref(r.url)),
		CreatedAt: created, UpdatedAt: updated,
	}
	if len(s.connection.Projects) == 1 {
		item.ProjectID = s.connection.Projects[0]
	}
	return item, true
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// parseLabels reads a JSON array of strings, else a comma separated list.
func parseLabels(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "[") {
		var labels []string
		if json.Unmarshal([]byte(trimmed), &labels) == nil {
			return labels
		}
		return nil
	}
	return memutil.SplitList(trimmed)
}

func timeOf(raw any) time.Time {
	switch v := raw.(type) {
	case int64:
		return memutil.UnixTime(float64(v))
	case float64:
		return memutil.UnixTime(v)
	case string:
		return memutil.ParseTime(v)
	case time.Time:
		return v.UTC()
	}
	return time.Time{}
}
