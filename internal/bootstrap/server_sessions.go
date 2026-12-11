package bootstrap

import (
	"context"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/httpclient"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/machineid"
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/version"
)

// ServerSessionUploadLevel is the most a server-mode client uploads with an
// event when no server policy is cached (domain.FallbackPolicy).
const ServerSessionUploadLevel = domain.CaptureMetadata

// serverClientDir returns the server URL of cfg and the per-user config
// directory of opts.
func serverClientDir(cfg config.BrainConfig, opts Options) (string, string, error) {
	if cfg.Mode != config.ModeServer {
		return "", "", domain.NewValidationError("config.mode", "must be server")
	}
	serverURL := strings.TrimSpace(cfg.ServerURL)
	if serverURL == "" {
		return "", "", domain.NewValidationError("config.server_url", "is required in server mode")
	}
	dir := strings.TrimSpace(opts.ConfigDir)
	if dir == "" {
		resolved, err := machineid.DefaultDir()
		if err != nil {
			return "", "", err
		}
		dir = resolved
	}
	return serverURL, dir, nil
}

func serverSessionClient(cfg config.BrainConfig, opts Options, queueFailedCreates bool) (*httpclient.Client, string, error) {
	serverURL, dir, err := serverClientDir(cfg, opts)
	if err != nil {
		return nil, "", err
	}
	secretStore := selectSecrets(opts)
	client, err := httpclient.New(httpclient.Config{
		BaseURL: serverURL, Token: resolveServerToken(secretStore), EngineVersion: version.Version,
	})
	if err != nil {
		return nil, "", err
	}
	if !staticTokenFromEnv() {
		auth, err := httpclient.NewAuth(client, secretStore)
		if err != nil {
			return nil, "", err
		}
		client.SetTokenProvider(auth)
	}
	client.SetOutbox(httpclient.NewFileOutbox(dir), queueFailedCreates)
	return client, dir, nil
}

// ServerSessionEvents wires the server-mode session event path for the
// session hooks (S4 §6.2): the event log appends to the machine-local log in
// the per-user config directory and uploads each hook event with the stored
// credential, queueing a retryable failure in the outbox; the pointers live
// in the same directory. It opens no record store, no index and no git, so
// the per-prompt and per-tool hooks stay fast.
func ServerSessionEvents(cfg config.BrainConfig, opts Options) (*httpclient.SessionEventUploader, ports.SessionPointerStore, error) {
	client, dir, err := serverSessionClient(cfg, opts, false)
	if err != nil {
		return nil, nil, err
	}
	log := fsstore.NewSessionLog(dir)
	level := ServerCapture(cfg, opts).Level
	return httpclient.NewSessionEventUploader(client, log, level), log, nil
}

// ServerCapture returns the capture settings of cfg with the level a
// server-mode client applies (S4 §7). With a fresh policy cached for the
// configured server it is domain.ServerPolicy.ClientCaptureLevel; without one
// (offline, 401, an older server, first run) the lower of the local level
// and metadata (domain.NoPolicyCaptureLevel). It reads the cache only, never
// the network. Local and git modes get cfg.EffectiveCapture unchanged.
func ServerCapture(cfg config.BrainConfig, opts Options) config.CaptureConfig {
	capture := cfg.EffectiveCapture()
	if cfg.Mode != config.ModeServer {
		return capture
	}
	local := capture.Level
	capture.Level = domain.NoPolicyCaptureLevel(local)
	if policies, err := cachedServerPolicies(cfg, opts); err == nil {
		if policy, ok := policies.Fresh(); ok {
			capture.Level = policy.ClientCaptureLevel(local)
		}
	}
	return capture
}

// cachedServerPolicies reads the policy cache without credentials: the
// client only names the server.
func cachedServerPolicies(cfg config.BrainConfig, opts Options) (*app.ServerPolicies, error) {
	serverURL, dir, err := serverClientDir(cfg, opts)
	if err != nil {
		return nil, err
	}
	client, err := httpclient.New(httpclient.Config{BaseURL: serverURL, EngineVersion: version.Version})
	if err != nil {
		return nil, err
	}
	return app.NewServerPolicies(client, httpclient.NewFilePolicyCache(dir), nil), nil
}

// policyCacheFor is the per-user policy cache of the server mode cfg, or nil
// when the config directory cannot be resolved.
func policyCacheFor(cfg config.BrainConfig, opts Options) ports.PolicyCache {
	_, dir, err := serverClientDir(cfg, opts)
	if err != nil {
		return nil
	}
	return httpclient.NewFilePolicyCache(dir)
}

// RefreshServerPolicy fetches the server policy with the stored credential
// and caches it for app.PolicyCacheTTL in the per-user config directory (S4
// §7). It is called at session start in server mode; its error is for the
// caller to ignore or log, never to fail a hook. Other modes do nothing.
func RefreshServerPolicy(ctx context.Context, cfg config.BrainConfig, opts Options) error {
	if cfg.Mode != config.ModeServer {
		return nil
	}
	client, dir, err := serverSessionClient(cfg, opts, false)
	if err != nil {
		return err
	}
	_, err = app.NewServerPolicies(client, httpclient.NewFilePolicyCache(dir), nil).Refresh(ctx)
	return err
}

// QueueServerSessionPut queues a session PUT into the outbox after a
// retryable offline failure (such as closing a session while offline).
func QueueServerSessionPut(cfg config.BrainConfig, opts Options, session domain.Session, cause error) error {
	client, _, err := serverSessionClient(cfg, opts, true)
	if err != nil {
		return err
	}
	return client.QueueSessionPut(session, cause)
}
