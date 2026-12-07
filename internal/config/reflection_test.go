package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"gopkg.in/yaml.v3"
)

func intPtr(v int) *int { return &v }

func validProvider() *ReflectionProviderConfig {
	return &ReflectionProviderConfig{
		Kind:    ProviderKindOpenAICompatible,
		BaseURL: "http://127.0.0.1:11434/v1",
		Model:   "local-model",
	}
}

func assertValidationField(t *testing.T, err error, field string) {
	t.Helper()
	var validation *domain.ValidationError
	if !errors.As(err, &validation) || validation.Field != field {
		t.Fatalf("error = %v, want a validation error for %s", err, field)
	}
}

func TestReflectionDefaults(t *testing.T) {
	// Arrange
	var cfg ReflectionConfig

	// Act
	gotMode := cfg.EffectiveMode()
	gotMin := cfg.EffectiveMinToolCalls()
	gotMax := cfg.EffectiveMaxPerSession()
	gotInject := cfg.EffectiveInject()
	gotAuto := cfg.EffectiveAutoAcceptSeen()

	// Assert
	if gotMode != ReflectionModeAgent || gotMin != 10 || gotMax != 5 || gotInject != 5 || gotAuto != 0 {
		t.Fatalf("defaults = %s %d %d %d %d", gotMode, gotMin, gotMax, gotInject, gotAuto)
	}
	if !cfg.IsZero() {
		t.Fatal("an empty block must report IsZero")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("zero block rejected: %v", err)
	}
}

func TestReflectionProviderDefaults(t *testing.T) {
	// Arrange
	var p ReflectionProviderConfig

	// Act
	maxTokens := p.EffectiveMaxInputTokens()
	budget := p.EffectiveDailyBudgetCalls()

	// Assert
	if maxTokens != 24000 || budget != 50 {
		t.Fatalf("provider defaults = %d %d", maxTokens, budget)
	}
}

func TestReflectionBoundsAccepted(t *testing.T) {
	cases := []struct {
		name string
		cfg  ReflectionConfig
	}{
		{name: "min tool calls zero", cfg: ReflectionConfig{MinToolCalls: intPtr(0)}},
		{name: "min tool calls max", cfg: ReflectionConfig{MinToolCalls: intPtr(10000)}},
		{name: "max per session min", cfg: ReflectionConfig{MaxPerSession: intPtr(1)}},
		{name: "max per session max", cfg: ReflectionConfig{MaxPerSession: intPtr(20)}},
		{name: "inject zero shows none", cfg: ReflectionConfig{Inject: intPtr(0)}},
		{name: "inject max", cfg: ReflectionConfig{Inject: intPtr(20)}},
		{name: "auto accept zero", cfg: ReflectionConfig{AutoAcceptSeen: intPtr(0)}},
		{name: "auto accept two", cfg: ReflectionConfig{AutoAcceptSeen: intPtr(2)}},
		{name: "auto accept hundred", cfg: ReflectionConfig{AutoAcceptSeen: intPtr(100)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			err := tc.cfg.Validate()

			// Assert
			if err != nil {
				t.Fatalf("validate: %v", err)
			}
		})
	}
}

func TestReflectionBoundsRejected(t *testing.T) {
	cases := []struct {
		name  string
		cfg   ReflectionConfig
		field string
	}{
		{name: "min tool calls negative", cfg: ReflectionConfig{MinToolCalls: intPtr(-1)}, field: "config.reflection.min_tool_calls"},
		{name: "min tool calls above max", cfg: ReflectionConfig{MinToolCalls: intPtr(10001)}, field: "config.reflection.min_tool_calls"},
		{name: "max per session zero", cfg: ReflectionConfig{MaxPerSession: intPtr(0)}, field: "config.reflection.max_per_session"},
		{name: "max per session above max", cfg: ReflectionConfig{MaxPerSession: intPtr(21)}, field: "config.reflection.max_per_session"},
		{name: "inject negative", cfg: ReflectionConfig{Inject: intPtr(-1)}, field: "config.reflection.inject"},
		{name: "inject above max", cfg: ReflectionConfig{Inject: intPtr(21)}, field: "config.reflection.inject"},
		{name: "auto accept one", cfg: ReflectionConfig{AutoAcceptSeen: intPtr(1)}, field: "config.reflection.auto_accept_seen"},
		{name: "auto accept negative", cfg: ReflectionConfig{AutoAcceptSeen: intPtr(-2)}, field: "config.reflection.auto_accept_seen"},
		{name: "auto accept above max", cfg: ReflectionConfig{AutoAcceptSeen: intPtr(101)}, field: "config.reflection.auto_accept_seen"},
		{name: "unknown mode", cfg: ReflectionConfig{Mode: "verbose"}, field: "config.reflection.mode"},
		{name: "uppercase mode", cfg: ReflectionConfig{Mode: "Agent"}, field: "config.reflection.mode"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			err := tc.cfg.Validate()

			// Assert
			assertValidationField(t, err, tc.field)
		})
	}
}

