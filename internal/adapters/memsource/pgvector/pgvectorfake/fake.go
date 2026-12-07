// Package pgvectorfake is an in-memory pgvector.Backend for the tests of the
// pgvector source and the presets over it. It keeps one table with typed
// columns and answers Columns, Rows and Vectors with the semantics the
// Backend contract states (keyset order, text cap, keyed vector lookup), so
// the source's cursor, mapping and checkpoint logic runs without a database.
// It is used only from _test.go files.
package pgvectorfake

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/pgvector"
)

// Record is one row: column name -> value. Values are string, []string
// (text[]), time.Time, []float32 (vector), map[string]any (jsonb) or nil.
type Record map[string]any

// Backend is the fake. The zero value is not usable; call New.
type Backend struct {
	mu      sync.Mutex
	schema  string
	table   string
	columns []pgvector.Column
	rows    map[string]Record
	// idColumn names the record key column.
	idColumn string
	// Calls counts Rows and Vectors calls.
	Calls int
	// Fail, when set, is returned by every call.
	Fail error
}

// New returns a fake table schema.table with the given columns; idColumn
// holds the row key.
func New(schema, table, idColumn string, columns ...pgvector.Column) *Backend {
	return &Backend{schema: schema, table: table, columns: columns, rows: map[string]Record{}, idColumn: idColumn}
}

// Put inserts or replaces rows by their id column.
func (b *Backend) Put(records ...Record) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, record := range records {
		b.rows[record[b.idColumn].(string)] = record
	}
}

// Remove deletes rows by id.
func (b *Backend) Remove(ids ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, id := range ids {
		delete(b.rows, id)
	}
}

// Ping implements pgvector.Backend.
func (b *Backend) Ping(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return b.Fail
}

// Columns implements pgvector.Backend.
func (b *Backend) Columns(ctx context.Context, schema, table string) ([]pgvector.Column, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if b.Fail != nil {
		return nil, b.Fail
	}
	if schema != b.schema || table != b.table {
		return nil, nil
	}
	return slices.Clone(b.columns), nil
}

// KeyText formats an updated time like the cursor key: UTC with
// microseconds; the zero time is "-infinity".
func KeyText(at time.Time) string {
	if at.IsZero() {
		return "-infinity"
	}
	return at.UTC().Format("2006-01-02 15:04:05.000000Z07:00")
}

func keyTime(key string) time.Time {
	if key == "-infinity" {
		return time.Time{}
	}
	at, _ := time.Parse("2006-01-02 15:04:05.000000Z07:00", key)
	return at
}

func compareID(a, b, idType string) int {
	switch idType {
	case "int2", "int4", "int8":
		na, _ := strconv.ParseInt(a, 10, 64)
		nb, _ := strconv.ParseInt(b, 10, 64)
		return cmp.Compare(na, nb)
	}
	return strings.Compare(a, b)
}

func timeOf(value any) time.Time {
	at, _ := value.(time.Time)
	return at.UTC()
}

