package pgvector

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func columnQuery() Query {
	return Query{
		Schema: "public", Table: "memories", ID: "id", IDType: "uuid", Text: "body", Title: "title",
		Labels: "tags", Created: "created_at", Updated: "updated_at", Vector: "embedding", MaxTextBytes: 1 << 20,
	}
}

func TestRowsSQLNamesEveryColumnAndParameterisesValues(t *testing.T) {
	// Act
	first, firstArgs := rowsSQL(columnQuery(), nil, 10)
	next, nextArgs := rowsSQL(columnQuery(), &Cursor{Key: "2026-11-02 10:30:00+00", ID: "x' OR 1=1 --"}, 10)

	// Assert
	for _, sql := range []string{first, next} {
		if strings.Contains(sql, "*") || !strings.Contains(sql, `FROM "public"."memories" AS t`) {
			t.Fatalf("sql = %s", sql)
		}
		if !strings.Contains(sql, `ORDER BY COALESCE(t."updated_at"::timestamptz, '-infinity'::timestamptz), t."id"`) {
			t.Fatalf("keyset order missing: %s", sql)
		}
	}
	if strings.Contains(next, "OR 1=1") || !strings.Contains(next, "CAST($4::text AS uuid)") {
		t.Fatalf("cursor not parameterised: %s", next)
	}
	if !strings.Contains(first, `octet_length(t."id"::text) <= $2`) || firstArgs[1] != MaxIDBytes {
		t.Fatalf("id length cap missing: %s %v", first, firstArgs)
	}
	if len(firstArgs) != 3 || len(nextArgs) != 5 || nextArgs[3] != "x' OR 1=1 --" {
		t.Fatalf("args = %v / %v", firstArgs, nextArgs)
	}
}

func TestNewPassStartsAtTheOverlapWindowAndKeepsNullRows(t *testing.T) {
	q := columnQuery()
	q.Since = "2026-11-02 10:30:00+00"

	sql, params := rowsSQL(q, nil, 10)

	if !strings.Contains(sql, `(t."updated_at" IS NULL OR t."updated_at"::timestamptz >= CAST($3::text AS timestamptz) - make_interval(secs => $4))`) {
		t.Fatalf("overlap window missing: %s", sql)
	}
	if params[2] != q.Since || params[3] != UpdatedOverlap.Seconds() {
		t.Fatalf("params = %v", params)
	}
}

func TestPayloadKeysArePassedAsParameters(t *testing.T) {
	q := Query{Schema: "public", Table: "mem0", ID: "id", IDType: "uuid", Payload: "payload", TextKey: "data'; DROP", Keys: []string{"user_id"}, Vector: "vector", MaxTextBytes: 10}

	rows, rowArgs := rowsSQL(q, &Cursor{ID: "6f9619ff-8b86-d011-b42d-00cf4fc964ff"}, 5)
	vectors, vectorArgs := vectorsSQL(q, []string{"a"})

	if strings.Contains(rows, "DROP") || strings.Contains(vectors, "DROP") {
		t.Fatalf("payload key interpolated: %s / %s", rows, vectors)
	}
	if rowArgs[0] != "data'; DROP" || vectorArgs[0] != "data'; DROP" {
		t.Fatalf("text key is not the first parameter: %v / %v", rowArgs, vectorArgs)
	}
	if !strings.Contains(rows, `t."id" > CAST(`) || strings.Contains(rows, "COALESCE") {
		t.Fatalf("id keyset expected: %s", rows)
	}
	if !strings.Contains(rows, `jsonb_typeof((t."payload"::jsonb -> $1)) = 'string'`) || !strings.Contains(vectors, "jsonb_typeof(") {
		t.Fatalf("text key is not required to be a JSON string: %s", rows)
	}
	if !strings.Contains(vectors, `= ANY(CAST($3::text[] AS uuid[]))`) {
		t.Fatalf("keyed lookup missing: %s", vectors)
	}
}

func TestParseVectorText(t *testing.T) {
	cases := []struct {
		text string
		dim  int
		ok   bool
	}{
		{"[1,2,3]", 3, true},
		{"[0.1, -2.5e-3,3]", 3, true},
		{"[1,2]", 3, false},
		{"1,2,3", 3, false},
		{"[1,NaN,3]", 3, false},
		{"[1,Infinity,3]", 3, false},
		{"[1,1e40,3]", 3, false},
		{"[]", 1, false},
		{"{1:1,2:2}/3", 3, false},
	}
	for _, tc := range cases {
		values, ok := ParseVectorText(tc.text, tc.dim)
		if ok != tc.ok || ok && len(values) != tc.dim {
			t.Errorf("ParseVectorText(%q, %d) = %v, %v", tc.text, tc.dim, values, ok)
		}
	}
}

func TestIDFitsType(t *testing.T) {
	if !idFitsType("42", "int8") || idFitsType("x", "int8") || idFitsType("70000", "int2") {
		t.Fatal("integer rule")
	}
	if !idFitsType("6f9619ff-8b86-d011-b42d-00cf4fc964ff", "uuid") || idFitsType("plain-en", "uuid") {
		t.Fatal("uuid rule")
	}
}

func TestSafeErrorHidesDetails(t *testing.T) {
	err := safeError(context.Background(), "read rows", &pgconn.PgError{Code: "22P02", Message: `invalid input syntax for type uuid: "secret row value"`})
	if strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), "22P02") {
		t.Fatalf("safeError = %v", err)
	}
	plain := safeError(context.Background(), "connect", errors.New("failed to connect to `user=reader database=app`: host db.example.test"))
	if strings.Contains(plain.Error(), "reader") || strings.Contains(plain.Error(), "db.example.test") {
		t.Fatalf("safeError = %v", plain)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if !errors.Is(safeError(ctx, "x", errors.New("boom")), context.Canceled) {
		t.Fatal("context error not kept")
	}
}
