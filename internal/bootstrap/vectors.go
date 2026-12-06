package bootstrap

import (
	"context"
	"errors"
	"path/filepath"
	"sync"

	"github.com/levapveeskela/lv24-brain/internal/adapters/embedhttp"
	"github.com/levapveeskela/lv24-brain/internal/adapters/vectorindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/connectorbuild"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// VectorsRelativePath is the embedding sidecar inside the data directory. It
// sits under index/, which the data repository ignores.
const VectorsRelativePath = "index/vectors.db"

// wireVectors connects the embedding sidecar when embeddings are enabled. It
// touches no file and makes no network call: the store creates its file on
// the first write and the embedder is built on first use (see
// sharedEmbedder).
func wireVectors(cfg config.BrainConfig, deps *app.Dependencies, secrets ports.SecretStore) *vectorindex.Store {
	if !cfg.Embeddings.Enabled || cfg.Mode == config.ModeServer || deps.Store == nil {
		return nil
	}
	store := vectorindex.New(filepath.Join(cfg.DataDir, filepath.FromSlash(VectorsRelativePath)))
	embeddings := cfg.Embeddings
	shared := &sharedEmbedder{build: func(ctx context.Context) (ports.Embedder, error) {
		return NewEmbedder(ctx, embeddings, secrets)
	}}
	deps.Vectors = app.VectorDependencies{Store: store, Embedder: shared.Get}
	if deps.Connections != nil {
		deps.Vectors.Sources = vectorSources{
			connections: deps.Connections,
			registry:    connectorbuild.Builtin(),
			deps:        connectorbuild.Deps{Credentials: connectorbuild.SecretCredentials{Store: secrets}, Secrets: secrets},
		}
	}
	return store
}

// NewEmbedder resolves the credential and builds the HTTP embedder for cfg.
func NewEmbedder(ctx context.Context, cfg config.EmbeddingsConfig, secrets ports.SecretStore) (ports.Embedder, error) {
	key, err := embedhttp.ResolveAPIKey(ctx, secrets, cfg.APIKey, config.EmbeddingsAPIKeySecret)
	if err != nil {
		return nil, err
	}
	return embedhttp.New(embedhttp.Config{
		BaseURL: cfg.BaseURL, Model: cfg.Model, APIKey: key, AllowRemote: cfg.AllowRemote, Dim: cfg.Dim,
	})
}

// sharedEmbedder hands out one embedder per process: built on the first
// successful call and reused after, so a per-query caller neither rebuilds the
// HTTP client nor re-reads the secret nor probes the dimension again. A
// failed build (for example a credential not stored yet) is not cached; the
// next call tries again. A credential rotated after a successful build takes
// effect after a restart.
type sharedEmbedder struct {
	build func(ctx context.Context) (ports.Embedder, error)

	mu       sync.Mutex
	embedder ports.Embedder
}

// Get returns the process embedder, building it when needed.
func (s *sharedEmbedder) Get(ctx context.Context) (ports.Embedder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.embedder != nil {
		return s.embedder, nil
	}
	embedder, err := s.build(ctx)
	if err != nil {
		return nil, err
	}
	s.embedder = embedder
	return embedder, nil
}

// vectorSources builds the source of a configured connection and returns it
// when it implements ports.VectorSource. Building a source reads its
// configuration only; nothing is fetched until the use case asks.
type vectorSources struct {
	connections ports.ConnectionStore
	registry    *connectorbuild.Registry
	deps        connectorbuild.Deps
}

func (v vectorSources) VectorSource(ctx context.Context, connectionID string) (ports.VectorSource, bool, error) {
	connection, err := v.connections.Get(ctx, connectionID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	source, err := v.registry.Build(connection, v.deps)
	if err != nil {
		return nil, false, err
	}
	vectorSource, ok := source.(ports.VectorSource)
	return vectorSource, ok, nil
}
