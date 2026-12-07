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
	"sort"
	"strings"
)

// This file is the narrow read API the repeatable engram memory source
// (internal/adapters/memsource/engram) uses. It reads observations page by
// page, deleted rows included, and never changes what `brain migrate --from
// engram` reads (loadEngram and its helpers are untouched).

// ErrNotEngram marks a database or export that is not an engram store.
var ErrNotEngram = errors.New("not an engram store")

// EngramMaxChangeKeyBytes caps a change key. A row whose key would be longer
// (a hostile or broken time value) gets the empty key and ChangeKeyTooLong,
// so a cursor never holds more than this many bytes of row content.
const EngramMaxChangeKeyBytes = 1024

// EngramObservation is one engram observation as the source reads it. Times
// are the strings engram wrote. ChangeKey orders rows by their latest
// change (the largest of created_at, updated_at and deleted_at) and is empty
// when the store has no updated_at column.
type EngramObservation struct {
	RowID        int64
	SyncID       string
	SessionID    string
	Type         string
	Title        string
	Content      string
	Project      string
	Scope        string
	TopicKey     string
	CreatedAt    string
	UpdatedAt    string
	DeletedAt    string
	SupersededBy string
	ChangeKey    string
	// ContentTooLong is set, with Content empty, when the content exceeds
	// EngramPage.MaxContentBytes.
	ContentTooLong bool
	// ChangeKeyTooLong is set, with ChangeKey empty, when the change key
	// exceeds EngramMaxChangeKeyBytes.
	ChangeKeyTooLong bool
}

// EngramPage selects the rows after a cursor. With a change marker the order
// is (ChangeKey, RowID) and both After fields apply, or, with FromKey, every
// row whose ChangeKey >= AfterKey; without one the order is RowID and only
// AfterID applies.
type EngramPage struct {
	AfterKey        string
	AfterID         int64
	FromKey         bool
	Limit           int
	MaxContentBytes int
}

// EngramHasChangeMarker reports whether the observations table has an
// updated_at column. It returns ErrNotEngram when the table, or its id or
// content column, is missing.
func EngramHasChangeMarker(ctx context.Context, db *sql.DB) (bool, error) {
	columns, err := engramObservationColumns(ctx, db)
	if err != nil {
		return false, err
	}
	return columns["updated_at"], nil
}

func engramObservationColumns(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	exists, err := tableExists(ctx, db, "observations")
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("%w: missing observations table", ErrNotEngram)
	}
	columns, err := tableColumns(ctx, db, "observations")
	if err != nil {
		return nil, err
	}
	if !columns["id"] || !columns["content"] {
		return nil, fmt.Errorf("%w: observations table without id or content column", ErrNotEngram)
	}
	return columns, nil
}

