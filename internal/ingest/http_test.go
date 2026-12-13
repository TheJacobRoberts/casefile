package ingest_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/TheJacobRoberts/casefile/internal/ingest"
	"github.com/TheJacobRoberts/casefile/internal/platform/idempotency"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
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

func (m *memStore) Complete(_ context.Context, tenant, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.recs[tenant+"#"+key]
	r.Status = idempotency.Complete
	m.recs[tenant+"#"+key] = r
	return nil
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
	srv := httptest.NewServer(ingest.NewHandler(pub, newMemStore(), logging.New(io.Discard, "test"), prometheus.NewRegistry()))
	defer srv.Close()

	for _, id := range []string{" acc-1", "acc-1 "} {
		postKey(t, srv.URL, "k-"+strings.TrimSpace(id)+id, `{"account_id":"`+id+`","amount_minor":100,"currency":"USD"}`)
	}
	if len(pub.keys) != 2 || pub.keys[0] != "acc-1" || pub.keys[1] != "acc-1" {
		t.Fatalf("keys = %q, want both acc-1", pub.keys)
	}
}

func TestPublishFailureIsNotAcknowledged(t *testing.T) {
	h := ingest.NewHandler(failingPublisher{}, newMemStore(), logging.New(io.Discard, "test"), prometheus.NewRegistry())
	srv := httptest.NewServer(h)
	defer srv.Close()

	if status, _, _ := postKey(t, srv.URL, "k-1", `{"account_id":"acc-1","amount_minor":100,"currency":"USD"}`); status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", status)
	}
}

func TestMissingOrInvalidIdempotencyKeyIsRejected(t *testing.T) {
	pub := &capturePublisher{}
	srv := httptest.NewServer(ingest.NewHandler(pub, newMemStore(), logging.New(io.Discard, "test"), prometheus.NewRegistry()))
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
