package casework_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

var base = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func record(t *testing.T, ev *paymentsv1.PaymentEvent) *kgo.Record {
	t.Helper()
	b, err := proto.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	return &kgo.Record{Value: b}
}

// payment is event n of an account, ingested n seconds after base.
func payment(account, device string, n int) *paymentsv1.PaymentEvent {
	at := timestamppb.New(base.Add(time.Duration(n) * time.Second))
	return &paymentsv1.PaymentEvent{
		EventId: fmt.Sprintf("%s-ev-%d", account, n), TenantId: tenant.NorthwindPay, AccountId: account,
		AmountMinor: int64(100 + n), Currency: "USD", DeviceId: device, OccurredAt: at, IngestedAt: at,
	}
}

func TestPaymentProjectorDedupesCapsAndLinksDevices(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	pool := testsupport.Postgres(t)
	ctx := context.Background()
	log := logging.New(io.Discard, "test")
	store := casework.NewPostgresStore(pool)
	proj := casework.NewPaymentProjector(pool, log, prometheus.NewRegistry(), 3)
	handle := func(ev *paymentsv1.PaymentEvent) {
		t.Helper()
		if err := proj.Handle(ctx, record(t, ev)); err != nil {
			t.Fatal(err)
		}
	}

	// Five payments with a cap of three: only the newest three stay, newest first.
	for n := 1; n <= 5; n++ {
		handle(payment("acc-a", "dev-1", n))
	}
	// Redelivery, and a republished copy with a later ingested_at: no duplicate,
	// and the device's last_seen does not move.
	handle(payment("acc-a", "dev-1", 5))
	late := payment("acc-a", "dev-1", 5)
	late.IngestedAt = timestamppb.New(base.Add(time.Hour))
	handle(late)
	// A different account on the same device, and one with no device at all.
	handle(payment("acc-b", "dev-1", 6))
	handle(payment("acc-c", "", 7))

	got, err := store.ForAccount(ctx, "acc-a", 10)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range got.Payments {
		ids = append(ids, p.EventID)
	}
	want := []string{"acc-a-ev-5", "acc-a-ev-4", "acc-a-ev-3"}
	if fmt.Sprint(ids) != fmt.Sprint(want) {
		t.Errorf("payments = %v, want %v", ids, want)
	}
	if len(got.Devices) != 1 || !got.Devices[0].FirstSeen.Equal(base.Add(time.Second)) || !got.Devices[0].LastSeen.Equal(base.Add(5*time.Second)) {
		t.Errorf("devices = %+v, want dev-1 first seen +1s, last seen +5s", got.Devices)
	}
	if len(got.LinkedAccounts) != 1 || got.LinkedAccounts[0].AccountID != "acc-b" || fmt.Sprint(got.LinkedAccounts[0].SharedDevices) != "[dev-1]" {
		t.Errorf("linked = %+v, want acc-b via dev-1", got.LinkedAccounts)
	}
	if limited, _ := store.ForAccount(ctx, "acc-a", 2); len(limited.Payments) != 2 {
		t.Errorf("limit 2 returned %d payments", len(limited.Payments))
	}

	// No accounts row yet: history still shows, with an honest status.
	if got.Status != casework.StatusUnknown {
		t.Errorf("status without an accounts row = %q, want %q", got.Status, casework.StatusUnknown)
	}
	if err := sqlc.New(pool).UpsertAccount(ctx, sqlc.UpsertAccountParams{TenantID: tenant.NorthwindPay, ID: "acc-a"}); err != nil {
		t.Fatal(err)
	}
	if got, _ = store.ForAccount(ctx, "acc-a", 10); got.Status != "active" {
		t.Errorf("status = %q, want active", got.Status)
	}
	// An account nobody has heard of has empty, non-null lists.
	empty, err := store.ForAccount(ctx, "acc-none", 10)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(empty)
	if string(b) != `{"account_id":"acc-none","status":"unknown","payments":[],"devices":[],"linked_accounts":[]}` {
		t.Errorf("empty context = %s", b)
	}
}

