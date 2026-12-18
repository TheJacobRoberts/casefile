// Command migrate applies the database migrations as the owner role, sets the
// application role's password and, in development, loads the fixture users. It
// is the only process that holds the owner credentials: the services connect as
// the application role, which cannot change or delete audit history.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/TheJacobRoberts/casefile/internal/platform/config"
	"github.com/TheJacobRoberts/casefile/internal/platform/db"
	"github.com/TheJacobRoberts/casefile/internal/platform/identity"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
)

func main() {
	log := logging.New(os.Stdout, "migrate")
	slog.SetDefault(log)
	if err := run(log); err != nil {
		log.Error("migrate failed", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	password := os.Getenv("APP_DB_PASSWORD")
	if password == "" {
		return errors.New("APP_DB_PASSWORD is required: it becomes the " + db.AppRole + " password")
	}
	owner, err := db.Connect(ctx, config.String("MIGRATE_DATABASE_URL", "postgres://casefile:casefile@localhost:5432/casefile"))
	if err != nil {
		return err
	}
	defer owner.Close()
	if err := db.Migrate(ctx, owner); err != nil {
		return err
	}
	if err := db.SetAppPassword(ctx, owner, password); err != nil {
		return err
	}
	if config.String("SEED_DEV_USERS", "") == "true" {
		log.Warn("loading DEVELOPMENT users with publicly known tokens; never do this outside local development")
		if err := identity.LoadDevUsers(ctx, owner); err != nil {
			return err
		}
	}
	log.Info("migrations applied")
	return nil
}
