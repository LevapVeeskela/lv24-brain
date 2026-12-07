package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Visibility (S4 §5) is enforced here, in the store layer, for every read of
// knowledge rows: Get*, List*, ListRevisions and the server search
// (serverstore). The reader comes from ports.RecordReaderFromContext; a
// context without a reader sees no private row. The predicate is always part
// of the SQL statement, never a post-filter, so it applies before LIMIT and
// adds no query per row.

// Revision detail keys stamped on the knowledge revisions that fix a
// record's visibility from then on: create, delete and share.
const (
	revisionVisibilityKey = "visibility"
	revisionOwnerKey      = "created_by"
)

// visibilityClause returns the SQL predicate hiding the private rows reader
// may not see, appending its parameters to args, or "" when the reader sees
// every private row. alias prefixes the visibility and created_by columns
// ("" or "x."); it is a package constant, never caller input.
func visibilityClause(reader domain.RecordReader, alias string, args *[]any) string {
	if !reader.FiltersPrivate() {
		return ""
	}
	owner := reader.OwnerID()
	if owner == "" {
		return alias + "visibility <> 'private'"
	}
	*args = append(*args, owner)
	return fmt.Sprintf("(%svisibility <> 'private' OR %screated_by = $%d)", alias, alias, len(*args))
}

// getVisibleRow loads one knowledge row by id through the reader's
// visibility predicate. A row the reader may not see is domain.ErrNotFound,
// exactly like a missing one. table and columns are package constants.
func getVisibleRow[T any](ctx context.Context, q dbQuerier, table, columns, op, id string, scan func(rowScanner) (T, error)) (T, error) {
	args := []any{id}
	query := "SELECT " + columns + " FROM " + table + " WHERE id = $1"
	if clause := visibilityClause(ports.RecordReaderFromContext(ctx), "", &args); clause != "" {
		query += " AND " + clause
	}
	record, err := scan(q.QueryRow(ctx, query, args...))
	if err != nil {
		var zero T
		return zero, mapPgError(op, err)
	}
	return record, nil
}

// revisionAccessJoin resolves, for each revision row r of a knowledge
// record, the visibility and owner that revision is judged by (S4 §5):
//
//  1. the newest revision of the same entity at or before r stamped with a
//     visibility (creates, deletes and shares stamp it), so the trail of a
//     record that was private stays private even after the id is re-used by
//     a later, wider record (idempotent re-create);
//  2. otherwise the live row (revisions written before stamping existed);
//  3. otherwise the newest stamped revision of the entity (a record created
//     before stamping and deleted after it);
//  4. otherwise nothing (rv.visibility IS NULL): not a knowledge record, or a
//     record deleted before visibility existed, which was project.
//
// COALESCE evaluates its arguments lazily, so a later branch runs only when
// every earlier one is NULL; each branch is a primary-key or
// revisions_entity_idx lookup. The branch list is wrapped in a jsonb pair so
// one evaluation yields both columns, and OFFSET 0 keeps the planner from
// inlining the subquery (which would evaluate the COALESCE once per output
// column). Checked with EXPLAIN ANALYZE on 200k revisions: one indexed
// lookup per returned revision, later branches never executed, so 0013 adds
// no index.
const revisionAccessJoin = `
LEFT JOIN LATERAL (
    SELECT acc.pair->>'v' AS visibility, acc.pair->>'o' AS created_by FROM (
        SELECT COALESCE(
            (SELECT jsonb_build_object('v', s.detail->>'visibility', 'o', coalesce(s.detail->>'created_by', ''))
               FROM revisions s
              WHERE s.entity_kind = r.entity_kind AND s.entity_id = r.entity_id AND s.id <= r.id
                AND s.detail->>'visibility' IS NOT NULL
              ORDER BY s.id DESC LIMIT 1),
            (SELECT jsonb_build_object('v', n.visibility, 'o', n.created_by) FROM notes n
              WHERE r.entity_kind = 'note' AND n.id = r.entity_id),
            (SELECT jsonb_build_object('v', d.visibility, 'o', d.created_by) FROM decisions d
              WHERE r.entity_kind = 'decision' AND d.id = r.entity_id),
            (SELECT jsonb_build_object('v', a.visibility, 'o', a.created_by) FROM attempts a
              WHERE r.entity_kind = 'attempt' AND a.id = r.entity_id),
            (SELECT jsonb_build_object('v', h.visibility, 'o', h.created_by) FROM handoffs h
              WHERE r.entity_kind = 'handoff' AND h.id = r.entity_id),
            (SELECT jsonb_build_object('v', s.detail->>'visibility', 'o', coalesce(s.detail->>'created_by', ''))
               FROM revisions s
              WHERE s.entity_kind = r.entity_kind AND s.entity_id = r.entity_id
                AND s.detail->>'visibility' IS NOT NULL
              ORDER BY s.id DESC LIMIT 1)
        ) AS pair
        WHERE r.entity_kind IN ('note', 'decision', 'attempt', 'handoff')
        OFFSET 0
    ) acc
) rv ON true`

