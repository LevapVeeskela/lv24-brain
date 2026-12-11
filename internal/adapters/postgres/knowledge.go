package postgres

import (
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// ListOptions narrows a project-scoped knowledge listing. A zero Limit uses
// the adapter default and values above the maximum are clamped.
type ListOptions struct {
	ProjectID string
	// CreatedBy keeps only the records this user created; "" keeps all.
	CreatedBy string
	Limit     int
	Offset    int
}

// collectRows scans every row with scan and closes the result set.
func collectRows[T any](rows pgx.Rows, scan func(rowScanner) (T, error)) ([]T, error) {
	defer rows.Close()
	var items []T
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, mapPgError("scan row", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, mapPgError("read rows", err)
	}
	return items, nil
}

// knowledgeListQuery builds a parameterized list query. table, columns and
// orderColumn are package constants, never caller input. The reader's
// visibility predicate is part of the WHERE clause, so hidden rows never
// consume the page and no post-filter is needed.
func knowledgeListQuery(table, columns, orderColumn string, opts ListOptions, reader domain.RecordReader) (string, []any) {
	query := "SELECT " + columns + " FROM " + table
	args := make([]any, 0, 4)
	conditions := make([]string, 0, 2)
	if opts.ProjectID != "" {
		args = append(args, opts.ProjectID)
		conditions = append(conditions, fmt.Sprintf("project_id = $%d", len(args)))
	}
	if opts.CreatedBy != "" {
		args = append(args, opts.CreatedBy)
		conditions = append(conditions, fmt.Sprintf("created_by = $%d", len(args)))
	}
	if clause := visibilityClause(reader, "", &args); clause != "" {
		conditions = append(conditions, clause)
	}
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	args = append(args, clampLimit(opts.Limit))
	limitPlaceholder := len(args)
	args = append(args, normalizeOffset(opts.Offset))
	offsetPlaceholder := len(args)
	query += fmt.Sprintf(" ORDER BY %s DESC, id LIMIT $%d OFFSET $%d", orderColumn, limitPlaceholder, offsetPlaceholder)
	return query, args
}
