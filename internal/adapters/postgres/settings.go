package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Server settings and the audit of reads (S4 §7, §9; migration 0016). Keys
// and values are validated by the engine (domain.SettingDefs); this layer
// stores JSON values and audit rows.

// StoredSetting is one row of server_settings.
type StoredSetting struct {
	Key       string
	Value     json.RawMessage
	UpdatedBy string
	UpdatedAt time.Time
}

// SettingChange sets (Value non-nil) or clears (Value nil) one setting.
// The store records one security audit event (no revision) with Action in
// the same transaction; its detail is AuditDetail plus key, from, to and
// cleared, where from and to are the JSON values (null when unset).
type SettingChange struct {
	Key         string
	Value       json.RawMessage
	UpdatedBy   string
	Action      string
	AuditDetail map[string]any
	// ExpectedVersion, when set, must equal the key's version (0 for a key
	// never changed); otherwise the change is a SettingVersionConflict and
	// nothing is written.
	ExpectedVersion *int64
}

// SettingVersionConflict refuses a change whose ExpectedVersion is not the
// key's version. It wraps domain.ErrConflict.
type SettingVersionConflict struct {
	Key     string
	Current int64
}

func (e *SettingVersionConflict) Error() string {
	return fmt.Sprintf("setting %s is at version %d", e.Key, e.Current)
}

func (e *SettingVersionConflict) Unwrap() error { return domain.ErrConflict }

// SettingVersions returns the version of every key changed since migration
// 0023; a key that is not listed has version 0.
func (s *Store) SettingVersions(ctx context.Context) (map[string]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT key, version FROM server_setting_versions`)
	if err != nil {
		return nil, mapPgError("list setting versions", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var key string
		var version int64
		if err := rows.Scan(&key, &version); err != nil {
			return nil, mapPgError("scan setting version", err)
		}
		out[key] = version
	}
	return out, mapPgError("list setting versions", rows.Err())
}

// ListSettings returns every stored setting ordered by key.
func (s *Store) ListSettings(ctx context.Context) ([]StoredSetting, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT key, value, coalesce(updated_by, ''), coalesce(updated_at, 'epoch'::timestamptz) FROM server_settings ORDER BY key`)
	if err != nil {
		return nil, mapPgError("list settings", err)
	}
	return collectRows(rows, scanStoredSetting)
}

func scanStoredSetting(row rowScanner) (StoredSetting, error) {
	var setting StoredSetting
	var raw []byte
	if err := row.Scan(&setting.Key, &raw, &setting.UpdatedBy, &setting.UpdatedAt); err != nil {
		return StoredSetting{}, err
	}
	setting.Value = json.RawMessage(raw)
	setting.UpdatedAt = setting.UpdatedAt.UTC()
	return setting, nil
}

