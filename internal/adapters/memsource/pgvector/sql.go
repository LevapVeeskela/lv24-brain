package pgvector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/levapveeskela/lv24-brain/internal/adapters/pgread"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	statementTimeout = 30 * time.Second
	applicationName  = "lv24-brain-pgvector"
)

// columnsSQL lists the live columns of one relation (table, partitioned
// table, view, materialized view or foreign table) with their type name and
// modifier. $1 schema, $2 relation.
const columnsSQL = `SELECT a.attname, t.typname, a.atttypmod
FROM pg_catalog.pg_attribute a
JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
JOIN pg_catalog.pg_type t ON t.oid = a.atttypid
WHERE n.nspname = $1 AND c.relname = $2 AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
  AND a.attnum > 0 AND NOT a.attisdropped
ORDER BY a.attnum`

// args collects positional parameters.
type args struct{ values []any }

func (a *args) add(value any) string {
	a.values = append(a.values, value)
	return "$" + strconv.Itoa(len(a.values))
}

func ident(names ...string) string { return pgx.Identifier(names).Sanitize() }

func col(name string) string { return "t." + ident(name) }

// textExpr is the SQL of the memory text: the text column, or the payload
// key when its JSON value is a string (the key is a parameter, never
// interpolated). A number, boolean, object or array under the key yields
// NULL, so the row counts as missing text instead of importing "42".
func textExpr(q Query, a *args) string {
	if q.Payload != "" {
		value := "(" + col(q.Payload) + "::jsonb -> " + a.add(q.TextKey) + ")"
		return "(CASE WHEN jsonb_typeof(" + value + ") = 'string' THEN " + value + " #>> '{}' END)"
	}
	return col(q.Text) + "::text"
}

func optionalText(name string) string {
	if name == "" {
		return "NULL::text"
	}
	return col(name) + "::text"
}

func optionalTime(name string) string {
	if name == "" {
		return "NULL::timestamptz"
	}
	return col(name) + "::timestamptz"
}

func keyExpr(q Query) string {
	return "COALESCE(" + col(q.Updated) + "::timestamptz, '-infinity'::timestamptz)"
}

func idCast(q Query, param string) string {
	return "CAST(" + param + "::text AS " + q.IDType + ")"
}

// rowsSQL builds the keyset page query. It never selects *: every column is
// named, and only identifiers that passed validation are quoted into it.
func rowsSQL(q Query, after *Cursor, limit int) (string, []any) {
	a := &args{}
	text := textExpr(q, a)
	maxText := a.add(q.MaxTextBytes)
	labels := "NULL::text"
	if q.Labels != "" {
		labels = "to_jsonb(" + col(q.Labels) + ")::text"
	}
	key := "''::text"
	if q.Updated != "" {
		key = keyExpr(q) + "::text"
	}
	selects := []string{
		col(q.ID) + "::text",
		"CASE WHEN octet_length(" + text + ") <= " + maxText + " THEN " + text + " END",
		"octet_length(" + text + ")",
		optionalText(q.Title), optionalText(q.Author), optionalText(q.URL), labels,
		optionalTime(q.Created), optionalTime(q.Updated), key,
	}
	// Other payload keys come back as JSON text; memmap checks their JSON
	// types (a time must be a string or a number, labels strings).
	for _, payloadKey := range q.Keys {
		selects = append(selects, "("+col(q.Payload)+"::jsonb -> "+a.add(payloadKey)+")::text")
	}
	where := col(q.ID) + " IS NOT NULL AND octet_length(" + col(q.ID) + "::text) <= " + a.add(MaxIDBytes)
	order := col(q.ID)
	if q.Updated != "" {
		order = keyExpr(q) + ", " + col(q.ID)
		if q.Since != "" {
			where += " AND (" + col(q.Updated) + " IS NULL OR " + col(q.Updated) + "::timestamptz >= CAST(" + a.add(q.Since) +
				"::text AS timestamptz) - make_interval(secs => " + a.add(UpdatedOverlap.Seconds()) + "))"
		}
	}
	if after != nil {
		if q.Updated != "" {
			where += " AND (" + keyExpr(q) + ", " + col(q.ID) + ") > (CAST(" + a.add(after.Key) + "::text AS timestamptz), " + idCast(q, a.add(after.ID)) + ")"
		} else {
			where += " AND " + col(q.ID) + " > " + idCast(q, a.add(after.ID))
		}
	}
	sql := "SELECT " + strings.Join(selects, ", ") +
		" FROM " + ident(q.Schema, q.Table) + " AS t WHERE " + where +
		" ORDER BY " + order + " LIMIT " + a.add(limit)
	return sql, a.values
}

