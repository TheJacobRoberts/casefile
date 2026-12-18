package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/telemetry"
)

// relayLockID is the Postgres advisory lock that makes one relay the active one.
// ("outbox" in ASCII.)
const relayLockID int64 = 0x6f7574626f78

// Publisher delivers one record and returns only once it is acknowledged. A
// returned error means the outcome is unknown: the record may still be delivered.
type Publisher interface {
	PublishTo(ctx context.Context, topic string, key, value []byte, headers map[string]string) error
}

// Relay publishes unpublished outbox rows to Kafka and marks them published.
//
// Delivery is at least once. A row is marked published only after the broker has
// acknowledged it, so a crash (or an error marking the row) between the two
// republishes that row on the next run, and a row is never lost. Consumers must
// tolerate duplicates.
//
// Order. Rows are published in id order, one at a time, and a failed publish
// stops the batch rather than skipping the row, so a later row for the same key
// can never overtake an earlier one. Exactly one relay publishes at a time: Run
// takes a Postgres advisory lock, and a second instance waits as a standby until
// the first one's session ends. Ids are allocated at insert time, so a row with
// a lower id can become visible after a higher id has been published. The relay
// selects on "published_at IS NULL", not on an id watermark, so such a row is
// still published, on a later pass: order across unrelated keys is not promised.
// Order for one key holds because writers serialise on the keyed entity (see the
// package comment). The cost of strictness is head-of-line blocking: a row that
// can never be published stops every row behind it, which shows in the backlog
// metrics.
type Relay struct {
	pool      *pgxpool.Pool
	pub       Publisher
	log       *slog.Logger
	batchSize int32
	poll      time.Duration

	published *prometheus.CounterVec
	failures  prometheus.Counter
	backlog   prometheus.Gauge
	oldestAge prometheus.Gauge
}

// NewRelay returns a relay reading from pool (connected as the application
// role) and publishing through pub. It registers its metrics on reg.
func NewRelay(pool *pgxpool.Pool, pub Publisher, log *slog.Logger, reg prometheus.Registerer, batchSize int, poll time.Duration) *Relay {
	r := &Relay{
		pool: pool, pub: pub, log: log, batchSize: int32(batchSize), poll: poll, //nolint:gosec // small configured batch size
		published: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "outbox_relay_published_total", Help: "Outbox rows published and marked, by topic.",
		}, []string{"topic"}),
		failures: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "outbox_relay_publish_failures_total", Help: "Publish attempts that failed or whose row could not be marked published.",
		}),
		backlog: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "outbox_unpublished_rows", Help: "Outbox rows waiting to be published.",
		}),
		oldestAge: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "outbox_oldest_unpublished_age_seconds", Help: "Age of the oldest unpublished outbox row, 0 when there is none.",
		}),
	}
	reg.MustRegister(r.published, r.failures, r.backlog, r.oldestAge)
	return r
}

// Run takes the relay lock (waiting as a standby while another relay holds it),
// then publishes until ctx is cancelled, which returns nil. It returns an error
// only if its database session is lost; the caller should exit and be restarted,
// which re-takes the lock.
func (r *Relay) Run(ctx context.Context) error {
	pc, err := r.pool.Acquire(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("acquire connection: %w", err)
	}
	// The lock belongs to this session. Hijack takes the connection out of the
	// pool so closing it releases the lock; returning it would leave it held.
	conn := pc.Hijack()
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	r.log.Info("outbox relay waiting for the relay lock")
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", relayLockID); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("take relay lock: %w", err)
	}
	r.log.Info("outbox relay active")
	q := sqlc.New(conn)

	for {
		n, err := r.publishBatch(ctx, q)
		r.refreshBacklog(ctx, q)
		if conn.IsClosed() {
			if ctx.Err() != nil {
				return nil
			}
			return errors.New("database session lost")
		}
		wait := r.poll
		switch {
		case err != nil && ctx.Err() == nil:
			r.log.WarnContext(ctx, "outbox publish failed; will retry", "error", err)
		case err == nil && n == int(r.batchSize):
			wait = 0 // a full batch: more is probably waiting
		}
		if wait > 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(wait):
			}
		} else if ctx.Err() != nil {
			return nil
		}
	}
}