// PutSetting applies change and its audit event in one transaction and
// returns the previous row (nil when the key was unset).
func (s *Store) PutSetting(ctx context.Context, change SettingChange) (*StoredSetting, error) {
	key := strings.TrimSpace(change.Key)
	if key == "" {
		return nil, domain.NewValidationError("settings.key", "is required")
	}
	if strings.TrimSpace(change.Action) == "" {
		return nil, domain.NewValidationError("audit.action", "is required")
	}
	if change.Value != nil && !json.Valid(change.Value) {
		return nil, domain.NewValidationError("settings.value", "must be JSON")
	}
	at := s.nowUTC()
	var previous *StoredSetting
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		// FOR UPDATE locks nothing while the key is unset, so two first
		// writes would both record "from: null". A transaction-scoped
		// advisory lock on the key serialises every write of it.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('brain.server_setting:' || $1, 0))`, key); err != nil {
			return mapPgError("lock setting key", err)
		}
		current, err := scanStoredSetting(tx.QueryRow(ctx,
			`SELECT key, value, coalesce(updated_by, ''), coalesce(updated_at, 'epoch'::timestamptz)
			 FROM server_settings WHERE key = $1 FOR UPDATE`, key))
		switch {
		case err == nil:
			previous = &current
		case !errors.Is(err, pgx.ErrNoRows):
			return mapPgError("lock setting", err)
		}
		var version int64
		err = tx.QueryRow(ctx, `SELECT version FROM server_setting_versions WHERE key = $1`, key).Scan(&version)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return mapPgError("read setting version", err)
		}
		if change.ExpectedVersion != nil && *change.ExpectedVersion != version {
			return &SettingVersionConflict{Key: key, Current: version}
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO server_setting_versions (key, version) VALUES ($1, 1)
			 ON CONFLICT (key) DO UPDATE SET version = server_setting_versions.version + 1`, key); err != nil {
			return mapPgError("bump setting version", err)
		}
		if change.Value == nil {
			if _, err := tx.Exec(ctx, `DELETE FROM server_settings WHERE key = $1`, key); err != nil {
				return mapPgError("clear setting", err)
			}
		} else if _, err := tx.Exec(ctx,
			`INSERT INTO server_settings (key, value, updated_by, updated_at) VALUES ($1, $2, $3, $4)
			 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_by = EXCLUDED.updated_by,
			     updated_at = EXCLUDED.updated_at`,
			key, []byte(change.Value), change.UpdatedBy, at); err != nil {
			return mapPgError("store setting", err)
		}
		return insertSecurityEventTx(ctx, tx, change.Action, "setting", key,
			settingAuditDetail(change, previous), ActorFromContext(ctx), at)
	})
	if err != nil {
		return nil, err
	}
	return previous, nil
}

func settingAuditDetail(change SettingChange, previous *StoredSetting) map[string]any {
	detail := make(map[string]any, len(change.AuditDetail)+4)
	for k, v := range change.AuditDetail {
		detail[k] = v
	}
	detail["key"] = change.Key
	detail["from"] = nil
	if previous != nil {
		detail["from"] = previous.Value
	}
	detail["to"] = nil
	if change.Value != nil {
		detail["to"] = change.Value
	}
	detail["cleared"] = change.Value == nil
	return detail
}

// insertSecurityEventTx appends an audit event without a revision inside tx.
func insertSecurityEventTx(ctx context.Context, tx pgx.Tx, action, entityKind, entityID string, detail map[string]any, actor string, at time.Time) error {
	raw, err := marshalJSON(detail)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO audit_events (revision, actor, action, entity_kind, entity_id, detail, created_at)
		 VALUES (NULL, $1, $2, $3, $4, $5, $6)`,
		actor, action, entityKind, entityID, raw, at)
	return mapPgError("insert security event", err)
}

// AccessAuditEntry is one row of access_audit.
type AccessAuditEntry struct {
	ID            int64
	At            time.Time
	ActorID       string
	SubjectUserID string
	EntityKind    string
	EntityID      string
	Action        string
	Route         string
	Reason        string
	Count         int
	// Resolved on listing from users; empty for a deleted account.
	ActorLogin         string
	ActorDisplayName   string
	SubjectLogin       string
	SubjectDisplayName string
}

// AccessAuditFilter narrows an access-audit listing; empty fields keep every
// value. Rows come newest first.
type AccessAuditFilter struct {
	ActorID       string
	SubjectUserID string
	EntityKind    string
	Since         *time.Time
	Until         *time.Time
	Limit         int
	Offset        int
}

const accessAuditColumns = `aa.id, aa.at, aa.actor_id, aa.subject_user_id, aa.entity_kind, coalesce(aa.entity_id, ''), aa.action,
	coalesce(aa.route, ''), coalesce(aa.reason, ''), aa.count,
	coalesce(actor.login, ''), coalesce(actor.display_name, ''), coalesce(subject.login, ''), coalesce(subject.display_name, '')`

// accessAuditFrom joins the reader's and the owner's account in the same
// query (no lookup per row). LEFT JOIN: a deleted account keeps its rows.
const accessAuditFrom = ` FROM access_audit aa
	LEFT JOIN users actor ON actor.id = aa.actor_id
	LEFT JOIN users subject ON subject.id = aa.subject_user_id`

