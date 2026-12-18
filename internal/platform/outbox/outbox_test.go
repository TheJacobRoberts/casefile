package outbox_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/outbox"
	"github.com/TheJacobRoberts/casefile/internal/platform/telemetry/testtrace"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

// env is a migrated database, a broker, one unique topic and a producer.
type env struct {
	pool    *pgxpool.Pool
	brokers []string
	topic   string
	prod    *kafka.Producer
}

func newEnv(t *testing.T) *env {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	e := &env{pool: testsupport.Postgres(t), brokers: testsupport.Redpanda(t), topic: testsupport.Topic("outbox.test")}
	if err := kafka.EnsureTopic(context.Background(), e.brokers, e.topic, 3); err != nil {
		t.Fatal(err)
	}
	prod, err := kafka.NewProducer(e.brokers, "", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(prod.Close)
	e.prod = prod
	return e
}

// add writes one outbox row in its own committed transaction and returns its id.
func (e *env) add(t *testing.T, key string, n int) int64 {
	t.Helper()
	tx, err := e.pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	id := addIn(t, tx, e.topic, key, n)
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	return id
}

func addIn(t *testing.T, tx pgx.Tx, topic, key string, n int) int64 {
	t.Helper()
	id, err := outbox.Add(context.Background(), tx, outbox.Message{
		TenantID: tenant.NorthwindPay, Topic: topic, Key: key, Payload: []byte(fmt.Sprintf("payload-%d", n)),
		Headers: map[string]string{"n": fmt.Sprint(n)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (e *env) relay(pub outbox.Publisher, batch int) *outbox.Relay {
	return outbox.NewRelay(e.pool, pub, logging.New(io.Discard, "test"), prometheus.NewRegistry(), batch, 20*time.Millisecond)
}

// run starts the relay in the background; stop cancels it and waits for Run.
func run(t *testing.T, r *outbox.Relay) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("relay: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func (e *env) unpublished(t *testing.T) int64 {
	t.Helper()
	b, err := sqlc.New(e.pool).OutboxBacklog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return b.Unpublished
}

func (e *env) waitDrained(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for e.unpublished(t) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("outbox not drained: %d rows unpublished", e.unpublished(t))
		}
		time.Sleep(20 * time.Millisecond) //nolint:forbidigo // poll interval of a deadline loop
	}
}

// consume reads the topic from the start until it has want records, or fails.
func (e *env) consume(t *testing.T, want int) []*kgo.Record {
	t.Helper()
	c, err := kgo.NewClient(kgo.SeedBrokers(e.brokers...), kgo.ConsumeTopics(e.topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var recs []*kgo.Record
	for len(recs) < want {
		f := c.PollFetches(ctx)
		if err := f.Err(); err != nil {
			t.Fatalf("got %d of %d records: %v", len(recs), want, err)
		}
		recs = append(recs, f.Records()...)
	}
	return recs
}

// endOffsets is how many records the topic holds in total.
func (e *env) endOffsets(t *testing.T) int64 {
	t.Helper()
	n, err := kafka.EndOffsets(context.Background(), e.brokers, e.topic)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRelayPublishesInOrderKeyedWithHeaders(t *testing.T) {
	e := newEnv(t)
	const rows = 30
	for i := range rows {
		e.add(t, fmt.Sprintf("case-%d", i%3), i)
	}
	// Small batches, so the order must hold across batch boundaries.
	run(t, e.relay(e.prod, 4))
	e.waitDrained(t)

	recs := e.consume(t, rows)
	if len(recs) != rows {
		t.Fatalf("got %d records, want exactly %d", len(recs), rows)
	}
	// Per key, records appear in insertion order (and so does the payload sequence).
	last := map[string]int{}
	for _, r := range recs {
		var n int
		if _, err := fmt.Sscanf(string(r.Value), "payload-%d", &n); err != nil {
			t.Fatalf("payload %q: %v", r.Value, err)
		}
		if n%3 != int(r.Key[len(r.Key)-1]-'0') {
			t.Errorf("record %q has key %q", r.Value, r.Key)
		}
		if prev, ok := last[string(r.Key)]; ok && n < prev {
			t.Errorf("key %s: payload %d arrived after %d", r.Key, n, prev)
		}
		last[string(r.Key)] = n
		var hdr string
		for _, h := range r.Headers {
			if h.Key == "n" {
				hdr = string(h.Value)
			}
		}
		if hdr != fmt.Sprint(n) {
			t.Errorf("record %q header n = %q, want %d", r.Value, hdr, n)
		}
	}
}

// failAfter publishes through the real producer but, once n records are out,
// reports the next one as an ambiguous failure after it has in fact been
// delivered (like a timeout after the broker acknowledged), and cancels the relay.
type failAfter struct {
	inner  outbox.Publisher
	n      int
	cancel func()
	sent   atomic.Int64
}

func (f *failAfter) PublishTo(ctx context.Context, topic string, key, value []byte, headers map[string]string) error {
	if err := f.inner.PublishTo(ctx, topic, key, value, headers); err != nil {
		return err
	}
	if int(f.sent.Add(1)) > f.n {
		f.cancel()
		return errors.New("simulated timeout after delivery")
	}
	return nil
}

func TestRelayRestartMidBatchLosesNothing(t *testing.T) {
	e := newEnv(t)
	const rows = 10
	for i := range rows {
		e.add(t, fmt.Sprintf("case-%d", i), i)
	}

	// First relay dies mid-batch: 3 rows published and marked, the 4th delivered
	// but reported failed (so left unmarked), the other 6 never attempted.
	ctx, cancel := context.WithCancel(context.Background())
	fa := &failAfter{inner: e.prod, n: 3, cancel: cancel}
	r1 := e.relay(fa, rows)
	if err := r1.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.unpublished(t); got != rows-3 {
		t.Fatalf("after the crash %d rows are unpublished, want %d", got, rows-3)
	}

	// A fresh relay (the restart) publishes the rest.
	run(t, e.relay(e.prod, rows))
	e.waitDrained(t)

	// 3 + the delivered-but-unmarked one twice + 6: duplicates are allowed, losses
	// are not.
	recs := e.consume(t, rows+1)
	seen := map[string]int{}
	for _, r := range recs {
		seen[string(r.Value)]++
	}
	for i := range rows {
		if seen[fmt.Sprintf("payload-%d", i)] == 0 {
			t.Errorf("payload-%d was lost", i)
		}
	}
	if len(recs) != rows+1 {
		t.Errorf("got %d records, want %d (every row once, the unmarked one twice)", len(recs), rows+1)
	}
}

func TestRolledBackTransactionPublishesNothing(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	addIn(t, tx, e.topic, "rolled-back", 0)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	e.add(t, "committed", 1)

	run(t, e.relay(e.prod, 10))
	e.waitDrained(t)
	// The committed row is the positive signal that the relay ran past the
	// rolled-back one.
	recs := e.consume(t, 1)
	if len(recs) != 1 || string(recs[0].Key) != "committed" {
		t.Fatalf("records = %v, want only the committed row", recs)
	}
	if n := e.endOffsets(t); n != 1 {
		t.Errorf("topic holds %d records, want 1", n)
	}
	var total int
	if err := e.pool.QueryRow(ctx, "SELECT count(*) FROM outbox").Scan(&total); err != nil || total != 1 {
		t.Errorf("outbox rows = %d, %v; want 1", total, err)
	}
}

// A row whose transaction commits after a higher id has been published must
// still be published, and not before its own commit.
func TestLateCommitWithLowerIDIsNotLost(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	slow, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	slowID := addIn(t, slow, e.topic, "case-slow", 1) // lower id, still open
	fastID := e.add(t, "case-fast", 2)                // higher id, committed
	if slowID >= fastID {
		t.Fatalf("ids %d, %d: want the open transaction to hold the lower id", slowID, fastID)
	}

	run(t, e.relay(e.prod, 10))
	first := e.consume(t, 1)
	if string(first[0].Key) != "case-fast" {
		t.Fatalf("first record key = %q, want case-fast", first[0].Key)
	}
	if err := slow.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	e.waitDrained(t)
	recs := e.consume(t, 2)
	if len(recs) != 2 {
		t.Fatalf("got %d records, want 2: the late committer was lost", len(recs))
	}
}

// Only one relay publishes at a time: a second instance waits on the lock.
func TestSecondRelayIsStandby(t *testing.T) {
	e := newEnv(t)
	const rows = 20
	for i := range rows {
		e.add(t, fmt.Sprintf("case-%d", i), i)
	}
	// Relay 1 is the active one once it has drained the rows (it holds the lock).
	stop1 := run(t, e.relay(e.prod, 3))
	e.waitDrained(t)
	// Relay 2 starts while relay 1 holds the lock, so it is the standby.
	run(t, e.relay(e.prod, 3))
	if n := e.endOffsets(t); n != rows {
		t.Errorf("topic holds %d records, want exactly %d: two relays published the same rows", n, rows)
	}
	// Stopping relay 1 hands over to the standby, which publishes the next row.
	stop1()
	e.add(t, "after-failover", 99)
	e.waitDrained(t)
	if n := e.endOffsets(t); n != rows+1 {
		t.Errorf("topic holds %d records after failover, want %d", n, rows+1)
	}
}

// The application role may add rows and stamp published_at, and nothing else:
// it cannot rewrite what a domain transaction wrote or delete rows.
func TestAppRoleCanOnlyInsertAndMarkPublished(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	id := e.add(t, "k", 1)
	if _, err := e.pool.Exec(ctx, "UPDATE outbox SET published_at = now() WHERE id = $1", id); err != nil {
		t.Errorf("marking published: %v", err)
	}
	for _, stmt := range []string{
		"UPDATE outbox SET payload = 'x'::bytea",
		"UPDATE outbox SET key = 'other'",
		"UPDATE outbox SET topic = 'other'",
		"DELETE FROM outbox",
		"TRUNCATE outbox",
	} {
		if _, err := e.pool.Exec(ctx, stmt); err == nil {
			t.Errorf("%q succeeded for the application role, want permission denied", stmt)
		}
	}
}

// The trace context active when a row is written travels through the outbox and
// the relay to Kafka: the published record's traceparent is in the writer's
// trace, and the relay's span is a child of the writer's span.
func TestOutboxCarriesTraceContextThroughRelay(t *testing.T) {
	spans := testtrace.Install(t)
	e := newEnv(t)

	ctx, writer := otel.Tracer("test").Start(context.Background(), "case write")
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := outbox.Add(ctx, tx, outbox.Message{TenantID: tenant.NorthwindPay, Topic: e.topic, Key: "c1", Payload: []byte("p"), Headers: map[string]string{"n": "1"}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	writer.End()

	run(t, e.relay(e.prod, 10))
	e.waitDrained(t)
	rec := e.consume(t, 1)[0]

	var traceparent, n string
	for _, h := range rec.Headers {
		switch h.Key {
		case "traceparent":
			traceparent = string(h.Value)
		case "n":
			n = string(h.Value)
		}
	}
	if n != "1" {
		t.Errorf("caller's header lost: n = %q", n)
	}
	got := trace.SpanContextFromContext(otel.GetTextMapPropagator().Extract(context.Background(), propagation.MapCarrier{"traceparent": traceparent}))
	if !got.IsValid() || got.TraceID() != writer.SpanContext().TraceID() {
		t.Fatalf("published traceparent %q is not in the writer's trace %s", traceparent, writer.SpanContext().TraceID())
	}
	// The record's parent is the relay's publish span, whose ancestor is the writer.
	byID := map[trace.SpanID]sdktrace.ReadOnlySpan{}
	for _, s := range spans.Ended() {
		byID[s.SpanContext().SpanID()] = s
	}
	pub, ok := byID[got.SpanID()]
	if !ok {
		t.Fatalf("no ended span %s for the record's traceparent", got.SpanID())
	}
	relay := byID[pub.Parent().SpanID()]
	if relay == nil || relay.Parent().SpanID() != writer.SpanContext().SpanID() {
		t.Errorf("relay span is not a child of the writer's span")
	}
}

type alwaysFails struct{}

func (alwaysFails) PublishTo(context.Context, string, []byte, []byte, map[string]string) error {
	return errors.New("broker down")
}

// lockedBuffer is a bytes.Buffer safe for the relay goroutine to write.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// The relay's failure log for a row carries the trace of the request that wrote
// the row, so the failure can be found from the trace.
func TestRelayPublishFailureLogCarriesRowTraceID(t *testing.T) {
	testtrace.Install(t)
	e := newEnv(t)
	ctx, writer := otel.Tracer("test").Start(context.Background(), "case write")
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := outbox.Add(ctx, tx, outbox.Message{TenantID: tenant.NorthwindPay, Topic: e.topic, Key: "c1", Payload: []byte("p")}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	writer.End()

	var buf lockedBuffer
	r := outbox.NewRelay(e.pool, alwaysFails{}, logging.New(&buf, "test"), prometheus.NewRegistry(), 10, 20*time.Millisecond)
	run(t, r)

	deadline := time.Now().Add(30 * time.Second)
	for {
		for _, l := range strings.Split(buf.String(), "\n") {
			var m map[string]any
			if json.Unmarshal([]byte(l), &m) == nil && m["msg"] == "outbox row publish failed" {
				if m["trace_id"] != writer.SpanContext().TraceID().String() {
					t.Fatalf("trace_id = %v, want the writer's %s", m["trace_id"], writer.SpanContext().TraceID())
				}
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no failure line logged: %q", buf.String())
		}
		time.Sleep(20 * time.Millisecond) //nolint:forbidigo // poll interval of a deadline loop
	}
}

// lockHolders returns the backend pids that currently hold a relay-style
// advisory lock in the test database.
func lockHolders(t *testing.T, owner *pgxpool.Pool) []int32 {
	t.Helper()
	rows, err := owner.Query(context.Background(),
		`SELECT pid FROM pg_locks WHERE locktype = 'advisory' AND granted AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var pids []int32
	for rows.Next() {
		var pid int32
		if err := rows.Scan(&pid); err != nil {
			t.Fatal(err)
		}
		pids = append(pids, pid)
	}
	return pids
}

// waitHolder waits until exactly one session holds the lock and returns it; if
// not is non-zero it must be a different session.
func waitHolder(t *testing.T, owner *pgxpool.Pool, not int32) int32 {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if h := lockHolders(t, owner); len(h) == 1 && h[0] != not {
			return h[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("no single new lock holder (not %d), holders %v", not, lockHolders(t, owner))
		}
		time.Sleep(20 * time.Millisecond) //nolint:forbidigo // poll interval of a deadline loop
	}
}

func runRetry(t *testing.T, r *outbox.Relay) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.RunWithRetry(ctx, 20*time.Millisecond) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("relay: %v", err)
		}
	})
}

// Killing the active relay's database session must not end the relay: it
// re-takes the lock and publishes rows added afterwards, with no duplicates.
func TestRelaySurvivesLosingItsSession(t *testing.T) {
	app, owner := testsupport.PostgresWithOwner(t)
	e := newEnv(t)
	e.pool = app
	e.add(t, "before", 1)
	runRetry(t, e.relay(e.prod, 10))
	e.waitDrained(t)
	pid := waitHolder(t, owner, 0)

	if _, err := owner.Exec(context.Background(), "SELECT pg_terminate_backend($1)", pid); err != nil {
		t.Fatal(err)
	}
	waitHolder(t, owner, pid)
	e.add(t, "after", 2)
	e.waitDrained(t)
	if n := e.endOffsets(t); n != 2 {
		t.Errorf("topic holds %d records, want 2", n)
	}
}

// With a standby running, killing the active session leaves exactly one active
// relay, and every row is published exactly once.
func TestOneRelayActiveAfterSessionKillWithStandby(t *testing.T) {
	app, owner := testsupport.PostgresWithOwner(t)
	e := newEnv(t)
	e.pool = app
	runRetry(t, e.relay(e.prod, 10))
	pid := waitHolder(t, owner, 0)
	runRetry(t, e.relay(e.prod, 10)) // standby: blocked on the lock
	e.add(t, "one", 1)
	e.waitDrained(t)

	if _, err := owner.Exec(context.Background(), "SELECT pg_terminate_backend($1)", pid); err != nil {
		t.Fatal(err)
	}
	waitHolder(t, owner, pid)
	e.add(t, "two", 2)
	e.waitDrained(t)
	time.Sleep(300 * time.Millisecond) //nolint:forbidigo // quiet window: a second lock holder has no positive signal; a second holder would show up by now
	if h := lockHolders(t, owner); len(h) != 1 {
		t.Errorf("lock holders = %v, want exactly one active relay", h)
	}
	if n := e.endOffsets(t); n != 2 {
		t.Errorf("topic holds %d records, want 2", n)
	}
}
