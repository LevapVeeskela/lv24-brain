package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestEmbeddingsValidate(t *testing.T) {
	batch := func(n int) *int { return &n }
	local := "http://127.0.0.1:11434/v1"
	cases := []struct {
		name    string
		cfg     EmbeddingsConfig
		wantErr string
	}{
		{"zero", EmbeddingsConfig{}, ""},
		{"enabled local", EmbeddingsConfig{Enabled: true, BaseURL: local, Model: "m"}, ""},
		{"enabled without url", EmbeddingsConfig{Enabled: true, Model: "m"}, "base_url"},
		{"enabled without model", EmbeddingsConfig{Enabled: true, BaseURL: local}, "model"},
		{"remote refused", EmbeddingsConfig{Enabled: true, BaseURL: "https://api.example.com/v1", Model: "m"}, "allow_remote"},
		{"remote allowed", EmbeddingsConfig{Enabled: true, BaseURL: "https://api.example.com/v1", Model: "m", AllowRemote: true}, ""},
		{"remote http", EmbeddingsConfig{Enabled: true, BaseURL: "http://api.example.com/v1", Model: "m", AllowRemote: true}, "https"},
		{"url credentials", EmbeddingsConfig{BaseURL: "http://u:p@127.0.0.1/v1"}, "credentials"},
		{"literal key", EmbeddingsConfig{APIKey: "sk-LITERAL-123"}, "api_key"},
		{"keychain", EmbeddingsConfig{APIKey: "$keychain"}, ""},
		{"batch zero", EmbeddingsConfig{Batch: batch(0)}, "batch"},
		{"batch max", EmbeddingsConfig{Batch: batch(MaxEmbeddingsBatch)}, ""},
		{"batch over", EmbeddingsConfig{Batch: batch(MaxEmbeddingsBatch + 1)}, "batch"},
		{"dim negative", EmbeddingsConfig{Dim: -1}, "dim"},
		{"dim over", EmbeddingsConfig{Dim: 8193}, "dim"},
		{"dim ok", EmbeddingsConfig{Dim: 384}, ""},
		{"kinds ok", EmbeddingsConfig{Kinds: []string{"note", "takeaway"}}, ""},
		{"kinds unknown", EmbeddingsConfig{Kinds: []string{"memo"}}, "kinds"},
		{"kinds repeated", EmbeddingsConfig{Kinds: []string{"note", "note"}}, "kinds"},
		{"kinds empty", EmbeddingsConfig{Kinds: []string{}}, "kinds"},
		{"model control", EmbeddingsConfig{Model: "a\tb"}, "model"},
		{"model padded", EmbeddingsConfig{Model: " m"}, "model"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Validate() = %v, want mention of %q", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), "LITERAL") || strings.Contains(err.Error(), "u:p@") {
				t.Fatalf("error echoes the input: %v", err)
			}
		})
	}
}

func TestEmbeddingsDefaults(t *testing.T) {
	var cfg EmbeddingsConfig
	if cfg.EffectiveBatch() != DefaultEmbeddingsBatch {
		t.Fatalf("batch = %d", cfg.EffectiveBatch())
	}
	if got := strings.Join(cfg.EffectiveKinds(), ","); got != "note,decision,attempt,handoff,takeaway" {
		t.Fatalf("kinds = %s", got)
	}
	if !cfg.IsZero() {
		t.Fatal("zero block not IsZero")
	}
}

func TestEmbeddingsYAMLOmittedWhenZero(t *testing.T) {
	data, err := yaml.Marshal(BrainConfig{Mode: ModeLocal})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "embeddings") {
		t.Fatalf("zero block written:\n%s", data)
	}
	var parsed BrainConfig
	src := "embeddings:\n  enabled: true\n  base_url: http://127.0.0.1:11434/v1\n  model: m\n  batch: 8\n  kinds: [note]\n"
	if err := yaml.Unmarshal([]byte(src), &parsed); err != nil {
		t.Fatal(err)
	}
	if !parsed.Embeddings.Enabled || parsed.Embeddings.EffectiveBatch() != 8 || parsed.Embeddings.Kinds[0] != "note" {
		t.Fatalf("parsed = %+v", parsed.Embeddings)
	}
}

func TestBrainConfigValidatesEmbeddings(t *testing.T) {
	cfg := BrainConfig{Mode: ModeLocal, DataDir: t.TempDir(), UpdateChannel: ChannelStable, SchemaVersion: 1,
		Embeddings: EmbeddingsConfig{APIKey: "literal"}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "embeddings.api_key") {
		t.Fatalf("Validate() = %v", err)
	}
}
