package scoring

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
)

// PostgresCases writes cases to the shared Postgres schema.
type PostgresCases struct {
	pool      *pgxpool.Pool
	retention time.Duration
}

// NewPostgresCases returns a CaseOpener backed by Postgres. retention is how
// long a processed source event suppresses redelivered copies; it must be the
// idempotency key's lifetime (ingest's IDEMPOTENCY_TTL), because after that a
// client may reuse a key and legitimately produce the same event ID again.
func NewPostgresCases(pool *pgxpool.Pool, retention time.Duration) *PostgresCases {
	return &PostgresCases{pool: pool, retention: retention}
}

func interval(d time.Duration) pgtype.Interval {
	return pgtype.Interval{Microseconds: d.Microseconds(), Valid: true}
}

// RecordEvent implements CaseOpener. The processed-event claim and, when any
// rule fired, the account row and one case write per hit are in one
// transaction, so a crash leaves all or none of them and a redelivered event is
// a no-op for every rule, even after a case closed.
func (c *PostgresCases) RecordEvent(ctx context.Context, tenantID, accountID, eventID string, ingestedAt time.Time, hits []RuleHit) (bool, error) {
	tx, err := c.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return false, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := sqlc.New(tx)
	if _, err := q.RecordProcessedEvent(ctx, sqlc.RecordProcessedEventParams{
		TenantID: tenantID, EventID: eventID, IngestedAt: pgtype.Timestamptz{Time: ingestedAt, Valid: true}, Retention: interval(c.retention),
	}); errors.Is(err, pgx.ErrNoRows) {
		return false, nil // already processed
	} else if err != nil {
		return false, fmt.Errorf("record processed event: %w", err)
	}
	if len(hits) > 0 {
		if err := q.UpsertAccount(ctx, sqlc.UpsertAccountParams{TenantID: tenantID, ID: accountID}); err != nil {
			return false, fmt.Errorf("upsert account: %w", err)
		}
		for _, h := range hits {
			if _, err := q.OpenCase(ctx, sqlc.OpenCaseParams{
				TenantID: tenantID, AccountID: accountID, Rule: h.Rule, Score: int32(h.Score), //nolint:gosec // score is 0..100
			}); err != nil {
				return false, fmt.Errorf("open %s case: %w", h.Rule, err)
			}
		}
	}
	return true, tx.Commit(ctx)
}

// PruneProcessedEvents deletes dedupe records older than the retention and
// returns how many it removed. Expired rows are already ignored, so this only
// bounds the table's size.
func (c *PostgresCases) PruneProcessedEvents(ctx context.Context) (int64, error) {
	n, err := sqlc.New(c.pool).PruneProcessedEvents(ctx, interval(c.retention))
	if err != nil {
		return 0, fmt.Errorf("prune processed events: %w", err)
	}
	return n, nil
}