// vectorsSQL builds the keyed vector lookup: id = ANY of the asked ids, a
// non-NULL vector and a usable text (the rule Read applies).
func vectorsSQL(q Query, ids []string) (string, []any) {
	a := &args{}
	text := textExpr(q, a)
	maxText := a.add(q.MaxTextBytes)
	sql := "SELECT " + col(q.ID) + "::text, " + col(q.Vector) + "::text FROM " + ident(q.Schema, q.Table) + " AS t" +
		" WHERE " + col(q.ID) + " = ANY(CAST(" + a.add(ids) + "::text[] AS " + q.IDType + "[]))" +
		" AND " + col(q.Vector) + " IS NOT NULL" +
		" AND octet_length(btrim(" + text + ", E' \\t\\r\\n')) > 0" +
		" AND octet_length(" + text + ") <= " + maxText
	return sql, a.values
}

// idControlPattern matches the control characters an external id must not
// hold (C0, DEL and C1; PostgreSQL text holds no NUL). It is bound as a
// parameter, never interpolated.
const idControlPattern = `[\x01-\x1f\x7f-\x9f]`

// countSQL counts the table and the rows Read certainly skips, in one
// statement: a NULL, empty, overlong or space-padded id, one with a control
// character, an external id (idPrefix + id) over MaxIDBytes, and a missing,
// overlong or blank text. Like rowsSQL it quotes only validated identifiers.
func countSQL(q Query, idPrefix string) (string, []any) {
	a := &args{}
	text := textExpr(q, a)
	maxText := a.add(q.MaxTextBytes)
	id := col(q.ID) + "::text"
	skipped := col(q.ID) + " IS NULL OR octet_length(" + id + ") > " + a.add(MaxIDBytes) +
		" OR " + id + " = '' OR " + id + " <> btrim(" + id + ", E' \\t\\n\\r\\v\\f')" +
		" OR " + id + " ~ " + a.add(idControlPattern) +
		" OR octet_length(" + a.add(idPrefix) + " || " + id + ") > " + a.add(MaxIDBytes) +
		" OR " + text + " IS NULL OR octet_length(" + text + ") > " + maxText +
		" OR octet_length(btrim(" + text + ", E' \\t\\r\\n')) = 0"
	sql := "SELECT count(*), count(*) FILTER (WHERE " + skipped + ") FROM " + ident(q.Schema, q.Table) + " AS t"
	return sql, a.values
}

// pgBackend opens one verified read-only session per call; it keeps no
// connection open between calls.
type pgBackend struct {
	endpoint     pgread.Endpoint
	connectionID string
	credentials  ports.CredentialProvider
}

