package scoring_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
	"github.com/TheJacobRoberts/casefile/internal/scoring"
)

type recordingCases struct{ opened int }

func (r *recordingCases) RecordEvent(_ context.Context, _, _, _, _ string, _ time.Time, score *int) (bool, error) {
	if score != nil {
		r.opened++
	}
	return true, nil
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
	p := &scoring.Processor{Rule: scoring.CardTesting{MinCount: 1, MaxAmountMinor: 500, Window: time.Minute}, Log: logging.New(io.Discard, "test")}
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
		if err := p.Handle(context.Background(), tt.rec); !errors.Is(err, scoring.ErrPoison) {
			t.Errorf("%s: err = %v, want ErrPoison", tt.name, err)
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
			Rule:     scoring.CardTesting{MinCount: 3, MaxAmountMinor: 500, Window: time.Minute},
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