func TestReflectionProviderBoundsRejected(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(p *ReflectionProviderConfig)
		field string
	}{
		{name: "max input tokens below min", edit: func(p *ReflectionProviderConfig) { p.MaxInputTokens = intPtr(999) },
			field: "config.reflection.provider.max_input_tokens"},
		{name: "max input tokens above max", edit: func(p *ReflectionProviderConfig) { p.MaxInputTokens = intPtr(1000001) },
			field: "config.reflection.provider.max_input_tokens"},
		{name: "daily budget zero", edit: func(p *ReflectionProviderConfig) { p.DailyBudgetCalls = intPtr(0) },
			field: "config.reflection.provider.daily_budget_calls"},
		{name: "daily budget above max", edit: func(p *ReflectionProviderConfig) { p.DailyBudgetCalls = intPtr(10001) },
			field: "config.reflection.provider.daily_budget_calls"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			cfg := ReflectionConfig{Mode: ReflectionModeWorker, Provider: validProvider()}
			tc.edit(cfg.Provider)

			// Act
			err := cfg.Validate()

			// Assert
			assertValidationField(t, err, tc.field)
		})
	}
	// Boundaries are accepted.
	for _, value := range []int{1000, 1000000} {
		cfg := ReflectionConfig{Mode: ReflectionModeWorker, Provider: validProvider()}
		cfg.Provider.MaxInputTokens = intPtr(value)
		if err := cfg.Validate(); err != nil {
			t.Fatalf("max_input_tokens %d rejected: %v", value, err)
		}
	}
}

func TestReflectionModeProviderRequirement(t *testing.T) {
	cases := []struct {
		name     string
		mode     ReflectionMode
		provider *ReflectionProviderConfig
		wantErr  bool
	}{
		{name: "off without provider", mode: ReflectionModeOff},
		{name: "agent without provider", mode: ReflectionModeAgent},
		{name: "empty mode without provider", mode: ""},
		{name: "off with provider", mode: ReflectionModeOff, provider: validProvider()},
		{name: "agent with provider", mode: ReflectionModeAgent, provider: validProvider()},
		{name: "worker without provider", mode: ReflectionModeWorker, wantErr: true},
		{name: "both without provider", mode: ReflectionModeBoth, wantErr: true},
		{name: "worker with provider", mode: ReflectionModeWorker, provider: validProvider()},
		{name: "both with provider", mode: ReflectionModeBoth, provider: validProvider()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			cfg := ReflectionConfig{Mode: tc.mode, Provider: tc.provider}

			// Act
			err := cfg.Validate()

			// Assert
			if tc.wantErr {
				assertValidationField(t, err, "config.reflection.provider")
				return
			}
			if err != nil {
				t.Fatalf("validate: %v", err)
			}
		})
	}
}

