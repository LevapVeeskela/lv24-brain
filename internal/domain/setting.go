package domain

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Server settings (S4 §7): a closed, typed set of keys an operator changes at
// runtime. settingDefs is the single table the server, the API and the docs
// read; a key that is not in it does not exist. Environment variables keep
// the secrets and the boot-time values.

// SettingType is the value type of one setting.
type SettingType string

const (
	// SettingEnum is a string from SettingDef.Allowed.
	SettingEnum SettingType = "enum"
	// SettingBool is true or false.
	SettingBool SettingType = "bool"
	// SettingInt is a whole number within SettingDef.Min and SettingDef.Max.
	SettingInt SettingType = "int"
)

// Setting keys.
const (
	SettingVisibilitySessions      = "visibility.sessions"
	SettingVisibilityTakeaways     = "visibility.takeaways"
	SettingVisibilityKnowledge     = "visibility.knowledge"
	SettingCaptureLevel            = "capture.level"
	SettingCaptureEnforce          = "capture.enforce"
	SettingCaptureTranscript       = "capture.transcript_upload"
	SettingReflectionMode          = "reflection.mode"
	SettingReflectionWorker        = "reflection.worker"
	SettingRetentionAuditDays      = "retention.audit_days"
	SettingRetentionRevisionDays   = "retention.revisions_days"
	SettingRetentionEventDays      = "retention.session_events_days"
	SettingRetentionTranscriptDays = "retention.transcripts_days"
	SettingDatasetsEnabled         = "datasets.enabled"
	SettingDatasetsUserConsent     = "datasets.require_user_consent"
	SettingDatasetsRetentionDays   = "datasets.retention_days"
	SettingAuditAdminReads         = "access.audit_admin_reads"
	SettingRequireReason           = "access.require_reason"
)

// Retention bounds of the retention.* keys, in days (the same range the
// BRAIN_*_RETENTION environment variables accept).
const (
	minRetentionDays = 1
	maxRetentionDays = 3650
)

// SettingDef defines one setting key.
type SettingDef struct {
	Key  string
	Type SettingType
	// Default is the built-in value: string (enum), bool or int.
	Default any
	// Allowed lists the values of an enum.
	Allowed []string
	// Min and Max bound an int.
	Min, Max int
	// DefaultMin, when set, is the lowest configured default (an environment
	// value passed to ResolveSettings) an int accepts; it may sit below Min,
	// the floor of a value written through the API.
	DefaultMin int
	// Capability is what a caller needs to change the key.
	Capability Capability
	// Consumer names what reads the key today; empty means stored and
	// validated only (its consumer comes with a later package).
	Consumer    string
	Description string
}

var captureLevelValues = []string{
	string(CaptureOff), string(CaptureMetadata), string(CapturePrompts), string(CaptureExcerpt), string(CaptureFull),
}

// ReflectionModes are the values of reflection.mode (S2): the calling agent
// reflects, a background worker does, both, or nothing.
var reflectionModes = []string{"off", "agent", "worker", "both"}

// minAuditRetentionDays is the floor of retention.audit_days written through
// the API, so an account with the settings capability cannot erase the audit
// trail of its own actions quickly. BRAIN_AUDIT_RETENTION, which needs host
// access, keeps its own bound.
const minAuditRetentionDays = 30

func auditRetentionDef() SettingDef {
	def := retentionDef(SettingRetentionAuditDays, 180, "retention job: audit_events, access_audit",
		"days audit events and access-audit rows are kept (at least 30 through the API); replaces BRAIN_AUDIT_RETENTION when set")
	def.Min, def.DefaultMin = minAuditRetentionDays, minRetentionDays
	return def
}

func retentionDef(key string, days int, consumer, description string) SettingDef {
	return SettingDef{
		Key: key, Type: SettingInt, Default: days, Min: minRetentionDays, Max: maxRetentionDays,
		Capability: CapManageSettings, Consumer: consumer, Description: description,
	}
}

