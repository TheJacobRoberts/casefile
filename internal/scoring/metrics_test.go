package scoring_test

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/types/known/timestamppb"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/rules"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
	"github.com/TheJacobRoberts/casefile/internal/scoring"
)

// absorbingCases opens the first hit per rule and absorbs the rest, like a
// store with an open case.
type absorbingCases struct {
	recordingCases
	open map[string]bool
}

func (a *absorbingCases) RecordEvent(ctx context.Context, tenantID, accountID, eventID string, at time.Time, hits []scoring.RuleHit) (bool, []scoring.HitResult, error) {
	applied, results, err := a.recordingCases.RecordEvent(ctx, tenantID, accountID, eventID, at, hits)
	if a.open == nil {
		a.open = map[string]bool{}
	}
	for i := range results {
		results[i].Opened = !a.open[results[i].Rule]
		a.open[results[i].Rule] = true
	}
	return applied, results, err
}

// Scoring moves the domain metrics: events by result, hits by rule, cases
// opened versus absorbed, and the latency histogram; a redelivery counts as a
// duplicate and adds no hits.
func TestScoringMetricsMove(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	rdb := redis.NewClient(&redis.Options{Addr: testsupport.Redis(t)})
	t.Cleanup(func() { _ = rdb.Close() })
	reg := prometheus.NewRegistry()
	p := &scoring.Processor{
		Rules:    rules.Set{CardTesting: rules.CardTesting{MinCount: 2, MaxAmountMinor: 500, Window: time.Minute}},
		Velocity: scoring.NewRedisVelocity(rdb),
		Cases:    &absorbingCases{},
		Log:      logging.New(io.Discard, "test"),
		Metrics:  scoring.NewMetrics(reg),
	}
	now := time.Now()
	send := func(id string) {
		t.Helper()
		ev := &paymentsv1.PaymentEvent{EventId: id, TenantId: tenant.NorthwindPay, AccountId: "acc-m", AmountMinor: 100, IngestedAt: timestamppb.New(now)}
		if err := p.Handle(context.Background(), record(t, ev)); err != nil {
			t.Fatal(err)
		}
	}
	send("m1") // below the threshold
	send("m2") // fires: opens
	send("m3") // fires: absorbed
	send("m3") // redelivery
	if err := p.Handle(context.Background(), record(t, &paymentsv1.PaymentEvent{})); err == nil {
		t.Fatal("want poison error")
	}

	rule := rules.CardTestingName
	for _, c := range []struct {
		name   string
		labels map[string]string
		want   float64
	}{
		{"scorer_events_processed_total", map[string]string{"result": "scored"}, 3},
		{"scorer_events_processed_total", map[string]string{"result": "duplicate"}, 1},
		{"scorer_events_processed_total", map[string]string{"result": "poison"}, 1},
		{"scorer_rule_hits_total", map[string]string{"rule": rule}, 2},
		{"scorer_rule_hits_total", map[string]string{"rule": rules.DeviceSharingName}, 0},
		{"scorer_cases_total", map[string]string{"rule": rule, "outcome": "opened"}, 1},
		{"scorer_cases_total", map[string]string{"rule": rule, "outcome": "absorbed"}, 1},
		{"scorer_event_duration_seconds", nil, 5},
	} {
		if got := testsupport.MetricValue(t, reg, c.name, c.labels); got != c.want {
			t.Errorf("%s%v = %v, want %v", c.name, c.labels, got, c.want)
		}
	}
}
