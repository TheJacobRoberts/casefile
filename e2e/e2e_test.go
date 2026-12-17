// Package e2e holds the primary end-to-end test: payments go in through the
// ingest API and the result is asserted only through the backoffice API.
package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/ingest"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/idempotency"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/rules"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
	"github.com/TheJacobRoberts/casefile/internal/scoring"
)

// baseTopic is the production topic name; tests share one broker and use Topic(baseTopic).
const baseTopic = "payments.events"

type caseList struct {
	Cases []casework.Case `json:"cases"`
}

func getJSON(t *testing.T, url string, v any) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+devusers.Analyst1.Token)
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // test URL
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if v != nil && resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("decode %s: %v", b, err)
		}
	}
	return resp.StatusCode
}

var keySeq atomic.Int64

func pay(t *testing.T, ingestURL, account string, amountMinor int) {
	t.Helper()
	body := fmt.Sprintf(`{"account_id":%q,"amount_minor":%d,"currency":"USD"}`, account, amountMinor)
	req, err := http.NewRequest(http.MethodPost, ingestURL+"/v1/payments", strings.NewReader(body)) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(ingest.IdempotencyKeyHeader, fmt.Sprintf("e2e-key-%d", keySeq.Add(1)))
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // test URL
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("ingest status = %d, want 202", resp.StatusCode)
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(200 * time.Millisecond) //nolint:forbidigo // poll interval of a deadline loop
	}
	t.Fatalf("timed out waiting for %s", what)
}

// consumer runs kafka.Consume in the background. done closes when Consume
// returns, so tests can fail fast with the real error and cleanup never waits
// on a channel something else has drained.
type consumer struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error // valid once done is closed
}

func startConsumer(t *testing.T, ctx context.Context, log *slog.Logger, brokers []string, group, topic string, h kafka.Handler, opts ...kafka.Option) *consumer {
	t.Helper()
	cctx, cancel := context.WithCancel(ctx)
	c := &consumer{cancel: cancel, done: make(chan struct{})}
	go func() {
		c.err = kafka.Consume(cctx, log, brokers, group, topic, h, opts...)
		close(c.done)
	}()
	t.Cleanup(func() {
		if err := c.stop(); err != nil {
			t.Errorf("consume: %v", err)
		}
	})
	return c
}

// stop cancels the consumer and waits for Consume to return.
func (c *consumer) stop() error {
	c.cancel()
	<-c.done
	return c.err
}

// check fails the test now if Consume has returned on its own.
func (c *consumer) check(t *testing.T) {
	t.Helper()
	select {
	case <-c.done:
		t.Fatalf("consume returned early: %v", c.err)
	default:
	}
}

