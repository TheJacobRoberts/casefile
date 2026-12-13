package scoring

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
)

// PostgresCases writes cases to the shared Postgres schema.
type PostgresCases struct {
	pool *pgxpool.Pool
}

// NewPostgresCases returns a CaseOpener backed by Postgres.
func NewPostgresCases(pool *pgxpool.Pool) *PostgresCases { return &PostgresCases{pool: pool} }

// OpenCase implements CaseOpener. The account row and the case are written in
// one transaction.
func (c *PostgresCases) OpenCase(ctx context.Context, tenantID, accountID, rule string, score int) error {
	tx, err := c.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := sqlc.New(tx)
	if err := q.UpsertAccount(ctx, sqlc.UpsertAccountParams{TenantID: tenantID, ID: accountID}); err != nil {
		return fmt.Errorf("upsert account: %w", err)
	}
	if _, err := q.OpenCase(ctx, sqlc.OpenCaseParams{
		TenantID: tenantID, AccountID: accountID, Rule: rule, Score: int32(score), //nolint:gosec // score is 0..100
	}); err != nil {
		return fmt.Errorf("open case: %w", err)
	}
	return tx.Commit(ctx)
}
