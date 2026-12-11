package main

import (
	"context"

	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
)

// The server policy in the session hooks (S4 §7). In server mode the capture
// level of a session comes from the server policy cached in the per-user
// config directory; session start refreshes that cache. Local and git modes
// keep the capture block of brain.yaml and write no policy file.

// sessionCapture is the capture settings the session hooks apply.
func sessionCapture(cfg config.BrainConfig, opts sessionOptions) config.CaptureConfig {
	if cfg.Mode != config.ModeServer {
		return cfg.EffectiveCapture()
	}
	return bootstrap.ServerCapture(cfg, sessionBuildOptions(opts))
}

// refreshSessionPolicy fetches the server policy at session start in server
// mode. A failure (offline, 401, an older server) keeps or drops the cache
// as app.ServerPolicies decides and is otherwise ignored: it never fails the
// hook and never writes to stdout.
func refreshSessionPolicy(ctx context.Context, cfg config.BrainConfig, opts sessionOptions) {
	if cfg.Mode != config.ModeServer {
		return
	}
	_ = bootstrap.RefreshServerPolicy(ctx, cfg, sessionBuildOptions(opts))
}
