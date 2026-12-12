package postgres

import (
	"context"
	"time"
)

// MyStatsFilter scopes CountMine; see httpapi.MyStatsFilter.
type MyStatsFilter struct {
	UserID        string
	Unreadable    []string
	Allowed       []string
	Limited       bool
	SessionsSince time.Time
}

// MyStats are the counts of CountMine.
type MyStats struct {
	Notes, Decisions, Attempts, Handoffs int
	Takeaways, TakeawaysProposed         int
	Sessions                             int
}

// countMineQuery counts one user's rows per table in one round trip. $1 is
// the user, $2 the unreadable projects, $3 whether the token is limited to
// the projects $4, $5 the session window start. work_sessions.project_id is
// nullable: it is read as the empty string (like the memory store), never NULL,
// which would drop a project-less session from the count. The knowledge
// tables and takeaways have NOT NULL project columns. Takeaways and sessions have
// owner indexes; the knowledge tables are scanned per project count, which
// is bounded by a single-node deployment's size.
const countMineQuery = `
WITH scope AS (SELECT $1::text AS uid, $2::text[] AS hidden, $3::boolean AS limited, $4::text[] AS allowed)
SELECT
  (SELECT count(*) FROM notes, scope WHERE created_by = uid AND NOT project_id = ANY(hidden) AND (NOT limited OR project_id = ANY(allowed))),
  (SELECT count(*) FROM decisions, scope WHERE created_by = uid AND NOT project_id = ANY(hidden) AND (NOT limited OR project_id = ANY(allowed))),
  (SELECT count(*) FROM attempts, scope WHERE created_by = uid AND NOT project_id = ANY(hidden) AND (NOT limited OR project_id = ANY(allowed))),
  (SELECT count(*) FROM handoffs, scope WHERE created_by = uid AND NOT project_id = ANY(hidden) AND (NOT limited OR project_id = ANY(allowed))),
  (SELECT count(*) FROM takeaways, scope WHERE created_by = uid AND NOT project_id = ANY(hidden) AND (CASE WHEN project_id = '' THEN NOT limited ELSE NOT limited OR project_id = ANY(allowed) END)),
  (SELECT count(*) FROM takeaways, scope WHERE created_by = uid AND status = 'proposed' AND NOT project_id = ANY(hidden) AND (CASE WHEN project_id = '' THEN NOT limited ELSE NOT limited OR project_id = ANY(allowed) END)),
  (SELECT count(*) FROM work_sessions, scope WHERE user_id = uid AND started_at >= $5 AND NOT coalesce(project_id, '') = ANY(hidden) AND (NOT limited OR coalesce(project_id, '') = ANY(allowed)))`

// CountMine counts the rows one user created.
func (s *Store) CountMine(ctx context.Context, filter MyStatsFilter) (MyStats, error) {
	hidden, allowed := filter.Unreadable, filter.Allowed
	if hidden == nil {
		hidden = []string{}
	}
	if allowed == nil {
		allowed = []string{}
	}
	var stats MyStats
	err := s.pool.QueryRow(ctx, countMineQuery, filter.UserID, hidden, filter.Limited, allowed, databaseTime(filter.SessionsSince)).Scan(
		&stats.Notes, &stats.Decisions, &stats.Attempts, &stats.Handoffs,
		&stats.Takeaways, &stats.TakeawaysProposed, &stats.Sessions)
	if err != nil {
		return MyStats{}, mapPgError("count own rows", err)
	}
	return stats, nil
}

// AppliedSchemaVersion is the newest migration recorded in the database.
func (s *Store) AppliedSchemaVersion(ctx context.Context) (int, error) {
	var version int
	if err := s.pool.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM brain_schema_migrations`).Scan(&version); err != nil {
		return 0, mapPgError("read schema version", err)
	}
	return version, nil
}
