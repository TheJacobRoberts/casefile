package scoring

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	casesv1 "github.com/TheJacobRoberts/casefile/gen/northwind/cases/v1"
	"github.com/TheJacobRoberts/casefile/internal/platform/audit"
	"github.com/TheJacobRoberts/casefile/internal/platform/authz"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/outbox"
	"github.com/TheJacobRoberts/casefile/internal/platform/timeline"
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
func (c *PostgresCases) RecordEvent(ctx context.Context, tenantID, accountID, eventID string, ingestedAt time.Time, hits []RuleHit) (applied bool, results []HitResult, err error) {
	// The case write is one span (the Postgres transaction). The outbox rows it
	// writes store this span's context, so the relay's publish is its child.
	ctx, span := otel.Tracer(tracerName).Start(ctx, "scorer case write (postgres)",
		trace.WithAttributes(attribute.String("db.system.name", "postgresql"), attribute.Int("rule_hits", len(hits))))
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		opened := 0
		for _, r := range results {
			if r.Opened {
				opened++
			}
		}
		span.SetAttributes(attribute.Bool("applied", applied), attribute.Int("cases_opened", opened))
		span.End()
	}()
	tx, err := c.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return false, nil, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := sqlc.New(tx)
	if _, err := q.RecordProcessedEvent(ctx, sqlc.RecordProcessedEventParams{
		TenantID: tenantID, EventID: eventID, IngestedAt: pgtype.Timestamptz{Time: ingestedAt, Valid: true}, Retention: interval(c.retention),
	}); errors.Is(err, pgx.ErrNoRows) {
		return false, nil, nil // already processed
	} else if err != nil {
		return false, nil, fmt.Errorf("record processed event: %w", err)
	}
	if len(hits) > 0 {
		if err := q.UpsertAccount(ctx, sqlc.UpsertAccountParams{TenantID: tenantID, ID: accountID}); err != nil {
			return false, nil, fmt.Errorf("upsert account: %w", err)
		}
		for _, h := range hits {
			cs, err := q.OpenCase(ctx, sqlc.OpenCaseParams{
				TenantID: tenantID, AccountID: accountID, Rule: h.Rule, Score: int32(h.Score), //nolint:gosec // score is 0..100
			})
			if err != nil {
				return false, nil, fmt.Errorf("open %s case: %w", h.Rule, err)
			}
			results = append(results, HitResult{CaseID: cs.ID.String(), Rule: h.Rule, Opened: cs.Opened})
			// Timeline: the opening hit is "created" then "rule_hit"; an absorbed
			// hit is just "rule_hit". The upsert above holds the case row's lock.
			if cs.Opened {
				if err := timeline.Add(ctx, tx, tenantID, cs.ID, timeline.TypeCreated, timeline.SystemActor,
					map[string]any{"rule": cs.Rule, "account_id": cs.AccountID}); err != nil {
					return false, nil, err
				}
			}
			if err := timeline.Add(ctx, tx, tenantID, cs.ID, timeline.TypeRuleHit, timeline.SystemActor,
				map[string]any{"rule": h.Rule, "score": h.Score, "event_id": eventID}); err != nil {
				return false, nil, err
			}
			if err := audit.Write(ctx, tx, scorerAudit(cs, h, eventID)); err != nil {
				return false, nil, err
			}
			if !cs.Opened {
				continue // absorbed: the case already announced itself
			}
			// Written after the case row, in the same transaction: the case is
			// never visible without its event, and a rollback drops both.
			msg, err := caseCreatedMessage(cs)
			if err != nil {
				return false, nil, err
			}
			if _, err := outbox.Add(ctx, tx, msg); err != nil {
				return false, nil, fmt.Errorf("outbox case-created for %s: %w", cs.ID, err)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, nil, fmt.Errorf("commit: %w", err)
	}
	return true, results, nil
}

// scorerAudit builds the audit entry for a hit: case.opened or
// case.hit_absorbed, by the scorer as a system actor, about the case and its
// account. before is omitted because OpenCase does not return the previous
// score; after carries the hit's score and the case's resulting score.
func scorerAudit(cs sqlc.OpenCaseRow, h RuleHit, eventID string) audit.Entry {
	action := audit.ActionCaseHitAbsorbed
	if cs.Opened {
		action = audit.ActionCaseOpened
	}
	return audit.Entry{
		Actor: timeline.SystemActor, ActorKind: authz.KindSystem, Action: action, Target: audit.CaseTarget(cs.ID.String()),
		After: map[string]any{"rule": h.Rule, "score": h.Score, "case_score": cs.Score, "event_id": eventID},
	}.ForCase(cs.ID, cs.AccountID)
}

// caseCreatedMessage builds the outbox row announcing a newly opened case on
// cases.events, keyed by case ID.
func caseCreatedMessage(cs sqlc.OpenCaseRow) (outbox.Message, error) {
	payload, err := proto.Marshal(&casesv1.CaseEvent{
		Type:       casesv1.CaseEvent_TYPE_CASE_CREATED,
		CaseId:     cs.ID.String(),
		TenantId:   cs.TenantID,
		AccountId:  cs.AccountID,
		Rule:       cs.Rule,
		Score:      cs.Score,
		OccurredAt: timestamppb.New(cs.CreatedAt.Time),
	})
	if err != nil {
		return outbox.Message{}, fmt.Errorf("marshal case event: %w", err)
	}
	return outbox.Message{TenantID: cs.TenantID, Topic: kafka.TopicCasesEvents, Key: cs.ID.String(), Payload: payload}, nil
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
