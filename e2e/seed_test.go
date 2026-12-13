package e2e_test

import (
	"bytes"
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/rules"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
	"github.com/TheJacobRoberts/casefile/internal/scoring"
	"github.com/TheJacobRoberts/casefile/internal/seed"
)

// The seed tool talks only to the ingest API. Its background traffic must not
// open cases; its card-testing scenario must open exactly one, visible through
// the backoffice API.
func TestSeedBackgroundTrafficAndCardTestingScenario(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	topic := testsupport.Topic(baseTopic)
	pool := testsupport.Postgres(t)
	rdb := redis.NewClient(&redis.Options{Addr: testsupport.Redis(t)})
	t.Cleanup(func() { _ = rdb.Close() })
	log := logging.New(io.Discard, "test")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := kafka.EnsureTopic(ctx, brokers, topic, 3); err != nil {
		t.Fatal(err)
	}
	prod, err := kafka.NewProducer(brokers, topic, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(prod.Close)
	ingestSrv := httptest.NewServer(newIngestHandler(prod, testsupport.IdempotencyStore(t, time.Hour), log))
	t.Cleanup(ingestSrv.Close)

	rule := rules.CardTesting{MinCount: 3, MaxAmountMinor: 500, Window: time.Minute}
	ruleSet := rules.Set{
		CardTesting:   rule,
		DeviceSharing: rules.DeviceSharing{MaxDevices: 2, Window: time.Minute},
		VelocityBurst: rules.VelocityBurst{ShortWindow: time.Minute, BaselineWindow: 10 * time.Minute, Factor: 5, MinCount: 30},
	}
	proc := &scoring.Processor{
		Rules:    ruleSet,
		Velocity: scoring.NewRedisVelocity(rdb),
		Cases:    scoring.NewPostgresCases(pool, 24*time.Hour),
		Log:      log,
	}
	var handled atomic.Int64
	cons := startConsumer(t, ctx, log, brokers, testsupport.Group("scorer-seed"), topic, func(ctx context.Context, rec *kgo.Record) error {
		err := proc.Handle(ctx, rec)
		if err == nil {
			handled.Add(1)
		}
		return err
	})
	backoffice := httptest.NewServer(casework.NewPostgresHandler(pool, log, prometheus.NewRegistry()))
	t.Cleanup(backoffice.Close)

	client := seed.NewClient(ingestSrv.URL, "test")

	// Background traffic: all accepted, amounts above the card-testing ceiling.
	bg := seed.Background{
		Accounts: seed.Accounts(3), Rate: 20, Duration: time.Second,
		MinAmountMinor: rule.MaxAmountMinor + 1, MaxAmountMinor: rule.MaxAmountMinor + 5000,
	}
	sent, err := bg.Run(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	if sent == 0 {
		t.Fatal("background run sent nothing")
	}
	eventually(t, "scorer handled all background payments", func() bool {
		cons.check(t)
		return handled.Load() >= int64(sent)
	})
	var list caseList
	getJSON(t, backoffice.URL+"/v1/cases?status=", &list)
	if len(list.Cases) != 0 {
		t.Fatalf("background traffic opened cases: %+v", list.Cases)
	}

	// Card-testing scenario, found through the backoffice API.
	sc, ok := seed.Lookup("card-testing")
	if !ok {
		t.Fatal("card-testing scenario is not registered")
	}
	var out bytes.Buffer
	env := seed.Env{Client: client, Rules: ruleSet, BackofficeURL: backoffice.URL, BackofficeToken: devusers.Analyst1.Token, WaitTimeout: 60 * time.Second, Out: &out}
	if err := sc(ctx, env); err != nil {
		t.Fatalf("scenario: %v\n%s", err, out.String())
	}
	getJSON(t, backoffice.URL+"/v1/cases?status=", &list)
	if len(list.Cases) != 1 {
		t.Fatalf("cases = %+v, want exactly the card-testing case", list.Cases)
	}
	got := list.Cases[0]
	if got.AccountID != "seed-cardtest-test" || got.Rule != rules.CardTestingName || got.Status != "open" || got.Score != 60 {
		t.Errorf("case = %+v, want open card_testing case for seed-cardtest-test with score 60", got)
	}
	if !strings.Contains(out.String(), got.ID) {
		t.Errorf("scenario output does not mention case %s: %q", got.ID, out.String())
	}

	// The other two scenarios each open exactly their own case.
	for _, tc := range []struct{ scenario, account, rule string }{
		{"shared-device-ring", "seed-devring-test", rules.DeviceSharingName},
		{"velocity-burst", "seed-burst-test", rules.VelocityBurstName},
	} {
		sc, ok := seed.Lookup(tc.scenario)
		if !ok {
			t.Fatalf("%s scenario is not registered", tc.scenario)
		}
		out.Reset()
		if err := sc(ctx, env); err != nil {
			t.Fatalf("scenario %s: %v\n%s", tc.scenario, err, out.String())
		}
		var found []casework.Case
		getJSON(t, backoffice.URL+"/v1/cases?status=", &list)
		for _, c := range list.Cases {
			if c.AccountID == tc.account {
				found = append(found, c)
			}
		}
		if len(found) != 1 || found[0].Rule != tc.rule || found[0].Status != "open" || !strings.Contains(out.String(), found[0].ID) {
			t.Errorf("%s: cases for %s = %+v (output %q), want one open %s case", tc.scenario, tc.account, found, out.String(), tc.rule)
		}
	}
	getJSON(t, backoffice.URL+"/v1/cases?status=", &list)
	if len(list.Cases) != 3 {
		t.Errorf("total cases = %d, want 3 (one per scenario): %+v", len(list.Cases), list.Cases)
	}
}