// Rows implements pgvector.Backend.
func (b *Backend) Rows(ctx context.Context, q pgvector.Query, after *pgvector.Cursor, limit int) ([]pgvector.Row, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.Calls++
	if b.Fail != nil {
		return nil, b.Fail
	}
	records := make([]Record, 0, len(b.rows))
	for _, record := range b.rows {
		records = append(records, record)
	}
	order := func(x, y Record) int {
		if q.Updated != "" {
			if c := timeOf(x[q.Updated]).Compare(timeOf(y[q.Updated])); c != 0 {
				return c
			}
		}
		return compareID(x[q.ID].(string), y[q.ID].(string), q.IDType)
	}
	slices.SortFunc(records, order)
	var out []pgvector.Row
	for _, record := range records {
		if !b.visible(q, record) {
			continue
		}
		if after != nil && !b.isAfter(q, record, after) {
			continue
		}
		out = append(out, b.row(q, record))
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func (b *Backend) isAfter(q pgvector.Query, record Record, after *pgvector.Cursor) bool {
	if q.Updated != "" {
		if c := timeOf(record[q.Updated]).Compare(keyTime(after.Key)); c != 0 {
			return c > 0
		}
	}
	return compareID(record[q.ID].(string), after.ID, q.IDType) > 0
}

// payloadOf returns the JSON payload column of record as raw JSON values per
// key, as jsonb stores it: the column may hold any Go value that encodes to a
// JSON object (a map, a struct, json.RawMessage); anything else is no object.
func payloadOf(q pgvector.Query, record Record) map[string]json.RawMessage {
	value, ok := record[q.Payload]
	if !ok || value == nil {
		return nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(data, &object) != nil {
		return nil
	}
	return object
}

// text follows the SQL: in payload mode the key's value counts only when its
// jsonb type is "string" (jsonb_typeof(payload -> key) = 'string'); a number,
// boolean, object, array or null yields no text.
func (b *Backend) text(q pgvector.Query, record Record) (string, bool) {
	if q.Payload != "" {
		raw := bytes.TrimSpace(payloadOf(q, record)[q.TextKey])
		if len(raw) == 0 || raw[0] != '"' {
			return "", false
		}
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return "", false
		}
		return text, true
	}
	text, ok := record[q.Text].(string)
	return text, ok
}

// visible applies the WHERE clause of the rows query: a non-NULL id of at
// most MaxIDBytes, and in updated mode with Since a NULL updated time or one
// no earlier than Since minus the overlap.
func (b *Backend) visible(q pgvector.Query, record Record) bool {
	id, ok := record[q.ID].(string)
	if !ok || len(id) > pgvector.MaxIDBytes {
		return false
	}
	if q.Updated == "" || q.Since == "" {
		return true
	}
	updated, ok := record[q.Updated].(time.Time)
	if !ok || updated.IsZero() {
		return true
	}
	return !updated.Before(keyTime(q.Since).Add(-pgvector.UpdatedOverlap))
}

func optional(record Record, column string) *string {
	if column == "" {
		return nil
	}
	if value, ok := record[column].(string); ok {
		return &value
	}
	return nil
}

func (b *Backend) row(q pgvector.Query, record Record) pgvector.Row {
	row := pgvector.Row{ID: record[q.ID].(string), Title: optional(record, q.Title), Author: optional(record, q.Author), URL: optional(record, q.URL)}
	if text, ok := b.text(q, record); ok {
		row.TextBytes = len(text)
		if len(text) <= q.MaxTextBytes {
			row.Text = &text
		}
	}
	if q.Labels != "" && record[q.Labels] != nil {
		data, _ := json.Marshal(record[q.Labels])
		labels := string(data)
		row.Labels = &labels
	}
	if q.Created != "" {
		row.Created = timeOf(record[q.Created])
	}
	if q.Updated != "" {
		row.Updated = timeOf(record[q.Updated])
		row.Key = KeyText(row.Updated)
	}
	if len(q.Keys) > 0 {
		row.Payload = map[string]json.RawMessage{}
		payload := payloadOf(q, record)
		for _, key := range q.Keys {
			if value, ok := payload[key]; ok {
				row.Payload[key] = value
			}
		}
	}
	return row
}

// Vectors implements pgvector.Backend.
func (b *Backend) Vectors(ctx context.Context, q pgvector.Query, ids []string) ([]pgvector.VectorRow, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.Calls++
	if b.Fail != nil {
		return nil, b.Fail
	}
	var out []pgvector.VectorRow
	for _, id := range ids {
		record, ok := b.rows[id]
		if !ok {
			continue
		}
		values, ok := record[q.Vector].([]float32)
		text, hasText := b.text(q, record)
		if !ok || !hasText || strings.TrimSpace(text) == "" || len(text) > q.MaxTextBytes {
			continue
		}
		out = append(out, pgvector.VectorRow{ID: id, Vector: VectorText(values)})
	}
	return out, nil
}

// VectorText renders values like pgvector's vector_out: "[v1,v2,...]".
func VectorText(values []float32) string {
	parts := make([]string, len(values))
	for index, value := range values {
		parts[index] = strconv.FormatFloat(float64(value), 'g', -1, 32)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// Count implements pgvector.Counter with the semantics of the count query:
// every row, and as skipped a missing, empty, overlong or space-padded id,
// one with a control character or whose external id (idPrefix + id) is over
// MaxIDBytes, a missing text, a text over q.MaxTextBytes or one of only ASCII
// whitespace.
func (b *Backend) Count(ctx context.Context, q pgvector.Query, idPrefix string) (pgvector.RowCount, error) {
	if err := ctx.Err(); err != nil {
		return pgvector.RowCount{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.Calls++
	if b.Fail != nil {
		return pgvector.RowCount{}, b.Fail
	}
	var out pgvector.RowCount
	for _, record := range b.rows {
		out.Total++
		id, idOK := record[q.ID].(string)
		text, textOK := b.text(q, record)
		if !idOK || badID(id, idPrefix) || !textOK || len(text) > q.MaxTextBytes || strings.Trim(text, " \t\r\n") == "" {
			out.Skipped++
		}
	}
	return out, nil
}

func badID(id, prefix string) bool {
	if id == "" || len(id) > pgvector.MaxIDBytes || len(prefix)+len(id) > pgvector.MaxIDBytes {
		return true
	}
	if strings.Trim(id, " \t\n\r\v\f") != id {
		return true
	}
	return strings.ContainsFunc(id, func(r rune) bool { return r < 0x20 && r != 0 || r >= 0x7f && r <= 0x9f })
}

var _ pgvector.Counter = (*Backend)(nil)
