package pgvector

import (
	"strings"
	"testing"
)

func TestCountSQLQuotesIdentifiersAndBindsEveryValue(t *testing.T) {
	// Arrange
	q := columnQuery()
	q.Since = "2026-11-02 10:30:00+00"

	// Act
	sql, args := countSQL(q, "pgvector:public.memories:")

	// Assert
	if !strings.HasPrefix(sql, "SELECT count(*), count(*) FILTER (WHERE ") || !strings.HasSuffix(sql, `FROM "public"."memories" AS t`) {
		t.Fatalf("sql = %s", sql)
	}
	if strings.Contains(sql, "pgvector:public") || strings.Contains(sql, `\x01`) || strings.Contains(sql, "2026-11-02") {
		t.Fatalf("a value is interpolated: %s", sql)
	}
	for _, want := range []string{`t."id" IS NULL`, `t."body"::text IS NULL`, "btrim("} {
		if !strings.Contains(sql, want) {
			t.Fatalf("sql lacks %q: %s", want, sql)
		}
	}
	if len(args) != 5 || args[0] != q.MaxTextBytes || args[2] != idControlPattern || args[3] != "pgvector:public.memories:" {
		t.Fatalf("args = %v", args)
	}
}
