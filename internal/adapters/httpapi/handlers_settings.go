package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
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
}

// SettingsStore persists server settings (migration 0016). It stores what an
// operator set; keys and values are validated by the HTTP layer.
type SettingsStore interface {
	// ListSettings returns every stored setting.
	ListSettings(ctx context.Context) ([]StoredSetting, error)
	// PutSetting applies change and its audit event atomically and returns
	// the previous setting (nil when unset).
	PutSetting(ctx context.Context, change SettingChange) (*StoredSetting, error)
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
	Key         string             `json:"key"`
	Type        domain.SettingType `json:"type"`
	Value       any                `json:"value"`
	Default     any                `json:"default"`
	Set         bool               `json:"set"`
	Allowed     []string           `json:"allowed,omitempty"`
	Min         *int               `json:"min,omitempty"`
	Max         *int               `json:"max,omitempty"`
	Capability  domain.Capability  `json:"capability"`
	UpdatedBy   string             `json:"updatedBy,omitempty"`
	UpdatedAt   *time.Time         `json:"updatedAt,omitempty"`
	Description string             `json:"description"`
}

// settingItems builds the response of every key from the stored rows.
func (a *API) settingItems(stored []StoredSetting) ([]settingItem, error) {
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

// listSettings is GET /v1/settings (admins and superadmins).
func (a *API) listSettings(w http.ResponseWriter, r *http.Request) {
	stored, err := a.store.ListSettings(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	items, err := a.settingItems(stored)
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
	stored, err := a.store.ListSettings(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	items, err := a.settingItems(stored)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	for _, item := range items {
		if item.Key == key {
			writeJSON(w, http.StatusOK, item)
			return
		}
	}
	writeErrorCode(w, http.StatusNotFound, "not_found", "unknown setting")
}

// putSettingRequest is the PUT /v1/settings/{key} body. A null value clears
// the setting (the default applies again); a missing value is 400.
type putSettingRequest struct {
	Value json.RawMessage `json:"value"`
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
	principal, _ := principalFrom(r.Context())
	_, err := a.store.PutSetting(r.Context(), SettingChange{
		Key: key, Value: value, UpdatedBy: principal.User.ID,
		Event: SecurityEvent{
			Action: AuditSettingChanged, EntityKind: "setting", EntityID: key,
			Detail: map[string]any{auditDetailClientField: clientIP(r, a.cfg.TrustedProxies)},
		},
	})
	a.invalidateSettings()
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.writeSettingItem(w, r, key)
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