// ReadEngramObservations reads one page of observations from an open
// engram database, deleted rows included. It reports whether the store has
// a change marker (updated_at).
func ReadEngramObservations(ctx context.Context, db *sql.DB, page EngramPage) ([]EngramObservation, bool, error) {
	columns, err := engramObservationColumns(ctx, db)
	if err != nil {
		return nil, false, err
	}
	keyed := columns["updated_at"]
	if page.Limit <= 0 {
		return nil, keyed, nil
	}
	maxBytes := page.MaxContentBytes
	if maxBytes <= 0 {
		maxBytes = 1 << 30
	}
	key, keyTooLong := "''", "0"
	if keyed {
		raw := engramChangeKey(columns)
		key = fmt.Sprintf("CASE WHEN length(CAST(%s AS BLOB)) > %d THEN '' ELSE %s END", raw, EngramMaxChangeKeyBytes, raw)
		keyTooLong = fmt.Sprintf("COALESCE(length(CAST(%s AS BLOB)) > %d, 0)", raw, EngramMaxChangeKeyBytes)
	}
	inner := "SELECT id AS row_id, " + key + " AS change_key, " + keyTooLong + " AS key_too_long, " +
		textColumn(columns, "sync_id") + " AS sync_id, " +
		textColumn(columns, "session_id") + " AS session_id, " +
		textColumn(columns, "type") + " AS type, " +
		textColumn(columns, "title") + " AS title, " +
		"CASE WHEN length(CAST(content AS BLOB)) > ? THEN '' ELSE COALESCE(content, '') END AS content, " +
		"COALESCE(length(CAST(content AS BLOB)) > ?, 0) AS too_long, " +
		textColumn(columns, "project") + " AS project, " +
		textColumn(columns, "scope") + " AS scope, " +
		textColumn(columns, "topic_key") + " AS topic_key, " +
		textColumn(columns, "created_at") + " AS created_at, " +
		textColumn(columns, "updated_at") + " AS updated_at, " +
		textColumn(columns, "deleted_at") + " AS deleted_at, " +
		textColumn(columns, "superseded_by_sync_id") + " AS superseded_by FROM observations"
	query := "SELECT row_id, change_key, key_too_long, sync_id, session_id, type, title, content, too_long, project, scope, " +
		"topic_key, created_at, updated_at, deleted_at, superseded_by FROM (" + inner + ") "
	args := []any{maxBytes, maxBytes}
	switch {
	case keyed && page.FromKey:
		query += "WHERE change_key >= ? ORDER BY change_key, row_id LIMIT ?"
		args = append(args, page.AfterKey, page.Limit)
	case keyed:
		query += "WHERE change_key > ? OR (change_key = ? AND row_id > ?) ORDER BY change_key, row_id LIMIT ?"
		args = append(args, page.AfterKey, page.AfterKey, page.AfterID, page.Limit)
	default:
		query += "WHERE row_id > ? ORDER BY row_id LIMIT ?"
		args = append(args, page.AfterID, page.Limit)
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, keyed, fmt.Errorf("migrate: read engram observations: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []EngramObservation
	for rows.Next() {
		var row EngramObservation
		if err := rows.Scan(&row.RowID, &row.ChangeKey, &row.ChangeKeyTooLong, &row.SyncID, &row.SessionID, &row.Type, &row.Title,
			&row.Content, &row.ContentTooLong, &row.Project, &row.Scope, &row.TopicKey, &row.CreatedAt,
			&row.UpdatedAt, &row.DeletedAt, &row.SupersededBy); err != nil {
			return nil, keyed, fmt.Errorf("migrate: read engram observation: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, keyed, fmt.Errorf("migrate: read engram observations: %w", err)
	}
	return out, keyed, nil
}

// engramChangeKey is the SQL expression of the latest change of a row: the
// largest of the time columns present, compared as text (engram writes one
// format per store).
func engramChangeKey(columns map[string]bool) string {
	var parts []string
	for _, name := range []string{"created_at", "updated_at", "deleted_at"} {
		if columns[name] {
			parts = append(parts, "COALESCE(CAST("+name+" AS TEXT), '')")
		}
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return "MAX(" + strings.Join(parts, ", ") + ")"
}

// ReadEngramExport reads every observation of an engram JSON export, deleted
// rows included, sorted by (ChangeKey, RowID). A file larger than maxBytes is
// refused; content longer than maxContentBytes is dropped and flagged. A
// file that is not JSON or has no observations list is ErrNotEngram.
func ReadEngramExport(path string, maxBytes int64, maxContentBytes int) ([]EngramObservation, error) {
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
	raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
	observations, sessions, err := decodeEngramExportObservations(raw)
	if err != nil {
		return nil, err
	}
	sessionProject := make(map[string]string, len(sessions))
	for _, session := range sessions {
		sessionProject[session.ID] = session.Project
	}
	out := make([]EngramObservation, 0, len(observations))
	for _, observation := range observations {
		project := derefString(observation.Project)
		if project == "" {
			project = sessionProject[observation.SessionID]
		}
		row := EngramObservation{
			RowID: observation.ID, SyncID: observation.SyncID, SessionID: observation.SessionID,
			Type: observation.Type, Title: observation.Title, Content: observation.Content,
			Project: project, Scope: observation.Scope, TopicKey: observation.TopicKey,
			CreatedAt: observation.CreatedAt, UpdatedAt: observation.UpdatedAt,
			DeletedAt: observation.DeletedAt, SupersededBy: observation.SupersededBy,
		}
		row.ChangeKey = max(row.CreatedAt, row.UpdatedAt, row.DeletedAt)
		if len(row.ChangeKey) > EngramMaxChangeKeyBytes {
			row.ChangeKey, row.ChangeKeyTooLong = "", true
		}
		if maxContentBytes > 0 && len(row.Content) > maxContentBytes {
			row.Content, row.ContentTooLong = "", true
		}
		out = append(out, row)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ChangeKey != out[j].ChangeKey {
			return out[i].ChangeKey < out[j].ChangeKey
		}
		return out[i].RowID < out[j].RowID
	})
	return out, nil
}

// decodeEngramExportObservations accepts the shapes loadEngramJSON accepts:
// an array of observations, or an object with "observations" at the top
// level or under "tables".
func decodeEngramExportObservations(raw []byte) ([]engramJSONObservation, []engramJSONSession, error) {
	if len(raw) == 0 {
		return nil, nil, fmt.Errorf("%w: empty export", ErrNotEngram)
	}
	if raw[0] == '[' {
		var observations []engramJSONObservation
		if err := json.Unmarshal(raw, &observations); err != nil {
			return nil, nil, fmt.Errorf("%w: not an observations array", ErrNotEngram)
		}
		return observations, nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, nil, fmt.Errorf("%w: not a JSON object", ErrNotEngram)
	}
	if tables, ok := fields["tables"]; ok {
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(tables, &nested); err == nil {
			for _, name := range []string{"observations", "sessions"} {
				if value, ok := nested[name]; ok {
					fields[name] = value
				}
			}
		}
	}
	rawObservations, ok := fields["observations"]
	if !ok {
		return nil, nil, fmt.Errorf("%w: no observations list", ErrNotEngram)
	}
	var observations []engramJSONObservation
	if err := json.Unmarshal(rawObservations, &observations); err != nil {
		return nil, nil, fmt.Errorf("%w: observations is not a list of objects", ErrNotEngram)
	}
	var sessions []engramJSONSession
	if value, ok := fields["sessions"]; ok {
		_ = json.Unmarshal(value, &sessions)
	}
	return observations, sessions, nil
}
