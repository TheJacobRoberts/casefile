package ingest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/testcontainers/testcontainers-go/modules/redpanda"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
	"github.com/TheJacobRoberts/casefile/internal/ingest"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

const topic = "payments.events"

func startRedpanda(t *testing.T) []string {
	t.Helper()
	ctx := context.Background()
	c, err := redpanda.Run(ctx, "docker.redpanda.com/redpandadata/redpanda:v24.3.18")
	if err != nil {
		t.Fatalf("start redpanda: %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	broker, err := c.KafkaSeedBroker(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return []string{broker}
}

var keySeq atomic.Int64

// post sends body with a fresh idempotency key.
func post(t *testing.T, url, body string) (int, string) {
	t.Helper()
	status, b, _ := postKey(t, url, fmt.Sprintf("test-key-%d", keySeq.Add(1)), body)
	return status, b
}

// postKey sends body with the given Idempotency-Key (omitted when empty) and
// returns the status, body and response headers.
func postKey(t *testing.T, url, key, body string) (int, string, http.Header) {
	t.Helper()
	status, b, h, err := tryPostKey(url, key, body)
	if err != nil {
		t.Fatal(err)
	}
	return status, b, h
}

// tryPostKey is postKey for goroutines, which must not call t.Fatal: it
// returns the error instead.
func tryPostKey(url, key, body string) (int, string, http.Header, error) {
	req, err := http.NewRequest(http.MethodPost, url+"/v1/payments", strings.NewReader(body))
	if err != nil {
		return 0, "", nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set(ingest.IdempotencyKeyHeader, key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, "", nil, err
	}
	return resp.StatusCode, string(b), resp.Header, nil
}

// flakyPublisher simulates a flaky broker. While down is set, publishes fail
// without delivering. While landThenFail is set, publishes are delivered but
// still report an error: the ambiguous timeout.
type flakyPublisher struct {
	inner        ingest.Publisher
	down         atomic.Bool
	landThenFail atomic.Bool
}

func (f *flakyPublisher) Publish(ctx context.Context, key, value []byte) error {
	if f.down.Load() {
		return errors.New("simulated publish failure")
	}
	if err := f.inner.Publish(ctx, key, value); err != nil {
		return err
	}
	if f.landThenFail.Load() {
		return errors.New("simulated timeout after delivery")
	}
	return nil
}

// endOffset returns how many records the topic holds in total. Publishes are
// acknowledged before ingest answers, so this is exact once a request returns.
func endOffset(t *testing.T, brokers []string) int64 {
	t.Helper()
	c, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ends, err := kadm.NewClient(c).ListEndOffsets(context.Background(), topic)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	ends.Each(func(o kadm.ListedOffset) {
		if o.Err != nil {
			t.Fatal(o.Err)
		}
		total += o.Offset
	})
	return total
}

func consumeAll(t *testing.T, brokers []string, want int) []*paymentsv1.PaymentEvent {
	t.Helper()
	consumer, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer consumer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var evs []*paymentsv1.PaymentEvent
	for len(evs) < want {
		fetches := consumer.PollRecords(ctx, 10)
		if err := fetches.Err(); err != nil {
			t.Fatalf("got %d of %d events: %v", len(evs), want, err)
		}
		for _, r := range fetches.Records() {
			var ev paymentsv1.PaymentEvent
			if err := proto.Unmarshal(r.Value, &ev); err != nil {
				t.Fatal(err)
			}
			evs = append(evs, &ev)
		}
	}
	return evs
}

func eventIDOf(t *testing.T, body string) string {
	t.Helper()
	var r struct {
		EventID string `json:"event_id"`
	}
	if err := json.Unmarshal([]byte(body), &r); err != nil || r.EventID == "" {
		t.Fatalf("body = %s, err = %v", body, err)
	}
	return r.EventID
}

func payloadFor(amount int) string {
	return fmt.Sprintf(`{"account_id":"acc-1","amount_minor":%d,"currency":"USD"}`, amount)
}

func TestIdempotentIngest(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := startRedpanda(t)
	store := testsupport.IdempotencyStore(t, time.Hour)
	if err := kafka.EnsureTopic(context.Background(), brokers, topic, 3); err != nil {
		t.Fatal(err)
	}
	prod, err := kafka.NewProducer(brokers, topic, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer prod.Close()
	pub := &flakyPublisher{inner: prod}
	reg := prometheus.NewRegistry()
	srv := httptest.NewServer(ingest.NewHandler(ingest.NewService(pub, store, logging.New(io.Discard, "test"), reg), logging.New(io.Discard, "test"), reg))
	defer srv.Close()

	// The subtests share one topic, so each asserts how many records it added.
	var base int64
	published := func(t *testing.T, want int64) {
		t.Helper()
		if got := endOffset(t, brokers) - base; got != want {
			t.Errorf("published %d events, want %d", got, want)
		}
		base += want
	}

	t.Run("retry replays the original response and publishes once", func(t *testing.T) {
		s1, b1, h1 := postKey(t, srv.URL, "key-retry", payloadFor(100))
		if s1 != http.StatusAccepted {
			t.Fatalf("first: status = %d, body = %s", s1, b1)
		}
		s2, b2, h2 := postKey(t, srv.URL, "key-retry", payloadFor(100))
		if s2 != s1 || b2 != b1 {
			t.Errorf("retry = %d %s, want the original %d %s", s2, b2, s1, b1)
		}
		if h1.Get(ingest.ReplayHeader) != "" || h2.Get(ingest.ReplayHeader) != "true" {
			t.Errorf("replay headers = %q, %q", h1.Get(ingest.ReplayHeader), h2.Get(ingest.ReplayHeader))
		}
		// Equivalent payload (field order, padded account) is a replay too.
		s3, b3, _ := postKey(t, srv.URL, "key-retry", `{ "currency":"USD", "amount_minor":100, "account_id":" acc-1" }`)
		if s3 != http.StatusAccepted || b3 != b1 {
			t.Errorf("equivalent payload: status = %d, body = %s, want replay", s3, b3)
		}
		// Different payload after completion: conflict.
		if s, b, _ := postKey(t, srv.URL, "key-retry", payloadFor(101)); s != http.StatusConflict {
			t.Errorf("conflict: status = %d, body = %s, want 409", s, b)
		}
		published(t, 1)
	})

	t.Run("retry after a failed publish succeeds", func(t *testing.T) {
		pub.down.Store(true)
		if s, b, _ := postKey(t, srv.URL, "key-fail", payloadFor(100)); s != http.StatusServiceUnavailable {
			t.Fatalf("failed publish: status = %d, body = %s, want 503", s, b)
		}
		pub.down.Store(false)
		published(t, 0)
		s, b, h := postKey(t, srv.URL, "key-fail", payloadFor(100))
		if s != http.StatusAccepted || h.Get(ingest.ReplayHeader) != "" {
			t.Fatalf("retry: status = %d, body = %s, replayed = %q", s, b, h.Get(ingest.ReplayHeader))
		}
		published(t, 1)
	})

	t.Run("different payload after a failed publish is a conflict and publishes nothing", func(t *testing.T) {
		pub.down.Store(true)
		if s, b, _ := postKey(t, srv.URL, "key-fail-diff", payloadFor(100)); s != http.StatusServiceUnavailable {
			t.Fatalf("failed publish: status = %d, body = %s, want 503", s, b)
		}
		pub.down.Store(false)
		if s, b, _ := postKey(t, srv.URL, "key-fail-diff", payloadFor(99999)); s != http.StatusConflict {
			t.Fatalf("different payload: status = %d, body = %s, want 409", s, b)
		}
		published(t, 0)
		// The original payload can still be retried.
		if s, b, _ := postKey(t, srv.URL, "key-fail-diff", payloadFor(100)); s != http.StatusAccepted {
			t.Fatalf("original payload: status = %d, body = %s, want 202", s, b)
		}
		published(t, 1)
	})

	t.Run("a publish that lands but reports failure is retried under the same event id", func(t *testing.T) {
		pub.landThenFail.Store(true)
		if s, b, _ := postKey(t, srv.URL, "key-landed", payloadFor(100)); s != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, body = %s, want 503", s, b)
		}
		pub.landThenFail.Store(false)
		published(t, 1)
		s, b, _ := postKey(t, srv.URL, "key-landed", payloadFor(100))
		if s != http.StatusAccepted {
			t.Fatalf("retry: status = %d, body = %s, want 202", s, b)
		}
		published(t, 1)
		id := eventIDOf(t, b)
		// The last two records on the topic are the late copy and the retry.
		evs := consumeAll(t, brokers, int(base))
		n := 0
		for _, ev := range evs {
			if ev.EventId == id {
				n++
			}
		}
		if n != 2 {
			t.Errorf("%d records carry event id %s, want the late copy and the retry", n, id)
		}
	})

	t.Run("concurrent first requests with different payloads: one wins, one conflicts", func(t *testing.T) {
		statuses := make([]int, 2)
		errs := make([]error, 2)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, amount := range []int{100, 200} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				statuses[i], _, _, errs[i] = tryPostKey(srv.URL, "key-race", payloadFor(amount))
			}()
		}
		close(start)
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		sort.Ints(statuses)
		if statuses[0] != http.StatusAccepted || statuses[1] != http.StatusConflict {
			t.Errorf("statuses = %v, want one 202 and one 409", statuses)
		}
		published(t, 1)
	})
}

// A publish whose outcome is unknown may land late. The retry must carry the
// same event id so the two copies can be matched downstream.
func TestEventIDIsStableAcrossAttempts(t *testing.T) {
	cap1, cap2 := &capturePublisher{}, &capturePublisher{}
	const payload = `{"account_id":"acc-1","amount_minor":100,"currency":"USD"}`
	var ids []string
	for _, pub := range []ingest.Publisher{cap1, cap2} {
		// Separate stores: each attempt looks like a first attempt, as after a 503.
		srv := httptest.NewServer(newHandler(pub, newMemStore(), logging.New(io.Discard, "test")))
		_, body, _ := postKey(t, srv.URL, "same-key", payload)
		srv.Close()
		var r struct {
			EventID string `json:"event_id"`
		}
		if err := json.Unmarshal([]byte(body), &r); err != nil || r.EventID == "" {
			t.Fatalf("body = %s, err = %v", body, err)
		}
		ids = append(ids, r.EventID)
	}
	if ids[0] != ids[1] {
		t.Errorf("event ids differ across attempts: %v", ids)
	}
}

func TestIngestAgainstRedpanda(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := startRedpanda(t)

	if err := kafka.EnsureTopic(context.Background(), brokers, topic, 3); err != nil {
		t.Fatal(err)
	}
	prod, err := kafka.NewProducer(brokers, topic, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer prod.Close()
	srv := httptest.NewServer(newHandler(prod, newMemStore(), logging.New(io.Discard, "test")))
	defer srv.Close()

	t.Run("rejected events name the field and publish nothing", func(t *testing.T) {
		cases := []struct{ name, body, field string }{
			{"missing account", `{"amount_minor":100,"currency":"USD"}`, "account_id"},
			{"non-positive amount", `{"account_id":"acc-1","amount_minor":0,"currency":"USD"}`, "amount_minor"},
			{"unknown currency", `{"account_id":"acc-1","amount_minor":100,"currency":"ZZZ"}`, "currency"},
		}
		for _, c := range cases {
			status, body := post(t, srv.URL, c.body)
			if status != http.StatusUnprocessableEntity {
				t.Errorf("%s: status = %d, want 422", c.name, status)
			}
			var er struct {
				Fields []struct{ Field string } `json:"fields"`
			}
			if err := json.Unmarshal([]byte(body), &er); err != nil || len(er.Fields) != 1 || er.Fields[0].Field != c.field {
				t.Errorf("%s: body = %s, want error on field %q", c.name, body, c.field)
			}
		}
	})

	t.Run("valid event is published keyed by account", func(t *testing.T) {
		status, body := post(t, srv.URL,
			`{"account_id":"acc-42","amount_minor":1999,"currency":"EUR","device_id":"dev-7"}`)
		if status != http.StatusAccepted {
			t.Fatalf("status = %d, body = %s, want 202", status, body)
		}

		consumer, err := kgo.NewClient(
			kgo.SeedBrokers(brokers...),
			kgo.ConsumeTopics(topic),
			kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		)
		if err != nil {
			t.Fatal(err)
		}
		defer consumer.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		fetches := consumer.PollRecords(ctx, 10)
		if err := fetches.Err(); err != nil {
			t.Fatal(err)
		}
		recs := fetches.Records()
		// The rejected events above must not have produced records.
		if len(recs) != 1 {
			t.Fatalf("got %d records, want 1", len(recs))
		}
		if string(recs[0].Key) != "acc-42" {
			t.Errorf("key = %q, want acc-42", recs[0].Key)
		}
		var ev paymentsv1.PaymentEvent
		if err := proto.Unmarshal(recs[0].Value, &ev); err != nil {
			t.Fatal(err)
		}
		if ev.AccountId != "acc-42" || ev.AmountMinor != 1999 || ev.Currency != "EUR" || ev.DeviceId != "dev-7" {
			t.Errorf("unexpected event: %v", &ev)
		}
		if ev.TenantId != tenant.NorthwindPay {
			t.Errorf("tenant = %q, want %q", ev.TenantId, tenant.NorthwindPay)
		}
		if ev.EventId == "" || ev.OccurredAt == nil {
			t.Errorf("event id / occurred_at not set: %v", &ev)
		}
	})
}

// With the broker gone, ingest must fail the request within the publish
// timeout and count the failure, never hang or acknowledge.
func TestBrokerOutageReturns503WithinTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	ctx := context.Background()
	c, err := redpanda.Run(ctx, "docker.redpanda.com/redpandadata/redpanda:v24.3.18")
	if err != nil {
		t.Fatalf("start redpanda: %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	broker, err := c.KafkaSeedBroker(ctx)
	if err != nil {
		t.Fatal(err)
	}
	brokers := []string{broker}
	if err := kafka.EnsureTopic(ctx, brokers, topic, 1); err != nil {
		t.Fatal(err)
	}

	const bound = 2 * time.Second
	prod, err := kafka.NewProducer(brokers, topic, bound)
	if err != nil {
		t.Fatal(err)
	}
	defer prod.Close()
	srv := httptest.NewServer(newHandler(prod, newMemStore(), logging.New(io.Discard, "test")))
	defer srv.Close()

	// Prove the path works, then take the broker away.
	if status, body := post(t, srv.URL, `{"account_id":"acc-1","amount_minor":100,"currency":"USD"}`); status != http.StatusAccepted {
		t.Fatalf("before outage: status = %d, body = %s", status, body)
	}
	if err := c.Stop(ctx, nil); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	status, body := post(t, srv.URL, `{"account_id":"acc-2","amount_minor":100,"currency":"USD"}`)
	elapsed := time.Since(start)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s, want 503", status, body)
	}
	if elapsed > bound+3*time.Second {
		t.Errorf("took %s, want within about %s", elapsed, bound)
	}

	resp, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	m, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(m), "ingest_publish_failures_total 1") {
		t.Errorf("publish failure not counted in metrics:\n%s", m)
	}
}

// With no reachable broker, ingest must fail fast within the publish timeout.
// This does not assert the record is never delivered later: a timeout is
// ambiguous for an at-least-once producer.
func TestUnreachableBrokerFailsFast(t *testing.T) {
	prod, err := kafka.NewProducer([]string{"127.0.0.1:1"}, topic, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer prod.Close()
	srv := httptest.NewServer(newHandler(prod, newMemStore(), logging.New(io.Discard, "test")))
	defer srv.Close()

	start := time.Now()
	status, _ := post(t, srv.URL, `{"account_id":"acc-1","amount_minor":100,"currency":"USD"}`)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", status)
	}
	if time.Since(start) > 4*time.Second {
		t.Errorf("took %s, want about 1s", time.Since(start))
	}
}

func TestGRPCIngestAgainstRedpanda(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := startRedpanda(t)
	store := testsupport.IdempotencyStore(t, time.Hour)
	if err := kafka.EnsureTopic(context.Background(), brokers, topic, 3); err != nil {
		t.Fatal(err)
	}
	prod, err := kafka.NewProducer(brokers, topic, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer prod.Close()
	log := logging.New(io.Discard, "test")
	reg := prometheus.NewRegistry()
	svc := ingest.NewService(prod, store, log, reg)
	c := startGRPC(t, svc, reg)
	httpSrv := httptest.NewServer(ingest.NewHandler(svc, log, reg))
	defer httpSrv.Close()

	req := &paymentsv1.SubmitPaymentRequest{AccountId: "acc-42", AmountMinor: 1999, Currency: "EUR", DeviceId: "dev-7"}

	// Invalid payments are rejected with the field and publish nothing.
	for field, bad := range map[string]*paymentsv1.SubmitPaymentRequest{
		"account_id":   {AmountMinor: 100, Currency: "USD"},
		"amount_minor": {AccountId: "acc-1", Currency: "USD"},
		"currency":     {AccountId: "acc-1", AmountMinor: 100, Currency: "ZZZ"},
	} {
		_, err := submit(t, c, "grpc-bad-"+field, bad)
		if st := status.Convert(err); st.Code() != codes.InvalidArgument || !strings.Contains(st.Message(), field) {
			t.Errorf("%s: err = %v, want InvalidArgument naming the field", field, err)
		}
	}
	if got := endOffset(t, brokers); got != 0 {
		t.Fatalf("end offset after invalid requests = %d, want 0", got)
	}

	first, err := submit(t, c, "grpc-key", req)
	if err != nil {
		t.Fatal(err)
	}
	if got := endOffset(t, brokers); got != 1 {
		t.Fatalf("end offset after publish = %d, want 1", got)
	}
	// Replay: same result, nothing published.
	again, err := submit(t, c, "grpc-key", req)
	if err != nil || !again.GetReplayed() || again.GetEventId() != first.GetEventId() {
		t.Fatalf("replay = %v, %v", again, err)
	}
	// A different payload conflicts.
	other := &paymentsv1.SubmitPaymentRequest{AccountId: "acc-42", AmountMinor: 2000, Currency: "EUR", DeviceId: "dev-7"}
	if _, err := submit(t, c, "grpc-key", other); status.Code(err) != codes.AlreadyExists {
		t.Errorf("different payload: %v, want AlreadyExists", err)
	}
	// The same key over HTTP replays the gRPC result.
	s, b, h := postKey(t, httpSrv.URL, "grpc-key", `{"account_id":"acc-42","amount_minor":1999,"currency":"EUR","device_id":"dev-7"}`)
	if s != http.StatusAccepted || h.Get(ingest.ReplayHeader) != "true" || eventIDOf(t, b) != first.GetEventId() {
		t.Errorf("HTTP replay = %d %s %v", s, b, h)
	}
	if got := endOffset(t, brokers); got != 1 {
		t.Fatalf("end offset after replays and conflict = %d, want 1", got)
	}

	evs := consumeAll(t, brokers, 1)
	ev := evs[0]
	if ev.EventId != first.GetEventId() || ev.AccountId != "acc-42" || ev.AmountMinor != 1999 || ev.Currency != "EUR" || ev.DeviceId != "dev-7" || ev.TenantId != tenant.NorthwindPay {
		t.Errorf("unexpected event: %v", ev)
	}

	// The reverse: a key first used over HTTP replays over gRPC.
	s, b, _ = postKey(t, httpSrv.URL, "http-key", `{"account_id":"acc-9","amount_minor":500,"currency":"GBP"}`)
	if s != http.StatusAccepted {
		t.Fatalf("HTTP: status = %d, body = %s", s, b)
	}
	res, err := submit(t, c, "http-key", &paymentsv1.SubmitPaymentRequest{AccountId: "acc-9", AmountMinor: 500, Currency: "GBP"})
	if err != nil || !res.GetReplayed() || res.GetEventId() != eventIDOf(t, b) {
		t.Errorf("gRPC replay = %v, %v", res, err)
	}
	if got := endOffset(t, brokers); got != 2 {
		t.Errorf("end offset = %d, want 2", got)
	}
}
