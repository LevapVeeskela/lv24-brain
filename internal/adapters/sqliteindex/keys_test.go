package sqliteindex

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func TestHitsByKeysAppliesSearchFilters(t *testing.T) {
	// Arrange
	index := openValidityIndex(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	docs := []ports.Document{
		{ID: "p/current", ProjectID: "p", Kind: "note", Title: "release rollout", Body: "canary first", UpdatedAt: base, ValidFrom: base},
		{ID: "p/old", ProjectID: "p", Kind: "decision", Title: "old rule", Body: "replaced", UpdatedAt: base, ValidFrom: base,
			ValidTo: base.Add(time.Hour), SupersededBy: "new"},
		{ID: "q/foreign", ProjectID: "q", Kind: "note", Title: "other project", Body: "same theme", UpdatedAt: base, ValidFrom: base},
		{ID: "p/attempt", ProjectID: "p", Kind: "attempt", Title: "tried it", Body: "did not work", UpdatedAt: base, ValidFrom: base},
	}
	for _, doc := range docs {
		upsertValidityDoc(t, index, doc)
	}
	if err := index.UpsertProjection(ctx, ports.Document{ID: "p/stub", ProjectID: "p", Kind: "note", Title: "stub",
		Body: "nothing new", UpdatedAt: base, ValidFrom: base}, "hash-stub", true); err != nil {
		t.Fatal(err)
	}
	keys := []string{"p/current", "p/old", "q/foreign", "p/attempt", "p/stub", "p/missing", "p/current"}
	query := ports.Query{Text: "ignored", ProjectID: "p", ExcludeKinds: []string{"attempt"}, Now: base.Add(48 * time.Hour), Explain: true}

	// Act
	hits, err := index.HitsByKeys(ctx, keys, query)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := validityHitIDs(hits); !reflect.DeepEqual(got, []string{"current"}) {
		t.Fatalf("hits = %v, want only the current note of project p", got)
	}
	hit := hits[0]
	if hit.Explain == nil || hit.Explain.BM25 != 0 || slices.Contains(hit.MatchReasons, "bm25") {
		t.Fatalf("lexical term must be zero: explain %+v reasons %v", hit.Explain, hit.MatchReasons)
	}
	if hit.Snippet != "canary first" {
		t.Fatalf("snippet = %q, want the leading body", hit.Snippet)
	}
	sum := hit.Explain.Recency + hit.Explain.Importance + hit.Explain.Pin + hit.Explain.Link
	if diff := sum - hit.Score; diff > 1e-12 || diff < -1e-12 {
		t.Fatalf("contributions %v != score %v", sum, hit.Score)
	}
}

func TestHitsByKeysWidensWithIncludeSuperseded(t *testing.T) {
	index := openValidityIndex(t)
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	upsertValidityDoc(t, index, ports.Document{ID: "p/old", ProjectID: "p", Kind: "decision", Title: "old rule",
		Body: "replaced", UpdatedAt: base, ValidFrom: base, ValidTo: base.Add(time.Hour)})
	hits, err := index.HitsByKeys(context.Background(), []string{"p/old"},
		ports.Query{ProjectID: "p", Now: base.Add(48 * time.Hour), IncludeSuperseded: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits = %v, want the superseded record when asked for", validityHitIDs(hits))
	}
}

func TestHitsByKeysEmptyAndOversized(t *testing.T) {
	index := openValidityIndex(t)
	hits, err := index.HitsByKeys(context.Background(), nil, ports.Query{})
	if err != nil || hits == nil || len(hits) != 0 {
		t.Fatalf("empty keys: hits %v err %v", hits, err)
	}
	keys := make([]string, MaxLimit+1)
	for position := range keys {
		keys[position] = "p/" + time.Duration(position).String()
	}
	if _, err := index.HitsByKeys(context.Background(), keys, ports.Query{}); err == nil {
		t.Fatal("more than MaxLimit keys must be refused")
	}
}

// The golden statements below are the full lexical SQL text and arguments of
// the base commit (before the key source existed), for the default query and
// for a query that sets every filter. The key source must never change them.
const (
	goldenLexicalDefault  = "WITH matched AS (\n\t\tSELECT d.id AS id, d.project_id AS project_id, d.kind AS kind, d.title AS title,\n\t\t\tsnippet(documents_fts, -1, ?, ?, ?, ?) AS snippet,\n\t\t\t'' AS body,\n\t\t\tMAX(0.0, -bm25(documents_fts, 3, 1)) AS bm,\n\t\t\texp(-0.6931471805599453 * MAX(0.0, ? - d.updated_at / 1000000000.0)\n\t\t\t\t/ (86400 * 30)) AS rec,\n\t\t\tCASE d.kind\n\t\t\t\tWHEN 'decision' THEN 1\n\t\t\t\tWHEN 'attempt' THEN 0.8\n\t\t\t\tWHEN 'handoff' THEN 0.7\n\t\t\t\tWHEN 'note' THEN 0.5\n\t\t\t\tELSE 0.3\n\t\t\tEND AS imp,\n\t\t\tCASE d.trust\n\t\t\t\tWHEN 'verified' THEN 1\n\t\t\t\tWHEN 'stated' THEN 0.6\n\t\t\t\tWHEN 'inferred' THEN 0.3\n\t\t\t\tELSE 1\n\t\t\tEND AS trs,\n\t\t\tMAX(\n\t\t\t\tCASE WHEN d.pinned = 1 THEN 1.0 ELSE 0.0 END,\n\t\t\t\tCASE WHEN d.kind = 'decision' AND d.status = 'accepted' THEN 1.0 ELSE 0.0 END,\n\t\t\t\tMIN(1.0, COALESCE(d.confidence, 0.0))\n\t\t\t) AS pin,\n\t\t\td.valid_from AS valid_from, d.valid_to AS valid_to, d.superseded_by AS superseded_by,\n\t\t\td.status AS status, d.priority AS priority, d.due_at AS due_at, d.due_date AS due_date, d.confidence AS confidence,\n\t\t\td.subtype AS subtype, d.scope AS scope, d.topic_key AS topic_key, d.occurrences AS occurrences,\n\t\t\td.pinned AS pinned,\n\t\t\td.content_hash AS content_hash,\n\t\t\td.updated_at AS updated_at,\n\t\t\td.polarity AS polarity, d.helpful_up AS helpful_up, d.helpful_down AS helpful_down\n\t\tFROM documents_fts\n\t\tJOIN documents d ON d.rowid = documents_fts.rowid\n\t\tWHERE documents_fts MATCH ? AND d.stub = 0 AND (d.valid_to IS NULL OR d.valid_to > ?)\n\t),\n\tranked AS (\n\t\tSELECT matched.*,\n\t\t\tCOUNT(*) OVER () AS n,\n\t\t\tMIN(bm) OVER () AS bm_min,\n\t\t\tMAX(bm) OVER () AS bm_max\n\t\tFROM matched\n\t),\n\tranked_scored AS (\n\t\tSELECT ranked.*,\n\t\t\tCASE\n\t\t\t\tWHEN n < 1 THEN 0.0\n\t\t\t\tWHEN n < 2 THEN 1.0\n\t\t\t\tWHEN n < 3 THEN CASE WHEN bm_max <= 0.0 THEN 0.0 ELSE MIN(1.0, bm / bm_max) END\n\t\t\t\tWHEN bm_max - bm_min <= 0.0 THEN 1.0\n\t\t\t\tELSE MIN(1.0, (bm - bm_min) / (bm_max - bm_min))\n\t\t\tEND AS bm_norm,\n\t\t\timp * 0.05 + trs * 0.05 AS authority\n\t\tFROM ranked\n\t),\n\tranked_contrib AS (\n\t\tSELECT ranked_scored.*,\n\t\t\t0.55 * bm_norm AS c_bm25,\n\t\t\t0.2 * rec AS c_recency,\n\t\t\tauthority AS c_importance,\n\t\t\t0.15 * pin AS c_pin,\n\t\t\t0.0 AS c_link,\n\t\t\t0.55 * bm_norm + 0.2 * rec + authority + 0.15 * pin AS score\n\t\tFROM ranked_scored\n\t)\n\tSELECT id, project_id, kind, title, snippet, body, score,\n\t\tc_bm25, c_recency, c_importance, c_pin, c_link,\n\t\tvalid_from, valid_to, superseded_by, status, priority, due_at, due_date, confidence, subtype, scope, topic_key, occurrences, pinned, content_hash, updated_at,\n\t\tpolarity, helpful_up, helpful_down\n\tFROM ranked_contrib\n\tWHERE score >= ?\n\tORDER BY score DESC, bm DESC, updated_at DESC, id ASC\n\tLIMIT ?"
	goldenLexicalFiltered = "WITH matched AS (\n\t\tSELECT d.id AS id, d.project_id AS project_id, d.kind AS kind, d.title AS title,\n\t\t\tsnippet(documents_fts, -1, ?, ?, ?, ?) AS snippet,\n\t\t\td.body AS body,\n\t\t\tMAX(0.0, -bm25(documents_fts, 3, 1)) AS bm,\n\t\t\texp(-0.6931471805599453 * MAX(0.0, ? - d.updated_at / 1000000000.0)\n\t\t\t\t/ (86400 * 30)) AS rec,\n\t\t\tCASE d.kind\n\t\t\t\tWHEN 'decision' THEN 1\n\t\t\t\tWHEN 'attempt' THEN 0.8\n\t\t\t\tWHEN 'handoff' THEN 0.7\n\t\t\t\tWHEN 'note' THEN 0.5\n\t\t\t\tELSE 0.3\n\t\t\tEND AS imp,\n\t\t\tCASE d.trust\n\t\t\t\tWHEN 'verified' THEN 1\n\t\t\t\tWHEN 'stated' THEN 0.6\n\t\t\t\tWHEN 'inferred' THEN 0.3\n\t\t\t\tELSE 1\n\t\t\tEND AS trs,\n\t\t\tMAX(\n\t\t\t\tCASE WHEN d.pinned = 1 THEN 1.0 ELSE 0.0 END,\n\t\t\t\tCASE WHEN d.kind = 'decision' AND d.status = 'accepted' THEN 1.0 ELSE 0.0 END,\n\t\t\t\tMIN(1.0, COALESCE(d.confidence, 0.0))\n\t\t\t) AS pin,\n\t\t\td.valid_from AS valid_from, d.valid_to AS valid_to, d.superseded_by AS superseded_by,\n\t\t\td.status AS status, d.priority AS priority, d.due_at AS due_at, d.due_date AS due_date, d.confidence AS confidence,\n\t\t\td.subtype AS subtype, d.scope AS scope, d.topic_key AS topic_key, d.occurrences AS occurrences,\n\t\t\td.pinned AS pinned,\n\t\t\td.content_hash AS content_hash,\n\t\t\td.updated_at AS updated_at,\n\t\t\td.polarity AS polarity, d.helpful_up AS helpful_up, d.helpful_down AS helpful_down\n\t\tFROM documents_fts\n\t\tJOIN documents d ON d.rowid = documents_fts.rowid\n\t\tWHERE documents_fts MATCH ? AND d.project_id IN (?,?) AND d.kind IN (?,?) AND d.kind NOT IN (?) AND d.subtype = ? AND d.scope = ? AND d.topic_key = ? AND d.status = ? AND d.polarity = ? AND d.machine = ? AND d.started_at >= ? AND d.started_at < ? AND COALESCE(NULLIF(d.content_updated_at, 0), d.updated_at) >= ? AND d.valid_from <= ? AND (d.valid_to IS NULL OR d.valid_to > ?)\n\t),\n\tranked AS (\n\t\tSELECT matched.*,\n\t\t\tCOUNT(*) OVER () AS n,\n\t\t\tMIN(bm) OVER () AS bm_min,\n\t\t\tMAX(bm) OVER () AS bm_max\n\t\tFROM matched\n\t),\n\tranked_scored AS (\n\t\tSELECT ranked.*,\n\t\t\tCASE\n\t\t\t\tWHEN n < 1 THEN 0.0\n\t\t\t\tWHEN n < 2 THEN 1.0\n\t\t\t\tWHEN n < 3 THEN CASE WHEN bm_max <= 0.0 THEN 0.0 ELSE MIN(1.0, bm / bm_max) END\n\t\t\t\tWHEN bm_max - bm_min <= 0.0 THEN 1.0\n\t\t\t\tELSE MIN(1.0, (bm - bm_min) / (bm_max - bm_min))\n\t\t\tEND AS bm_norm,\n\t\t\timp * 0.05 + trs * 0.05 AS authority\n\t\tFROM ranked\n\t),\n\tranked_contrib AS (\n\t\tSELECT ranked_scored.*,\n\t\t\t0.55 * bm_norm AS c_bm25,\n\t\t\t0.2 * rec AS c_recency,\n\t\t\tauthority AS c_importance,\n\t\t\t0.15 * pin AS c_pin,\n\t\t\t0.0 AS c_link,\n\t\t\t0.55 * bm_norm + 0.2 * rec + authority + 0.15 * pin AS score\n\t\tFROM ranked_scored\n\t)\n\tSELECT id, project_id, kind, title, snippet, body, score,\n\t\tc_bm25, c_recency, c_importance, c_pin, c_link,\n\t\tvalid_from, valid_to, superseded_by, status, priority, due_at, due_date, confidence, subtype, scope, topic_key, occurrences, pinned, content_hash, updated_at,\n\t\tpolarity, helpful_up, helpful_down\n\tFROM ranked_contrib\n\tWHERE score >= ?\n\tORDER BY score DESC, bm DESC, updated_at DESC, id ASC\n\tLIMIT ?"
)

func TestLexicalStatementMatchesBaseCommit(t *testing.T) {
	cases := []struct {
		name      string
		query     ports.Query
		statement string
		args      string
	}{
		{name: "default", query: ports.Query{Text: "x", Now: time.Unix(1, 0)},
			statement: goldenLexicalDefault, args: "string:[|string:]|string:…|int:16|int64:1|string:\"x\"|int64:1000000000|float64:0|int:20|"},
		{name: "every filter", query: ports.Query{Text: "x", ProjectID: "p", Kinds: []string{"note", "decision"}, ExcludeKinds: []string{"dump"},
			Since: time.Unix(2, 0), AsOf: time.Unix(3, 0), IncludeStubs: true, Now: time.Unix(1, 0), MatchMode: "all",
			MinScore: 0.5, Explain: true, IncludeBody: true, Subtype: "bug", Scope: "project", TopicKey: "t",
			Status: "open", Machine: "m", StartedFrom: time.Unix(4, 0), StartedBefore: time.Unix(5, 0),
			AlsoProjectIDs: []string{"q"}, Polarity: "positive", Order: "recent"},
			statement: goldenLexicalFiltered, args: "string:[|string:]|string:…|int:16|int64:1|string:\"x\"|string:p|string:q|string:note|string:decision|string:dump|string:bug|string:project|string:t|string:open|string:positive|string:m|int64:4000000000|int64:5000000000|int64:2000000000|int64:3000000000|int64:3000000000|float64:0.5|int:20|"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			statement, args := buildSearchStatement(tc.query, `"x"`)
			if statement != tc.statement {
				t.Fatalf("lexical statement changed:\n%s", statement)
			}
			if got := typedArgs(args); got != tc.args {
				t.Fatalf("lexical args = %s, want %s", got, tc.args)
			}
		})
	}
}

// typedArgs renders arguments with their dynamic types, so an int64 bound
// where an int was bound before is a change too.
func typedArgs(args []any) string {
	out := ""
	for _, arg := range args {
		out += fmt.Sprintf("%T:%v|", arg, arg)
	}
	return out
}
