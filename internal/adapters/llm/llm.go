// Package llm holds the adapters of ports.TextGenerator: one for
// OpenAI-compatible chat completion endpoints (a local runtime or a hosted
// one) and one for the Anthropic Messages API (spec S2 §6).
//
// Only the background reflection worker uses this package. An adapter makes
// one HTTP request per Generate call, never follows a redirect, never logs
// the request text, the response text or the credential, and refuses an
// endpoint outside this machine unless the configuration allows it.
package llm

import (
	"context"
	"errors"
	"net/http"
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
	_ = cfg
	return nil, errors.New("llm: adapters are not built yet")
}

// ResolveAPIKey returns the credential that reference names: "" for an empty
// reference, the secret APIKeySecret for KeychainReference, and an error for
// anything else (a literal secret in the configuration is refused, and never
// echoed). A missing secret is a *ports.GeneratorError of kind
// GeneratorUnauthorized that names the secret, not its value.
func ResolveAPIKey(ctx context.Context, secrets ports.SecretStore, reference string) (string, error) {
	_, _, _ = ctx, secrets, reference
	return "", errors.New("llm: adapters are not built yet")
}
