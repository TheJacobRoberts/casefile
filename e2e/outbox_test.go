package e2e_test

import (
	"bytes"
	"context"
	"io"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	casesv1 "github.com/TheJacobRoberts/casefile/gen/northwind/cases/v1"
	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/outbox"
	"github.com/TheJacobRoberts/casefile/internal/platform/rules"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
	"github.com/TheJacobRoberts/casefile/internal/scoring"
	"github.com/TheJacobRoberts/casefile/internal/seed"
)

// A seeded card-testing case produces exactly one case-created event on
// cases.events, keyed by the case ID, and a further hit absorbed into that case
// produces none. Everything between the seed tool and the topic is real: ingest,
// the scorer's consumer, Postgres, the outbox and the relay.
func TestCardTestingCaseReachesCasesEventsOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	paymentsTopic := testsupport.Topic(baseTopic)
	pool := testsupport.Postgres(t)
	rdb := redis.NewClient(&redis.Options{Addr: testsupport.Redis(t)})
	t.Cleanup(func() { _ = rdb.Close() })
	log := logging.New(io.Discard, "test")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := kafka.EnsureTopic(ctx, brokers, paymentsTopic, 3); err != nil {
		t.Fatal(err)
	}
	if err := kafka.EnsureTopic(ctx, brokers, kafka.TopicCasesEvents, 3); err != nil {
		t.Fatal(err)
	}
	// Only this test's relay publishes to cases.events on the shared broker, but
	// count from the offsets as they stand.
	startOffsets, err := kafka.EndOffsets(ctx, brokers, kafka.TopicCasesEvents)
	if err != nil {
		t.Fatal(err)
	}

	prod, err := kafka.NewProducer(brokers, paymentsTopic, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(prod.Close)
	ingestSrv := httptest.NewServer(newIngestHandler(prod, testsupport.IdempotencyStore(t, time.Hour), log))
	t.Cleanup(ingestSrv.Close)

	ruleSet := rules.Set{CardTesting: rules.CardTesting{MinCount: 3, MaxAmountMinor: 500, Window: time.Minute}}
	proc := &scoring.Processor{
		Rules:    ruleSet,
		Velocity: scoring.NewRedisVelocity(rdb),
		Cases:    scoring.NewPostgresCases(pool, 24*time.Hour),
		Log:      log,
	}
	var handled atomic.Int64
	cons := startConsumer(t, ctx, log, brokers, testsupport.Group("scorer-outbox"), paymentsTopic, func(ctx context.Context, rec *kgo.Record) error {
		err := proc.Handle(ctx, rec)
		if err == nil {
			handled.Add(1)
		}
		return err
	})

	relayProd, err := kafka.NewProducer(brokers, "", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relayProd.Close)
	relay := outbox.NewRelay(pool, relayProd, log, prometheus.NewRegistry(), 100, 50*time.Millisecond)
	relayDone := make(chan error, 1)
	go func() { relayDone <- relay.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-relayDone; err != nil {
			t.Errorf("relay: %v", err)
		}
	})

	backoffice := httptest.NewServer(casework.NewPostgresHandler(pool, log, prometheus.NewRegistry()))
	t.Cleanup(backoffice.Close)

	client := seed.NewClient(ingestSrv.URL, "test")
	sc, ok := seed.Lookup("card-testing")
	if !ok {
		t.Fatal("card-testing scenario is not registered")
	}
	var out bytes.Buffer
	env := seed.Env{Client: client, Rules: ruleSet, BackofficeURL: backoffice.URL, BackofficeToken: devusers.Analyst1.Token, WaitTimeout: 60 * time.Second, Out: &out}
	if err := sc(ctx, env); err != nil {
		t.Fatalf("scenario: %v\n%s", err, out.String())
	}
	var list caseList
	getJSON(t, backoffice.URL+"/v1/cases?status=", &list)
	if len(list.Cases) != 1 {
		t.Fatalf("cases = %+v, want exactly the card-testing case", list.Cases)
	}
	theCase := list.Cases[0]

	// The event arrives on cases.events, keyed by the case ID.
	rec := consumeByKey(t, brokers, kafka.TopicCasesEvents, theCase.ID)
	if string(rec.Key) != theCase.ID {
		t.Errorf("event key = %q, want the case ID %s", rec.Key, theCase.ID)
	}
	var ev casesv1.CaseEvent
	if err := proto.Unmarshal(rec.Value, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.GetType() != casesv1.CaseEvent_TYPE_CASE_CREATED || ev.GetCaseId() != theCase.ID || ev.GetAccountId() != "seed-cardtest-test" ||
		ev.GetRule() != rules.CardTestingName || ev.GetScore() != 60 || ev.GetTenantId() != tenant.NorthwindPay {
		t.Errorf("event = %v, want case-created for %s (card_testing, seed-cardtest-test, score 60)", &ev, theCase.ID)
	}
	// occurred_at is the case's created_at, stamped by the database's clock, which
	// in a container can drift from the host's: compare with the database's now().
	var dbNow time.Time
	if err := pool.QueryRow(ctx, "SELECT now()").Scan(&dbNow); err != nil {
		t.Fatal(err)
	}
	if d := dbNow.Sub(ev.GetOccurredAt().AsTime()); d > time.Minute || d < -time.Minute {
		t.Errorf("occurred_at = %v, want within a minute of the database's now() %v", ev.GetOccurredAt().AsTime(), dbNow)
	}

	// A further hit is absorbed into the open case: the scorer handles it, the
	// outbox gets nothing, and the topic still holds the one event.
	before := handled.Load()
	pay(t, ingestSrv.URL, "seed-cardtest-test", 100)
	eventually(t, "absorbed hit handled", func() bool { cons.check(t); return handled.Load() > before })
	eventually(t, "case score raised by the absorbed hit", func() bool {
		var c casework.Case
		getJSON(t, backoffice.URL+"/v1/cases/"+theCase.ID, &c)
		return c.Score == 65
	})
	b, err := sqlc.New(pool).OutboxBacklog(ctx)
	if err != nil || b.Unpublished != 0 {
		t.Fatalf("backlog = %+v, %v; want everything published", b, err)
	}
	var rows int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM outbox").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("outbox rows = %d, %v; want 1 (the absorbed hit writes none)", rows, err)
	}
	end, err := kafka.EndOffsets(ctx, brokers, kafka.TopicCasesEvents)
	if err != nil || end-startOffsets != 1 {
		t.Fatalf("cases.events gained %d records, %v; want exactly 1", end-startOffsets, err)
	}
}

// consumeByKey reads topic from the start until it finds a record with the key.
// The topic is shared with earlier runs in the same process, so it skips other
// cases' events.
func consumeByKey(t *testing.T, brokers []string, topic, key string) *kgo.Record {
	t.Helper()
	c, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for {
		f := c.PollFetches(ctx)
		if err := f.Err(); err != nil {
			t.Fatalf("waiting for case %s on %s: %v", key, topic, err)
		}
		for _, r := range f.Records() {
			if string(r.Key) == key {
				return r
			}
		}
	}
}
