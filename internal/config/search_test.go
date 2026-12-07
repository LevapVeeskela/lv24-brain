package config

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestSearchConfigDefaults(t *testing.T) {
	var cfg SearchConfig
	if !cfg.IsZero() || cfg.HybridEnabled() || cfg.EffectiveMinSimilarity() != DefaultSearchMinSimilarity {
		t.Fatalf("zero block = %+v", cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestSearchConfigValidate(t *testing.T) {
	value := func(v float64) *float64 { return &v }
	cases := []struct {
		name string
		cfg  SearchConfig
		ok   bool
	}{
		{"on", SearchConfig{Hybrid: SearchHybridOn}, true},
		{"off", SearchConfig{Hybrid: SearchHybridOff}, true},
		{"unknown mode", SearchConfig{Hybrid: "yes"}, false},
		{"floor 0", SearchConfig{MinSimilarity: value(0)}, true},
		{"floor 1", SearchConfig{MinSimilarity: value(1)}, true},
		{"floor below", SearchConfig{MinSimilarity: value(-0.1)}, false},
		{"floor above", SearchConfig{MinSimilarity: value(1.01)}, false},
		{"floor NaN", SearchConfig{MinSimilarity: value(math.NaN())}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if tc.ok && err != nil {
				t.Fatalf("Validate: %v", err)
			}
			if !tc.ok && !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("Validate = %v, want a validation error", err)
			}
		})
	}
}

func TestSearchConfigLoadsUnquotedOnOff(t *testing.T) {
	// Arrange: YAML 1.1 would read on/off as booleans; the field is a string.
	path := filepath.Join(t.TempDir(), "brain.yaml")
	raw := "mode: local\ndata_dir: data\nsearch:\n  hybrid: on\n  min_similarity: 0.6\n"
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	cfg, err := Load(path)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Search.HybridEnabled() || cfg.Search.EffectiveMinSimilarity() != 0.6 {
		t.Fatalf("search = %+v", cfg.Search)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	cfg.Search.Hybrid = "maybe"
	if err := cfg.Validate(); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("BrainConfig.Validate does not check the search block: %v", err)
	}
}
