package domain

import (
	"encoding/json"
	"errors"
	"testing"
)

// The settings table (S4 §7).

func TestSettingDefsAreClosedAndValid(t *testing.T) {
	want := []string{
		SettingVisibilitySessions, SettingVisibilityTakeaways, SettingVisibilityKnowledge,
		SettingCaptureLevel, SettingCaptureEnforce, SettingCaptureTranscript,
		SettingReflectionMode, SettingReflectionWorker,
		SettingRetentionAuditDays, SettingRetentionRevisionDays, SettingRetentionEventDays, SettingRetentionTranscriptDays,
		SettingDatasetsEnabled, SettingDatasetsUserConsent, SettingDatasetsRetentionDays, SettingAuditAdminReads, SettingRequireReason,
	}
	defs := SettingDefs()
	if len(defs) != len(want) {
		t.Fatalf("defs = %d, want %d", len(defs), len(want))
	}
	for _, key := range want {
		def, ok := LookupSetting(key)
		if !ok {
			t.Fatalf("%s missing", key)
		}
		if _, err := def.Normalize(def.Default); err != nil {
			t.Fatalf("%s default %v invalid: %v", key, def.Default, err)
		}
		if def.Capability != CapManageSettings {
			t.Fatalf("%s capability = %s", key, def.Capability)
		}
	}
	if _, ok := LookupSetting("no.such.key"); ok {
		t.Fatal("unknown key found")
	}
}

func TestSettingNormalize(t *testing.T) {
	level, _ := LookupSetting(SettingCaptureLevel)
	days, _ := LookupSetting(SettingRetentionAuditDays)
	enforce, _ := LookupSetting(SettingCaptureEnforce)
	sessions, _ := LookupSetting(SettingVisibilitySessions)
	cases := []struct {
		name  string
		def   SettingDef
		value any
		want  any
		ok    bool
	}{
		{"enum", level, "full", "full", true},
		{"enum unknown", level, "everything", nil, false},
		{"enum wrong type", level, 3.0, nil, false},
		{"session org", sessions, "org", nil, false},
		{"bool", enforce, false, false, true},
		{"bool as string", enforce, "false", nil, false},
		{"int from JSON", days, 30.0, 30, true},
		{"int fraction", days, 30.5, nil, false},
		{"int below range", days, 0.0, nil, false},
		{"int above range", days, 3651.0, nil, false},
		{"int native", days, 90, 90, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.def.Normalize(tc.value)
			if tc.ok != (err == nil) {
				t.Fatalf("Normalize(%v) err = %v", tc.value, err)
			}
			if err != nil && !errors.Is(err, ErrValidation) {
				t.Fatalf("error %v is not a validation error", err)
			}
			if tc.ok && got != tc.want {
				t.Fatalf("Normalize(%v) = %v (%T), want %v", tc.value, got, got, tc.want)
			}
		})
	}
}

func TestResolveSettings(t *testing.T) {
	// Stored over overrides over defaults; an invalid stored value is ignored.
	values, err := ResolveSettings(
		map[string]any{SettingCaptureLevel: "prompts", SettingRetentionRevisionDays: "bad", "gone.key": true},
		map[string]any{SettingRetentionRevisionDays: 45, SettingRetentionAuditDays: 60},
	)
	if err != nil {
		t.Fatal(err)
	}
	if values.String(SettingCaptureLevel) != "prompts" || values.Int(SettingRetentionRevisionDays) != 45 ||
		values.Int(SettingRetentionAuditDays) != 60 || !values.Bool(SettingCaptureEnforce) {
		t.Fatalf("values = %+v", values)
	}
	if _, set := values.Value(SettingCaptureLevel); !set {
		t.Fatal("stored key not set")
	}
	if _, set := values.Value(SettingRetentionAuditDays); set {
		t.Fatal("override counted as set")
	}
	if _, err := ResolveSettings(nil, map[string]any{"no.such.key": 1}); err == nil {
		t.Fatal("unknown override accepted")
	}
	if _, err := ResolveSettings(nil, map[string]any{SettingCaptureLevel: "bad"}); err == nil {
		t.Fatal("invalid override accepted")
	}
}

func TestServerPolicyRules(t *testing.T) {
	policy := DefaultSettingValues().Policy()
	if policy != FallbackPolicy() {
		t.Fatalf("default policy %+v != fallback %+v", policy, FallbackPolicy())
	}
	if policy.TranscriptUploadAllowed() || policy.ServerAcceptsLevel() != CaptureMetadata {
		t.Fatalf("default = %+v", policy)
	}
	full := ServerPolicy{Capture: CapturePolicySettings{Level: CaptureFull, Enforce: true, TranscriptUpload: true}, Reflection: ReflectionPolicySettings{Mode: "agent"}}
	if !full.TranscriptUploadAllowed() {
		t.Fatal("transcripts at full refused")
	}
	excerpt := full
	excerpt.Capture.Level = CaptureExcerpt
	if excerpt.TranscriptUploadAllowed() {
		t.Fatal("transcripts below full allowed")
	}
	loose := full
	loose.Capture.Enforce = false
	loose.Capture.Level = CaptureMetadata
	if loose.ServerAcceptsLevel() != CaptureFull {
		t.Fatal("enforce off still limits the server")
	}
	// The client applies the server level; a local off only without enforce.
	if got := full.ClientCaptureLevel(CaptureOff); got != CaptureFull {
		t.Fatalf("enforced client level = %s", got)
	}
	if got := loose.ClientCaptureLevel(CaptureOff); got != CaptureOff {
		t.Fatalf("unenforced local off = %s", got)
	}
	// Without enforce the server does not bind: the local level applies.
	if got := loose.ClientCaptureLevel(CapturePrompts); got != CapturePrompts {
		t.Fatalf("unenforced local prompts = %s", got)
	}
	// Without a policy the client never records above its local level nor
	// above metadata.
	for local, want := range map[CaptureLevel]CaptureLevel{
		CaptureOff: CaptureOff, CaptureMetadata: CaptureMetadata, CapturePrompts: CaptureMetadata,
		CaptureExcerpt: CaptureMetadata, CaptureFull: CaptureMetadata, "bogus": CaptureOff, "": CaptureOff,
	} {
		if got := NoPolicyCaptureLevel(local); got != want {
			t.Fatalf("no policy, local %q = %s, want %s", local, got, want)
		}
	}
	raw, err := json.Marshal(full)
	if err != nil || string(raw) != `{"capture":{"level":"full","enforce":true,"transcriptUpload":true},"reflection":{"mode":"agent"}}` {
		t.Fatalf("json = %s, %v", raw, err)
	}
	bad := full
	bad.Capture.Level = "loud"
	if bad.Validate() == nil {
		t.Fatal("invalid policy validated")
	}
}
