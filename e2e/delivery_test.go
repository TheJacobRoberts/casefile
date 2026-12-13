package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
	"github.com/TheJacobRoberts/casefile/internal/scoring"
)

// deliveryEnv is real Redpanda, Postgres and Redis plus a backoffice server.
// Tests publish payment events straight to the topic, so they can repeat an
// event_id the way an ambiguous 503 retry does.
type deliveryEnv struct {
	ctx        context.Context
	brokers    []string
	backoffice string
	q          *sqlc.Queries
}

var rule = scoring.CardTesting{MinCount: 3, MaxAmountMinor: 500, Window: time.Minute}

func newDeliveryEnv(t *testing.T) (*deliveryEnv, func(topic string) *kafka.Producer, *scoring.Processor) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	brokers := testsupport.Redpanda(t)
	pool := testsupport.Postgres(t)
	rdb := redis.NewClient(&redis.Options{Addr: testsupport.Redis(t)})
	t.Cleanup(func() { _ = rdb.Close() })
	log := logging.New(io.Discard, "test")
	proc := &scoring.Processor{
		Rule:     rule,
		Velocity: scoring.NewRedisVelocity(rdb),
		Cases:    scoring.NewPostgresCases(pool, 24*time.Hour),
		Log:      log,
	}
	srv := httptest.NewServer(casework.NewHandler(casework.NewPostgresReader(pool), log, prometheus.NewRegistry()))
	t.Cleanup(srv.Close)
	env := &deliveryEnv{ctx: ctx, brokers: brokers, backoffice: srv.URL, q: sqlc.New(pool)}
	producer := func(topic string) *kafka.Producer {
		if err := kafka.EnsureTopic(ctx, brokers, topic, 1); err != nil {
			t.Fatal(err)
		}
		p, err := kafka.NewProducer(brokers, topic, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	return env, producer, proc
}

func paymentRecord(t *testing.T, eventID, account string, ingestedAt time.Time) []byte {
	t.Helper()
	b, err := proto.Marshal(&paymentsv1.PaymentEvent{
		EventId: eventID, TenantId: tenant.NorthwindPay, AccountId: account, AmountMinor: 100, Currency: "USD",
		OccurredAt: timestamppb.New(ingestedAt), IngestedAt: timestamppb.New(ingestedAt),
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func publish(t *testing.T, ctx context.Context, p *kafka.Producer, eventID, account string, ingestedAt time.Time) {
	t.Helper()
	if err := p.Publish(ctx, []byte(account), paymentRecord(t, eventID, account, ingestedAt)); err != nil {
		t.Fatal(err)
	}
}

// cases returns the account's cases in every status, through the backoffice API.
func (e *deliveryEnv) cases(t *testing.T, account string) []casework.Case {
	t.Helper()
	var list caseList
	if status := getJSON(t, e.backoffice+"/v1/cases?status=", &list); status != 200 {
		t.Fatalf("list cases status = %d", status)
	}
	var mine []casework.Case
	for _, c := range list.Cases {
		if c.AccountID == account {
			mine = append(mine, c)
		}
	}
	return mine
}

func (e *deliveryEnv) closeCase(t *testing.T, id string) {
	t.Helper()
	cid, err := uuid.Parse(id)
	if err != nil {
		t.Fatal(err)
	}
	res := "legitimate"
	if _, err := e.q.CloseCase(e.ctx, sqlc.CloseCaseParams{TenantID: tenant.NorthwindPay, ID: cid, Resolution: &res}); err != nil {
		t.Fatal(err)
	}
}

// counting wraps proc.Handle and counts successful handler calls per event ID.
type counting struct {
	proc *scoring.Processor
	mu   sync.Mutex
	seen map[string]int
}

func (c *counting) handle(ctx context.Context, rec *kgo.Record) error {
	if err := c.proc.Handle(ctx, rec); err != nil {
		return err
	}
	var ev paymentsv1.PaymentEvent
	_ = proto.Unmarshal(rec.Value, &ev)
	c.mu.Lock()
	c.seen[ev.GetEventId()]++
	c.mu.Unlock()
	return nil
}

func (c *counting) total() (n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range c.seen {
		n += v
	}
	return n
}

func (c *counting) count(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seen[id]
}

func TestRedeliveryAndRepeatedHitsThroughBackoffice(t *testing.T) {
	env, producer, proc := newDeliveryEnv(t)
	log := logging.New(io.Discard, "test")

	t.Run("redelivered event opens no second case, even after close", func(t *testing.T) {
		const topic = "payments.redelivery"
		prod := producer(topic)
		cnt := &counting{proc: proc, seen: map[string]int{}}
		cons := startConsumer(t, env.ctx, log, env.brokers, "g-redelivery", topic, cnt.handle)
		now := time.Now()
		for i := range 3 {
			publish(t, env.ctx, prod, fmt.Sprintf("r-%d", i), "acc-r", now)
		}
		eventually(t, "case opened", func() bool { cons.check(t); return len(env.cases(t, "acc-r")) == 1 })

		// The same event again, twice, with later timestamps: a retried publish.
		publish(t, env.ctx, prod, "r-2", "acc-r", now.Add(time.Second))
		publish(t, env.ctx, prod, "r-2", "acc-r", now.Add(2*time.Second))
		eventually(t, "duplicates handled", func() bool { cons.check(t); return cnt.count("r-2") == 3 })
		got := env.cases(t, "acc-r")
		if len(got) != 1 || got[0].Score != 60 || got[0].Status != "open" {
			t.Fatalf("cases = %+v, want one open case with score 60", got)
		}

		// Close the case; a further copy must not reopen it.
		env.closeCase(t, got[0].ID)
		publish(t, env.ctx, prod, "r-2", "acc-r", now.Add(3*time.Second))
		eventually(t, "post-close duplicate handled", func() bool { cons.check(t); return cnt.count("r-2") == 4 })
		got = env.cases(t, "acc-r")
		if len(got) != 1 || got[0].Status != "closed" {
			t.Fatalf("cases = %+v, want the one closed case and no new one", got)
		}

		// A genuinely new hit after the close opens a new case.
		publish(t, env.ctx, prod, "r-3", "acc-r", now.Add(4*time.Second))
		eventually(t, "new case after close", func() bool {
			cons.check(t)
			cs := env.cases(t, "acc-r")
			return len(cs) == 2
		})
		open := 0
		for _, c := range env.cases(t, "acc-r") {
			if c.Status == "open" {
				open++
				if c.Score != 65 {
					t.Errorf("new case score = %d, want 65 (r-2 counted once, r-3 once)", c.Score)
				}
			}
		}
		if open != 1 {
			t.Errorf("open cases = %d, want 1", open)
		}
	})

	t.Run("redelivered below-threshold event after close opens no case", func(t *testing.T) {
		const topic = "payments.belowthreshold"
		prod := producer(topic)
		cnt := &counting{proc: proc, seen: map[string]int{}}
		cons := startConsumer(t, env.ctx, log, env.brokers, "g-below", topic, cnt.handle)
		now := time.Now()
		for i := range 3 {
			publish(t, env.ctx, prod, fmt.Sprintf("b-%d", i), "acc-b", now)
		}
		eventually(t, "case opened", func() bool { cons.check(t); return len(env.cases(t, "acc-b")) == 1 })
		env.closeCase(t, env.cases(t, "acc-b")[0].ID)
		// b-1 was below the threshold when first delivered; now the count is 3.
		publish(t, env.ctx, prod, "b-1", "acc-b", now.Add(time.Second))
		eventually(t, "redelivery handled", func() bool { cons.check(t); return cnt.count("b-1") == 2 })
		got := env.cases(t, "acc-b")
		if len(got) != 1 || got[0].Status != "closed" {
			t.Fatalf("cases = %+v, want only the closed case", got)
		}
	})

	t.Run("repeated hits attach to the open case", func(t *testing.T) {
		const topic = "payments.hits"
		prod := producer(topic)
		cnt := &counting{proc: proc, seen: map[string]int{}}
		cons := startConsumer(t, env.ctx, log, env.brokers, "g-hits", topic, cnt.handle)
		now := time.Now()
		for i := range 5 {
			publish(t, env.ctx, prod, fmt.Sprintf("h-%d", i), "acc-h", now)
		}
		eventually(t, "all hits handled", func() bool { cons.check(t); return cnt.total() == 5 })
		mine := env.cases(t, "acc-h")
		if len(mine) != 1 || mine[0].Score != 70 || mine[0].Status != "open" {
			t.Fatalf("cases = %+v, want one open case with score 70", mine)
		}
	})

	t.Run("restart before the commit redelivers without a second case", func(t *testing.T) {
		const topic, group = "payments.restart", "g-restart"
		prod := producer(topic)
		now := time.Now()
		for i := range 3 {
			publish(t, env.ctx, prod, fmt.Sprintf("s-%d", i), "acc-s", now)
		}

		// First instance: finishes scoring s-2 (the case is written), then dies
		// before the offset is committed.
		var cnt1 atomic.Int64
		scored := make(chan struct{})
		crash := func(ctx context.Context, rec *kgo.Record) error {
			if err := proc.Handle(ctx, rec); err != nil {
				return err
			}
			if cnt1.Add(1) == 3 {
				close(scored)
				<-ctx.Done() // hold the commit until the instance is stopped
				return errors.New("crashed before commit")
			}
			return nil
		}
		first := startConsumer(t, env.ctx, log, env.brokers, group, topic, crash)
		select {
		case <-scored:
		case <-time.After(60 * time.Second):
			t.Fatal("first instance did not score the third record")
		}
		if err := first.stop(); err != nil {
			t.Fatal(err)
		}
		cs := env.cases(t, "acc-s")
		if len(cs) != 1 || cs[0].AccountID != "acc-s" {
			t.Fatalf("cases after first instance = %+v, want one", cs)
		}
		adm, err := kafka.NewAdmin(env.brokers)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(adm.Close)
		if n, err := adm.Committed(env.ctx, group, topic); err != nil || n != 2 {
			t.Fatalf("committed = %d, %v; want 2: the third record must be uncommitted", n, err)
		}
		// Even if the case was closed meanwhile, redelivery must not reopen it.
		env.closeCase(t, cs[0].ID)

		// Second instance in the same group gets the third record again.
		cnt := &counting{proc: proc, seen: map[string]int{}}
		cons := startConsumer(t, env.ctx, log, env.brokers, group, topic, cnt.handle)
		eventually(t, "s-2 redelivered, then committed", func() bool {
			cons.check(t)
			n, _ := adm.Committed(env.ctx, group, topic)
			return cnt.count("s-2") == 1 && n == 3
		})
		cs = env.cases(t, "acc-s")
		if len(cs) != 1 || cs[0].Status != "closed" {
			t.Fatalf("cases = %+v, want the single closed case and no duplicate", cs)
		}
	})
}
