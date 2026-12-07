package server

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// bootstrapActor is the audit actor of account changes the server makes on
// start, outside any request.
const bootstrapActor = "system:bootstrap"

// superadminBootstrapper is implemented by stores that run the start-up
// account step atomically (memory and PostgreSQL).
type superadminBootstrapper interface {
	BootstrapSuperadmin(ctx context.Context, account domain.User, passwordHash string) (httpapi.BootstrapResult, error)
}

// bootstrapAccounts runs the start-up account step: the bootstrap account
// from the environment is created as superadmin when its login does not exist;
// when no superadmin exists (a deployment upgraded from a release without the
// role), the bootstrap account is promoted if it is an admin, otherwise the
// oldest admin, once and audited. The store decides create and promote under
// one lock, so two processes starting together promote at most one account.
func bootstrapAccounts(ctx context.Context, cfg Config, store httpapi.Store, logger *slog.Logger) error {
	bootstrapper, ok := store.(superadminBootstrapper)
	if !ok {
		return fmt.Errorf("server: store %T cannot bootstrap accounts", store)
	}
	ctx = ports.WithActor(ctx, bootstrapActor)
	account := domain.User{}
	hash := ""
	if cfg.BootstrapLogin != "" {
		var err error
		hash, err = auth.HashPassword(cfg.BootstrapPassword, cfg.PasswordParams)
		if err != nil {
			return fmt.Errorf("server: hash bootstrap password: %w", err)
		}
		account = domain.User{Login: cfg.BootstrapLogin, DisplayName: "Bootstrap administrator", AuthSource: "local"}
	}
	result, err := bootstrapper.BootstrapSuperadmin(ctx, account, hash)
	if err != nil {
		return fmt.Errorf("server: bootstrap accounts: %w", err)
	}
	if result.Promoted != nil {
		logger.Info("no superadmin existed; promoted an admin to superadmin", "user_id", result.Promoted.ID)
	}
	if cfg.BootstrapLogin != "" && result.SuperadminExisted {
		logger.Warn("bootstrap account variables are still set although a superadmin exists; " +
			"remove BRAIN_BOOTSTRAP_ADMIN_LOGIN and BRAIN_BOOTSTRAP_ADMIN_PASSWORD (a deleted bootstrap account is re-created as superadmin on the next start)")
	}
	return nil
}