// settingDefs is the S4 §7 table plus access.require_reason (§9).
var settingDefs = []SettingDef{
	{Key: SettingVisibilitySessions, Type: SettingEnum, Default: string(VisibilityPrivate),
		Allowed: []string{string(VisibilityPrivate), string(VisibilityProject)}, Capability: CapManageSettings,
		Consumer: "PUT /v1/sessions/{id} (new sessions)", Description: "visibility of a new work session; never org"},
	{Key: SettingVisibilityTakeaways, Type: SettingEnum, Default: string(VisibilityPrivate),
		Allowed: visibilityValues(), Capability: CapManageSettings,
		Consumer: "POST /v1/takeaways (new takeaways)", Description: "visibility of a new takeaway"},
	{Key: SettingVisibilityKnowledge, Type: SettingEnum, Default: string(VisibilityProject),
		Allowed: visibilityValues(), Capability: CapManageSettings,
		Consumer: "record creates without a visibility", Description: "visibility of a new note, decision, attempt or handoff"},
	{Key: SettingCaptureLevel, Type: SettingEnum, Default: string(CaptureMetadata),
		Allowed: captureLevelValues, Capability: CapManageSettings,
		Consumer: "GET /v1/policy; session event uploads", Description: "capture level for clients"},
	{Key: SettingCaptureEnforce, Type: SettingBool, Default: true, Capability: CapManageSettings,
		Consumer: "session event uploads", Description: "refuse uploaded events above capture.level"},
	{Key: SettingCaptureTranscript, Type: SettingBool, Default: false, Capability: CapManageSettings,
		Consumer: "POST /v1/sessions/{id}/transcript", Description: "accept full transcripts (needs capture.level full)"},
	{Key: SettingReflectionMode, Type: SettingEnum, Default: "agent", Allowed: reflectionModes,
		Capability: CapManageSettings, Consumer: "GET /v1/policy", Description: "which paths produce takeaways"},
	{Key: SettingReflectionWorker, Type: SettingBool, Default: false, Capability: CapManageSettings,
		Description: "run the reflection worker inside the server"},
	auditRetentionDef(),
	retentionDef(SettingRetentionRevisionDays, 90, "retention job: revisions",
		"days unreferenced revisions are kept; replaces BRAIN_REVISION_RETENTION when set"),
	retentionDef(SettingRetentionEventDays, 90, "", "days session events are kept"),
	retentionDef(SettingRetentionTranscriptDays, 30, "", "days session transcripts are kept"),
	{Key: SettingDatasetsEnabled, Type: SettingBool, Default: false, Capability: CapManageSettings,
		Consumer: "POST /v1/datasets", Description: "allow dataset jobs on the server"},
	{Key: SettingDatasetsUserConsent, Type: SettingBool, Default: true, Capability: CapManageSettings,
		Consumer: "dataset jobs (scope=org)", Description: "dataset jobs need each user's consent"},
	retentionDef(SettingDatasetsRetentionDays, 7, "dataset jobs: expiry of a new job",
		"days a dataset job and its files are kept (S6 §8)"),
	{Key: SettingAuditAdminReads, Type: SettingBool, Default: true, Capability: CapManageSettings,
		Consumer: "access audit of admin reads", Description: "record admin reads of other users' private data"},
	{Key: SettingRequireReason, Type: SettingBool, Default: false, Capability: CapManageSettings,
		Consumer: "access audit of admin reads", Description: "admin detail reads of private data need X-Access-Reason"},
}

func visibilityValues() []string {
	return []string{string(VisibilityPrivate), string(VisibilityProject), string(VisibilityOrg)}
}

// SettingDefs returns every setting definition in table order.
func SettingDefs() []SettingDef {
	out := make([]SettingDef, len(settingDefs))
	for i, def := range settingDefs {
		def.Allowed = slices.Clone(def.Allowed)
		out[i] = def
	}
	return out
}

