package scoring_test

import (
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/rules"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
	"github.com/TheJacobRoberts/casefile/internal/scoring"
)

// recordingCases claims every event once, like the real store, and keeps the hits.
type recordingCases struct {
	opened int
	hits   []scoring.RuleHit
	claims map[string]bool
}

func (r *recordingCases) RecordEvent(_ context.Context, _, _, eventID string, _ time.Time, hits []scoring.RuleHit) (bool, []scoring.HitResult, error) {
	if r.claims == nil {
		r.claims = map[string]bool{}
	}
	if r.claims[eventID] {
		return false, nil, nil
	}
	r.claims[eventID] = true
	r.opened += len(hits)
	r.hits = append(r.hits, hits...)
	results := make([]scoring.HitResult, len(hits))
	for i, h := range hits {
		results[i] = scoring.HitResult{Rule: h.Rule, Opened: true}
	}
	return true, results, nil
}

func record(t *testing.T, ev *paymentsv1.PaymentEvent) *kgo.Record {
	t.Helper()
	b, err := proto.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	return &kgo.Record{Value: b}
}

func TestHandleReturnsPoisonForBadEvents(t *testing.T) {
	p := &scoring.Processor{Rules: rules.Set{CardTesting: rules.CardTesting{MinCount: 1, MaxAmountMinor: 500, Window: time.Minute}}, Log: logging.New(io.Discard, "test")}
	valid := &paymentsv1.PaymentEvent{
		EventId: "e", TenantId: tenant.NorthwindPay, AccountId: "a", AmountMinor: 1,
		IngestedAt: timestamppb.Now(),
	}
	noAccount := proto.Clone(valid).(*paymentsv1.PaymentEvent)
	noAccount.AccountId = ""
	tests := []struct {
		name string
		rec  *kgo.Record
	}{
		{"garbage", &kgo.Record{Value: []byte("\xff\xff not protobuf")}},
		{"missing account", record(t, noAccount)},
		{"empty", &kgo.Record{}},
	}
	for _, tt := range tests {
		if err := p.Handle(context.Background(), tt.rec); !errors.Is(err, scoring.ErrPoison) || !errors.Is(err, kafka.ErrPoison) {
			t.Errorf("%s: err = %v, want ErrPoison (and kafka.ErrPoison, so the consumer dead-letters it)", tt.name, err)
		}
	}
}

// The window is measured on ingested_at, not the client-supplied occurred_at.
func TestVelocityWindowsOnIngestedAt(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	rdb := redis.NewClient(&redis.Options{Addr: testsupport.Redis(t)})
	t.Cleanup(func() { _ = rdb.Close() })
	t0 := time.Now()
	tests := []struct {
		name     string
		ingested []time.Duration // offsets from t0
		occurred []time.Duration
		wantCase bool
	}{
		{"ingested together, occurred far apart", []time.Duration{0, 10 * time.Second, 20 * time.Second}, []time.Duration{-time.Hour, 0, 24 * time.Hour}, true},
		{"ingested far apart, claim same occurred_at", []time.Duration{0, 2 * time.Minute, 4 * time.Minute}, []time.Duration{0, 0, 0}, false},
		{"future-dated does not linger", []time.Duration{0, 2 * time.Minute, 4 * time.Minute}, []time.Duration{24 * time.Hour, 24 * time.Hour, 24 * time.Hour}, false},
	}
	for i, tt := range tests {
		cases := &recordingCases{}
		p := &scoring.Processor{
			Rules:    rules.Set{CardTesting: rules.CardTesting{MinCount: 3, MaxAmountMinor: 500, Window: time.Minute}},
			Velocity: scoring.NewRedisVelocity(rdb),
			Cases:    cases,
			Log:      logging.New(io.Discard, "test"),
		}
		account := "acc-" + string(rune('a'+i))
		for j := range tt.ingested {
			ev := &paymentsv1.PaymentEvent{
				EventId: account + string(rune('0'+j)), TenantId: tenant.NorthwindPay, AccountId: account, AmountMinor: 100,
				OccurredAt: timestamppb.New(t0.Add(tt.occurred[j])),
				IngestedAt: timestamppb.New(t0.Add(tt.ingested[j])),
			}
			if err := p.Handle(context.Background(), record(t, ev)); err != nil {
				t.Fatal(err)
			}
		}
		if got := cases.opened > 0; got != tt.wantCase {
			t.Errorf("%s: case opened = %v, want %v", tt.name, got, tt.wantCase)
		}
	}
}

// allRules uses windows short enough to drive with explicit ingested_at values.
var allRules = rules.Set{
	CardTesting:   rules.CardTesting{MinCount: 100, MaxAmountMinor: 500, Window: time.Minute}, // out of the way
	DeviceSharing: rules.DeviceSharing{MaxDevices: 2, Window: time.Minute},
	VelocityBurst: rules.VelocityBurst{ShortWindow: 10 * time.Second, BaselineWindow: time.Minute, Factor: 5, MinCount: 5},
}

