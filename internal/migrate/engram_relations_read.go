package migrate

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The relations between engram memories are read here for both consumers:
// `brain migrate --from engram` (every row, unbounded, through
// readEngramRelations) and the repeatable engram memory source of
// `brain unify relations` (spec S8 WP3; paged and bounded, through
// ReadEngramRelations). There is one SELECT, one row type and one export
// entry type; the consumers differ only in bounds and paging.

// ErrEngramRelationLayout marks a memory_relations table or an export relation
// list whose layout is not the one this reader knows. The import refuses it
// instead of guessing.
var ErrEngramRelationLayout = errors.New("unknown engram relation layout")

// EngramRelationLayout names the supported layout in errors.
const EngramRelationLayout = "supported: table memory_relations with id, source_id, target_id, relation and judgment_status " +
	"(engram schema with user_version 1), or an engram JSON export with a relations list (export version 0.2.0)"

// engramRelationRequired are the columns the paged reader cannot read a
// relation row without.
var engramRelationRequired = []string{"id", "source_id", "target_id", "relation", "judgment_status"}

// Bounds of one relation row in the paged reader: an id longer than
// EngramMaxRelationIDBytes or a time longer than engramMaxTimeBytes is read as
// empty, so a hostile store cannot make a page large.
const (
	EngramMaxRelationIDBytes = 1024
	engramMaxTimeBytes       = 64
)

// EngramRelationRow is one row of memory_relations (or one entry of an
// export's relation list) as stored.
type EngramRelationRow struct {
	// RowID is the table id; the 1-based position in an export.
	RowID          int64
	SyncID         string
	SourceID       string
	TargetID       string
	Relation       string
	JudgmentStatus string
	Reason         string
	Confidence     float64
	MarkedByKind   string
	MarkedByActor  string
	MarkedByModel  string
	CreatedAt      string
	UpdatedAt      string
	SupersededAt   string
	// SupersededByRelation is true when a superseding relation is recorded.
	SupersededByRelation bool
}

// Superseded reports whether the store marks the row as replaced by a later
// one.
func (r EngramRelationRow) Superseded() bool {
	return strings.TrimSpace(r.SupersededAt) != "" || r.SupersededByRelation
}

// MapEngramRelation maps the engram verdict vocabulary onto the brain relation
// verbs. Engram's "related" is brain's "relates_to". It is the one alias table
// for every engram importer.
func MapEngramRelation(value string) (domain.RelationKind, bool) { return mapEngramRelation(value) }

// EngramVerdictBy maps engram's marked_by_kind to the brain judge, the same
// way for every engram importer: a person's mark is human, anything else is an
// agent.
func EngramVerdictBy(kind string) domain.VerdictBy { return engramVerdictBy(kind) }

// engramRelationBounds selects the bounded, paged form of the query. The zero
// value is the unbounded read of every row.
type engramRelationBounds struct {
	paged       bool
	idBytes     int
	timeBytes   int
	reasonRunes int
}

// engramRelationQuery is the one SELECT over memory_relations. Paged, it takes
// the arguments (after id, limit).
func engramRelationQuery(columns map[string]bool, bounds engramRelationBounds) string {
	text := func(name string, limit int) string {
		if limit <= 0 {
			return textColumn(columns, name)
		}
		return boundedText(columns, name, limit)
	}
	reason := textColumn(columns, "reason")
	confidence := realColumn(columns, "confidence")
	if bounds.paged {
		reason = fmt.Sprintf("substr(COALESCE(CAST(%s AS TEXT), ''), 1, %d)", reason, max(bounds.reasonRunes, 0))
		confidence = typedConfidence(columns)
	}
	query := "SELECT " + intColumn(columns, "id") + ", " +
		text("sync_id", bounds.idBytes) + ", " +
		text("source_id", bounds.idBytes) + ", " +
		text("target_id", bounds.idBytes) + ", " +
		text("relation", bounds.idBytes) + ", " +
		text("judgment_status", bounds.idBytes) + ", " +
		reason + ", " +
		confidence + ", " +
		text("marked_by_kind", bounds.idBytes) + ", " +
		text("marked_by_actor", bounds.idBytes) + ", " +
		text("marked_by_model", bounds.idBytes) + ", " +
		text("created_at", bounds.timeBytes) + ", " +
		text("updated_at", bounds.timeBytes) + ", " +
		text("superseded_at", bounds.timeBytes) + ", " +
		supersededByColumn(columns) +
		" FROM memory_relations"
	if bounds.paged {
		return query + " WHERE id > ? ORDER BY id LIMIT ?"
	}
	return query + " ORDER BY id"
}

