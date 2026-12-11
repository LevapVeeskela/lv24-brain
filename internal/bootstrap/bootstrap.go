// Package bootstrap is the CLI composition root. It selects filesystem, git,
// index and update adapters and injects them into the use-case layer.
package bootstrap

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/gitstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/httpclient"
	"github.com/levapveeskela/lv24-brain/internal/adapters/journal"
	"github.com/levapveeskela/lv24-brain/internal/adapters/secrets"
	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/adapters/vectorindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/machineid"
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/update"
	"github.com/levapveeskela/lv24-brain/internal/version"
)

const (
	indexRelativePath = "index/brain.db"
	serverTokenKey    = "server-token"
	serverTokenEnv    = "BRAIN_TOKEN"
	// serverSecretTokenEnv is the environment form of the static server token
	// read by the secret store (BRAIN_SECRET_ + canonical SERVER_TOKEN).
	serverSecretTokenEnv = secrets.DefaultEnvPrefix + "SERVER_TOKEN"
)

// Options overrides adapters for tests and embedding.
type Options struct {
	// Secrets replaces the default environment/OS secret store.
	Secrets ports.SecretStore
	// ConfigDir is the per-user config directory that holds machine.json and,
	// in server mode, outbox/. Empty means machineid.DefaultDir.
	ConfigDir string
	// QueueFailedWrites makes a server-mode record create that fails with a
	// retryable error land in the outbox instead of failing. Session hooks
	// set it; interactive commands keep failing loudly.
	QueueFailedWrites bool
}

// Runtime owns the use cases and the resources created for them.
type Runtime struct {
	App     *app.App
	Secrets ports.SecretStore
	// Updater is the concrete updater behind App. Update; the CLI uses it for
	// the notify-only daily check.
	Updater *update.Updater
	// RunStore persists connector run records. It is nil in server mode: the CLI
	// calls the server API instead of writing a local Markdown run store.
	RunStore ports.ConnectorRunStore
	// Sources builds the read-only source of a configured connection. It is
	// nil in server mode and without an initialised data directory.
	Sources ports.SourceLookup
	index   *sqliteindex.Index
	vectors *vectorindex.Store
}

// Build selects adapters for cfg with production defaults.
func Build(cfg config.BrainConfig) (*Runtime, error) {
	return BuildWithOptions(cfg, Options{})
}

// BuildWithOptions selects adapters for cfg. A missing or uninitialized data
// directory (one without projects/) is not fatal: the runtime keeps diagnostics
// usable and write use cases report that the store is unavailable. Server mode
// selects the HTTP client with a token from BRAIN_TOKEN, then the OS secret
// store key "server-token".
func BuildWithOptions(cfg config.BrainConfig, opts Options) (*Runtime, error) {
	secretStore := selectSecrets(opts)
	deps := app.Dependencies{Now: time.Now, Secrets: secretStore}
	var index *sqliteindex.Index
	var runStore ports.ConnectorRunStore

	switch cfg.Mode {
	case config.ModeLocal, config.ModeGit:
		store, openedIndex, err := openFilesystem(cfg.DataDir)
		if err != nil {
			return nil, err
		}
		if store != nil {
			connections, connErr := fsstore.NewConnectionStore(cfg.DataDir)
			if connErr != nil {
				if openedIndex != nil {
					_ = openedIndex.Close()
				}
				return nil, connErr
			}
			contextGrants, grantsErr := fsstore.NewContextAllowStore(cfg.DataDir)
			if grantsErr != nil {
				if openedIndex != nil {
					_ = openedIndex.Close()
				}
				return nil, grantsErr
			}
			deps.Store = store
			deps.Connections = connections
			deps.Items = store.ItemZone()
			deps.Proposals = store
			deps.ContextGrants = contextGrants
			// Session records live in the data directory in local and git
			// mode; server mode leaves deps.Sessions nil (ErrUnsupported).
			deps.Sessions = store
			// Takeaways too; server mode uses the server's (S4 §8).
			deps.Takeaways = store
			runStore = store
			index = openedIndex
			deps.Index = index
			deps.Journal = journal.New(cfg.DataDir)
		}
		if cfg.Mode == config.ModeGit && store != nil {
			sync, syncErr := gitstore.Open(cfg.DataDir, gitstore.Options{})
			if syncErr != nil {
				if index != nil {
					_ = index.Close()
				}
				return nil, syncErr
			}
			deps.Sync = sync
			deps.MergeDrivers = sync
		}
	case config.ModeServer:
		if strings.TrimSpace(cfg.ServerURL) != "" {
			client, clientErr := httpclient.New(httpclient.Config{
				BaseURL:       cfg.ServerURL,
				Token:         resolveServerToken(secretStore),
				EngineVersion: version.Version,
			})
			if clientErr == nil {
				deps.Outbox = wireOutbox(client, opts)
				deps.Store = client
				// Search runs on the server through GET /v1/search; the
				// local index is not built in server mode.
				deps.Searcher = client
				// Takeaways and proposals live on the server (S4 §8, WP5);
				// relations travel through deps.Store (ports.RecordRelationSetter).
				deps.Takeaways = client
				deps.Proposals = client
				// BRAIN_TOKEN and an environment-provided
				// BRAIN_SECRET_SERVER_TOKEN pin the client to a static token
				// and win over stored credentials. Login would be confusing
				// (and could silently ignore the env token), so only stored
				// credentials wire the auth provider, refresh, and logout.
				if !staticTokenFromEnv() {
					auth, authErr := httpclient.NewAuth(client, secretStore)
					if authErr == nil {
						client.SetTokenProvider(auth)
						deps.Auth = auth
						deps.PolicyCache = policyCacheFor(cfg, opts)
						// Session records live on the server (S4 §6.2) and
						// need the machine-bound credential of brain login
						// --server; without one deps.Sessions stays nil.
						if auth.EnrolledMachineID(context.Background()) != "" {
							deps.Sessions = client
						}
					}
				}
			}
			// Invalid server URLs are reported by doctor's config check rather
			// than blocking diagnostics with a bootstrap error.
		}
	default:
		return nil, domain.NewValidationError("config.mode", "must be local, git, or server")
	}

	updater, err := update.New(update.Options{IgnoreDisabled: true, TokenSource: githubTokenSource(secretStore)})
	if err != nil {
		if index != nil {
			_ = index.Close()
		}
		return nil, err
	}
	deps.Updater = updater
	vectors := wireVectors(cfg, &deps, secretStore)
	var sources ports.SourceLookup
	if deps.Connections != nil {
		sources = newConnectionSources(deps.Connections, secretStore)
	}

	return &Runtime{
		App:      app.New(cfg, deps),
		Secrets:  secretStore,
		Updater:  updater,
		RunStore: runStore,
		Sources:  sources,
		index:    index,
		vectors:  vectors,
	}, nil
}

