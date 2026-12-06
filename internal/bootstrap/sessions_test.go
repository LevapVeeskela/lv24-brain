package bootstrap_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The session store (deps.Sessions) is wired in local and git mode and left
// nil in server mode. Deps are private to the app, so the test observes the
// wiring through a session read: ErrUnsupported exactly when it is nil.
func TestSessionStoreIsWiredInLocalAndGitModeOnly(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{config.ModeLocal, config.ModeGit} {
		t.Run(mode, func(t *testing.T) {
			if mode == config.ModeGit {
				requireGit(t)
			}
			dataDir := filepath.Join(t.TempDir(), "brain")
			cfgPath := filepath.Join(dataDir, "brain.yaml")
			initCfg := config.Default()
			initCfg.Mode, initCfg.DataDir = mode, dataDir
			if _, err := app.New(initCfg, app.Dependencies{}).Init(ctx, app.InitOptions{
				ConfigPath: cfgPath, Mode: mode, DataDir: dataDir,
			}); err != nil {
				t.Fatalf("Init: %v", err)
			}
			cfg, err := config.Load(cfgPath)
			if err != nil {
				t.Fatalf("config.Load: %v", err)
			}
			runtime, err := bootstrap.Build(cfg)
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			defer func() { _ = runtime.Close() }()

			result, err := runtime.App.ListSessions(ctx, app.SessionListOptions{})

			if err != nil || result.Total != 0 {
				t.Fatalf("%s mode ListSessions = %+v, %v, want an empty list", mode, result, err)
			}
		})
	}
	t.Run(config.ModeServer, func(t *testing.T) {
		server, _ := newServerStub(t, "env-token")
		t.Setenv("BRAIN_TOKEN", "env-token")
		cfg := config.Default()
		cfg.Mode, cfg.ServerURL = config.ModeServer, server.URL
		runtime, err := bootstrap.BuildWithOptions(cfg, bootstrap.Options{Secrets: &fakeSecretStore{values: map[string]string{}}})
		if err != nil {
			t.Fatalf("BuildWithOptions: %v", err)
		}
		defer func() { _ = runtime.Close() }()

		_, err = runtime.App.ListSessions(ctx, app.SessionListOptions{})

		if !errors.Is(err, domain.ErrUnsupported) {
			t.Fatalf("server mode ListSessions err = %v, want ErrUnsupported", err)
		}
	})
}