func TestReflectionProviderRequiredFields(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(p *ReflectionProviderConfig)
		field string
	}{
		{name: "kind missing", edit: func(p *ReflectionProviderConfig) { p.Kind = "" }, field: "config.reflection.provider.kind"},
		{name: "kind unknown", edit: func(p *ReflectionProviderConfig) { p.Kind = "gemini" }, field: "config.reflection.provider.kind"},
		{name: "base url missing", edit: func(p *ReflectionProviderConfig) { p.BaseURL = "" }, field: "config.reflection.provider.base_url"},
		{name: "model missing", edit: func(p *ReflectionProviderConfig) { p.Model = "" }, field: "config.reflection.provider.model"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			cfg := ReflectionConfig{Mode: ReflectionModeWorker, Provider: validProvider()}
			tc.edit(cfg.Provider)

			// Act
			err := cfg.Validate()

			// Assert
			assertValidationField(t, err, tc.field)
		})
	}
}

func TestReflectionKindAnthropic(t *testing.T) {
	// Arrange
	p := validProvider()
	p.Kind = ProviderKindAnthropic
	p.BaseURL = "http://127.0.0.1:9000"
	cfg := ReflectionConfig{Mode: ReflectionModeBoth, Provider: p}

	// Act
	err := cfg.Validate()

	// Assert
	if err != nil {
		t.Fatalf("anthropic kind rejected: %v", err)
	}
}

func TestReflectionBaseURL(t *testing.T) {
	cases := []struct {
		name        string
		baseURL     string
		allowRemote bool
		field       string // empty means accepted
	}{
		{name: "ipv4 loopback http", baseURL: "http://127.0.0.1:11434/v1"},
		{name: "localhost http", baseURL: "http://localhost:8080"},
		{name: "ipv6 loopback", baseURL: "http://[::1]:8080/v1"},
		{name: "loopback range", baseURL: "http://127.10.0.2:8080"},
		{name: "remote without allow", baseURL: "https://llm.example.com/v1", field: "config.reflection.provider.base_url"},
		{name: "remote with allow", baseURL: "https://llm.example.com/v1", allowRemote: true},
		{name: "remote http with allow", baseURL: "http://llm.example.com/v1", allowRemote: true, field: "config.reflection.provider.base_url"},
		{name: "userinfo", baseURL: "http://user:hunter2@127.0.0.1/", field: "config.reflection.provider.base_url"},
		{name: "query", baseURL: "http://127.0.0.1/v1?key=1", field: "config.reflection.provider.base_url"},
		{name: "fragment", baseURL: "http://127.0.0.1/v1#frag", field: "config.reflection.provider.base_url"},
		{name: "no scheme", baseURL: "127.0.0.1:11434", field: "config.reflection.provider.base_url"},
		{name: "ftp scheme", baseURL: "ftp://127.0.0.1/", field: "config.reflection.provider.base_url"},
		{name: "relative", baseURL: "/v1", field: "config.reflection.provider.base_url"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := validProvider()
			p.BaseURL = tc.baseURL
			p.AllowRemote = tc.allowRemote
			cfg := ReflectionConfig{Mode: ReflectionModeWorker, Provider: p}

			// Act
			err := cfg.Validate()

			// Assert
			if tc.field == "" {
				if err != nil {
					t.Fatalf("validate: %v", err)
				}
				return
			}
			assertValidationField(t, err, tc.field)
			if strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("error echoes credentials: %v", err)
			}
		})
	}
}

func TestReflectionProviderIsRemote(t *testing.T) {
	cases := []struct {
		baseURL string
		want    bool
	}{
		{baseURL: "http://127.0.0.1:11434/v1", want: false},
		{baseURL: "http://localhost:8080", want: false},
		{baseURL: "http://[::1]:8080", want: false},
		{baseURL: "https://llm.example.com/v1", want: true},
		{baseURL: "", want: true},
		{baseURL: "http://[::1", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.baseURL, func(t *testing.T) {
			// Arrange
			p := ReflectionProviderConfig{BaseURL: tc.baseURL}

			// Act
			got := p.IsRemote()

			// Assert
			if got != tc.want {
				t.Fatalf("IsRemote(%q) = %v, want %v", tc.baseURL, got, tc.want)
			}
		})
	}
}