// entityAccess is what a write needs to keep a record's visibility on its
// revision trail.
type entityAccess struct {
	ProjectID  string
	Visibility domain.Visibility
	CreatedBy  string
}

// entityAccessTx reads the project, visibility and owner of a knowledge row
// inside a write transaction. A missing row returns the zero value and lets
// the write report not-found itself. table is a package constant.
func entityAccessTx(ctx context.Context, tx pgx.Tx, table, id string) (entityAccess, error) {
	var access entityAccess
	err := tx.QueryRow(ctx,
		`SELECT project_id, visibility, created_by FROM `+pgx.Identifier{table}.Sanitize()+` WHERE id = $1`, id,
	).Scan(&access.ProjectID, &access.Visibility, &access.CreatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return entityAccess{}, nil
	}
	if err != nil {
		return entityAccess{}, mapPgError("read "+table+" access", err)
	}
	return access, nil
}

// lockEntityAccessTx is entityAccessTx with the row locked (FOR UPDATE)
// until the transaction ends, so an update and a concurrent share are
// serialised and the update sees the visibility its revision belongs to.
func lockEntityAccessTx(ctx context.Context, tx pgx.Tx, table, id string) (entityAccess, error) {
	var access entityAccess
	err := tx.QueryRow(ctx,
		`SELECT project_id, visibility, created_by FROM `+pgx.Identifier{table}.Sanitize()+` WHERE id = $1 FOR UPDATE`, id,
	).Scan(&access.ProjectID, &access.Visibility, &access.CreatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return entityAccess{}, nil
	}
	if err != nil {
		return entityAccess{}, mapPgError("lock "+table+" access", err)
	}
	return access, nil
}

// revisionDetail is the revision detail of a delete or share; see
// recordStamp.
func (a entityAccess) revisionDetail() map[string]any {
	if a.ProjectID == "" {
		return nil
	}
	return recordStamp(a.ProjectID, a.Visibility, a.CreatedBy, nil)
}

// recordStamp is the revision detail of a knowledge write that fixes who may
// read the record from that revision on (create, delete, share): project_id
// for event-stream filtering plus the visibility and owner that
// revisionAccessJoin judges this and later revisions by. extra keys (a
// decision's status) are kept. The in-memory store writes the same keys
// (httpapi.recordStamp).
func recordStamp(projectID string, visibility domain.Visibility, owner string, extra map[string]any) map[string]any {
	detail := make(map[string]any, len(extra)+2)
	for key, value := range extra {
		detail[key] = value
	}
	detail[revisionVisibilityKey] = string(visibility.Effective())
	detail[revisionOwnerKey] = owner
	return projectDetail(projectID, detail)
}

// SetRecordVisibility changes the visibility of one knowledge record and
// bumps its revision (POST /v1/records/{kind}/{id}/share). expected is the
// caller's last seen revision; zero skips the optimistic check. Authorisation
// (owner or admin, how wide a role may share) is the HTTP layer's job.
func (s *Store) SetRecordVisibility(ctx context.Context, kind, id string, visibility domain.Visibility, expected int64) (domain.SyncRevision, error) {
	if strings.TrimSpace(id) == "" {
		return domain.SyncRevision{}, domain.NewValidationError("record.id", "is required")
	}
	table, ok := recordProvenanceTable(kind)
	if !ok {
		return domain.SyncRevision{}, domain.NewValidationError("kind", fmt.Sprintf("unknown record kind %q", kind))
	}
	if !visibility.Valid() {
		return domain.SyncRevision{}, domain.NewValidationError("visibility", fmt.Sprintf("unknown visibility %q", visibility))
	}
	at := s.nowUTC()
	actor := ActorFromContext(ctx)
	var revision domain.SyncRevision
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		access, err := entityAccessTx(ctx, tx, table, id)
		if err != nil {
			return err
		}
		access.Visibility = visibility
		revisionID, err := insertRevisionTx(ctx, tx, actor, kind, id, access.revisionDetail(), at)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(
			ctx,
			`UPDATE `+pgx.Identifier{table}.Sanitize()+`
			 SET visibility = $1, revision = $2
			 WHERE id = $3 AND ($4 = 0 OR revision = $4)`,
			string(visibility), revisionID, id, expected,
		)
		if err != nil {
			return mapPgError("update record visibility", err)
		}
		if tag.RowsAffected() == 0 {
			return revisionConflict(ctx, tx, table, id, expected)
		}
		if err := insertAuditTx(ctx, tx, auditEntry{
			Revision: revisionID, Actor: actor, Action: kind + ".visibility",
			EntityKind: kind, EntityID: id, Detail: map[string]any{"visibility": string(visibility)}, At: at,
		}); err != nil {
			return err
		}
		revision = RevisionFromValue(revisionID, at)
		return nil
	})
	if err != nil {
		return domain.SyncRevision{}, err
	}
	return revision, nil
}
