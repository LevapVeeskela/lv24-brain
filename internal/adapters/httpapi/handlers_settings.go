package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Server settings and the client policy (S4 §7). The keys, types, defaults
// and validators are the one table in internal/domain (domain.SettingDefs);
// this file serves them and reads them for the rest of the API: the capture
// policy of session uploads, the visibility of new records and sessions, and
// the switches of the access audit (accessaudit.go).

// AuditSettingChanged is the security audit action of a settings change.
const AuditSettingChanged = "settings.changed"

// Error codes of the settings routes.
const (
	settingsUnavailableCode = "settings_unavailable"
	// settingsCacheTTL bounds how long a read of the settings store is
	// reused; a change through this process invalidates it at once.
	settingsCacheTTL = 5 * time.Second
)

// StoredSetting is one stored setting: its JSON value and who set it.
type StoredSetting struct {
	Key       string
	Value     json.RawMessage
	UpdatedBy string
	UpdatedAt time.Time
}

// SettingChange sets (Value non-nil) or clears (Value nil) one setting.
// The store records Event as a security audit event (no revision) in the
// same transaction, adding key, from, to and cleared to its detail; from and
// to are the JSON values, null when unset.
type SettingChange struct {
	Key       string
	Value     json.RawMessage
	UpdatedBy string
	Event     SecurityEvent
	// ExpectedVersion, when set, must equal the key's version; otherwise
	// the store writes nothing and returns an error wrapping
	// domain.ErrConflict.
	ExpectedVersion *int64
}

// SettingsStore persists server settings (migration 0016). It stores what an
// operator set; keys and values are validated by the HTTP layer.
type SettingsStore interface {
	// ListSettings returns every stored setting.
	ListSettings(ctx context.Context) ([]StoredSetting, error)
	// PutSetting applies change and its audit event atomically and returns
	// the previous setting (nil when unset). Every change, a clear
	// included, adds one to the key's version.
	PutSetting(ctx context.Context, change SettingChange) (*StoredSetting, error)
	// SettingVersions returns the version of every key changed so far; a
	// key that is not listed has version 0.
	SettingVersions(ctx context.Context) (map[string]int64, error)
}

// settingsCache keeps the resolved settings for settingsCacheTTL.
type settingsCache struct {
	mu     sync.Mutex
	values domain.SettingValues
	loaded time.Time
	valid  bool
	// generation grows on every invalidation; a read that started under an
	// older generation may predate a change and is not cached.
	generation uint64
}

// settingValues returns the effective settings: the stored values over the
// configured defaults (Config.SettingDefaults) over the built-in ones.
func (a *API) settingValues(ctx context.Context) (domain.SettingValues, error) {
	now := a.cfg.Now()
	a.settings.mu.Lock()
	if a.settings.valid && now.Sub(a.settings.loaded) < settingsCacheTTL && !now.Before(a.settings.loaded) {
		values := a.settings.values
		a.settings.mu.Unlock()
		return values, nil
	}
	generation := a.settings.generation
	a.settings.mu.Unlock()
	stored, err := a.store.ListSettings(ctx)
	if err != nil {
		return domain.SettingValues{}, err
	}
	values, err := domain.ResolveSettings(decodeStoredSettings(stored), a.cfg.SettingDefaults)
	if err != nil {
		return domain.SettingValues{}, err
	}
	a.storeSettings(generation, values, now)
	return values, nil
}

// storeSettings caches values read under generation, unless a change
// invalidated the cache since.
func (a *API) storeSettings(generation uint64, values domain.SettingValues, loaded time.Time) {
	a.settings.mu.Lock()
	defer a.settings.mu.Unlock()
	if generation != a.settings.generation {
		return
	}
	a.settings.values, a.settings.loaded, a.settings.valid = values, loaded, true
}

// invalidateSettings drops the cached settings after a change.
func (a *API) invalidateSettings() {
	a.settings.mu.Lock()
	a.settings.valid = false
	a.settings.generation++
	a.settings.mu.Unlock()
}

// decodeStoredSettings decodes stored JSON values; an undecodable value is
// left out (ResolveSettings then uses the default).
func decodeStoredSettings(stored []StoredSetting) map[string]any {
	out := make(map[string]any, len(stored))
	for _, setting := range stored {
		var value any
		if err := json.Unmarshal(setting.Value, &value); err == nil {
			out[setting.Key] = value
		}
	}
	return out
}