// LookupSetting returns the definition of key.
func LookupSetting(key string) (SettingDef, bool) {
	for _, def := range settingDefs {
		if def.Key == key {
			def.Allowed = slices.Clone(def.Allowed)
			return def, true
		}
	}
	return SettingDef{}, false
}

// Normalize checks value against the definition and returns it as string
// (enum), bool or int. It accepts what a JSON decoder produces (float64 for
// numbers) and Go ints. The error names the key.
func (d SettingDef) Normalize(value any) (any, error) {
	field := "settings." + d.Key
	switch d.Type {
	case SettingEnum:
		text, ok := value.(string)
		if !ok {
			return nil, NewValidationError(field, "must be a string, one of "+strings.Join(d.Allowed, ", "))
		}
		if !slices.Contains(d.Allowed, text) {
			return nil, NewValidationError(field, fmt.Sprintf("must be one of %s, got %q", strings.Join(d.Allowed, ", "), text))
		}
		return text, nil
	case SettingBool:
		flag, ok := value.(bool)
		if !ok {
			return nil, NewValidationError(field, "must be true or false")
		}
		return flag, nil
	case SettingInt:
		number, ok := settingInt(value)
		if !ok {
			return nil, NewValidationError(field, "must be a whole number")
		}
		if number < d.Min || number > d.Max {
			return nil, NewValidationError(field, "must be between "+strconv.Itoa(d.Min)+" and "+strconv.Itoa(d.Max))
		}
		return number, nil
	default:
		return nil, NewValidationError(field, "has an unknown type")
	}
}

func settingInt(value any) (int, bool) {
	switch v := value.(type) {
	case int:
		return v, true
	case int64:
		if v < math.MinInt32 || v > math.MaxInt32 {
			return 0, false
		}
		return int(v), true
	case float64:
		if v != math.Trunc(v) || v < math.MinInt32 || v > math.MaxInt32 {
			return 0, false
		}
		return int(v), true
	default:
		return 0, false
	}
}

// SettingValues holds the effective value of every key: the stored value
// where one is set, the default otherwise. Build it with ResolveSettings.
type SettingValues struct {
	values map[string]any
	set    map[string]bool
}

// ResolveSettings combines stored values with the defaults. overrides
// replaces built-in defaults (the server passes the environment values of
// the retention keys); stored replaces both. Unknown keys and invalid values
// in stored are ignored, so a row written by a newer engine never breaks an
// older one; invalid overrides are an error.
func ResolveSettings(stored, overrides map[string]any) (SettingValues, error) {
	out := SettingValues{values: make(map[string]any, len(settingDefs)), set: map[string]bool{}}
	for _, def := range settingDefs {
		out.values[def.Key] = def.Default
		if raw, ok := overrides[def.Key]; ok {
			value, err := def.defaultBounds().Normalize(raw)
			if err != nil {
				return SettingValues{}, err
			}
			out.values[def.Key] = value
		}
		if raw, ok := stored[def.Key]; ok {
			if value, err := def.Normalize(raw); err == nil {
				out.values[def.Key] = value
				out.set[def.Key] = true
			}
		}
	}
	for key := range overrides {
		if _, ok := LookupSetting(key); !ok {
			return SettingValues{}, NewValidationError("settings."+key, "is not a setting")
		}
	}
	return out, nil
}

// defaultBounds is d with Min lowered to DefaultMin, for configured defaults.
func (d SettingDef) defaultBounds() SettingDef {
	if d.DefaultMin != 0 {
		d.Min = d.DefaultMin
	}
	return d
}

// DefaultSettingValues is ResolveSettings with nothing stored.
func DefaultSettingValues() SettingValues {
	values, _ := ResolveSettings(nil, nil)
	return values
}

// Value returns the effective value of key and whether key was stored.
func (v SettingValues) Value(key string) (any, bool) {
	if v.values == nil {
		v = DefaultSettingValues()
	}
	return v.values[key], v.set[key]
}

// String returns an enum value ("" for an unknown key).
func (v SettingValues) String(key string) string {
	value, _ := v.Value(key)
	text, _ := value.(string)
	return text
}