func (b *pgBackend) session(ctx context.Context, fn func(pgx.Tx) error) error {
	password, err := b.credentials.Get(ctx, b.connectionID, "password")
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return errors.New("pgvector: read the password credential: not available")
	}
	config, err := b.endpoint.Config(password, pgread.Session{
		ApplicationName: applicationName, StatementTimeout: statementTimeout,
		Params: map[string]string{"TimeZone": "UTC", "DateStyle": "ISO, MDY"},
	}, "pgvector")
	if err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return safeError(ctx, "connect", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	tx, err := pgread.BeginReadOnly(ctx, conn, statementTimeout, "pgvector")
	if err != nil {
		return safeError(ctx, "begin a read-only transaction", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	return fn(tx)
}

// safeError keeps context errors and validation errors; any other database
// error is reduced to its class and SQLSTATE so neither the DSN, the host,
// the user nor row values reach a log.
func safeError(ctx context.Context, action string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return fmt.Errorf("pgvector: %s: the server refused (SQLSTATE %s)", action, pgErr.Code)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Errorf("pgvector: %s: timed out", action)
	}
	if strings.Contains(err.Error(), "refusing a writable") {
		return fmt.Errorf("pgvector: %s: refusing a writable PostgreSQL session", action)
	}
	return fmt.Errorf("pgvector: %s: the database is not reachable or refused the session", action)
}

var _ Counter = (*pgBackend)(nil)

func (b *pgBackend) Ping(ctx context.Context) error {
	return b.session(ctx, func(tx pgx.Tx) error {
		var one int
		if err := tx.QueryRow(ctx, "SELECT 1").Scan(&one); err != nil {
			return safeError(ctx, "check", err)
		}
		return nil
	})
}

func (b *pgBackend) Columns(ctx context.Context, schema, table string) ([]Column, error) {
	var out []Column
	err := b.session(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, columnsSQL, schema, table)
		if err != nil {
			return safeError(ctx, "read the table columns", err)
		}
		defer rows.Close()
		for rows.Next() {
			var column Column
			if err := rows.Scan(&column.Name, &column.Type, &column.TypeMod); err != nil {
				return safeError(ctx, "read the table columns", err)
			}
			out = append(out, column)
		}
		if err := rows.Err(); err != nil {
			return safeError(ctx, "read the table columns", err)
		}
		return nil
	})
	return out, err
}

func (b *pgBackend) Rows(ctx context.Context, q Query, after *Cursor, limit int) ([]Row, error) {
	sql, params := rowsSQL(q, after, limit)
	var out []Row
	err := b.session(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, params...)
		if err != nil {
			return safeError(ctx, "read rows", err)
		}
		defer rows.Close()
		for rows.Next() {
			row, err := scanRow(rows, q)
			if err != nil {
				return safeError(ctx, "read rows", err)
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			return safeError(ctx, "read rows", err)
		}
		return nil
	})
	return out, err
}

// Count implements Counter inside the verified read-only session.
func (b *pgBackend) Count(ctx context.Context, q Query, idPrefix string) (RowCount, error) {
	sql, params := countSQL(q, idPrefix)
	var out RowCount
	err := b.session(ctx, func(tx pgx.Tx) error {
		var total, skipped int64
		if err := tx.QueryRow(ctx, sql, params...).Scan(&total, &skipped); err != nil {
			return safeError(ctx, "count rows", err)
		}
		out = RowCount{Total: int(total), Skipped: int(skipped)}
		return nil
	})
	return out, err
}

func scanRow(rows pgx.Rows, q Query) (Row, error) {
	var row Row
	var textBytes *int32
	var created, updated pgtype.Timestamptz
	payload := make([]*string, len(q.Keys))
	dest := []any{&row.ID, &row.Text, &textBytes, &row.Title, &row.Author, &row.URL, &row.Labels, &created, &updated, &row.Key}
	for index := range payload {
		dest = append(dest, &payload[index])
	}
	if err := rows.Scan(dest...); err != nil {
		return Row{}, err
	}
	if textBytes != nil {
		row.TextBytes = int(*textBytes)
	}
	row.Created = finiteTime(created)
	row.Updated = finiteTime(updated)
	if len(q.Keys) > 0 {
		row.Payload = map[string]json.RawMessage{}
		for index, key := range q.Keys {
			if payload[index] != nil {
				row.Payload[key] = json.RawMessage(*payload[index])
			}
		}
	}
	return row, nil
}

func finiteTime(value pgtype.Timestamptz) time.Time {
	if !value.Valid || value.InfinityModifier != pgtype.Finite {
		return time.Time{}
	}
	return value.Time.UTC()
}

func (b *pgBackend) Vectors(ctx context.Context, q Query, ids []string) ([]VectorRow, error) {
	sql, params := vectorsSQL(q, ids)
	var out []VectorRow
	err := b.session(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, params...)
		if err != nil {
			return safeError(ctx, "read vectors", err)
		}
		defer rows.Close()
		for rows.Next() {
			var row VectorRow
			if err := rows.Scan(&row.ID, &row.Vector); err != nil {
				return safeError(ctx, "read vectors", err)
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			return safeError(ctx, "read vectors", err)
		}
		return nil
	})
	return out, err
}
