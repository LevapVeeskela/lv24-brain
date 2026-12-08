package sqliteindex

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

var _ ports.ExternalIDIndex = (*Index)(nil)

// validateExternalIDs checks the identity map projection before a write, so a
// malformed origin fails the upsert instead of being stored.
func validateExternalIDs(doc ports.Document) error {
	for i, origin := range doc.ExternalIDs {
		if err := origin.Validate(fmt.Sprintf("index.document.externalIds[%d]", i)); err != nil {
			return err
		}
	}
	return nil
}

// externalIDArgs binds one origin row to insertExternalIDSQL.
func externalIDArgs(doc ports.Document, origin domain.ExternalOrigin) []any {
	firstSeen := ""
	if !origin.FirstSeen.IsZero() {
		firstSeen = origin.FirstSeen.UTC().Format(time.RFC3339)
	}
	return []any{doc.ID, origin.System, origin.ID, firstSeen}
}

// FindByExternalID returns the indexed records known under externalID, joined
// with their documents for the project and kind. An empty system matches every
// system. Rows are ordered by project, document key and system, and bounded by
// ports.MaxExternalIDMatches.
func (i *Index) FindByExternalID(ctx context.Context, system, externalID string) ([]ports.ExternalIDMatch, error) {
	return i.findByExternalID(ctx, "", system, externalID)
}

var _ ports.ExternalIDProjectIndex = (*Index)(nil)

// FindByExternalIDInProject is FindByExternalID limited to the records of
// one project, so more than ports.MaxExternalIDMatches matches in projects
// sorted before it cannot hide a match in it.
func (i *Index) FindByExternalIDInProject(ctx context.Context, projectID, system, externalID string) ([]ports.ExternalIDMatch, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return nil, domain.NewValidationError("projectId", "is required")
	}
	return i.findByExternalID(ctx, projectID, system, externalID)
}

// findByExternalID runs the lookup; an empty projectID covers every project.
func (i *Index) findByExternalID(ctx context.Context, projectID, system, externalID string) ([]ports.ExternalIDMatch, error) {
	system = strings.TrimSpace(system)
	if system != "" {
		if err := domain.ValidateOriginSystem("system", system); err != nil {
			return nil, err
		}
	}
	if err := domain.ValidateExternalID("externalId", externalID); err != nil {
		return nil, err
	}
	query := `SELECT e.record_key, d.project_id, d.kind, e.system, e.external_id, e.first_seen
	FROM external_ids e
	JOIN documents d ON d.id = e.record_key
	WHERE e.external_id = ?`
	args := []any{externalID}
	if system != "" {
		query += ` AND e.system = ?`
		args = append(args, system)
	}
	if projectID != "" {
		query += ` AND d.project_id = ?`
		args = append(args, projectID)
	}
	query += ` ORDER BY d.project_id, e.record_key, e.system LIMIT ?`
	args = append(args, ports.MaxExternalIDMatches)
	rows, err := i.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sqliteindex: find external id: %w", err)
	}
	defer func() { _ = rows.Close() }()
	matches := []ports.ExternalIDMatch{}
	for rows.Next() {
		match, err := scanExternalIDMatch(rows)
		if err != nil {
			return nil, err
		}
		matches = append(matches, match)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqliteindex: read external ids: %w", err)
	}
	return matches, nil
}

// scanExternalIDMatch reads one lookup row. The record id is the document key
// without its project prefix.
func scanExternalIDMatch(rows *sql.Rows) (ports.ExternalIDMatch, error) {
	var match ports.ExternalIDMatch
	var firstSeen string
	if err := rows.Scan(&match.Key, &match.ProjectID, &match.Kind, &match.System, &match.ExternalID, &firstSeen); err != nil {
		return ports.ExternalIDMatch{}, fmt.Errorf("sqliteindex: read external ids: %w", err)
	}
	match.RecordID = strings.TrimPrefix(match.Key, match.ProjectID+"/")
	if firstSeen != "" {
		parsed, err := time.Parse(time.RFC3339, firstSeen)
		if err != nil {
			return ports.ExternalIDMatch{}, fmt.Errorf("sqliteindex: read external id first_seen %q: %w", firstSeen, err)
		}
		match.FirstSeen = parsed.UTC()
	}
	return match, nil
}