// Bool returns a bool value (false for an unknown key).
func (v SettingValues) Bool(key string) bool {
	value, _ := v.Value(key)
	flag, _ := value.(bool)
	return flag
}

// Int returns an int value (0 for an unknown key).
func (v SettingValues) Int(key string) int {
	value, _ := v.Value(key)
	number, _ := value.(int)
	return number
}

// Policy returns what clients must apply (GET /v1/policy).
func (v SettingValues) Policy() ServerPolicy {
	return ServerPolicy{
		Capture: CapturePolicySettings{
			Level:            CaptureLevel(v.String(SettingCaptureLevel)),
			Enforce:          v.Bool(SettingCaptureEnforce),
			TranscriptUpload: v.Bool(SettingCaptureTranscript),
		},
		Reflection: ReflectionPolicySettings{Mode: v.String(SettingReflectionMode)},
	}
}

// ServerPolicy is the capture and reflection policy a server publishes to
// its clients (S4 §7, GET /v1/policy). It carries no secrets.
type ServerPolicy struct {
	Capture    CapturePolicySettings    `json:"capture"`
	Reflection ReflectionPolicySettings `json:"reflection"`
}

// CapturePolicySettings is the capture part of ServerPolicy.
type CapturePolicySettings struct {
	Level            CaptureLevel `json:"level"`
	Enforce          bool         `json:"enforce"`
	TranscriptUpload bool         `json:"transcriptUpload"`
}

// ReflectionPolicySettings is the reflection part of ServerPolicy.
type ReflectionPolicySettings struct {
	Mode string `json:"mode"`
}

// FallbackPolicy is what a server-mode client applies when no policy is
// available (offline, unauthorised, an older server): metadata, no
// transcripts.
func FallbackPolicy() ServerPolicy {
	return ServerPolicy{
		Capture:    CapturePolicySettings{Level: CaptureMetadata, Enforce: true},
		Reflection: ReflectionPolicySettings{Mode: "agent"},
	}
}

// Validate checks a policy received from a server.
func (p ServerPolicy) Validate() error {
	if !p.Capture.Level.Valid() {
		return NewValidationError("policy.capture.level", fmt.Sprintf("unknown level %q", p.Capture.Level))
	}
	if !slices.Contains(reflectionModes, p.Reflection.Mode) {
		return NewValidationError("policy.reflection.mode", fmt.Sprintf("unknown mode %q", p.Reflection.Mode))
	}
	return nil
}

// TranscriptUploadAllowed reports whether a full transcript may be uploaded:
// the server accepts transcripts and the policy level is full.
func (p ServerPolicy) TranscriptUploadAllowed() bool {
	return p.Capture.TranscriptUpload && p.Capture.Level == CaptureFull
}

// ClientCaptureLevel is the capture level a server-mode client applies under
// a policy it received from its server: the policy level when the policy is
// enforced, the local level otherwise (the server does not bind). An invalid
// policy level falls back to NoPolicyCaptureLevel.
func (p ServerPolicy) ClientCaptureLevel(local CaptureLevel) CaptureLevel {
	if !p.Capture.Level.Valid() {
		return NoPolicyCaptureLevel(local)
	}
	if p.Capture.Enforce {
		return p.Capture.Level
	}
	return local
}

// NoPolicyCaptureLevel is the capture level of a server-mode client without
// a policy from its server (offline, 401, an older server, first run): the
// lower of the local level and metadata. A local off stays off; nothing is
// ever recorded above what the user configured.
func NoPolicyCaptureLevel(local CaptureLevel) CaptureLevel {
	if !local.Valid() || captureRank(local) == 0 {
		return CaptureOff
	}
	return CaptureMetadata
}

// ServerAcceptsLevel is the most an uploaded event may carry under the
// policy: the policy level when enforced, any level otherwise.
func (p ServerPolicy) ServerAcceptsLevel() CaptureLevel {
	if p.Capture.Enforce {
		return p.Capture.Level
	}
	return CaptureFull
}
