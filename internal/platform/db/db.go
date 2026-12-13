// Package db holds the shared Postgres plumbing: the connection pool, the goose
// migrations and (in the sqlc subpackage) the generated query code.
//
// The schema is shared infrastructure, not owned by one context. Scoring writes
// cases and casework reads them, each through its own narrow interface over the
// sqlc Queries, so neither imports the other's packages.
package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

//go:embed migrations/*.sql
var migrations embed.FS

// AppRole is the Postgres role the services connect as. It can INSERT and SELECT
// on audit_log but not UPDATE or DELETE. Migrations run as the owner role.
const AppRole = "casefile_app"

// Connect opens a pool and waits until the database answers, so services can
// start before Postgres is ready.
func Connect(ctx context.Context, url string) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	for attempt := 1; ; attempt++ {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = pool.Ping(pctx)
		cancel()
		if err == nil {
			return pool, nil
		}
		if attempt >= 30 {
			pool.Close()
			return nil, fmt.Errorf("ping postgres: %w", err)
		}
		select {
		case <-ctx.Done():
			pool.Close()
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// Migrate applies pending goose migrations. It takes a Postgres advisory lock,
// so several services can call it at startup concurrently.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	sqlDB := stdlib.OpenDB(*pool.Config().ConnConfig)
	defer func() { _ = sqlDB.Close() }()
	return migrate(ctx, sqlDB)
}

// SetAppPassword sets the application role's password. Run it as the owner role
// after Migrate (which creates the role without one). The password is quoted by
// Postgres itself, not interpolated by the caller.
func SetAppPassword(ctx context.Context, owner *pgxpool.Pool, password string) error {
	var stmt string
	err := owner.QueryRow(ctx, "SELECT format('ALTER ROLE %I PASSWORD %L', $1::text, $2::text)", AppRole, password).Scan(&stmt)
	if err != nil {
		return fmt.Errorf("format set-password statement: %w", err)
	}
	if _, err := owner.Exec(ctx, stmt); err != nil {
		return fmt.Errorf("set %s password: %w", AppRole, err)
	}
	return nil
}

func migrate(ctx context.Context, sqlDB *sql.DB) error {
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return fmt.Errorf("create migration locker: %w", err)
	}
	fsys, err := migrationsFS()
	if err != nil {
		return err
	}
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, fsys, goose.WithSessionLocker(locker))
	if err != nil {
		return fmt.Errorf("create migration provider: %w", err)
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
}

func migrationsFS() (fs.FS, error) {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return nil, fmt.Errorf("open migrations: %w", err)
	}
	return sub, nil
}