// wireOutbox attaches the per-user outbox to the server client. Without a
// resolvable config directory server mode runs without one, as before.
func wireOutbox(client *httpclient.Client, opts Options) app.OutboxDependencies {
	dir := strings.TrimSpace(opts.ConfigDir)
	if dir == "" {
		resolved, err := machineid.DefaultDir()
		if err != nil {
			return app.OutboxDependencies{}
		}
		dir = resolved
	}
	outbox := httpclient.NewFileOutbox(dir)
	client.SetOutbox(outbox, opts.QueueFailedWrites)
	return app.OutboxDependencies{Queue: outbox, Projects: outbox, Sender: client, Records: client}
}

func selectSecrets(opts Options) ports.SecretStore {
	if opts.Secrets != nil {
		return opts.Secrets
	}
	return secrets.Default()
}

// OpenRunStore opens only the connector run store. Connector runs must not
// depend on git sync or the SQLite index: a broken repository should not block
// recording its own run history. A missing or uninitialized data directory
// yields a nil store, matching Runtime.RunStore.
func OpenRunStore(cfg config.BrainConfig) (ports.ConnectorRunStore, error) {
	if cfg.Mode != config.ModeLocal && cfg.Mode != config.ModeGit {
		return nil, nil
	}
	dataDir := strings.TrimSpace(cfg.DataDir)
	if dataDir == "" {
		return nil, nil
	}
	info, err := os.Stat(dataDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if !info.IsDir() {
		return nil, nil
	}
	projects, err := os.Stat(filepath.Join(dataDir, "projects"))
	if err != nil || !projects.IsDir() {
		return nil, nil
	}
	return fsstore.New(dataDir)
}

func resolveServerToken(store ports.SecretStore) string {
	if token := strings.TrimSpace(os.Getenv(serverTokenEnv)); token != "" {
		return token
	}
	if store == nil {
		return ""
	}
	token, err := store.Get(context.Background(), serverTokenKey)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(token)
}

// staticTokenFromEnv reports whether a static server token is supplied by the
// environment. Both names shadow stored credentials and must disable login and
// logout for the process.
func staticTokenFromEnv() bool {
	return strings.TrimSpace(os.Getenv(serverTokenEnv)) != "" ||
		strings.TrimSpace(os.Getenv(serverSecretTokenEnv)) != ""
}

// Close releases the SQLite index. It is safe to call on a nil Runtime or a
// runtime without an index.
func (r *Runtime) Close() error {
	if r == nil {
		return nil
	}
	var vectorsErr error
	if r.vectors != nil {
		vectorsErr = r.vectors.Close()
		r.vectors = nil
	}
	if r.index == nil {
		return vectorsErr
	}
	index := r.index
	r.index = nil
	return errors.Join(index.Close(), vectorsErr)
}

func openFilesystem(dataDir string) (*fsstore.Store, *sqliteindex.Index, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return nil, nil, nil
	}
	info, err := os.Stat(dataDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if !info.IsDir() {
		return nil, nil, nil
	}
	if projectsInfo, projectsErr := os.Stat(filepath.Join(dataDir, "projects")); projectsErr != nil || !projectsInfo.IsDir() {
		return nil, nil, nil
	}
	store, err := fsstore.New(dataDir)
	if err != nil {
		return nil, nil, err
	}
	index, err := sqliteindex.Open(filepath.Join(dataDir, filepath.FromSlash(indexRelativePath)))
	if err != nil {
		// The index is derived data; Markdown remains usable without it.
		return store, nil, nil
	}
	if index.NeedsReindex() && hasProjects(dataDir) {
		// The index is new or was recreated for another schema version while
		// records exist (for example a fresh clone of the data repository):
		// the next search refills it from Markdown.
		_ = app.MarkIndexDirty(dataDir)
	}
	return store, index, nil
}

// hasProjects reports whether the data directory holds any project.
func hasProjects(dataDir string) bool {
	entries, err := os.ReadDir(filepath.Join(dataDir, "projects"))
	return err == nil && len(entries) > 0
}
