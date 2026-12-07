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

// The takeaway store (deps.Takeaways) is wired in local and git mode, where
// the takeaway list use case reads the empty data directory, and left nil in
// server mode, where the use case reports domain.ErrUnsupported.
func TestTakeawayStoreIsWiredInLocalAndGitModeOnly(t *testing.T) {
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

			listed, err := runtime.App.ListTakeaways(ctx, app.TakeawayListOptions{IncludeGlobal: true})

			if err != nil || len(listed.Takeaways) != 0 || len(listed.Problems) != 0 {
				t.Fatalf("%s mode ListTakeaways = %+v, %v; want an empty list", mode, listed, err)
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

		_, err = runtime.App.ListTakeaways(context.Background(), app.TakeawayListOptions{})

		if !errors.Is(err, domain.ErrUnsupported) {
			t.Fatalf("server mode ListTakeaways = %v, want ErrUnsupported", err)
		}
	})
}
