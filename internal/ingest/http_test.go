package ingest_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/TheJacobRoberts/casefile/internal/ingest"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
)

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
	srv := httptest.NewServer(ingest.NewHandler(pub, logging.New(io.Discard, "test"), prometheus.NewRegistry()))
	defer srv.Close()

	for _, id := range []string{" acc-1", "acc-1 "} {
		resp, err := http.Post(srv.URL+"/v1/payments", "application/json",
			strings.NewReader(`{"account_id":"`+id+`","amount_minor":100,"currency":"USD"}`))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	if len(pub.keys) != 2 || pub.keys[0] != "acc-1" || pub.keys[1] != "acc-1" {
		t.Fatalf("keys = %q, want both acc-1", pub.keys)
	}
}

func TestPublishFailureIsNotAcknowledged(t *testing.T) {
	h := ingest.NewHandler(failingPublisher{}, logging.New(io.Discard, "test"), prometheus.NewRegistry())
	srv := httptest.NewServer(h)
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/v1/payments", "application/json",
		strings.NewReader(`{"account_id":"acc-1","amount_minor":100,"currency":"USD"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
}
