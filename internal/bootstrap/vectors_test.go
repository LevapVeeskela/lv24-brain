package bootstrap

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func vectorsTestConfig(t *testing.T, enabled bool) config.BrainConfig {
	t.Helper()
	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "projects"), 0o750); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = dataDir
	cfg.Embeddings = config.EmbeddingsConfig{Enabled: enabled, BaseURL: "http://127.0.0.1:9/v1", Model: "m"}
	return cfg
}

func TestBuildWiresNoSidecarWhileDisabled(t *testing.T) {
	cfg := vectorsTestConfig(t, false)
	runtime, err := Build(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()

	_, err = runtime.App.IndexVectors(context.Background(), app.IndexVectorsOptions{})

	if !errors.Is(err, app.ErrVectorsDisabled) || runtime.vectors != nil {
		t.Fatalf("err = %v, vectors = %v", err, runtime.vectors)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, filepath.FromSlash(VectorsRelativePath))); !os.IsNotExist(err) {
		t.Fatalf("sidecar exists: %v", err)
	}
}

func TestBuildWiresLazySidecarWhenEnabled(t *testing.T) {
	cfg := vectorsTestConfig(t, true)
	runtime, err := Build(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.vectors == nil {
		t.Fatal("sidecar not wired")
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, filepath.FromSlash(VectorsRelativePath))); !os.IsNotExist(err) {
		t.Fatalf("build created the sidecar: %v", err)
	}
	if err := runtime.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestNewEmbedderRefusesLiteralKey(t *testing.T) {
	_, err := NewEmbedder(context.Background(), config.EmbeddingsConfig{BaseURL: "http://127.0.0.1:9/v1", Model: "m",
		APIKey: "literal-value"}, nil)
	if ports.EmbedderErrorKindOf(err) != ports.EmbedderBlocked {
		t.Fatalf("err = %v", err)
	}
}

type stubEmbedder struct{ ports.Embedder }

func TestSharedEmbedderBuildsOnceAndRetriesFailure(t *testing.T) {
	builds := 0
	fail := true
	shared := &sharedEmbedder{build: func(context.Context) (ports.Embedder, error) {
		builds++
		if fail {
			return nil, &ports.EmbedderError{Kind: ports.EmbedderUnauthorized, Message: "missing"}
		}
		return &stubEmbedder{}, nil
	}}
	if _, err := shared.Get(context.Background()); err == nil {
		t.Fatal("failed build returned an embedder")
	}
	fail = false
	first, err := shared.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	second, err := shared.Get(context.Background())
	if err != nil || first != second || builds != 2 {
		t.Fatalf("builds = %d, same = %v, err %v", builds, first == second, err)
	}
}

func TestBuildHandsOutOneEmbedderPerRuntime(t *testing.T) {
	cfg := vectorsTestConfig(t, true)
	deps := app.Dependencies{Store: struct{ ports.Store }{}}
	wireVectors(cfg, &deps, nil)
	first, err := deps.Vectors.Embedder(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	second, err := deps.Vectors.Embedder(context.Background())
	if err != nil || first != second {
		t.Fatalf("second embedder differs: %v", err)
	}
}
