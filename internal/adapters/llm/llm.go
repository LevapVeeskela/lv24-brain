// Package llm holds the adapters of ports.TextGenerator: one for
// OpenAI-compatible chat completion endpoints (a local runtime or a hosted
// one) and one for the Anthropic Messages API (spec S2 §6).
//
// Only the background reflection worker uses this package. An adapter makes
// one HTTP request per Generate call, never follows a redirect, never logs
// the request text, the response text or the credential, and refuses an
// endpoint outside this machine unless the configuration allows it.
//
// A loopback endpoint (localhost or a loopback IP literal) is dialled with a
// guard that refuses any resolved address outside this machine, and without
// a proxy. A caller-supplied Config.HTTPClient whose transport is not an
// *http.Transport keeps its transport unguarded; only tests supply one.
//
// OpenAI-compatible: POST {base_url}/chat/completions, where base_url is the
// API root (for example http://127.0.0.1:11434/v1). The output limit is sent
// as max_tokens, which local runtimes (Ollama, llama.cpp, vLLM) accept;
// hosted reasoning models that accept only max_completion_tokens answer 400,
// reported as GeneratorRefused. JSON sets response_format json_object.
//
// Anthropic: POST {base_url}/v1/messages with x-api-key and
// anthropic-version; a base_url that already ends in /v1 gets /messages.
// System is the top-level system parameter and Prompt the one user message,
// with no prefill. JSON is a no-op: the API's structured output requires a
// JSON schema, which the request does not carry.
//
// A stop at the output limit (finish_reason length; stop_reason max_tokens or
// model_context_window_exceeded) sets Truncated. A 2xx answer the provider
// marks as filtered or refused (finish_reason content_filter, a non-empty
// message refusal, stop_reason refusal) is GeneratorRefused with the real
// status. 402 and 404 are GeneratorMisconfigured. The anthropic-version
// header is pinned and not configurable.
//
// A client never stores or sends cookies. Without Config.HTTPClient the
// adapter builds its own transport and never uses http.DefaultTransport.
package llm

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Provider kinds, equal to the values of reflection.provider.kind.
const (
	KindOpenAICompatible = "openai-compatible"
	KindAnthropic        = "anthropic"
)

// APIKeySecret is the name of the provider credential in the secret store
// (ports.SecretStore): the OS store entry, or the environment variable
// BRAIN_SECRET_REFLECTION_PROVIDER_API_KEY. The credential is never written
// to brain.yaml; `api_key: $keychain` there only says that one is stored.
const APIKeySecret = "reflection/provider/api_key"

// KeychainReference is the only non-empty value of reflection.provider.api_key.
const KeychainReference = "$keychain"

// DefaultTimeout bounds one Generate call when Config.Timeout is zero.
const DefaultTimeout = 120 * time.Second

// Config is everything an adapter needs. The caller maps brain.yaml onto it
// and resolves the credential first (ResolveAPIKey).
type Config struct {
	// Kind is KindOpenAICompatible or KindAnthropic.
	Kind string
	// BaseURL is the absolute endpoint root, without credentials, query or
	// fragment. http is accepted for a loopback host only.
	BaseURL string
	// Model is the provider's model name.
	Model string
	// APIKey is the resolved credential. It may be empty for a loopback
	// OpenAI-compatible endpoint; every other endpoint requires it.
	APIKey string
	// AllowRemote permits a non-loopback BaseURL. Without it New refuses
	// such an endpoint.
	AllowRemote bool
	// Timeout bounds one call. Zero selects DefaultTimeout.
	Timeout time.Duration
	// HTTPClient replaces the transport in tests. The adapter applies its
	// own redirect policy and timeout to a copy; nil builds a client.
	HTTPClient *http.Client
}

// New builds the adapter for cfg.Kind. It validates the configuration and
// makes no network call. Every refusal is a *ports.GeneratorError of kind
// GeneratorBlocked, or GeneratorUnauthorized for a missing credential.
func New(cfg Config) (ports.TextGenerator, error) {
	if cfg.Kind != KindOpenAICompatible && cfg.Kind != KindAnthropic {
		return nil, blocked("provider kind must be openai-compatible or anthropic")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, blocked("model is required")
	}
	if cfg.Timeout < 0 {
		return nil, blocked("timeout must not be negative")
	}
	base, err := parseEndpoint(cfg.BaseURL, cfg.AllowRemote)
	if err != nil {
		return nil, err
	}
	if err := checkAPIKey(cfg, base.loopback); err != nil {
		return nil, err
	}
	send := newSender(cfg, base.loopback)
	if cfg.Kind == KindAnthropic {
		return &anthropicMessages{target: anthropicPath(base), model: cfg.Model, apiKey: cfg.APIKey, sender: send}, nil
	}
	return &openAICompatible{target: base.withPath("/chat/completions"), model: cfg.Model, apiKey: cfg.APIKey, sender: send}, nil
}

// checkAPIKey requires a credential for anthropic and every remote endpoint,
// and refuses one that cannot be sent as a header value.
func checkAPIKey(cfg Config, loopback bool) error {
	if cfg.APIKey == "" {
		if cfg.Kind == KindAnthropic || !loopback {
			return unauthorized("an api key is required for this endpoint; store it as secret " + APIKeySecret)
		}
		return nil
	}
	for _, r := range cfg.APIKey {
		if r < 0x21 || r == 0x7f {
			return unauthorized("the api key contains whitespace or control characters")
		}
	}
	return nil
}

// apiKeyEnv is the environment variable that supplies APIKeySecret.
const apiKeyEnv = "BRAIN_SECRET_REFLECTION_PROVIDER_API_KEY"

// ResolveAPIKey returns the credential that reference names: "" for an empty
// reference, the secret APIKeySecret for KeychainReference, and an error for
// anything else (a literal secret in the configuration is refused, and never
// echoed). A missing secret is a *ports.GeneratorError of kind
// GeneratorUnauthorized that names the secret, not its value.
func ResolveAPIKey(ctx context.Context, secrets ports.SecretStore, reference string) (string, error) {
	switch strings.TrimSpace(reference) {
	case "":
		return "", nil
	case KeychainReference:
	default:
		return "", blocked("api_key must be empty or " + KeychainReference + "; a literal key is refused")
	}
	missing := "secret " + APIKeySecret + " is missing or unreadable; store it with `brain secret set " + APIKeySecret +
		"` or the environment variable " + apiKeyEnv
	if secrets == nil {
		return "", unauthorized(missing)
	}
	value, err := secrets.Get(ctx, APIKeySecret)
	if err != nil || value == "" {
		return "", &ports.GeneratorError{Kind: ports.GeneratorUnauthorized, Message: missing, Err: err}
	}
	return value, nil
}
