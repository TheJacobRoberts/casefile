package ingest_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/TheJacobRoberts/casefile/internal/ingest"
	"github.com/TheJacobRoberts/casefile/internal/platform/idempotency"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
)

// memStore is an in-memory idempotency.Store for tests that need no Docker.
type memStore struct {
	mu   sync.Mutex
	recs map[string]idempotency.Record
}

func newMemStore() *memStore { return &memStore{recs: map[string]idempotency.Record{}} }

func (m *memStore) Get(_ context.Context, tenant, key string) (*idempotency.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.recs[tenant+"#"+key]; ok {
		return &r, nil
	}
	return nil, nil
}

func (m *memStore) Reserve(_ context.Context, tenant, key string, rec idempotency.Record) (*idempotency.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.recs[tenant+"#"+key]; ok {
		return &r, nil
	}
	rec.Status = idempotency.Pending
	m.recs[tenant+"#"+key] = rec
	return nil, nil
}

func (m *memStore) Complete(_ context.Context, tenant, key, requestHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.recs[tenant+"#"+key]
	if !ok || r.RequestHash != requestHash {
		return errors.New("record missing or changed")
	}
	r.Status = idempotency.Complete
	m.recs[tenant+"#"+key] = r
	return nil
}

// newHandler builds the HTTP handler over one Service and one metrics registry.
func newHandler(pub ingest.Publisher, store idempotency.Store, log *slog.Logger) http.Handler {
	reg := prometheus.NewRegistry()
	return ingest.NewHandler(ingest.NewService(pub, store, log, reg), log, reg)
}

type failingPublisher struct{}

func (failingPublisher) Publish(context.Context, []byte, []byte) error {
	return errors.New("broker unavailable")
}

type capturePublisher struct{ keys []string }

func (c *capturePublisher) Publish(_ context.Context, key, _ []byte) error {
	c.keys = append(c.keys, string(key))
	return nil
}

func TestAccountIDIsTrimmedBeforeKeying(t *testing.T) {
	pub := &capturePublisher{}
	srv := httptest.NewServer(newHandler(pub, newMemStore(), logging.New(io.Discard, "test")))
	defer srv.Close()

	for _, id := range []string{" acc-1", "acc-1 "} {
		postKey(t, srv.URL, "k-"+strings.TrimSpace(id)+id, `{"account_id":"`+id+`","amount_minor":100,"currency":"USD"}`)
	}
	if len(pub.keys) != 2 || pub.keys[0] != "acc-1" || pub.keys[1] != "acc-1" {
		t.Fatalf("keys = %q, want both acc-1", pub.keys)
	}
}

func TestPublishFailureIsNotAcknowledged(t *testing.T) {
	h := newHandler(failingPublisher{}, newMemStore(), logging.New(io.Discard, "test"))
	srv := httptest.NewServer(h)
	defer srv.Close()

	if status, _, _ := postKey(t, srv.URL, "k-1", `{"account_id":"acc-1","amount_minor":100,"currency":"USD"}`); status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", status)
	}
}

func TestMissingOrInvalidIdempotencyKeyIsRejected(t *testing.T) {
	pub := &capturePublisher{}
	srv := httptest.NewServer(newHandler(pub, newMemStore(), logging.New(io.Discard, "test")))
	defer srv.Close()

	for name, key := range map[string]string{
		"missing":  "",
		"too long": strings.Repeat("k", 256),
	} {
		status, body, _ := postKey(t, srv.URL, key, `{"account_id":"acc-1","amount_minor":100,"currency":"USD"}`)
		if status != http.StatusBadRequest {
			t.Errorf("%s: status = %d, body = %s, want 400", name, status, body)
		}
	}
	if len(pub.keys) != 0 {
		t.Errorf("published %d events for rejected requests", len(pub.keys))
	}
}

// completeFailingStore is a memStore whose Complete always fails.
type completeFailingStore struct{ *memStore }

func (completeFailingStore) Complete(context.Context, string, string, string) error {
	return errors.New("dynamodb unavailable")
}

func TestFailedCompleteStillSucceedsAndKeyStaysPending(t *testing.T) {
	store := completeFailingStore{newMemStore()}
	pub := &capturePublisher{}
	log := logging.New(io.Discard, "test")
	reg := prometheus.NewRegistry()
	srv := httptest.NewServer(ingest.NewHandler(ingest.NewService(pub, store, log, reg), log, reg))
	defer srv.Close()

	const body = `{"account_id":"acc-1","amount_minor":100,"currency":"USD"}`
	status, b1, h := postKey(t, srv.URL, "k-pending", body)
	if status != http.StatusAccepted || h.Get(ingest.ReplayHeader) != "" {
		t.Fatalf("first: status = %d, body = %s, replayed = %q", status, b1, h.Get(ingest.ReplayHeader))
	}
	rec, err := store.Get(context.Background(), tenant.NorthwindPay, "k-pending")
	if err != nil || rec == nil || rec.Status != idempotency.Pending {
		t.Fatalf("record = %+v, %v, want pending", rec, err)
	}
	if got := counterValue(t, reg, "ingest_idempotency_record_failures_total"); got != 1 {
		t.Errorf("record failures = %v, want 1", got)
	}

	// Same payload: republished under the same event id, not replayed.
	status, b2, h := postKey(t, srv.URL, "k-pending", body)
	if status != http.StatusAccepted || h.Get(ingest.ReplayHeader) != "" || b2 != b1 {
		t.Errorf("retry: status = %d, body = %s, replayed = %q, want the same 202 not replayed", status, b2, h.Get(ingest.ReplayHeader))
	}
	if len(pub.keys) != 2 {
		t.Errorf("published %d times, want 2 (the retry republishes)", len(pub.keys))
	}

	// Different payload: conflict, nothing published.
	status, b3, _ := postKey(t, srv.URL, "k-pending", `{"account_id":"acc-1","amount_minor":999,"currency":"USD"}`)
	if status != http.StatusConflict {
		t.Errorf("different payload: status = %d, body = %s, want 409", status, b3)
	}
	if len(pub.keys) != 2 {
		t.Errorf("published %d times after the conflict, want 2", len(pub.keys))
	}
	if got := counterValue(t, reg, "ingest_idempotency_record_failures_total"); got != 2 {
		t.Errorf("record failures = %v, want 2", got)
	}
}

// counterValue returns the value of the unlabelled counter with the given name.
func counterValue(t *testing.T, reg *prometheus.Registry, name string) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() == name {
			return mf.GetMetric()[0].GetCounter().GetValue()
		}
	}
	t.Fatalf("metric %s not registered", name)
	return 0
}
