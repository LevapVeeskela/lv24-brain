package bootstrap

import (
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/httpclient"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/machineid"
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/version"
)

// ServerSessionUploadLevel is the most a server-mode client uploads with an
// event until the server publishes its capture policy (S4 WP6).
const ServerSessionUploadLevel = domain.CaptureMetadata

func serverSessionClient(cfg config.BrainConfig, opts Options, queueFailedCreates bool) (*httpclient.Client, string, error) {
	if cfg.Mode != config.ModeServer {
		return nil, "", domain.NewValidationError("config.mode", "must be server")
	}
	serverURL := strings.TrimSpace(cfg.ServerURL)
	if serverURL == "" {
		return nil, "", domain.NewValidationError("config.server_url", "is required in server mode")
	}
	dir := strings.TrimSpace(opts.ConfigDir)
	if dir == "" {
		resolved, err := machineid.DefaultDir()
		if err != nil {
			return nil, "", err
		}
		dir = resolved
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
	return httpclient.NewSessionEventUploader(client, log, ServerSessionUploadLevel), log, nil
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
