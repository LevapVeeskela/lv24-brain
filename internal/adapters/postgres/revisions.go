package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const revisionColumns = `id, kind, actor, entity_kind, entity_id, detail, created_at`

// RevisionRecord is one row of the global server revision trail.
type RevisionRecord struct {
	ID         int64           `json:"id"`
	Kind       domain.SyncKind `json:"kind"`
	Actor      string          `json:"actor,omitempty"`
	EntityKind string          `json:"entityKind,omitempty"`
	EntityID   string          `json:"entityId,omitempty"`
	Detail     map[string]any  `json:"detail,omitempty"`
	CreatedAt  time.Time       `json:"createdAt"`
	// Visibility is the effective visibility of the knowledge record the
	// revision belongs to ("" for other entities and for GetRevision).
	Visibility domain.Visibility `json:"-"`
	// Owner is the owner that Visibility was judged with ("" when unknown).
	Owner string `json:"-"`
}

// Sync converts the record into a domain revision.
func (r RevisionRecord) Sync() domain.SyncRevision {
	return RevisionFromValue(r.ID, r.CreatedAt)
}

// RevisionFilter narrows a revision listing.
type RevisionFilter struct {
	AfterID    int64
	EntityKind string
	EntityID   string
	// Ascending lists oldest first (event-stream replay); the default is
	// newest first.
	Ascending bool
	// SkipAccess lets a caller that reads every record and needs neither the
	// org rule nor the owners of private revisions skip revisionAccessJoin.
	// It is ignored when the reader of ctx filters private records.
	SkipAccess bool
	Limit      int
	Offset     int
}

// CurrentRevision returns the newest server revision. An empty database
// reports revision "0" with a zero timestamp.
func (s *Store) CurrentRevision(ctx context.Context) (domain.SyncRevision, error) {
	var id int64
	var at time.Time
	err := s.pool.QueryRow(ctx, `SELECT id, created_at FROM revisions ORDER BY id DESC LIMIT 1`).Scan(&id, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.SyncRevision{Kind: domain.SyncKindServer, Value: "0"}, nil
	}
	if err != nil {
		return domain.SyncRevision{}, mapPgError("current revision", err)
	}
	return RevisionFromValue(id, at), nil
}

// GetRevision loads one revision row.
func (s *Store) GetRevision(ctx context.Context, id int64) (RevisionRecord, error) {
	if id < 0 {
		return RevisionRecord{}, domain.NewValidationError("revision.id", "must be non-negative")
	}
	record, err := scanRevision(s.pool.QueryRow(ctx, `SELECT `+revisionColumns+` FROM revisions WHERE id = $1`, id))
	if err != nil {
		return RevisionRecord{}, mapPgError("get revision", err)
	}
	return record, nil
}

// ListRevisions returns revisions newest first (or oldest first with
// filter.Ascending) with optional filters. Revisions of knowledge records the
// reader of ctx may not see (S4 §5: another user's private record) are
// dropped in SQL, before LIMIT, so they neither leak nor shorten the page; see
// revisionAccessJoin for how a record's visibility is resolved. Each returned
// record carries that effective visibility for the caller's org rule.
func (s *Store) ListRevisions(ctx context.Context, filter RevisionFilter) ([]RevisionRecord, error) {
	reader := ports.RecordReaderFromContext(ctx)
	query := "SELECT r.id, r.kind, r.actor, r.entity_kind, r.entity_id, r.detail, r.created_at, coalesce(rv.visibility, ''), coalesce(rv.created_by, '') FROM revisions r" + revisionAccessJoin
	if filter.SkipAccess && !reader.FiltersPrivate() {
		query = "SELECT r.id, r.kind, r.actor, r.entity_kind, r.entity_id, r.detail, r.created_at, '', '' FROM revisions r"
	}
	args := make([]any, 0, 6)
	conditions := make([]string, 0, 4)
	if filter.AfterID > 0 {
		args = append(args, filter.AfterID)
		conditions = append(conditions, fmt.Sprintf("r.id > $%d", len(args)))
	}
	if filter.EntityKind != "" {
		args = append(args, filter.EntityKind)
		conditions = append(conditions, fmt.Sprintf("r.entity_kind = $%d", len(args)))
	}
	if filter.EntityID != "" {
		args = append(args, filter.EntityID)
		conditions = append(conditions, fmt.Sprintf("r.entity_id = $%d", len(args)))
	}
	if clause := visibilityClause(reader, "rv.", &args); clause != "" {
		conditions = append(conditions, "(rv.visibility IS NULL OR "+clause+")")
	}
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	order := "DESC"
	if filter.Ascending {
		order = "ASC"
	}
	args = append(args, clampLimit(filter.Limit))
	limitPlaceholder := len(args)
	args = append(args, normalizeOffset(filter.Offset))
	offsetPlaceholder := len(args)
	query += fmt.Sprintf(" ORDER BY r.id %s LIMIT $%d OFFSET $%d", order, limitPlaceholder, offsetPlaceholder)

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, mapPgError("list revisions", err)
	}
	return collectRows(rows, scanVisibleRevision)
}

// scanVisibleRevision scans a revision row followed by its effective
// visibility and owner (ListRevisions).
func scanVisibleRevision(row rowScanner) (RevisionRecord, error) {
	var record RevisionRecord
	var kind, visibility string
	var detail []byte
	if err := row.Scan(
		&record.ID, &kind, &record.Actor, &record.EntityKind, &record.EntityID, &detail, &record.CreatedAt, &visibility, &record.Owner,
	); err != nil {
		return RevisionRecord{}, err
	}
	return finishRevision(record, kind, detail, domain.Visibility(visibility))
}

func scanRevision(row rowScanner) (RevisionRecord, error) {
	var record RevisionRecord
	var kind string
	var detail []byte
	if err := row.Scan(
		&record.ID, &kind, &record.Actor, &record.EntityKind, &record.EntityID, &detail, &record.CreatedAt,
	); err != nil {
		return RevisionRecord{}, err
	}
	return finishRevision(record, kind, detail, "")
}

func finishRevision(record RevisionRecord, kind string, detail []byte, visibility domain.Visibility) (RevisionRecord, error) {
	record.Kind = domain.SyncKind(kind)
	decoded, err := unmarshalJSON(detail, map[string]any{})
	if err != nil {
		return RevisionRecord{}, err
	}
	record.Detail = decoded
	record.CreatedAt = record.CreatedAt.UTC()
	record.Visibility = visibility
	return record, nil
}
