package seed

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestRegistry(t *testing.T) {
	if !slices.Contains(Names(), "card-testing") {
		t.Errorf("Names() = %v, want card-testing", Names())
	}
	if _, ok := Lookup("nope"); ok {
		t.Error("Lookup of an unknown scenario succeeded")
	}
}

func TestAccountsAreFakeAndDistinct(t *testing.T) {
	ids := Accounts(12)
	if len(ids) != 12 || ids[0] != "seed-acct-0001" || ids[11] != "seed-acct-0012" {
		t.Errorf("Accounts(12) = %v", ids)
	}
}

// A 503 is retried under the same idempotency key.
func TestSendRetriesWithSameKey(t *testing.T) {
	var calls atomic.Int32
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get(IdempotencyKeyHeader))
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "r1")
	c.Backoff = time.Millisecond
	if err := c.Send(context.Background(), Payment{AccountID: "seed-acct-0001", AmountMinor: 100}); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
		t.Errorf("keys = %v, want the same non-empty key twice", keys)
	}
}

func TestSendDoesNotRetryClientErrors(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnprocessableEntity)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "r2")
	if err := c.Send(context.Background(), Payment{AccountID: "x", AmountMinor: 1}); err == nil {
		t.Fatal("want an error")
	}
	if calls.Load() != 1 {
		t.Errorf("calls = %d, want 1", calls.Load())
	}
}
