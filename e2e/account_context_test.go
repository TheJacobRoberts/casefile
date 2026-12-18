package e2e_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/rules"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
	"github.com/TheJacobRoberts/casefile/internal/scoring"
	"github.com/TheJacobRoberts/casefile/internal/seed"
)

// accountEnv is ingest, the scorer and the backoffice (its API and its payments
// consumer, in its own group) over one topic.
type accountEnv struct {
	ingestURL, backoffice string
	prod                  *kafka.Producer
	brokers               []string
	topic                 string
	projected             atomic.Int64 // records the backoffice consumer has processed without error
	projectorCons         *consumer
	ctx                   context.Context
	ruleSet               rules.Set
}

func newAccountEnv(t *testing.T) *accountEnv {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	topic := testsupport.Topic(baseTopic)
	pool := testsupport.Postgres(t)
	rdb := redis.NewClient(&redis.Options{Addr: testsupport.Redis(t)})
	t.Cleanup(func() { _ = rdb.Close() })
	log := logging.New(io.Discard, "test")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := kafka.EnsureTopic(ctx, brokers, topic, 3); err != nil {
		t.Fatal(err)
	}
	prod, err := kafka.NewProducer(brokers, topic, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(prod.Close)
	ingestSrv := httptest.NewServer(newIngestHandler(prod, testsupport.IdempotencyStore(t, time.Hour), log))
	t.Cleanup(ingestSrv.Close)

	ruleSet := rules.Set{
		CardTesting:   rules.CardTesting{MinCount: 3, MaxAmountMinor: 500, Window: time.Minute},
		DeviceSharing: rules.DeviceSharing{MaxDevices: 2, Window: time.Minute},
	}
	proc := &scoring.Processor{
		Rules: ruleSet, Velocity: scoring.NewRedisVelocity(rdb),
		Cases: scoring.NewPostgresCases(pool, 24*time.Hour), Log: log,
	}
	startConsumer(t, ctx, log, brokers, testsupport.Group("scorer-account"), topic, proc.Handle)

	e := &accountEnv{ingestURL: ingestSrv.URL, prod: prod, brokers: brokers, topic: topic, ctx: ctx, ruleSet: ruleSet}
	proj := casework.NewPaymentProjector(pool, log, prometheus.NewRegistry(), 0)
	e.projectorCons = startConsumer(t, ctx, log, brokers, testsupport.Group("backoffice-account"), topic, func(ctx context.Context, rec *kgo.Record) error {
		err := proj.Handle(ctx, rec)
		if err == nil {
			e.projected.Add(1)
		}
		return err
	})
	backoffice := httptest.NewServer(casework.NewPostgresHandler(pool, log, prometheus.NewRegistry()))
	t.Cleanup(backoffice.Close)
	e.backoffice = backoffice.URL
	return e
}

func (e *accountEnv) account(t *testing.T, caseID string) casework.AccountContext {
	t.Helper()
	var ctxt casework.AccountContext
	if status := getJSON(t, e.backoffice+"/v1/cases/"+caseID+"/account", &ctxt); status != 200 {
		t.Fatalf("account context status = %d", status)
	}
	return ctxt
}

func (e *accountEnv) caseFor(t *testing.T, account string) casework.Case {
	t.Helper()
	var list caseList
	getJSON(t, e.backoffice+"/v1/cases?status=", &list)
	for _, c := range list.Cases {
		if c.AccountID == account {
			return c
		}
	}
	t.Fatalf("no case for %s in %+v", account, list.Cases)
	return casework.Case{}
}

func TestAccountContextCardTestingPaymentsAndRedelivery(t *testing.T) {
	e := newAccountEnv(t)
	for range 3 {
		pay(t, e.ingestURL, "acc-card", 100)
	}
	var c casework.Case
	eventually(t, "card-testing case", func() bool {
		var list caseList
		getJSON(t, e.backoffice+"/v1/cases", &list)
		if len(list.Cases) == 1 {
			c = list.Cases[0]
		}
		return c.ID != ""
	})
	eventually(t, "three payments in the account context", func() bool {
		return len(e.account(t, c.ID).Payments) == 3
	})
	got := e.account(t, c.ID)
	if got.AccountID != "acc-card" || got.Status != "active" {
		t.Errorf("context = %+v, want acc-card, active", got)
	}
	for i, p := range got.Payments {
		if p.EventID == "" || p.AmountMinor != 100 || p.Currency != "USD" || p.OccurredAt.IsZero() || p.IngestedAt.IsZero() {
			t.Errorf("payment %d incomplete: %+v", i, p)
		}
		if i > 0 && got.Payments[i-1].IngestedAt.Before(p.IngestedAt) {
			t.Errorf("payments are not newest first: %+v", got.Payments)
		}
	}

	// Republish two of the stored events byte-for-byte, as an ambiguous retry
	// or a redelivery would, then wait until the consumer has processed them.
	before := e.projected.Load()
	for _, p := range got.Payments[:2] {
		ev := &paymentsv1.PaymentEvent{
			EventId: p.EventID, TenantId: "northwind-pay", AccountId: "acc-card", AmountMinor: p.AmountMinor, Currency: p.Currency,
			OccurredAt: timestamppb.New(p.OccurredAt), IngestedAt: timestamppb.New(p.IngestedAt.Add(time.Minute)),
		}
		b, err := proto.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.prod.Publish(e.ctx, []byte("acc-card"), b); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "republished events processed", func() bool {
		e.projectorCons.check(t)
		return e.projected.Load() >= before+2
	})
	after := e.account(t, c.ID)
	if len(after.Payments) != 3 {
		t.Errorf("after redelivery: %d payments, want 3: %+v", len(after.Payments), after.Payments)
	}
}

func TestAccountContextSharedDeviceRing(t *testing.T) {
	e := newAccountEnv(t)
	sc, ok := seed.Lookup("shared-device-ring")
	if !ok {
		t.Fatal("shared-device-ring scenario is not registered")
	}
	var out bytes.Buffer
	env := seed.Env{
		Client: seed.NewClient(e.ingestURL, "ring"), Rules: e.ruleSet, BackofficeURL: e.backoffice,
		BackofficeToken: devusers.Analyst1.Token, WaitTimeout: 60 * time.Second, Out: &out,
	}
	if err := sc(e.ctx, env); err != nil {
		t.Fatalf("scenario: %v\n%s", err, out.String())
	}
	ring := "seed-devring-ring"
	c := e.caseFor(t, ring)
	want := 3 + seed.RingLinkedAccounts // ring payments plus the linked accounts' payments
	eventually(t, "ring payments and links projected", func() bool {
		got := e.account(t, c.ID)
		return len(got.Payments) == 3 && len(got.LinkedAccounts) == seed.RingLinkedAccounts && int(e.projected.Load()) >= want
	})
	got := e.account(t, c.ID)
	if len(got.Devices) != 3 {
		t.Errorf("devices = %+v, want the ring's 3", got.Devices)
	}
	var linked []string
	for i, l := range got.LinkedAccounts {
		linked = append(linked, l.AccountID)
		wantDevice := fmt.Sprintf("seed-ring-ring-%d", i+1)
		if !slices.Equal(l.SharedDevices, []string{wantDevice}) {
			t.Errorf("linked %s shares %v, want [%s]", l.AccountID, l.SharedDevices, wantDevice)
		}
	}
	if !slices.Equal(linked, []string{ring + "-linked-1", ring + "-linked-2"}) {
		t.Errorf("linked accounts = %v", linked)
	}
}

// A malformed event is dead-lettered by the backoffice consumer too: it is
// committed and the payment behind it is projected.
func TestAccountConsumerDeadLettersPoisonEvent(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	topic := testsupport.Topic(baseTopic)
	dlqTopic := testsupport.Topic(kafka.TopicPaymentsDLQ)
	pool := testsupport.Postgres(t)
	log := logging.New(io.Discard, "test")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	for _, tp := range []string{topic, dlqTopic} {
		if err := kafka.EnsureTopic(ctx, brokers, tp, 1); err != nil {
			t.Fatal(err)
		}
	}
	prod, err := kafka.NewProducer(brokers, topic, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(prod.Close)
	if err := prod.Publish(ctx, []byte("acc-poison"), []byte("\xff\xff not protobuf")); err != nil {
		t.Fatal(err)
	}
	ev, err := proto.Marshal(&paymentsv1.PaymentEvent{
		EventId: "behind", TenantId: "northwind-pay", AccountId: "acc-behind", AmountMinor: 1, Currency: "USD",
		IngestedAt: timestamppb.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := prod.Publish(ctx, []byte("acc-behind"), ev); err != nil {
		t.Fatal(err)
	}

	proj := casework.NewPaymentProjector(pool, log, prometheus.NewRegistry(), 0)
	group := testsupport.Group("backoffice-poison")
	cons := startConsumer(t, ctx, log, brokers, group, topic, proj.Handle, kafka.WithDeadLetterTopic(dlqTopic))
	store := casework.NewPostgresStore(pool)
	eventually(t, "the payment behind the poison event is projected", func() bool {
		cons.check(t)
		got, err := store.ForAccount(ctx, "acc-behind", 10)
		return err == nil && len(got.Payments) == 1
	})
	adm, err := kafka.NewAdmin(brokers)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adm.Close)
	eventually(t, "both records committed", func() bool {
		n, err := adm.Committed(ctx, group, topic)
		return err == nil && n == 2
	})
	dl := readFirst(t, brokers, dlqTopic)
	hdr := map[string]string{}
	for _, h := range dl.Headers {
		hdr[h.Key] = string(h.Value)
	}
	if string(dl.Key) != "acc-poison" || hdr[kafka.HeaderConsumerGroup] != group || hdr[kafka.HeaderSourceOffset] != "0" {
		t.Errorf("dead letter = key %q headers %v", dl.Key, hdr)
	}
}