// maxRetryWait caps the backoff between RunWithRetry attempts.
const maxRetryWait = 30 * time.Second

// RunWithRetry runs Run until ctx is cancelled (then it returns nil). When Run
// fails because the database session was lost or could not be opened, it waits
// and runs again, which reconnects and re-takes the relay lock (or waits as a
// standby), so a Postgres outage or a killed session does not end the process.
// The wait starts at base, doubles per consecutive failure up to 30s, and resets
// once a run has lasted that long, so a long outage logs a warning every 30s
// rather than every base.
func (r *Relay) RunWithRetry(ctx context.Context, base time.Duration) error {
	wait := base
	for {
		started := time.Now()
		err := r.Run(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(started) >= maxRetryWait {
			wait = base
		}
		r.log.WarnContext(ctx, "outbox relay stopped; retrying", "error", err, "retry_in", wait.String())
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		wait = min(wait*2, maxRetryWait)
	}
}

// publishBatch publishes up to one batch of unpublished rows in id order and
// returns how many it published. It stops at the first failure.
func (r *Relay) publishBatch(ctx context.Context, q *sqlc.Queries) (int, error) {
	rows, err := q.ListUnpublishedOutbox(ctx, r.batchSize)
	if err != nil {
		return 0, fmt.Errorf("list unpublished: %w", err)
	}
	for i, row := range rows {
		if ctx.Err() != nil {
			return i, nil
		}
		var headers map[string]string
		if row.Headers != nil {
			if err := json.Unmarshal(row.Headers, &headers); err != nil {
				r.failures.Inc()
				return i, fmt.Errorf("outbox row %d: bad headers: %w", row.ID, err)
			}
		}
		// The row's stored trace context is the parent of the relay span, whose
		// child is the producer's publish span; the producer writes that span's
		// context over the stored traceparent, so consumers continue the trace.
		pctx, span := otel.Tracer("github.com/TheJacobRoberts/casefile/internal/platform/outbox").Start(
			telemetry.FromHeaders(ctx, headers), "outbox relay "+row.Topic, trace.WithSpanKind(trace.SpanKindProducer),
			trace.WithAttributes(attribute.Int64("outbox.row_id", row.ID), attribute.String("messaging.destination.name", row.Topic)))
		perr := r.pub.PublishTo(pctx, row.Topic, []byte(row.Key), row.Payload, headers)
		if perr != nil {
			span.RecordError(perr)
			span.SetStatus(codes.Error, perr.Error())
		}
		span.End()
		if err := perr; err != nil {
			r.log.WarnContext(pctx, "outbox row publish failed", "row_id", row.ID, "topic", row.Topic, "error", err)
			if ctx.Err() == nil {
				r.failures.Inc()
			}
			return i, fmt.Errorf("outbox row %d: %w", row.ID, err)
		}
		// Mark even if shutdown has begun: the record is out, and marking it avoids
		// a needless duplicate. If marking fails the row is republished later.
		mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := q.MarkOutboxPublished(mctx, row.ID)
		cancel()
		if err != nil {
			r.failures.Inc()
			return i, fmt.Errorf("outbox row %d: mark published (it will be republished): %w", row.ID, err)
		}
		r.published.WithLabelValues(row.Topic).Inc()
	}
	return len(rows), nil
}

func (r *Relay) refreshBacklog(ctx context.Context, q *sqlc.Queries) {
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	b, err := q.OutboxBacklog(bctx)
	if err != nil {
		if ctx.Err() == nil {
			r.log.WarnContext(ctx, "outbox backlog query failed", "error", err)
		}
		return
	}
	r.backlog.Set(float64(b.Unpublished))
	r.oldestAge.Set(b.OldestAgeSeconds)
}
