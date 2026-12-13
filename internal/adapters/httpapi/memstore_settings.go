package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Settings, the audit of reads and session sharing of the in-memory store
// (S4 §7, §9, §5). They mirror the PostgreSQL store: a setting change and
// its audit event happen under one lock, access-audit rows are all or none,
// and a share follows ports.PlanWorkSessionShare.

// maxMemoryAccessAudit bounds the in-memory audit of reads (oldest dropped).
const maxMemoryAccessAudit = 10000

// ListSettings returns the stored settings ordered by key.
func (m *MemoryStore) ListSettings(ctx context.Context) ([]StoredSetting, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]StoredSetting, 0, len(m.settings))
	for _, setting := range m.settings {
		setting.Value = slices.Clone(setting.Value)
		out = append(out, setting)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// PutSetting sets or clears one setting and appends its audit event.
func (m *MemoryStore) PutSetting(ctx context.Context, change SettingChange) (*StoredSetting, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := strings.TrimSpace(change.Key)
	if key == "" {
		return nil, domain.NewValidationError("settings.key", "is required")
	}
	if strings.TrimSpace(change.Event.Action) == "" {
		return nil, domain.NewValidationError("audit.action", "is required")
	}
	if change.Value != nil && !json.Valid(change.Value) {
		return nil, domain.NewValidationError("settings.value", "must be JSON")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.settings == nil {
		m.settings = map[string]StoredSetting{}
	}
	var previous *StoredSetting
	if current, ok := m.settings[key]; ok {
		previous = &current
	}
	if change.ExpectedVersion != nil && *change.ExpectedVersion != m.settingVersions[key] {
		return nil, fmt.Errorf("%w: setting %s is at version %d", domain.ErrConflict, key, m.settingVersions[key])
	}
	if m.settingVersions == nil {
		m.settingVersions = map[string]int64{}
	}
	m.settingVersions[key]++
	now := m.nowUTC()
	if change.Value == nil {
		delete(m.settings, key)
	} else {
		m.settings[key] = StoredSetting{Key: key, Value: slices.Clone(change.Value), UpdatedBy: change.UpdatedBy, UpdatedAt: now}
	}
	detail := make(map[string]any, len(change.Event.Detail)+4)
	for k, v := range change.Event.Detail {
		detail[k] = v
	}
	detail["key"], detail["from"], detail["to"], detail["cleared"] = key, nil, nil, change.Value == nil
	if previous != nil {
		detail["from"] = previous.Value
	}
	if change.Value != nil {
		detail["to"] = slices.Clone(change.Value)
	}
	m.auditNextID++
	m.audit = append(m.audit, AuditEvent{
		ID: m.auditNextID, Actor: actorFromContext(ctx), Action: change.Event.Action,
		EntityKind: change.Event.EntityKind, EntityID: change.Event.EntityID, Detail: detail, CreatedAt: now,
	})
	if overflow := len(m.audit) - maxMemoryAuditEvents; overflow > 0 {
		m.audit = append([]AuditEvent(nil), m.audit[overflow:]...)
	}
	return previous, nil
}

// SettingVersions returns the version of every key changed so far.
func (m *MemoryStore) SettingVersions(ctx context.Context) (map[string]int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]int64, len(m.settingVersions))
	for key, version := range m.settingVersions {
		out[key] = version
	}
	return out, nil
}

// RecordAccessAudit appends entries; an invalid entry stores none.
func (m *MemoryStore) RecordAccessAudit(ctx context.Context, entries []AccessAuditEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.ActorID == "" || entry.SubjectUserID == "" || entry.EntityKind == "" || entry.Action == "" {
			return domain.NewValidationError("access_audit", "actor, subject, entity kind and action are required")
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.nowUTC()
	for _, entry := range entries {
		m.accessAuditNextID++
		entry.ID = m.accessAuditNextID
		if entry.At.IsZero() {
			entry.At = now
		}
		entry.At = entry.At.UTC()
		entry.Count = max(entry.Count, 1)
		m.accessAudit = append(m.accessAudit, entry)
	}
	if overflow := len(m.accessAudit) - maxMemoryAccessAudit; overflow > 0 {
		m.accessAudit = append([]AccessAuditEntry(nil), m.accessAudit[overflow:]...)
	}
	return nil
}

// ListAccessAudit lists rows newest first.
func (m *MemoryStore) ListAccessAudit(ctx context.Context, filter AccessAuditFilter) ([]AccessAuditEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]AccessAuditEntry, 0)
	for i := len(m.accessAudit) - 1; i >= 0; i-- {
		entry := m.accessAudit[i]
		switch {
		case filter.ActorID != "" && entry.ActorID != filter.ActorID,
			filter.SubjectUserID != "" && entry.SubjectUserID != filter.SubjectUserID,
			filter.EntityKind != "" && entry.EntityKind != filter.EntityKind,
			filter.Since != nil && entry.At.Before(*filter.Since),
			filter.Until != nil && !entry.At.Before(*filter.Until):
			continue
		}
		if actor, ok := m.users[entry.ActorID]; ok {
			entry.ActorLogin, entry.ActorDisplayName = actor.Login, actor.DisplayName
		}
		if subject, ok := m.users[entry.SubjectUserID]; ok {
			entry.SubjectLogin, entry.SubjectDisplayName = subject.Login, subject.DisplayName
		}
		out = append(out, entry)
	}
	offset := max(filter.Offset, 0)
	if offset >= len(out) {
		return []AccessAuditEntry{}, nil
	}
	out = out[offset:]
	if limit := clampAccessAuditLimit(filter.Limit); len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ShareWorkSession changes a session's visibility under the store lock.
func (m *MemoryStore) ShareWorkSession(ctx context.Context, share ports.WorkSessionShare) (ports.WorkSession, bool, error) {
	if err := ctx.Err(); err != nil {
		return ports.WorkSession{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	work := m.workLocked()
	stored, ok := work.sessions[share.ID]
	if !ok {
		return ports.WorkSession{}, false, domain.ErrNotFound
	}
	next, changed, err := ports.PlanWorkSessionShare(stored, share)
	if err != nil {
		return ports.WorkSession{}, false, err
	}
	if changed {
		work.sessions[share.ID] = next
	}
	return next, changed, nil
}
