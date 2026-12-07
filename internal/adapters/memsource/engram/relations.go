package engram

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/adapters/memsource/internal/memutil"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/migrate"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// ReadRelations returns one page of the relations between memories (spec S8
// WP3): the memory_relations table of a SQLite store, or the relations list
// of a JSON export, in row order. The ends are the external ids Read gives
// the observations (engram:observations:<sync id>); an end whose id the
// external id rules refuse is empty. A store without relations reports
// Absent; a relation table of another layout is refused with
// ErrUnknownLayout. The cursor is the last row id read.
func (s *Source) ReadRelations(ctx context.Context, req ports.RelationPageRequest) (ports.RelationPage, error) {
	if err := ctx.Err(); err != nil {
		return ports.RelationPage{}, err
	}
	after, err := relationCursor(req.Cursor)
	if err != nil {
		return ports.RelationPage{}, err
	}
	limit := req.Limit
	if limit <= 0 || limit > ports.MaxRelationPage {
		limit = ports.MaxRelationPage
	}
	rows, present, err := s.relationRows(ctx, after, limit+1)
	if err != nil {
		return ports.RelationPage{}, err
	}
	if !present {
		return ports.RelationPage{Absent: true}, nil
	}
	page := ports.RelationPage{Relations: make([]ports.ForeignRelation, 0, min(len(rows), limit))}
	for index, row := range rows {
		if index == limit {
			page.NextCursor = strconv.FormatInt(rows[index-1].RowID, 10)
			break
		}
		page.Relations = append(page.Relations, foreignRelation(row))
	}
	return page, nil
}

// relationRows reads up to limit rows after the row id from the store.
func (s *Source) relationRows(ctx context.Context, after int64, limit int) ([]migrate.EngramRelationRow, bool, error) {
	isDB, err := memutil.IsSQLite(s.path)
	if err != nil {
		return nil, false, fmt.Errorf("engram relations: %w", err)
	}
	if !isDB {
		rows, present, err := s.exportRelations()
		if err != nil || !present {
			return nil, present, err
		}
		return pageExportRelations(rows, after, limit), true, nil
	}
	db, err := memutil.OpenSQLite(ctx, s.path)
	if err != nil {
		return nil, false, fmt.Errorf("engram relations: %w", err)
	}
	defer func() { _ = db.Close() }()
	rows, present, err := migrate.ReadEngramRelations(ctx, db.DB, migrate.EngramRelationPage{
		AfterID: after, Limit: limit, MaxReasonRunes: ports.MaxForeignRelationReasonRunes,
	})
	if err != nil {
		return nil, false, s.relationLayoutError(err)
	}
	if err := db.Stable(); err != nil {
		return nil, false, err
	}
	return rows, present, nil
}

// exportRelations decodes the export's relation list once per source.
func (s *Source) exportRelations() ([]migrate.EngramRelationRow, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.relationsLoaded {
		return s.relations, s.relationsPresent, nil
	}
	rows, present, err := migrate.ReadEngramExportRelations(s.path, MaxExportBytes, ports.MaxForeignRelationReasonRunes)
	if err != nil {
		return nil, false, s.relationLayoutError(err)
	}
	s.relations, s.relationsPresent, s.relationsLoaded = rows, present, true
	return rows, present, nil
}

func pageExportRelations(rows []migrate.EngramRelationRow, after int64, limit int) []migrate.EngramRelationRow {
	var out []migrate.EngramRelationRow
	for _, row := range rows {
		if row.RowID <= after {
			continue
		}
		out = append(out, row)
		if len(out) == limit {
			break
		}
	}
	return out
}

func (s *Source) relationLayoutError(err error) error {
	switch {
	case errors.Is(err, migrate.ErrEngramRelationLayout):
		return fmt.Errorf("%w: %q: %v; %s", ErrUnknownLayout, filepath.Base(s.path), err, migrate.EngramRelationLayout)
	case errors.Is(err, migrate.ErrNotEngram):
		return fmt.Errorf("%w: %q: %s", ErrUnknownLayout, filepath.Base(s.path), supportedLayouts)
	}
	return fmt.Errorf("engram relations: %w", err)
}

func relationCursor(raw string) (int64, error) {
	if strings.TrimSpace(raw) == "" {
		return 0, nil
	}
	after, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || after < 0 {
		return 0, domain.NewValidationError("engram.relationCursor", "is not a cursor of this source")
	}
	return after, nil
}

// foreignRelation maps one row; the ends use Read's external id rule for an
// observation with a sync id. The verb and the judge are mapped with the same
// functions `brain migrate --from engram` uses.
func foreignRelation(row migrate.EngramRelationRow) ports.ForeignRelation {
	id := strings.TrimSpace(row.SyncID)
	if id == "" {
		id = "local-" + strconv.FormatInt(row.RowID, 10)
	}
	kind, _ := migrate.MapEngramRelation(row.Relation)
	return ports.ForeignRelation{
		ID:               id,
		SourceExternalID: relationEnd(row.SourceID),
		TargetExternalID: relationEnd(row.TargetID),
		Verb:             strings.TrimSpace(row.Relation),
		Kind:             kind,
		JudgmentStatus:   strings.TrimSpace(row.JudgmentStatus),
		JudgedBy:         migrate.EngramVerdictBy(row.MarkedByKind),
		Reason:           row.Reason,
		Confidence:       row.Confidence,
		CreatedAt:        memutil.ParseTime(row.CreatedAt),
		UpdatedAt:        memutil.ParseTime(row.UpdatedAt),
		Superseded:       row.Superseded(),
	}
}

func relationEnd(syncID string) string {
	if strings.TrimSpace(syncID) == "" {
		return ""
	}
	externalID, ok := memutil.ExternalID(Name, Collection, syncID)
	if !ok {
		return ""
	}
	return externalID
}

var _ ports.RelationSource = (*Source)(nil)
