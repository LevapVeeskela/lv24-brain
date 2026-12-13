package serverstore

import (
	"context"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/adapters/postgres"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Settings, the audit of reads and session sharing (S4 §7, §9, §5;
// migration 0016): passthroughs that convert records only.

// ListSettings returns every stored setting.
func (s *Store) ListSettings(ctx context.Context) ([]httpapi.StoredSetting, error) {
	stored, err := s.pg.ListSettings(ctx)
	if err != nil {
		return nil, mapError(err)
	}
	out := make([]httpapi.StoredSetting, 0, len(stored))
	for _, setting := range stored {
		out = append(out, httpapi.StoredSetting(setting))
	}
	return out, nil
}

// PutSetting stores or clears a setting and its audit event atomically.
func (s *Store) PutSetting(ctx context.Context, change httpapi.SettingChange) (*httpapi.StoredSetting, error) {
	previous, err := s.pg.PutSetting(ctx, postgres.SettingChange{
		Key: change.Key, Value: change.Value, UpdatedBy: change.UpdatedBy,
		Action: change.Event.Action, AuditDetail: change.Event.Detail, ExpectedVersion: change.ExpectedVersion,
	})
	if err != nil || previous == nil {
		return nil, mapError(err)
	}
	out := httpapi.StoredSetting(*previous)
	return &out, nil
}

// SettingVersions returns the version of every key changed so far.
func (s *Store) SettingVersions(ctx context.Context) (map[string]int64, error) {
	versions, err := s.pg.SettingVersions(ctx)
	return versions, mapError(err)
}

// RecordAccessAudit inserts audit-of-read rows atomically.
func (s *Store) RecordAccessAudit(ctx context.Context, entries []httpapi.AccessAuditEntry) error {
	rows := make([]postgres.AccessAuditEntry, 0, len(entries))
	for _, entry := range entries {
		rows = append(rows, postgres.AccessAuditEntry(entry))
	}
	return mapError(s.pg.RecordAccessAudit(ctx, rows))
}

// ListAccessAudit returns audit-of-read rows newest first.
func (s *Store) ListAccessAudit(ctx context.Context, filter httpapi.AccessAuditFilter) ([]httpapi.AccessAuditEntry, error) {
	rows, err := s.pg.ListAccessAudit(ctx, postgres.AccessAuditFilter(filter))
	if err != nil {
		return nil, mapError(err)
	}
	out := make([]httpapi.AccessAuditEntry, 0, len(rows))
	for _, row := range rows {
		out = append(out, httpapi.AccessAuditEntry(row))
	}
	return out, nil
}

// ShareWorkSession changes a session's visibility under its row lock.
func (s *Store) ShareWorkSession(ctx context.Context, share ports.WorkSessionShare) (ports.WorkSession, bool, error) {
	session, changed, err := s.pg.ShareWorkSession(ctx, share)
	return session, changed, mapError(err)
}
