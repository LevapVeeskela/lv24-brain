package config

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// EmbeddingsAPIKeySecret is the name of the embedding provider credential in
// the secret store: the OS store entry, or the environment variable
// BRAIN_SECRET_EMBEDDINGS_API_KEY. brain.yaml only says `api_key: $keychain`.
const EmbeddingsAPIKeySecret = "embeddings/api_key"

// Defaults and limits of the embeddings block (spec S3 §6.2).
const (
	DefaultEmbeddingsBatch = 32
	// MaxEmbeddingsBatch equals ports.MaxEmbedBatch; config does not import
	// ports, a test keeps the two equal.
	MaxEmbeddingsBatch    = 256
	maxEmbeddingsModelLen = 200
)

// EmbeddableKinds is the closed set of record kinds that may be embedded, in
// the default order.
var EmbeddableKinds = []string{"note", "decision", "attempt", "handoff", domain.TakeawayKind}

// EmbeddingsConfig enables the embedding sidecar (index/vectors.db) and names
// the OpenAI-compatible endpoint record text is sent to. The zero value keeps
// it off: no file, no request, no vector read from any source.
type EmbeddingsConfig struct {
	// Enabled switches the sidecar on. base_url and model are then required.
	Enabled bool `yaml:"enabled,omitempty"`
	// BaseURL is the API root, for example http://127.0.0.1:11434/v1; the
	// adapter posts to {base_url}/embeddings.
	BaseURL string `yaml:"base_url,omitempty"`
	// Model is the provider's model name; it also names the vector space.
	Model string `yaml:"model,omitempty"`
	// APIKey is empty or $keychain (the secret EmbeddingsAPIKeySecret). A
	// literal key is refused.
	APIKey string `yaml:"api_key,omitempty"`
	// AllowRemote permits a non-loopback base_url (https only).
	AllowRemote bool `yaml:"allow_remote,omitempty"`
	// Batch is the number of texts per request, 1..MaxEmbeddingsBatch.
	Batch *int `yaml:"batch,omitempty"`
	// Kinds are the record kinds to embed; nil means EmbeddableKinds.
	Kinds []string `yaml:"kinds,omitempty"`
	// Dim fixes the dimension; zero means one probe request learns it.
	Dim int `yaml:"dim,omitempty"`
}

// IsZero lets yaml omit an untouched block.
func (c EmbeddingsConfig) IsZero() bool {
	return !c.Enabled && c.BaseURL == "" && c.Model == "" && c.APIKey == "" && !c.AllowRemote &&
		c.Batch == nil && c.Kinds == nil && c.Dim == 0
}

// EffectiveBatch returns Batch or the default.
func (c EmbeddingsConfig) EffectiveBatch() int {
	return intOrDefault(c.Batch, DefaultEmbeddingsBatch)
}

// EffectiveKinds returns the configured kinds or the default set.
func (c EmbeddingsConfig) EffectiveKinds() []string {
	if len(c.Kinds) == 0 {
		return slices.Clone(EmbeddableKinds)
	}
	return slices.Clone(c.Kinds)
}

// IsRemote reports a base_url whose host is not loopback.
func (c EmbeddingsConfig) IsRemote() bool {
	parsed, err := url.Parse(c.BaseURL)
	if err != nil {
		return true
	}
	return !isLoopbackHost(parsed.Hostname())
}

// Validate checks the block. Messages never echo base_url or api_key.
func (c EmbeddingsConfig) Validate() error {
	if c.Enabled && strings.TrimSpace(c.BaseURL) == "" {
		return domain.NewValidationError("config.embeddings.base_url", "is required when embeddings are enabled")
	}
	if c.BaseURL != "" {
		if err := validateEndpointURL("config.embeddings.base_url", c.BaseURL, c.AllowRemote,
			"points outside this machine, so record text would leave it; set allow_remote: true to permit this"); err != nil {
			return err
		}
	}
	if err := validateEmbeddingsModel(c.Model, c.Enabled); err != nil {
		return err
	}
	if c.APIKey != "" && c.APIKey != SecretReferenceKeychain {
		return domain.NewValidationError("config.embeddings.api_key",
			"must be empty or $keychain; a literal secret is never stored in brain.yaml")
	}
	if err := validateReflectionRange("config.embeddings.batch", c.Batch, 1, MaxEmbeddingsBatch); err != nil {
		return err
	}
	if c.Dim != 0 && (c.Dim < 1 || c.Dim > domain.MaxVectorDim) {
		return domain.NewValidationError("config.embeddings.dim",
			fmt.Sprintf("must be between 1 and %d", domain.MaxVectorDim))
	}
	return validateEmbeddingsKinds(c.Kinds)
}

func validateEmbeddingsModel(model string, required bool) error {
	const field = "config.embeddings.model"
	if model == "" {
		if required {
			return domain.NewValidationError(field, "is required when embeddings are enabled")
		}
		return nil
	}
	if strings.TrimSpace(model) != model || utf8.RuneCountInString(model) > maxEmbeddingsModelLen ||
		len(model) > domain.MaxVectorModelLength {
		return domain.NewValidationError(field,
			fmt.Sprintf("must be 1 to %d bytes without leading or trailing space", domain.MaxVectorModelLength))
	}
	if strings.IndexFunc(model, unicode.IsControl) >= 0 {
		return domain.NewValidationError(field, "must not contain control characters")
	}
	return nil
}

func validateEmbeddingsKinds(kinds []string) error {
	const field = "config.embeddings.kinds"
	if kinds != nil && len(kinds) == 0 {
		return domain.NewValidationError(field, "must list at least one kind when set")
	}
	seen := map[string]bool{}
	for _, kind := range kinds {
		if !slices.Contains(EmbeddableKinds, kind) {
			return domain.NewValidationError(field, "must be note, decision, attempt, handoff or takeaway")
		}
		if seen[kind] {
			return domain.NewValidationError(field, "must not repeat a kind")
		}
		seen[kind] = true
	}
	return nil
}