// scanEngramRelations reads every row of an engramRelationQuery result.
func scanEngramRelations(rows *sql.Rows, capacity int) ([]EngramRelationRow, error) {
	defer func() { _ = rows.Close() }()
	out := make([]EngramRelationRow, 0, capacity)
	for rows.Next() {
		var row EngramRelationRow
		if err := rows.Scan(&row.RowID, &row.SyncID, &row.SourceID, &row.TargetID, &row.Relation,
			&row.JudgmentStatus, &row.Reason, &row.Confidence, &row.MarkedByKind, &row.MarkedByActor,
			&row.MarkedByModel, &row.CreatedAt, &row.UpdatedAt, &row.SupersededAt, &row.SupersededByRelation); err != nil {
			return nil, fmt.Errorf("migrate: read engram relation: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("migrate: read engram relations: %w", err)
	}
	return out, nil
}

// EngramRelationPage selects the rows after a row id.
type EngramRelationPage struct {
	AfterID        int64
	Limit          int
	MaxReasonRunes int
}

// ReadEngramRelations reads one page of memory_relations ordered by id. present
// is false (with no error) when the store has no memory_relations table; a
// table without a required column is ErrEngramRelationLayout.
func ReadEngramRelations(ctx context.Context, db *sql.DB, page EngramRelationPage) (rows []EngramRelationRow, present bool, err error) {
	exists, err := tableExists(ctx, db, "memory_relations")
	if err != nil || !exists {
		return nil, false, err
	}
	columns, err := tableColumns(ctx, db, "memory_relations")
	if err != nil {
		return nil, true, err
	}
	for _, name := range engramRelationRequired {
		if !columns[name] {
			return nil, true, fmt.Errorf("%w: memory_relations has no %s column", ErrEngramRelationLayout, name)
		}
	}
	if page.Limit <= 0 {
		return nil, true, nil
	}
	query := engramRelationQuery(columns, engramRelationBounds{
		paged: true, idBytes: EngramMaxRelationIDBytes, timeBytes: engramMaxTimeBytes, reasonRunes: page.MaxReasonRunes,
	})
	result, err := db.QueryContext(ctx, query, page.AfterID, page.Limit)
	if err != nil {
		return nil, true, fmt.Errorf("migrate: read engram relations: %w", err)
	}
	rows, err = scanEngramRelations(result, page.Limit)
	if err != nil {
		return nil, true, err
	}
	for index := range rows {
		rows[index].Reason = cutRunes(rows[index].Reason, page.MaxReasonRunes)
	}
	return rows, true, nil
}

// boundedText selects a text column, or the empty string when it is missing
// or longer than maxBytes.
func boundedText(columns map[string]bool, name string, maxBytes int) string {
	if !columns[name] {
		return "''"
	}
	return fmt.Sprintf("CASE WHEN length(CAST(%s AS BLOB)) > %d THEN '' ELSE COALESCE(CAST(%s AS TEXT), '') END", name, maxBytes, name)
}

// typedConfidence reads only a numeric confidence, so a text value cannot
// fail the scan.
func typedConfidence(columns map[string]bool) string {
	if !columns["confidence"] {
		return "0.0"
	}
	return "CASE WHEN typeof(confidence) IN ('integer', 'real') THEN CAST(confidence AS REAL) ELSE 0.0 END"
}

func supersededByColumn(columns map[string]bool) string {
	if !columns["superseded_by_relation_id"] {
		return "0"
	}
	return "(superseded_by_relation_id IS NOT NULL)"
}

// cutRunes keeps at most limit runes of valid UTF-8; limit <= 0 keeps nothing.
func cutRunes(value string, limit int) string {
	value = strings.ToValidUTF8(value, "�")
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	runes := []rune(value)
	return string(runes[:limit])
}

// relationFromJSON is the one mapping of an export relation entry to a row.
func relationFromJSON(entry engramJSONRelation, rowID int64) EngramRelationRow {
	return EngramRelationRow{
		RowID: rowID, SyncID: entry.SyncID, SourceID: entry.SourceID, TargetID: entry.TargetID,
		Relation: entry.Relation, JudgmentStatus: entry.JudgmentStatus,
		Reason: entry.Reason, Confidence: entry.Confidence,
		MarkedByKind: entry.MarkedByKind, MarkedByActor: entry.MarkedByActor, MarkedByModel: entry.MarkedByModel,
		CreatedAt: entry.CreatedAt, UpdatedAt: entry.UpdatedAt, SupersededAt: entry.SupersededAt,
		SupersededByRelation: strings.TrimSpace(entry.SupersededByRelationSyncID) != "",
	}
}

// ReadEngramExportRelations reads the relations list of an engram JSON export:
// "relations" (what `engram export` writes) or "memory_relations", at the top
// level or under "tables". present is false when the export has no such list
// (a 0.1.0 export, or an observations array); a list that is not a list of
// relation objects is ErrEngramRelationLayout. RowID is the 1-based position.
func ReadEngramExportRelations(path string, maxBytes int64, maxReasonRunes int) (rows []EngramRelationRow, present bool, err error) {
	raw, err := readBoundedFile(path, maxBytes)
	if err != nil {
		return nil, false, err
	}
	if len(raw) == 0 {
		return nil, false, fmt.Errorf("%w: empty export", ErrNotEngram)
	}
	if raw[0] == '[' {
		return nil, false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, false, fmt.Errorf("%w: not a JSON object", ErrNotEngram)
	}
	list, found := exportRelationList(fields)
	if !found {
		return nil, false, nil
	}
	var entries []engramJSONRelation
	if err := json.Unmarshal(list, &entries); err != nil {
		return nil, true, fmt.Errorf("%w: relations is not a list of relation objects", ErrEngramRelationLayout)
	}
	rows = make([]EngramRelationRow, 0, len(entries))
	for index, entry := range entries {
		row := relationFromJSON(entry, int64(index+1))
		row.SyncID, row.SourceID, row.TargetID = boundID(row.SyncID), boundID(row.SourceID), boundID(row.TargetID)
		row.Relation, row.JudgmentStatus, row.MarkedByKind = boundID(row.Relation), boundID(row.JudgmentStatus), boundID(row.MarkedByKind)
		row.MarkedByActor, row.MarkedByModel = boundID(row.MarkedByActor), boundID(row.MarkedByModel)
		row.CreatedAt, row.UpdatedAt, row.SupersededAt = boundTime(row.CreatedAt), boundTime(row.UpdatedAt), boundTime(row.SupersededAt)
		row.Reason = cutRunes(row.Reason, maxReasonRunes)
		rows = append(rows, row)
	}
	return rows, true, nil
}

// exportRelationList finds the relation list; a JSON null counts as absent.
func exportRelationList(fields map[string]json.RawMessage) (json.RawMessage, bool) {
	scopes := []map[string]json.RawMessage{fields}
	if tables, ok := fields["tables"]; ok {
		var nested map[string]json.RawMessage
		if json.Unmarshal(tables, &nested) == nil {
			scopes = append(scopes, nested)
		}
	}
	for _, scope := range scopes {
		for _, name := range []string{"relations", "memory_relations"} {
			value, ok := scope[name]
			if ok && len(bytes.TrimSpace(value)) > 0 && string(bytes.TrimSpace(value)) != "null" {
				return value, true
			}
		}
	}
	return nil, false
}

func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("migrate: open engram export: %w", errors.Unwrap(err))
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("migrate: read engram export: %w", err)
	}
	if int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("migrate: engram export is larger than %d bytes", maxBytes)
	}
	return bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})), nil
}

func boundID(value string) string {
	if len(value) > EngramMaxRelationIDBytes {
		return ""
	}
	return value
}

func boundTime(value string) string {
	if len(value) > engramMaxTimeBytes {
		return ""
	}
	return value
}
