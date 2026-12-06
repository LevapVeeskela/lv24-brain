package bootstrap_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The takeaway store (deps.Takeaways) is wired in local and git mode, where
// it lists the empty data directory, and left nil in server mode.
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

			store := runtime.TakeawayStore()

			if store == nil {
				t.Fatalf("%s mode has no takeaway store", mode)
			}
			takeaways, problems, err := store.ListTakeaways(ctx, ports.TakeawayFilter{})
			if err != nil || len(takeaways) != 0 || len(problems) != 0 {
				t.Fatalf("%s mode ListTakeaways = %v, %v, %v; want an empty list", mode, takeaways, problems, err)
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

		if store := runtime.TakeawayStore(); store != nil {
			t.Fatalf("server mode takeaway store = %T, want nil", store)
		}
	})
}