func TestPaymentProjectorRejectsPoisonEvents(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	proj := casework.NewPaymentProjector(testsupport.Postgres(t), logging.New(io.Discard, "test"), prometheus.NewRegistry(), 0)
	bad := payment("acc-a", "", 1)
	bad.EventId = ""
	for name, rec := range map[string]*kgo.Record{
		"garbage":        {Value: []byte("\xff\xff not protobuf")},
		"missing fields": record(t, bad),
	} {
		if err := proj.Handle(context.Background(), rec); !errors.Is(err, casework.ErrPoison) || !errors.Is(err, kafka.ErrPoison) {
			t.Errorf("%s: err = %v, want ErrPoison (and kafka.ErrPoison, so the consumer dead-letters it)", name, err)
		}
	}
}

func TestAccountEndpoint(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	pool := testsupport.Postgres(t)
	ctx := context.Background()
	log := logging.New(io.Discard, "test")
	q := sqlc.New(pool)
	if err := q.UpsertAccount(ctx, sqlc.UpsertAccountParams{TenantID: tenant.NorthwindPay, ID: "acc-a"}); err != nil {
		t.Fatal(err)
	}
	c, err := q.OpenCase(ctx, sqlc.OpenCaseParams{TenantID: tenant.NorthwindPay, AccountID: "acc-a", Rule: "card_testing", Score: 60})
	if err != nil {
		t.Fatal(err)
	}
	proj := casework.NewPaymentProjector(pool, log, prometheus.NewRegistry(), 0)
	for _, ev := range []*paymentsv1.PaymentEvent{payment("acc-a", "dev-1", 1), payment("acc-a", "dev-2", 2), payment("acc-z", "dev-2", 3)} {
		if err := proj.Handle(ctx, record(t, ev)); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(casework.NewPostgresHandler(pool, log, prometheus.NewRegistry()))
	t.Cleanup(srv.Close)
	get := func(path, token string) (int, []byte) {
		req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil) //nolint:noctx // test
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	path := "/v1/cases/" + c.ID.String() + "/account"
	if status, _ := get(path, ""); status != http.StatusUnauthorized {
		t.Errorf("no token: %d, want 401", status)
	}
	if status, _ := get("/v1/cases/"+uuid.NewString()+"/account", devusers.Analyst1.Token); status != http.StatusNotFound {
		t.Errorf("unknown case: %d, want 404", status)
	}
	if status, _ := get("/v1/cases/not-a-uuid/account", devusers.Analyst1.Token); status != http.StatusBadRequest {
		t.Errorf("bad id: %d, want 400", status)
	}
	for _, l := range []string{"0", "-1", "x"} {
		if status, _ := get(path+"?limit="+l, devusers.Analyst1.Token); status != http.StatusBadRequest {
			t.Errorf("limit=%s: %d, want 400", l, status)
		}
	}
	if status, b := get(path+"?limit=100000", devusers.Analyst1.Token); status != http.StatusOK {
		t.Errorf("huge limit: %d %s, want it clamped to the cap with 200", status, b)
	}
	status, b := get(path+"?limit=1", devusers.Analyst1.Token)
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, b)
	}
	var got casework.AccountContext
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.AccountID != "acc-a" || got.Status != "active" || len(got.Payments) != 1 || got.Payments[0].EventID != "acc-a-ev-2" {
		t.Errorf("context = %+v, want acc-a active with only its newest payment", got)
	}
	if len(got.LinkedAccounts) != 1 || got.LinkedAccounts[0].AccountID != "acc-z" || fmt.Sprint(got.LinkedAccounts[0].SharedDevices) != "[dev-2]" {
		t.Errorf("linked = %+v, want acc-z via dev-2", got.LinkedAccounts)
	}
}