// settingItem is one setting as GET /v1/settings returns it.
type settingItem struct {
	Key        string             `json:"key"`
	Type       domain.SettingType `json:"type"`
	Value      any                `json:"value"`
	Default    any                `json:"default"`
	Set        bool               `json:"set"`
	Allowed    []string           `json:"allowed,omitempty"`
	Min        *int               `json:"min,omitempty"`
	Max        *int               `json:"max,omitempty"`
	Capability domain.Capability  `json:"capability"`
	UpdatedBy  string             `json:"updatedBy,omitempty"`
	UpdatedAt  *time.Time         `json:"updatedAt,omitempty"`
	// Version counts the changes of the key, clears included (0 when never
	// changed); PUT takes it as expectedVersion.
	Version     int64  `json:"version"`
	Description string `json:"description"`
}

// settingItems builds the response of every key from the stored rows and
// the key versions.
func (a *API) settingItems(stored []StoredSetting, versions map[string]int64) ([]settingItem, error) {
	values, err := domain.ResolveSettings(decodeStoredSettings(stored), a.cfg.SettingDefaults)
	if err != nil {
		return nil, err
	}
	defaults, err := domain.ResolveSettings(nil, a.cfg.SettingDefaults)
	if err != nil {
		return nil, err
	}
	rows := make(map[string]StoredSetting, len(stored))
	for _, setting := range stored {
		rows[setting.Key] = setting
	}
	defs := domain.SettingDefs()
	items := make([]settingItem, 0, len(defs))
	for _, def := range defs {
		value, set := values.Value(def.Key)
		fallback, _ := defaults.Value(def.Key)
		item := settingItem{
			Key: def.Key, Type: def.Type, Value: value, Default: fallback, Set: set,
			Allowed: def.Allowed, Capability: def.Capability, Description: def.Description,
			Version: versions[def.Key],
		}
		if def.Type == domain.SettingInt {
			item.Min, item.Max = &def.Min, &def.Max
		}
		if row, ok := rows[def.Key]; ok && set {
			item.UpdatedBy = row.UpdatedBy
			if !row.UpdatedAt.IsZero() && row.UpdatedAt.Unix() > 0 {
				at := row.UpdatedAt.UTC()
				item.UpdatedAt = &at
			}
		}
		items = append(items, item)
	}
	return items, nil
}

// readSettingItems reads every key with its stored value and version.
func (a *API) readSettingItems(ctx context.Context) ([]settingItem, error) {
	stored, err := a.store.ListSettings(ctx)
	if err != nil {
		return nil, err
	}
	versions, err := a.store.SettingVersions(ctx)
	if err != nil {
		return nil, err
	}
	return a.settingItems(stored, versions)
}