func TestHandleDeviceSharingAndVelocityBurst(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	rdb := redis.NewClient(&redis.Options{Addr: testsupport.Redis(t)})
	t.Cleanup(func() { _ = rdb.Close() })
	t0 := time.Now()
	type step struct {
		id, device string
		at         time.Duration
		wantRules  []string // rules that fire on this event
	}
	tests := []struct {
		name  string
		steps []step
	}{
		{"distinct devices over the limit fire, at the limit do not", []step{
			{"a0", "d1", 0, nil},
			{"a1", "d2", time.Second, nil},
			{"a2", "d1", 2 * time.Second, nil},
			{"a3", "d3", 3 * time.Second, []string{rules.DeviceSharingName}},
		}},
		{"the same device repeated is one device", []step{
			{"b0", "d1", 0, nil}, {"b1", "d1", time.Second, nil}, {"b2", "d1", 2 * time.Second, nil},
		}},
		{"no device_id contributes nothing", []step{
			{"c0", "", 0, nil}, {"c1", "", time.Second, nil}, {"c2", "", 2 * time.Second, nil},
		}},
		{"a device seen long ago leaves the window", []step{
			{"d0", "d1", 0, nil}, {"d1", "d2", time.Second, nil},
			{"d2", "d3", 2 * time.Minute, nil}, // d1 and d2 expired
		}},
		{"burst fires at the floor on a new account", []step{
			{"e0", "", 0, nil}, {"e1", "", time.Second, nil}, {"e2", "", 2 * time.Second, nil},
			{"e3", "", 3 * time.Second, nil},
			{"e4", "", 4 * time.Second, []string{rules.VelocityBurstName}},
		}},
		{"burst does not fire when the account is normally this busy", []step{
			// 12 payments spread over the baseline, then 5 inside the short window:
			// short rate 5/10s is 0.5/s, earlier rate 11/50s = 0.22/s, under 5x.
			{"f00", "", 0, nil}, {"f01", "", 4 * time.Second, nil}, {"f02", "", 8 * time.Second, nil}, {"f03", "", 12 * time.Second, nil},
			{"f04", "", 16 * time.Second, nil}, {"f05", "", 20 * time.Second, nil}, {"f06", "", 24 * time.Second, nil}, {"f07", "", 28 * time.Second, nil},
			{"f08", "", 32 * time.Second, nil}, {"f09", "", 36 * time.Second, nil}, {"f10", "", 40 * time.Second, nil}, {"f11", "", 44 * time.Second, nil},
			{"f12", "", 50 * time.Second, nil}, {"f13", "", 52 * time.Second, nil}, {"f14", "", 54 * time.Second, nil}, {"f15", "", 56 * time.Second, nil}, {"f16", "", 57 * time.Second, nil},
		}},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cases := &recordingCases{}
			p := &scoring.Processor{Rules: allRules, Velocity: scoring.NewRedisVelocity(rdb), Cases: cases, Log: logging.New(io.Discard, "test")}
			account := "acc-r" + string(rune('a'+i))
			for _, st := range tt.steps {
				ev := &paymentsv1.PaymentEvent{
					EventId: st.id, TenantId: tenant.NorthwindPay, AccountId: account, DeviceId: st.device,
					AmountMinor: 10000, IngestedAt: timestamppb.New(t0.Add(st.at)),
				}
				before := len(cases.hits)
				if err := p.Handle(context.Background(), record(t, ev)); err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, h := range cases.hits[before:] {
					got = append(got, h.Rule)
				}
				if !slices.Equal(got, st.wantRules) {
					t.Errorf("event %s: rules fired %v, want %v", st.id, got, st.wantRules)
				}
			}
		})
	}
}