func TestCardTestingOpensCaseVisibleInBackoffice(t *testing.T) {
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

	store := testsupport.IdempotencyStore(t, time.Hour)
	prod, err := kafka.NewProducer(brokers, topic, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(prod.Close)
	ingestSrv := httptest.NewServer(newIngestHandler(prod, store, log))
	t.Cleanup(ingestSrv.Close)

	proc := &scoring.Processor{
		Rules:    rules.Set{CardTesting: rules.CardTesting{MinCount: 3, MaxAmountMinor: 500, Window: time.Minute}},
		Velocity: scoring.NewRedisVelocity(rdb),
		Cases:    scoring.NewPostgresCases(pool, 24*time.Hour),
		Log:      log,
	}
	var handled atomic.Int64
	handle := func(ctx context.Context, rec *kgo.Record) error {
		err := proc.Handle(ctx, rec)
		if err == nil {
			handled.Add(1)
		}
		return err
	}
	cons := startConsumer(t, ctx, log, brokers, testsupport.Group("scorer-e2e"), topic, handle)

	backoffice := httptest.NewServer(casework.NewPostgresHandler(pool, log, prometheus.NewRegistry()))
	t.Cleanup(backoffice.Close)

	// Below the count threshold, and above the amount ceiling: neither opens a case.
	for range 2 {
		pay(t, ingestSrv.URL, "acc-few", 100)
	}
	for range 5 {
		pay(t, ingestSrv.URL, "acc-large", 100000)
	}
	// At the threshold.
	for range 3 {
		pay(t, ingestSrv.URL, "acc-card", 100)
	}

	var list caseList
	eventually(t, "card-testing case in the queue", func() bool {
		list = caseList{}
		getJSON(t, backoffice.URL+"/v1/cases", &list)
		return len(list.Cases) > 0
	})
	// Wait until the scorer has handled every payment sent so far, including the
	// below-threshold accounts', before asserting they have no case.
	eventually(t, "all 10 payments handled", func() bool {
		cons.check(t)
		return handled.Load() >= 10
	})
	getJSON(t, backoffice.URL+"/v1/cases", &list)
	if len(list.Cases) != 1 {
		t.Fatalf("queue has %d cases, want only acc-card's: %+v", len(list.Cases), list.Cases)
	}
	got := list.Cases[0]
	if got.AccountID != "acc-card" || got.Rule != rules.CardTestingName || got.Score != 60 || got.Status != "open" {
		t.Errorf("case = %+v, want open card_testing case for acc-card with score 60", got)
	}

	var byID casework.Case
	if status := getJSON(t, backoffice.URL+"/v1/cases/"+got.ID, &byID); status != http.StatusOK {
		t.Fatalf("get case status = %d", status)
	}
	if byID.ID != got.ID || byID.AccountID != "acc-card" || byID.Rule != rules.CardTestingName {
		t.Errorf("get by ID = %+v", byID)
	}

	// A further hit is absorbed into the open case and raises its score.
	pay(t, ingestSrv.URL, "acc-card", 100)
	eventually(t, "score to rise on the same case", func() bool {
		list = caseList{}
		getJSON(t, backoffice.URL+"/v1/cases?rule=card_testing", &list)
		return len(list.Cases) == 1 && list.Cases[0].ID == got.ID && list.Cases[0].Score == 65
	})
}

// A malformed event is dead-lettered (original bytes, reason header), its offset
// is committed, and valid events behind it on the same partition still open
// cases.
func TestPoisonEventIsDeadLetteredAndLaterEventsStillScored(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	topic := testsupport.Topic(baseTopic)
	dlqTopic := testsupport.Topic(kafka.TopicPaymentsDLQ)
	pool := testsupport.Postgres(t)
	rdb := redis.NewClient(&redis.Options{Addr: testsupport.Redis(t)})
	t.Cleanup(func() { _ = rdb.Close() })
	log := logging.New(io.Discard, "test")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	for _, tp := range []string{topic, dlqTopic} {
		if err := kafka.EnsureTopic(ctx, brokers, tp, 1); err != nil {
			t.Fatal(err)
		}
	}
	store := testsupport.IdempotencyStore(t, time.Hour)
	prod, err := kafka.NewProducer(brokers, topic, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(prod.Close)
	ingestSrv := httptest.NewServer(newIngestHandler(prod, store, log))
	t.Cleanup(ingestSrv.Close)
	backoffice := httptest.NewServer(casework.NewPostgresHandler(pool, log, prometheus.NewRegistry()))
	t.Cleanup(backoffice.Close)

	poison := []byte("\xff\xff not protobuf")
	if err := prod.Publish(ctx, []byte("acc-poison"), poison); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		pay(t, ingestSrv.URL, "acc-behind", 100)
	}

	group := testsupport.Group("scorer-poison")
	proc := &scoring.Processor{
		Rules:    rules.Set{CardTesting: rules.CardTesting{MinCount: 3, MaxAmountMinor: 500, Window: time.Minute}},
		Velocity: scoring.NewRedisVelocity(rdb),
		Cases:    scoring.NewPostgresCases(pool, 24*time.Hour),
		Log:      log,
	}
	cons := startConsumer(t, ctx, log, brokers, group, topic, proc.Handle, kafka.WithDeadLetterTopic(dlqTopic))

	var list caseList
	eventually(t, "the case behind the poison event opens", func() bool {
		cons.check(t)
		list = caseList{}
		getJSON(t, backoffice.URL+"/v1/cases", &list)
		return len(list.Cases) == 1
	})
	if c := list.Cases[0]; c.AccountID != "acc-behind" || c.Rule != rules.CardTestingName {
		t.Errorf("case = %+v, want card_testing for acc-behind", c)
	}
	adm, err := kafka.NewAdmin(brokers)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adm.Close)
	eventually(t, "all four records committed", func() bool {
		n, err := adm.Committed(ctx, group, topic)
		return err == nil && n == 4
	})

	dl := readFirst(t, brokers, dlqTopic)
	if string(dl.Key) != "acc-poison" || !bytes.Equal(dl.Value, poison) {
		t.Errorf("dead letter = key %q value %q", dl.Key, dl.Value)
	}
	hdr := map[string]string{}
	for _, h := range dl.Headers {
		hdr[h.Key] = string(h.Value)
	}
	if hdr[kafka.HeaderConsumerGroup] != group || hdr[kafka.HeaderSourceTopic] != topic || hdr[kafka.HeaderSourceOffset] != "0" ||
		!strings.Contains(hdr[kafka.HeaderError], "poison payment event: unparseable") {
		t.Errorf("dead-letter headers = %v", hdr)
	}
}

// readFirst reads the first record of topic.
func readFirst(t *testing.T, brokers []string, topic string) *kgo.Record {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for {
		var first *kgo.Record
		cl.PollFetches(ctx).EachRecord(func(r *kgo.Record) {
			if first == nil {
				first = r
			}
		})
		if first != nil {
			return first
		}
		if ctx.Err() != nil {
			t.Fatalf("no record on %s", topic)
		}
	}
}

// newIngestHandler builds the ingest HTTP handler over one Service and one
// metrics registry, as cmd/ingest does.
func newIngestHandler(pub ingest.Publisher, store idempotency.Store, log *slog.Logger) http.Handler {
	reg := prometheus.NewRegistry()
	return ingest.NewHandler(ingest.NewService(pub, store, log, reg), log, reg)
}
