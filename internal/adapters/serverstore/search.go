package serverstore

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/adapters/postgres"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	defaultSearchLimit = 20
	maxSearchLimit     = 100
)

// Search runs a PostgreSQL full-text search over notes, decisions, attempts
// and handoffs. Matching uses the generated search_tsv columns (migration
// 0007) with websearch_to_tsquery, so quoted phrases, OR and exclusion work;
// plain words additionally match their word-form stem as a prefix (see
// buildTSQuery), and query.Since drops older items.
// Ranking and LIMIT happen in SQL before snippets are built, so the result is
// the true top N. Records whose provenance is explicitly quarantined are
// dropped before ranking; a pre-provenance row (empty origin, reviewed=false)
// is a human write and stays. When the query has no lexemes (only punctuation),
// it falls back to a case-insensitive substring match. All input is
// parameterized.
func (s *Store) Search(ctx context.Context, query ports.Query) ([]ports.Hit, error) {
	return s.SearchScoped(ctx, query, httpapi.ProjectScope{})
}

// SearchScoped is Search restricted to the projects a caller may read: hits
// outside scope.Only (when set) or inside scope.Exclude are dropped in SQL,
// before ranking and LIMIT, so pages stay full and nothing leaks.
func (s *Store) SearchScoped(ctx context.Context, query ports.Query, scope httpapi.ProjectScope) ([]ports.Hit, error) {
	text := strings.TrimSpace(query.Text)
	if text == "" {
		return nil, domain.NewValidationError("search.text", "is required")
	}
	limit := query.Limit
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}

	tsquery, tsArgs := buildTSQuery(text, searchFirstTSParam)
	includeItems, kinds := itemSearchFilter(query)
	reader := ports.RecordReaderFromContext(ctx)
	args := append([]any{
		query.ProjectID,
		optionalTime(query.Since),
		"%" + escapeLike(text) + "%",
		optionalArray(kinds),
		optionalArray(query.ExcludeKinds),
		limit,
		optionalArray(scope.Only),
		optionalArray(scope.Exclude),
		includeItems,
		scope.NoProjects,
		optionalArray(scope.OrgOnly),
		reader.FiltersPrivate(),
		reader.OwnerID(),
		scope.CreatedBy,
	}, tsArgs...)
	rows, err := s.pg.Pool().Query(ctx, searchStatement(tsquery), args...)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()

	hits := make([]ports.Hit, 0, limit)
	for rows.Next() {
		var hit ports.Hit
		var visibility, owner string
		if err := rows.Scan(&hit.ID, &hit.ProjectID, &hit.Kind, &hit.Title, &hit.Snippet, &hit.Score, &visibility, &owner); err != nil {
			return nil, mapError(err)
		}
		if scope.PrivateRead != nil && reader.ReadsOthersPrivate(domain.Visibility(visibility), owner) {
			scope.PrivateRead(hit.Kind, hit.ID, owner)
		}
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, mapError(err)
	}
	return hits, nil
}

// Server-side raw-zone items are the server's "dumps": a search includes them
// only when it asks for dumps or items, exactly like local dumps.
const (
	searchKindDump = "dump"
	searchKindItem = "item"
)

// itemSearchFilter decides whether connector_items join the search and
// returns the kinds filter to bind. Items are included when kinds names
// "item" or "dump" ("dump" then also matches item hits), or when no kinds
// are given and neither "dump" nor "item" is excluded. Clients send
// exclude_kind=dump for a curated search, so items stay out by default.
func itemSearchFilter(query ports.Query) (bool, []string) {
	if len(query.Kinds) > 0 {
		wantsDump := slices.Contains(query.Kinds, searchKindDump)
		wantsItem := slices.Contains(query.Kinds, searchKindItem)
		kinds := query.Kinds
		if wantsDump && !wantsItem {
			kinds = append(slices.Clone(query.Kinds), searchKindItem)
		}
		return wantsDump || wantsItem, kinds
	}
	excluded := slices.Contains(query.ExcludeKinds, searchKindDump) || slices.Contains(query.ExcludeKinds, searchKindItem)
	return !excluded, nil
}