// RecordAccessAudit inserts entries in one transaction: all or none. A zero
// At takes the store clock.
func (s *Store) RecordAccessAudit(ctx context.Context, entries []AccessAuditEntry) error {
	if len(entries) == 0 {
		return nil
	}
	for _, entry := range entries {
		if entry.ActorID == "" || entry.SubjectUserID == "" || entry.EntityKind == "" || entry.Action == "" {
			return domain.NewValidationError("access_audit", "actor, subject, entity kind and action are required")
		}
	}
	now := s.nowUTC()
	return s.withTx(ctx, func(tx pgx.Tx) error {
		for _, entry := range entries {
			at := entry.At
			if at.IsZero() {
				at = now
			}
			count := max(entry.Count, 1)
			if _, err := tx.Exec(ctx,
				`INSERT INTO access_audit (at, actor_id, subject_user_id, entity_kind, entity_id, action, route, reason, count)
				 VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6, NULLIF($7, ''), NULLIF($8, ''), $9)`,
				at.UTC(), entry.ActorID, entry.SubjectUserID, entry.EntityKind, entry.EntityID, entry.Action,
				entry.Route, entry.Reason, count); err != nil {
				return mapPgError("insert access audit", err)
			}
		}
		return nil
	})
}

// ListAccessAudit returns access-audit rows newest first.
func (s *Store) ListAccessAudit(ctx context.Context, filter AccessAuditFilter) ([]AccessAuditEntry, error) {
	query := "SELECT " + accessAuditColumns + accessAuditFrom
	var args []any
	var conditions []string
	add := func(condition string, value any) {
		args = append(args, value)
		conditions = append(conditions, fmt.Sprintf(condition, len(args)))
	}
	if filter.ActorID != "" {
		add("aa.actor_id = $%d", filter.ActorID)
	}
	if filter.SubjectUserID != "" {
		add("aa.subject_user_id = $%d", filter.SubjectUserID)
	}
	if filter.EntityKind != "" {
		add("aa.entity_kind = $%d", filter.EntityKind)
	}
	if filter.Since != nil {
		add("aa.at >= $%d", filter.Since.UTC())
	}
	if filter.Until != nil {
		add("aa.at < $%d", filter.Until.UTC())
	}
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	args = append(args, clampLimit(filter.Limit), normalizeOffset(filter.Offset))
	query += fmt.Sprintf(" ORDER BY aa.id DESC LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, mapPgError("list access audit", err)
	}
	return collectRows(rows, scanAccessAudit)
}

func scanAccessAudit(row rowScanner) (AccessAuditEntry, error) {
	var entry AccessAuditEntry
	if err := row.Scan(&entry.ID, &entry.At, &entry.ActorID, &entry.SubjectUserID, &entry.EntityKind,
		&entry.EntityID, &entry.Action, &entry.Route, &entry.Reason, &entry.Count,
		&entry.ActorLogin, &entry.ActorDisplayName, &entry.SubjectLogin, &entry.SubjectDisplayName); err != nil {
		return AccessAuditEntry{}, err
	}
	entry.At = entry.At.UTC()
	return entry, nil
}

// ShareWorkSession changes the visibility of one session
// (ports.PlanWorkSessionShare) under a row lock. It is not filtered by the
// reader: the caller authorises first. A missing session is
// domain.ErrNotFound.
func (s *Store) ShareWorkSession(ctx context.Context, share ports.WorkSessionShare) (ports.WorkSession, bool, error) {
	var (
		result  ports.WorkSession
		changed bool
	)
	err := s.withTx(ctx, func(tx pgx.Tx) error {
		stored, err := scanWorkSession(tx.QueryRow(ctx,
			`SELECT `+workSessionColumns+` FROM work_sessions WHERE id = $1 FOR UPDATE`, share.ID))
		if err != nil {
			return mapPgError("lock work session", err)
		}
		next, write, err := ports.PlanWorkSessionShare(stored, share)
		if err != nil {
			return err
		}
		result, changed = next, write
		if !write {
			return nil
		}
		_, err = tx.Exec(ctx, `UPDATE work_sessions SET visibility = $2, updated_at = $3 WHERE id = $1`,
			next.ID, string(next.Visibility), next.UpdatedAt)
		return mapPgError("share work session", err)
	})
	if err != nil {
		return ports.WorkSession{}, false, err
	}
	return result, changed, nil
}