func TestReflectionAPIKey(t *testing.T) {
	const literal = "sk-live-abc123"
	cases := []struct {
		name   string
		apiKey string
		field  string
	}{
		{name: "empty", apiKey: ""},
		{name: "keychain reference", apiKey: SecretReferenceKeychain},
		{name: "literal secret", apiKey: literal, field: "config.reflection.provider.api_key"},
		{name: "keychain with suffix", apiKey: "$keychain/other", field: "config.reflection.provider.api_key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := validProvider()
			p.APIKey = tc.apiKey
			cfg := ReflectionConfig{Mode: ReflectionModeWorker, Provider: p}

			// Act
			err := cfg.Validate()

			// Assert
			if tc.field == "" {
				if err != nil {
					t.Fatalf("validate: %v", err)
				}
				return
			}
			assertValidationField(t, err, tc.field)
			if strings.Contains(err.Error(), literal) {
				t.Fatalf("error echoes the secret: %v", err)
			}
		})
	}
}

func TestReflectionModel(t *testing.T) {
	cases := []struct {
		name  string
		model string
		field string
	}{
		{name: "one character", model: "m"},
		{name: "200 characters", model: strings.Repeat("m", 200)},
		{name: "200 runes", model: strings.Repeat("é", 200)},
		{name: "201 characters", model: strings.Repeat("m", 201), field: "config.reflection.provider.model"},
		{name: "control character", model: "model\x07", field: "config.reflection.provider.model"},
		{name: "newline", model: "model\nx", field: "config.reflection.provider.model"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := validProvider()
			p.Model = tc.model
			cfg := ReflectionConfig{Mode: ReflectionModeWorker, Provider: p}

			// Act
			err := cfg.Validate()

			// Assert
			if tc.field == "" {
				if err != nil {
					t.Fatalf("validate: %v", err)
				}
				return
			}
			assertValidationField(t, err, tc.field)
		})
	}
}

func TestReflectionBlockOmittedWhenUnset(t *testing.T) {
	raw, err := yaml.Marshal(Default())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), "reflection:") {
		t.Fatalf("unset reflection block was written:\n%s", raw)
	}
}

func TestBrainConfigValidateChecksReflection(t *testing.T) {
	// Arrange
	cfg := Default()
	cfg.DataDir = "data"
	cfg.Reflection.Mode = "verbose"

	// Act
	err := cfg.Validate()

	// Assert
	assertValidationField(t, err, "config.reflection.mode")
}

func TestReflectionYAMLRoundTrip(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	path := filepath.Join(dir, "brain.yaml")
	raw := "mode: local\ndata_dir: data\nreflection:\n  mode: both\n  min_tool_calls: 0\n" +
		"  max_per_session: 3\n  inject: 0\n  auto_accept_seen: 3\n  unknown_key: 7\n" +
		"  provider:\n    kind: anthropic\n    base_url: https://llm.example.com/v1\n" +
		"    model: remote-model\n    api_key: $keychain\n    max_input_tokens: 4000\n" +
		"    daily_budget_calls: 9\n    allow_remote: true\n"
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	// Act
	cfg, err := Load(path)

	// Assert
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	r := cfg.Reflection
	if r.EffectiveMode() != ReflectionModeBoth || r.EffectiveMinToolCalls() != 0 ||
		r.EffectiveMaxPerSession() != 3 || r.EffectiveInject() != 0 || r.EffectiveAutoAcceptSeen() != 3 {
		t.Fatalf("effective reflection = %+v", r)
	}
	p := r.Provider
	if p == nil || p.Kind != ProviderKindAnthropic || p.Model != "remote-model" || !p.AllowRemote ||
		p.EffectiveMaxInputTokens() != 4000 || p.EffectiveDailyBudgetCalls() != 9 || !p.IsRemote() {
		t.Fatalf("effective provider = %+v", p)
	}
}

func TestReflectionYAMLDefaultsWhenOmitted(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "brain.yaml")
	if err := os.WriteFile(path, []byte("mode: local\ndata_dir: data\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	// Act
	cfg, err := Load(path)

	// Assert
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !cfg.Reflection.IsZero() || cfg.Reflection.EffectiveMode() != ReflectionModeAgent {
		t.Fatalf("omitted block = %+v", cfg.Reflection)
	}
}
