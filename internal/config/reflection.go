package config

import (
	"fmt"
	"net"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// ReflectionMode selects which paths produce takeaways from a session.
type ReflectionMode string

const (
	ReflectionModeOff    ReflectionMode = "off"
	ReflectionModeAgent  ReflectionMode = "agent"
	ReflectionModeWorker ReflectionMode = "worker"
	ReflectionModeBoth   ReflectionMode = "both"
)

// DefaultReflectionMode lets the calling agent reflect; no provider is needed.
const DefaultReflectionMode = ReflectionModeAgent

// ProviderKind is the wire protocol of the reflection worker's LLM endpoint.
type ProviderKind string

const (
	ProviderKindOpenAICompatible ProviderKind = "openai-compatible"
	ProviderKindAnthropic        ProviderKind = "anthropic"
)

// SecretReferenceKeychain is the only secret reference accepted in brain.yaml.
// It names an entry of the secret store (BRAIN_SECRET_* or the OS store); the
// value itself is never written to the file.
const SecretReferenceKeychain = "$keychain"

// Defaults of the reflection block, applied when a key is omitted.
const (
	DefaultReflectionMinToolCalls     = 10
	DefaultReflectionMaxPerSession    = 5
	DefaultReflectionInject           = 5
	DefaultReflectionAutoAcceptSeen   = 0
	DefaultReflectionMaxInputTokens   = 24000
	DefaultReflectionDailyBudgetCalls = 50
)

// Allowed ranges of the reflection block, inclusive.
const (
	minReflectionMinToolCalls = 0
	maxReflectionMinToolCalls = 10000
	minReflectionPerSession   = 1
	maxReflectionPerSession   = 20
	minReflectionInject       = 0
	maxReflectionInject       = 20
	minReflectionAutoAccept   = 2
	maxReflectionAutoAccept   = 100
	minReflectionInputTokens  = 1000
	maxReflectionInputTokens  = 1000000
	minReflectionBudgetCalls  = 1
	maxReflectionBudgetCalls  = 10000
	maxReflectionModelRunes   = 200
)

// ReflectionConfig is the `reflection` block of brain.yaml: how a finished
// session is reflected into takeaways. Omitted keys select the defaults.
// Integer keys are pointers so an explicit value is range-checked even when
// it equals zero.
type ReflectionConfig struct {
	// Mode is off, agent, worker or both. Empty selects DefaultReflectionMode.
	Mode ReflectionMode `yaml:"mode,omitempty"`
	// MinToolCalls is the tool-call count below which a session is not
	// reflected. Nil selects DefaultReflectionMinToolCalls.
	MinToolCalls *int `yaml:"min_tool_calls,omitempty"`
	// MaxPerSession caps the takeaways one session may submit. Nil selects
	// DefaultReflectionMaxPerSession.
	MaxPerSession *int `yaml:"max_per_session,omitempty"`
	// Inject is how many accepted takeaways session start shows. Nil selects
	// DefaultReflectionInject; zero shows none.
	Inject *int `yaml:"inject,omitempty"`
	// AutoAcceptSeen accepts a takeaway after that many independent sessions
	// reinforce it. Nil or zero means never; one is refused.
	AutoAcceptSeen *int `yaml:"auto_accept_seen,omitempty"`
	// Provider configures the LLM endpoint used by the background worker. It
	// is required in worker and both mode and may be omitted otherwise.
	Provider *ReflectionProviderConfig `yaml:"provider,omitempty"`
}

// ReflectionProviderConfig is the `reflection.provider` sub-block.
type ReflectionProviderConfig struct {
	// Kind is openai-compatible or anthropic.
	Kind ProviderKind `yaml:"kind,omitempty"`
	// BaseURL is the absolute http or https endpoint, without credentials,
	// query or fragment.
	BaseURL string `yaml:"base_url,omitempty"`
	// Model is the provider's model name, 1 to 200 characters.
	Model string `yaml:"model,omitempty"`
	// APIKey must be empty or SecretReferenceKeychain; a literal secret is refused.
	APIKey string `yaml:"api_key,omitempty"`
	// MaxInputTokens caps the prompt sent to the provider. Nil selects
	// DefaultReflectionMaxInputTokens.
	MaxInputTokens *int `yaml:"max_input_tokens,omitempty"`
	// DailyBudgetCalls caps provider calls per day. Nil selects
	// DefaultReflectionDailyBudgetCalls.
	DailyBudgetCalls *int `yaml:"daily_budget_calls,omitempty"`
	// AllowRemote permits a non-loopback base_url, so session excerpts leave
	// this machine. The default is false.
	AllowRemote bool `yaml:"allow_remote,omitempty"`
}

// IsZero lets yaml omit a reflection block that was never configured.
func (c ReflectionConfig) IsZero() bool {
	return c.Mode == "" && c.MinToolCalls == nil && c.MaxPerSession == nil &&
		c.Inject == nil && c.AutoAcceptSeen == nil && c.Provider == nil
}

// EffectiveMode resolves an omitted mode to DefaultReflectionMode.
func (c ReflectionConfig) EffectiveMode() ReflectionMode {
	if c.Mode == "" {
		return DefaultReflectionMode
	}
	return c.Mode
}

// EffectiveMinToolCalls resolves an omitted min_tool_calls to its default.
func (c ReflectionConfig) EffectiveMinToolCalls() int {
	return intOrDefault(c.MinToolCalls, DefaultReflectionMinToolCalls)
}

// EffectiveMaxPerSession resolves an omitted max_per_session to its default.
func (c ReflectionConfig) EffectiveMaxPerSession() int {
	return intOrDefault(c.MaxPerSession, DefaultReflectionMaxPerSession)
}

// EffectiveInject resolves an omitted inject to its default; zero is kept.
func (c ReflectionConfig) EffectiveInject() int {
	return intOrDefault(c.Inject, DefaultReflectionInject)
}

// EffectiveAutoAcceptSeen resolves an omitted auto_accept_seen to zero (never).
func (c ReflectionConfig) EffectiveAutoAcceptSeen() int {
	return intOrDefault(c.AutoAcceptSeen, DefaultReflectionAutoAcceptSeen)
}

// EffectiveMaxInputTokens resolves an omitted max_input_tokens to its default.
func (p ReflectionProviderConfig) EffectiveMaxInputTokens() int {
	return intOrDefault(p.MaxInputTokens, DefaultReflectionMaxInputTokens)
}

// EffectiveDailyBudgetCalls resolves an omitted daily_budget_calls to its default.
func (p ReflectionProviderConfig) EffectiveDailyBudgetCalls() int {
	return intOrDefault(p.DailyBudgetCalls, DefaultReflectionDailyBudgetCalls)
}

// IsRemote reports whether BaseURL points outside this machine. An empty or
// unparsable value counts as remote, so a bad URL never bypasses allow_remote.
func (p ReflectionProviderConfig) IsRemote() bool {
	parsed, err := url.Parse(p.BaseURL)
	if err != nil {
		return true
	}
	return !isLoopbackHost(parsed.Hostname())
}

// Validate checks the reflection block and names the key of each error. It
// never echoes a credential-bearing value.
func (c ReflectionConfig) Validate() error {
	if c.Mode != "" && !c.Mode.valid() {
		return domain.NewValidationError("config.reflection.mode",
			"must be off, agent, worker or both")
	}
	if err := validateReflectionRange("config.reflection.min_tool_calls", c.MinToolCalls,
		minReflectionMinToolCalls, maxReflectionMinToolCalls); err != nil {
		return err
	}
	if err := validateReflectionRange("config.reflection.max_per_session", c.MaxPerSession,
		minReflectionPerSession, maxReflectionPerSession); err != nil {
		return err
	}
	if err := validateReflectionRange("config.reflection.inject", c.Inject,
		minReflectionInject, maxReflectionInject); err != nil {
		return err
	}
	if err := validateAutoAcceptSeen(c.AutoAcceptSeen); err != nil {
		return err
	}
	return c.validateProvider()
}

func (c ReflectionConfig) validateProvider() error {
	required := c.EffectiveMode().needsProvider()
	if c.Provider == nil {
		if required {
			return domain.NewValidationError("config.reflection.provider",
				"is required in worker or both mode")
		}
		return nil
	}
	return c.Provider.validate(required)
}

func (p ReflectionProviderConfig) validate(required bool) error {
	if err := validateProviderKind(p.Kind, required); err != nil {
		return err
	}
	if err := validateProviderBaseURL(p, required); err != nil {
		return err
	}
	if err := validateProviderModel(p.Model, required); err != nil {
		return err
	}
	if err := validateProviderAPIKey(p.APIKey); err != nil {
		return err
	}
	if err := validateReflectionRange("config.reflection.provider.max_input_tokens", p.MaxInputTokens,
		minReflectionInputTokens, maxReflectionInputTokens); err != nil {
		return err
	}
	return validateReflectionRange("config.reflection.provider.daily_budget_calls", p.DailyBudgetCalls,
		minReflectionBudgetCalls, maxReflectionBudgetCalls)
}

func (m ReflectionMode) valid() bool {
	switch m {
	case ReflectionModeOff, ReflectionModeAgent, ReflectionModeWorker, ReflectionModeBoth:
		return true
	default:
		return false
	}
}

func (m ReflectionMode) needsProvider() bool {
	return m == ReflectionModeWorker || m == ReflectionModeBoth
}

func (k ProviderKind) valid() bool {
	switch k {
	case ProviderKindOpenAICompatible, ProviderKindAnthropic:
		return true
	default:
		return false
	}
}

func validateProviderKind(kind ProviderKind, required bool) error {
	if kind == "" {
		if required {
			return domain.NewValidationError("config.reflection.provider.kind", "is required in worker or both mode")
		}
		return nil
	}
	if !kind.valid() {
		return domain.NewValidationError("config.reflection.provider.kind",
			"must be openai-compatible or anthropic")
	}
	return nil
}

func validateProviderBaseURL(p ReflectionProviderConfig, required bool) error {
	const field = "config.reflection.provider.base_url"
	if p.BaseURL == "" {
		if required {
			return domain.NewValidationError(field, "is required in worker or both mode")
		}
		return nil
	}
	return validateEndpointURL(field, p.BaseURL, p.AllowRemote,
		"points outside this machine, so session excerpts would leave it; set allow_remote: true to permit this")
}

// validateEndpointURL checks a provider base URL: absolute http or https,
// no credentials, query or fragment; a non-loopback host needs allowRemote
// (refused with remoteMessage) and https. Messages never echo raw.
func validateEndpointURL(field, raw string, allowRemote bool, remoteMessage string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return domain.NewValidationError(field, "is not a valid URL")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.Host == "" {
		return domain.NewValidationError(field, "must be an absolute http or https URL")
	}
	if parsed.User != nil {
		return domain.NewValidationError(field, "must not contain credentials")
	}
	if parsed.ForceQuery || parsed.RawQuery != "" || strings.Contains(raw, "?") {
		return domain.NewValidationError(field, "must not contain a query")
	}
	if parsed.Fragment != "" || strings.Contains(raw, "#") {
		return domain.NewValidationError(field, "must not contain a fragment")
	}
	if isLoopbackHost(parsed.Hostname()) {
		return nil
	}
	if !allowRemote {
		return domain.NewValidationError(field, remoteMessage)
	}
	if scheme != "https" {
		return domain.NewValidationError(field, "a remote base_url must use https")
	}
	return nil
}

func validateProviderModel(model string, required bool) error {
	const field = "config.reflection.provider.model"
	if model == "" {
		if required {
			return domain.NewValidationError(field, "is required in worker or both mode")
		}
		return nil
	}
	if n := utf8.RuneCountInString(model); n < 1 || n > maxReflectionModelRunes {
		return domain.NewValidationError(field,
			fmt.Sprintf("must be 1 to %d characters", maxReflectionModelRunes))
	}
	if strings.IndexFunc(model, unicode.IsControl) >= 0 {
		return domain.NewValidationError(field, "must not contain control characters")
	}
	return nil
}

// validateProviderAPIKey accepts no literal value. The message does not echo
// the rejected input.
func validateProviderAPIKey(apiKey string) error {
	if apiKey == "" || apiKey == SecretReferenceKeychain {
		return nil
	}
	return domain.NewValidationError("config.reflection.provider.api_key",
		"must be empty or $keychain; a literal secret is never stored in brain.yaml")
}

func validateAutoAcceptSeen(value *int) error {
	const field = "config.reflection.auto_accept_seen"
	if value == nil || *value == 0 {
		return nil
	}
	if *value < minReflectionAutoAccept || *value > maxReflectionAutoAccept {
		return domain.NewValidationError(field, fmt.Sprintf(
			"must be 0 (never) or %d to %d; one session is not a repeat", minReflectionAutoAccept, maxReflectionAutoAccept))
	}
	return nil
}

func validateReflectionRange(field string, value *int, lo, hi int) error {
	if value == nil {
		return nil
	}
	if *value < lo || *value > hi {
		return domain.NewValidationError(field, fmt.Sprintf("must be between %d and %d, got %d", lo, hi, *value))
	}
	return nil
}

func intOrDefault(value *int, fallback int) int {
	if value == nil {
		return fallback
	}
	return *value
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