// optionalTime binds the zero time as SQL NULL ("no filter").
func optionalTime(value time.Time) any {
	if value.IsZero() {
		return nil
	}
	return value.UTC()
}

// searchStatement returns searchSQL with the tsquery expression built by
// buildTSQuery. The expression holds only fixed SQL and $N placeholders, never
// user text.
func searchStatement(tsquery string) string {
	return strings.Replace(searchSQL, searchTSQueryMarker, tsquery, 1)
}

// optionalArray binds an empty filter as SQL NULL, which the query treats as
// "no filter"; a non-empty slice binds as text[].
func optionalArray(values []string) any {
	if len(values) == 0 {
		return nil
	}
	return values
}

// searchTSQueryMarker is replaced by the tsquery expression of buildTSQuery.
const searchTSQueryMarker = "{{tsquery}}"

// searchFirstTSParam is the first placeholder the tsquery expression uses.
const searchFirstTSParam = 15

// searchSQL parameters: $1 project id (empty for all), $2 since (NULL = no
// time filter), $3 ILIKE pattern for the fallback, $4 kinds (NULL = all), $5
// excluded kinds (NULL = none), $6 limit, $7 readable project ids (NULL =
// all), $8 unreadable project ids (NULL = none), $9 include raw-zone items,
// $10 the project ACL admits no project, $11 projects org records may come
// from (NULL = all; a token's allow-list), $12 the reader is denied some
// private records, $13 the reader's own id for its private records (empty =
// none), $14 the creator to keep (empty = any; items have none), $15 onwards
// the tsquery fragments of buildTSQuery.
//
// Visibility (S4 §5) is applied in matched, before ranking and LIMIT: org
// records pass the project scope ($7, $8, $10) when they are inside $11;
// private records pass only for their owner ($13) or when $12 is false.
//
// Items join only when $9 is true, only live ones mapped to an existing
// project, and they pass the same project scope ($1, $7, $8) as curated
// records before ranking. Upstream ACL tags are not enforced here.
//
// The CTEs are: query (the tsquery), items (union of the searchable tables),
// matched (filters plus rank), page (ranked top N). Snippets are built only
// for the N rows in page, with ts_headline, bounded to MaxWords.
//
// Quarantined records (an unreviewed agent/connector/import write, or an origin
// this engine does not know) are dropped before ranking and LIMIT, like local
// search. The rule mirrors domain.Provenance.Quarantined: an empty origin is a
// pre-provenance human write and stays visible even when reviewed is false.
const searchSQL = `
WITH query AS (
    SELECT {{tsquery}} AS tsq, $3::text AS pattern
), items AS (
    SELECT id, project_id, 'note'::text AS kind, title,
           coalesce(body, '') AS content, updated_at, search_tsv AS tsv,
           origin, reviewed, visibility, created_by
    FROM notes
    UNION ALL
    SELECT id, project_id, 'decision'::text, title,
           coalesce(decision_context, '') || ' ' || brain_search_join(alternatives) || ' ' ||
           brain_search_join(consequences) || ' ' || brain_search_join(evidence),
           updated_at, search_tsv, origin, reviewed, visibility, created_by
    FROM decisions
    UNION ALL
    SELECT id, project_id, 'attempt'::text, title,
           coalesce(hypothesis, '') || ' ' || coalesce(result, '') || ' ' || coalesce(reason, ''),
           updated_at, search_tsv, origin, reviewed, visibility, created_by
    FROM attempts
    UNION ALL
    SELECT id, project_id, 'handoff'::text, summary,
           coalesce(git_context, '') || ' ' || coalesce(next_action, ''),
           created_at, search_tsv, origin, reviewed, visibility, created_by
    FROM handoffs
    UNION ALL
    SELECT 'item:' || ci.item_key, ci.project_id, 'item'::text, ci.title,
           ci.body || ' ' || ci.url || ' ' || ci.author || ' ' || brain_search_join(ci.labels),
           coalesce(ci.updated_at, ci.observed_at, ci.stored_at), ci.search_tsv,
           ''::text, true, 'project'::text, ''::text
    FROM connector_items ci
    WHERE $9::boolean AND NOT ci.deleted AND ci.project_id <> ''
      AND EXISTS (SELECT 1 FROM projects p WHERE p.id = ci.project_id)
), matched AS (
    SELECT items.id, items.project_id, items.kind, items.title, items.content,
           items.updated_at, items.visibility, items.created_by, query.tsq,
           CAST(CASE WHEN numnode(query.tsq) > 0 THEN ts_rank(items.tsv, query.tsq) ELSE 0 END AS float8) AS rank
    FROM items
    CROSS JOIN query
    WHERE ($1 = '' OR items.project_id = $1)
      AND ($4::text[] IS NULL OR items.kind = ANY($4::text[]))
      AND ($5::text[] IS NULL OR NOT (items.kind = ANY($5::text[])))
      AND (
            (    NOT $10::boolean
             AND ($7::text[] IS NULL OR items.project_id = ANY($7::text[]))
             AND ($8::text[] IS NULL OR NOT (items.project_id = ANY($8::text[]))))
         OR (    items.visibility = 'org'
             AND ($11::text[] IS NULL OR items.project_id = ANY($11::text[])))
      )
      AND (NOT $12::boolean OR items.visibility <> 'private'
           OR ($13::text <> '' AND items.created_by = $13::text))
      AND ($14::text = '' OR items.created_by = $14::text)
      AND ($2::timestamptz IS NULL OR items.updated_at >= $2::timestamptz)
      AND NOT (
            items.origin <> ''
        AND (
                items.origin NOT IN ('human', 'agent', 'connector', 'import')
             OR (items.origin <> 'human' AND NOT items.reviewed)
        )
      )
      AND (
            (numnode(query.tsq) > 0 AND items.tsv @@ query.tsq)
         OR (numnode(query.tsq) = 0 AND (items.title || ' ' || items.content) ILIKE query.pattern ESCAPE '!')
      )
), page AS (
    SELECT * FROM matched
    ORDER BY rank DESC, updated_at DESC, id ASC
    LIMIT $6
)
SELECT id, project_id, kind, title,
       ts_headline('simple', content, tsq,
                   'MaxFragments=1, MaxWords=30, MinWords=10, StartSel="[", StopSel="]"') AS snippet,
       rank, visibility, created_by
FROM page
ORDER BY rank DESC, updated_at DESC, id ASC`

// ListRevisions returns the global revision trail, newest or oldest first.
// Filters, ordering and the visibility predicate live in postgres.Store.
func (s *Store) ListRevisions(ctx context.Context, filter httpapi.RevisionFilter) ([]httpapi.RevisionRecord, error) {
	records, err := s.pg.ListRevisions(ctx, postgres.RevisionFilter{
		AfterID:    filter.AfterID,
		EntityKind: filter.EntityKind,
		EntityID:   filter.EntityID,
		Ascending:  filter.Ascending,
		SkipAccess: filter.SkipAccess,
		Limit:      filter.Limit,
		Offset:     filter.Offset,
	})
	if err != nil {
		return nil, mapError(err)
	}
	revisions := make([]httpapi.RevisionRecord, 0, len(records))
	for _, record := range records {
		revisions = append(revisions, toRevisionRecord(record))
	}
	return revisions, nil
}

// escapeLike neutralizes LIKE wildcards for the '!' escape character.
func escapeLike(value string) string {
	replacer := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	return replacer.Replace(value)
}