// Every Redis update is idempotent per event: recording the same event again
// with the same ingested_at does not inflate a count. (A copy with a later
// ingested_at is covered by TestLateCopyLeavesRedisStateUnchanged.)
func TestVelocityUpdatesAreIdempotentPerEvent(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	rdb := redis.NewClient(&redis.Options{Addr: testsupport.Redis(t)})
	t.Cleanup(func() { _ = rdb.Close() })
	v := scoring.NewRedisVelocity(rdb)
	ctx := context.Background()
	t0 := time.Now()
	for range 3 {
		if n, err := v.RecordSmall(ctx, "t", "a", "e1", t0, time.Minute); err != nil || n != 1 {
			t.Fatalf("RecordSmall = %d, %v; want 1", n, err)
		}
		if s, b, err := v.RecordAny(ctx, "t", "a", "e1", t0, 10*time.Second, time.Minute); err != nil || s != 1 || b != 1 {
			t.Fatalf("RecordAny = %d, %d, %v; want 1, 1", s, b, err)
		}
		if n, err := v.RecordDevice(ctx, "t", "a", "d1", t0, time.Minute); err != nil || n != 1 {
			t.Fatalf("RecordDevice = %d, %v; want 1", n, err)
		}
	}
	// A different event on the same device adds a payment but not a device.
	if s, b, _ := v.RecordAny(ctx, "t", "a", "e2", t0.Add(time.Second), 10*time.Second, time.Minute); s != 2 || b != 2 {
		t.Fatalf("RecordAny = %d, %d; want 2, 2", s, b)
	}
	if n, _ := v.RecordDevice(ctx, "t", "a", "d1", t0.Add(time.Second), time.Minute); n != 1 {
		t.Fatalf("RecordDevice = %d; want 1", n)
	}
	// An out-of-order older sighting does not move the device back in time, so it
	// still expires relative to the latest one.
	if n, _ := v.RecordDevice(ctx, "t", "a", "d1", t0.Add(-30*time.Second), time.Minute); n != 1 {
		t.Fatalf("RecordDevice = %d; want 1", n)
	}
	if n, _ := v.RecordDevice(ctx, "t", "a", "d2", t0.Add(50*time.Second), time.Minute); n != 2 {
		t.Fatalf("RecordDevice = %d; want 2 (d1 seen at +1s is still inside the window)", n)
	}
}

// Ingest republishes a pending key with a fresh ingested_at, so a copy of an
// event can arrive with a later time. It must leave every Redis structure
// unchanged, and the genuine events after it must see the true counts.
func TestLateCopyLeavesRedisStateUnchanged(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	ctx := context.Background()
	rdb := redis.NewClient(&redis.Options{Addr: testsupport.Redis(t)})
	t.Cleanup(func() { _ = rdb.Close() })
	rs := rules.Set{
		CardTesting:   rules.CardTesting{MinCount: 100, MaxAmountMinor: 500, Window: 10 * time.Second},
		DeviceSharing: rules.DeviceSharing{MaxDevices: 1, Window: time.Minute},
		VelocityBurst: rules.VelocityBurst{ShortWindow: 10 * time.Second, BaselineWindow: time.Minute, Factor: 1, MinCount: 3},
	}
	cases := &recordingCases{}
	p := &scoring.Processor{Rules: rs, Velocity: scoring.NewRedisVelocity(rdb), Cases: cases, Log: logging.New(io.Discard, "test")}
	t0 := time.Now()
	send := func(account, id, device string, at time.Duration) []string {
		t.Helper()
		before := len(cases.hits)
		ev := &paymentsv1.PaymentEvent{
			EventId: id, TenantId: tenant.NorthwindPay, AccountId: account, DeviceId: device,
			AmountMinor: 100, IngestedAt: timestamppb.New(t0.Add(at)),
		}
		if err := p.Handle(ctx, record(t, ev)); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, h := range cases.hits[before:] {
			got = append(got, h.Rule)
		}
		return got
	}
	snapshot := func(account string) map[string][]redis.Z {
		t.Helper()
		out := map[string][]redis.Z{}
		for _, k := range []string{"velocity:small", "velocity:all", "devices"} {
			z, err := rdb.ZRangeWithScores(ctx, k+":"+tenant.NorthwindPay+":"+account, 0, -1).Result()
			if err != nil || len(z) == 0 {
				t.Fatalf("%s for %s: %v, %v", k, account, z, err)
			}
			out[k] = z
		}
		return out
	}

	// Velocity: e1, e2 twenty seconds later, a copy of e1 a second after that,
	// then e3. The short window (10s) truly holds e2 and e3 only.
	const v = "acc-late-velocity"
	send(v, "e1", "d1", 0)
	send(v, "e2", "d1", 20*time.Second)
	before := snapshot(v)
	if got := send(v, "e1", "d1", 21*time.Second); got != nil {
		t.Fatalf("copy fired %v", got)
	}
	if after := snapshot(v); !reflect.DeepEqual(before, after) {
		t.Fatalf("copy changed redis state:\nbefore %v\nafter  %v", before, after)
	}
	if got := send(v, "e3", "d1", 22*time.Second); got != nil {
		t.Fatalf("e3 fired %v on an inflated count; the true short count is 2, under the floor of 3", got)
	}

	// Devices: x1 on d1, a copy of x1 fifty seconds later, then x2 on d2 at 90s.
	// d1 has left the 60s window by then, so there is one device, not two.
	const d = "acc-late-device"
	send(d, "x1", "d1", 0)
	before = snapshot(d)
	send(d, "x1", "d1", 50*time.Second)
	if after := snapshot(d); !reflect.DeepEqual(before, after) {
		t.Fatalf("copy changed redis state:\nbefore %v\nafter  %v", before, after)
	}
	if got := send(d, "x2", "d2", 90*time.Second); got != nil {
		t.Fatalf("x2 fired %v; d1 had left the window so the account has one device", got)
	}
}
