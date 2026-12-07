package config

import (
	"fmt"
	"math"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Values of search.hybrid.
const (
	SearchHybridOff = "off"
	SearchHybridOn  = "on"
)

// DefaultSearchMinSimilarity is the cosine a record found only by the vector
// side of a hybrid search must reach to be kept. The right floor depends on
// the embedding model; it is a setting to tune, not a constant of the engine.
const DefaultSearchMinSimilarity = 0.50

// SearchConfig selects how brain search, MCP brain_search and the local API
// search rank records. The zero value keeps search lexical.
type SearchConfig struct {
	// Hybrid is off (default) or on. On fuses the lexical ranking with the
	// nearest vectors of the embedding sidecar; it needs embeddings enabled
	// and falls back to lexical, with a notice, when it cannot run.
	Hybrid string `yaml:"hybrid,omitempty"`
	// MinSimilarity is the cosine floor of a vector-only candidate, 0..1;
	// nil means DefaultSearchMinSimilarity.
	MinSimilarity *float64 `yaml:"min_similarity,omitempty"`
}

// IsZero lets yaml omit an untouched block.
func (c SearchConfig) IsZero() bool {
	return c.Hybrid == "" && c.MinSimilarity == nil
}

// HybridEnabled reports search.hybrid: on.
func (c SearchConfig) HybridEnabled() bool {
	return c.Hybrid == SearchHybridOn
}

// EffectiveMinSimilarity returns MinSimilarity or the default.
func (c SearchConfig) EffectiveMinSimilarity() float64 {
	if c.MinSimilarity == nil {
		return DefaultSearchMinSimilarity
	}
	return *c.MinSimilarity
}

// Validate checks the block.
func (c SearchConfig) Validate() error {
	switch c.Hybrid {
	case "", SearchHybridOff, SearchHybridOn:
	default:
		return domain.NewValidationError("config.search.hybrid",
			fmt.Sprintf("must be %s or %s, got %q", SearchHybridOff, SearchHybridOn, c.Hybrid))
	}
	if c.MinSimilarity != nil {
		value := *c.MinSimilarity
		if math.IsNaN(value) || value < 0 || value > 1 {
			return domain.NewValidationError("config.search.min_similarity", "must be between 0 and 1")
		}
	}
	return nil
}