// listSettings is GET /v1/settings (admins and superadmins).
func (a *API) listSettings(w http.ResponseWriter, r *http.Request) {
	items, err := a.readSettingItems(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// getSetting is GET /v1/settings/{key}; an unknown key is 404.
func (a *API) getSetting(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if _, ok := domain.LookupSetting(key); !ok {
		writeErrorCode(w, http.StatusNotFound, "not_found", "unknown setting")
		return
	}
	a.writeSettingItem(w, r, key)
}

func (a *API) writeSettingItem(w http.ResponseWriter, r *http.Request, key string) {
	item, err := a.readSettingItem(r.Context(), key)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

// readSettingItem is one key of readSettingItems; an unknown key is
// domain.ErrNotFound.
func (a *API) readSettingItem(ctx context.Context, key string) (settingItem, error) {
	items, err := a.readSettingItems(ctx)
	if err != nil {
		return settingItem{}, err
	}
	for _, item := range items {
		if item.Key == key {
			return item, nil
		}
	}
	return settingItem{}, domain.ErrNotFound
}

// putSettingRequest is the PUT /v1/settings/{key} body. A null value clears
// the setting (the default applies again); a missing value is 400.
// ExpectedVersion, when sent, must be the key's current version (the
// version of GET /v1/settings): a different one is 409 conflict with the
// current item in error.details.setting, and nothing changes. Absent, the
// write applies whatever the version (as before 0.34).
type putSettingRequest struct {
	Value           json.RawMessage `json:"value"`
	ExpectedVersion *int64          `json:"expectedVersion,omitempty"`
}

// putSetting is PUT /v1/settings/{key} (settings.manage: superadmin). Every
// change, a clear included, is one audit event with the old and new value.
// An unknown key or a value of the wrong type or range is 400.
func (a *API) putSetting(w http.ResponseWriter, r *http.Request) {
	var body putSettingRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	key := r.PathValue("key")
	def, ok := domain.LookupSetting(key)
	if !ok {
		a.writeError(w, r, domain.NewValidationError("settings.key", "unknown setting "+key))
		return
	}
	if !requireCapability(w, r, def.Capability, "only a superadmin can change server settings") {
		return
	}
	if body.Value == nil {
		a.writeError(w, r, domain.NewValidationError("value", "is required (null clears the setting)"))
		return
	}
	var value json.RawMessage
	if !bytes.Equal(bytes.TrimSpace(body.Value), []byte("null")) {
		normalized, err := normalizeSettingJSON(def, body.Value)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		value = normalized
	}
	if body.ExpectedVersion != nil && *body.ExpectedVersion < 0 {
		a.writeError(w, r, domain.NewValidationError("expectedVersion", "must not be negative"))
		return
	}
	principal, _ := principalFrom(r.Context())
	_, err := a.store.PutSetting(r.Context(), SettingChange{
		Key: key, Value: value, UpdatedBy: principal.User.ID, ExpectedVersion: body.ExpectedVersion,
		Event: SecurityEvent{
			Action: AuditSettingChanged, EntityKind: "setting", EntityID: key,
			Detail: map[string]any{auditDetailClientField: clientIP(r, a.cfg.TrustedProxies)},
		},
	})
	a.invalidateSettings()
	if errors.Is(err, domain.ErrConflict) {
		a.writeSettingConflict(w, r, key)
		return
	}
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.writeSettingItem(w, r, key)
}

// writeSettingConflict answers a stale expectedVersion: 409 conflict with
// the key's current item (value, version, who changed it) in
// error.details.setting.
func (a *API) writeSettingConflict(w http.ResponseWriter, r *http.Request, key string) {
	item, err := a.readSettingItem(r.Context(), key)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusConflict, errorEnvelope{Error: errorBody{
		Code:    "conflict",
		Message: "the setting changed since it was read; reload it and retry with its current version",
		Details: &errorDetails{Setting: &item},
	}})
}

// normalizeSettingJSON validates a JSON value against def and returns its
// canonical JSON.
func normalizeSettingJSON(def domain.SettingDef, raw json.RawMessage) (json.RawMessage, error) {
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, domain.NewValidationError("value", "invalid JSON")
	}
	value, err := def.Normalize(decoded)
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// getPolicy is GET /v1/policy: the capture and reflection values a client
// must apply, for any authenticated caller (viewers and machine tokens
// included). Nothing else from the settings leaves the server here.
func (a *API) getPolicy(w http.ResponseWriter, r *http.Request) {
	values, err := a.settingValues(r.Context())
	if err != nil {
		a.logger.Error("policy read failed", "request_id", requestIDFrom(r.Context()), "error", err)
		writeErrorCode(w, http.StatusServiceUnavailable, settingsUnavailableCode, "the server settings are unavailable")
		return
	}
	writeJSON(w, http.StatusOK, values.Policy())
}

// capturePolicyFromSettings is the capture policy of session uploads: with
// capture.enforce an event above capture.level is refused; a transcript is
// accepted only with capture.transcript_upload and level full. An unreadable
// settings store fails closed (metadata, no transcripts).
func (a *API) capturePolicyFromSettings(r *http.Request) CapturePolicy {
	values, err := a.settingValues(r.Context())
	if err != nil {
		a.logger.Error("capture policy read failed", "request_id", requestIDFrom(r.Context()), "error", err)
		return defaultCapturePolicy
	}
	policy := values.Policy()
	return CapturePolicy{Level: policy.ServerAcceptsLevel(), TranscriptUpload: policy.TranscriptUploadAllowed()}
}

// knowledgeVisibilityDefault is the visibility of a new knowledge record
// when the client names none: the setting visibility.knowledge.
func (a *API) knowledgeVisibilityDefault(ctx context.Context) (domain.Visibility, error) {
	values, err := a.settingValues(ctx)
	if err != nil {
		return "", err
	}
	return domain.Visibility(values.String(domain.SettingVisibilityKnowledge)), nil
}

// sessionVisibilityDefault is the visibility of a new work session that
// names none: the setting visibility.sessions (private or project).
func (a *API) sessionVisibilityDefault(ctx context.Context) (domain.Visibility, error) {
	values, err := a.settingValues(ctx)
	if err != nil {
		return "", err
	}
	return domain.Visibility(values.String(domain.SettingVisibilitySessions)), nil
}
