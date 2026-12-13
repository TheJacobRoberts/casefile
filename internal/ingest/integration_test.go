package ingest_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/testcontainers/testcontainers-go/modules/redpanda"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
	"github.com/TheJacobRoberts/casefile/internal/ingest"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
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

func post(t *testing.T, url, body string) (int, string) {
	t.Helper()
	resp, err := http.Post(url+"/v1/payments", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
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
	srv := httptest.NewServer(ingest.NewHandler(prod, logging.New(io.Discard, "test"), prometheus.NewRegistry()))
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
	srv := httptest.NewServer(ingest.NewHandler(prod, logging.New(io.Discard, "test"), prometheus.NewRegistry()))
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
	srv := httptest.NewServer(ingest.NewHandler(prod, logging.New(io.Discard, "test"), prometheus.NewRegistry()))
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
