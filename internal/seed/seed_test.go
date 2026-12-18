package seed

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TheJacobRoberts/casefile/internal/platform/rules"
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

func TestRegistryHasEveryScenario(t *testing.T) {
	for _, n := range []string{"card-testing", "shared-device-ring", "velocity-burst"} {
		if _, ok := Lookup(n); !ok {
			t.Errorf("scenario %q is not registered (have %v)", n, Names())
		}
	}
}

func TestDeviceForIsStablePerAccount(t *testing.T) {
	a, again, b := DeviceFor("seed-acct-0001"), DeviceFor("seed-acct-0001"), DeviceFor("seed-acct-0002")
	if a != again || a == b {
		t.Error("DeviceFor is not a stable one-to-one mapping")
	}
}

// waitForCase must ask for the largest page, so the case is found even when
// more cases than the default page are open.
func TestWaitForCaseAsksForTheLargestPage(t *testing.T) {
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		_, _ = w.Write([]byte(`{"cases":[{"id":"c1","account_id":"acc","rule":"velocity_burst","score":60,"status":"open"}]}`))
	}))
	defer srv.Close()
	c, err := waitForCase(context.Background(), Env{BackofficeURL: srv.URL, WaitTimeout: 5 * time.Second}, "acc", "velocity_burst")
	if err != nil || c.ID != "c1" {
		t.Fatalf("waitForCase = %+v, %v", c, err)
	}
	if got.Get("limit") != "500" || got.Get("rule") != "velocity_burst" || got.Get("status") != "open" {
		t.Errorf("query = %v, want limit=500 rule=velocity_burst status=open", got)
	}
}

// A scenario sends exactly what the thresholds need and fails on bad ones.
func TestScenariosSendWhatTheRulesNeed(t *testing.T) {
	var mu sync.Mutex
	var sent []Payment
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p Payment
		_ = json.NewDecoder(r.Body).Decode(&p)
		mu.Lock()
		sent = append(sent, p)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()
	rs := rules.Set{
		CardTesting:   rules.CardTesting{MinCount: 3, MaxAmountMinor: 500, Window: time.Minute},
		DeviceSharing: rules.DeviceSharing{MaxDevices: 2, Window: time.Minute},
		VelocityBurst: rules.VelocityBurst{ShortWindow: time.Minute, BaselineWindow: 10 * time.Minute, Factor: 5, MinCount: 7},
	}
	env := Env{Client: NewClient(srv.URL, "u"), Rules: rs, Out: io.Discard}

	if err := SharedDeviceRing(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	devices := map[string]bool{}
	for _, p := range sent {
		devices[p.DeviceID] = true
		if p.AmountMinor <= rs.CardTesting.MaxAmountMinor || !strings.HasPrefix(p.AccountID, "seed-devring-u") {
			t.Errorf("payment %+v should be a large payment from the ring account or a linked one", p)
		}
	}
	// Three ring payments over three devices, then one payment each from two
	// linked accounts on devices the ring already used.
	if len(sent) != 3+RingLinkedAccounts || len(devices) != 3 {
		t.Errorf("ring sent %d payments over %d devices, want %d over 3", len(sent), len(devices), 3+RingLinkedAccounts)
	}
	for i, p := range sent[3:] {
		if p.AccountID == "seed-devring-u" || p.DeviceID != sent[i].DeviceID {
			t.Errorf("linked payment %+v should come from another account on a ring device", p)
		}
	}

	sent = nil
	if err := VelocityBurst(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 7 {
		t.Errorf("burst sent %d payments, want 7", len(sent))
	}
	for _, p := range sent {
		if p.AmountMinor <= rs.CardTesting.MaxAmountMinor || p.DeviceID != DeviceFor("seed-burst-u") {
			t.Errorf("payment %+v should be large and from the account's one device", p)
		}
	}

	env.Rules.VelocityBurst = rules.VelocityBurst{}
	if err := VelocityBurst(context.Background(), env); err == nil {
		t.Error("invalid thresholds accepted")
	}
}

// The backoffice rejects requests without an identity, so polling must send the
// configured bearer token.
func TestWaitForCaseSendsTheBackofficeToken(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"cases":[{"id":"c1","account_id":"acc","rule":"card_testing","score":60,"status":"open"}]}`))
	}))
	defer srv.Close()
	env := Env{BackofficeURL: srv.URL, BackofficeToken: "tok", WaitTimeout: 5 * time.Second}
	if _, err := waitForCase(context.Background(), env, "acc", "card_testing"); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer tok" {
		t.Errorf("Authorization = %q, want %q", auth, "Bearer tok")
	}
}
