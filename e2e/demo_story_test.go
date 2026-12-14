package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/proto"

	actionsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/actions/v1"
	"github.com/TheJacobRoberts/casefile/internal/audit"
	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/outbox"
	"github.com/TheJacobRoberts/casefile/internal/platform/rules"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
	"github.com/TheJacobRoberts/casefile/internal/scoring"
	"github.com/TheJacobRoberts/casefile/internal/seed"
	"github.com/TheJacobRoberts/casefile/internal/triage"
)

// The whole card-testing story, as `make demo` plays it, through public APIs
// only: the seed tool sends payments to ingest, the scorer opens a case, the
// relay publishes cases.events, the triage agent (stub model) writes a
// recommendation through the backoffice API, an analyst requests a freeze, a
// lead approves it, the account is frozen and actions.events carries the
// executed action. The assertions read the backoffice and audit APIs (and the
// topic), never the database, and the audit log must show a system, an agent
// and two human actors.
func TestCardTestingStoryFromPaymentToFrozenAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	paymentsTopic := testsupport.Topic(baseTopic)
	pool := testsupport.Postgres(t)
	rdb := redis.NewClient(&redis.Options{Addr: testsupport.Redis(t)})
	t.Cleanup(func() { _ = rdb.Close() })
	log := logging.New(io.Discard, "test")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	// The relay writes to the fixed production topics, so create them here and
	// note where actions.events ends (the broker is shared with other tests). The
	// triage agent reads cases.events from the start, so it also sees earlier
	// tests' events: they name cases this database lacks and are dead-lettered
	// to this test's own DLQ topic.
	triageDLQ := testsupport.Topic(kafka.TopicCasesDLQ)
	for topic, partitions := range map[string]int{paymentsTopic: 3, kafka.TopicCasesEvents: 3, kafka.TopicActionsEvents: 3, triageDLQ: 1} {
		if err := kafka.EnsureTopic(ctx, brokers, topic, int32(partitions)); err != nil {
			t.Fatal(err)
		}
	}
	actionsStart, err := kafka.EndOffsets(ctx, brokers, kafka.TopicActionsEvents)
	if err != nil {
		t.Fatal(err)
	}

	// Ingest.
	prod, err := kafka.NewProducer(brokers, paymentsTopic, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(prod.Close)
	ingestSrv := httptest.NewServer(newIngestHandler(prod, testsupport.IdempotencyStore(t, time.Hour), log))
	t.Cleanup(ingestSrv.Close)

	// Scorer.
	ruleSet := rules.Set{CardTesting: rules.CardTesting{MinCount: 3, MaxAmountMinor: 500, Window: time.Minute}}
	proc := &scoring.Processor{
		Rules:    ruleSet,
		Velocity: scoring.NewRedisVelocity(rdb),
		Cases:    scoring.NewPostgresCases(pool, 24*time.Hour),
		Log:      log,
	}
	startConsumer(t, ctx, log, brokers, testsupport.Group("scorer-story"), paymentsTopic, proc.Handle)

	// Outbox relay.
	relayProd, err := kafka.NewProducer(brokers, "", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relayProd.Close)
	relay := outbox.NewRelay(pool, relayProd, log, prometheus.NewRegistry(), 100, 50*time.Millisecond)
	relayDone := make(chan error, 1)
	go func() { relayDone <- relay.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-relayDone; err != nil {
			t.Errorf("relay: %v", err)
		}
	})

	// Backoffice with its audit API, as cmd/backoffice mounts them.
	mux := http.NewServeMux()
	mux.Handle("/v1/audit/", audit.NewPostgresHandler(pool, log))
	mux.Handle("/", casework.NewPostgresHandler(pool, log, prometheus.NewRegistry()))
	backoffice := httptest.NewServer(mux)
	t.Cleanup(backoffice.Close)

	// Triage agent with the stub model, as cmd/triage-agent builds it.
	agent := &triage.Agent{
		Model: triage.StubModel{}, API: triage.NewClient(backoffice.URL, devusers.TriageAgent.Token), Log: log,
		Metrics: triage.NewMetrics(prometheus.NewRegistry()),
	}
	startConsumer(t, ctx, log, brokers, testsupport.Group("triage-story"), kafka.TopicCasesEvents, agent.Handler(), kafka.WithDeadLetterTopic(triageDLQ))

	// 1-2. The card-testing scenario through the ingest API; the case opens.
	// A fresh run ID gives a fresh account and idempotency keys, so the shared
	// actions.events topic never holds an earlier run's event for it (-count=2).
	runID := "story-" + uuid.NewString()
	sc, ok := seed.Lookup("card-testing")
	if !ok {
		t.Fatal("card-testing scenario is not registered")
	}
	var out bytes.Buffer
	env := seed.Env{Client: seed.NewClient(ingestSrv.URL, runID), Rules: ruleSet, BackofficeURL: backoffice.URL, BackofficeToken: devusers.Analyst1.Token, WaitTimeout: 60 * time.Second, Out: &out}
	if err := sc(ctx, env); err != nil {
		t.Fatalf("scenario: %v\n%s", err, out.String())
	}
	account := "seed-cardtest-" + runID
	var list caseList
	getJSON(t, backoffice.URL+"/v1/cases?rule=card_testing", &list)
	if len(list.Cases) != 1 || list.Cases[0].AccountID != account || list.Cases[0].Status != "open" || list.Cases[0].Score != 60 {
		t.Fatalf("queue = %+v, want one open card_testing case for %s with score 60", list.Cases, account)
	}
	caseID := list.Cases[0].ID

	// 3-4. cases.events reaches the agent, which attaches a recommendation.
	var rec struct {
		Recommendation *casework.Recommendation `json:"recommendation"`
	}
	eventually(t, "the agent's recommendation on the case", func() bool {
		rec.Recommendation = nil
		getJSON(t, backoffice.URL+"/v1/cases/"+caseID+"/recommendation", &rec)
		return rec.Recommendation != nil
	})
	if r := rec.Recommendation; r.CaseID != caseID || r.Verdict != "fraud" || r.CreatedBy != devusers.TriageAgent.ID || r.Model != triage.StubModelName {
		t.Errorf("recommendation = %+v", r)
	}

	// 5-7. An analyst requests a freeze, a lead approves it, the account is frozen.
	status, body := postAs(t, devusers.Analyst1, backoffice.URL+"/v1/cases/"+caseID+"/actions", `{"kind":"freeze"}`)
	var act casework.Action
	if status != http.StatusCreated || json.Unmarshal(body, &act) != nil || act.State != "requested" {
		t.Fatalf("request freeze: %d %s", status, body)
	}
	status, body = postAs(t, devusers.Lead, backoffice.URL+"/v1/actions/"+act.ID+"/approve", `{"reason":"confirmed card testing"}`)
	var done casework.Action
	if status != http.StatusOK || json.Unmarshal(body, &done) != nil || done.State != "executed" {
		t.Fatalf("approve freeze: %d %s", status, body)
	}
	var acct casework.AccountContext
	getJSON(t, backoffice.URL+"/v1/cases/"+caseID+"/account", &acct)
	if acct.Status != "frozen" {
		t.Errorf("account status = %q, want frozen", acct.Status)
	}

	// 8. actions.events carries the executed action.
	rcd := consumeByKey(t, brokers, kafka.TopicActionsEvents, account)
	var ev actionsv1.ActionEvent
	if err := proto.Unmarshal(rcd.Value, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.GetKind() != actionsv1.ActionEvent_KIND_FREEZE || ev.GetActionId() != act.ID || ev.GetCaseId() != caseID ||
		ev.GetRequestedBy() != devusers.Analyst1.ID || ev.GetApprovedBy() != devusers.Lead.ID {
		t.Errorf("action event = %v", &ev)
	}
	// The approval wrote one outbox row and the key was found, so the relay has
	// published it; nothing else publishes to this topic during the test.
	if end, err := kafka.EndOffsets(ctx, brokers, kafka.TopicActionsEvents); err != nil || end-actionsStart != 1 {
		t.Errorf("actions.events gained %d records, %v; want exactly 1", end-actionsStart, err)
	}

	// 9. The audit log, read as a lead, holds every step with the right actors.
	type step struct{ actor, kind, action string }
	want := []step{
		{"scorer", "system", "case.opened"},
		{devusers.TriageAgent.ID, "agent", "recommendation.written"},
		{devusers.Analyst1.ID, "human", "action.requested"},
		{devusers.Lead.ID, "human", "action.approved"},
		{devusers.Lead.ID, "human", "action.executed"},
	}
	q := url.Values{"case_id": {caseID}, "limit": {"500"}}
	status, body = do(t, http.MethodGet, backoffice.URL+"/v1/audit/log?"+q.Encode(), devusers.Lead, "")
	var log1 struct {
		Entries []auditEntry `json:"entries"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &log1) != nil {
		t.Fatalf("audit log: %d %s", status, body)
	}
	var got []step
	for _, e := range log1.Entries {
		got = append(got, step{e.Actor, e.ActorKind, e.Action})
	}
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("audit log has no %+v for the case; entries: %+v", w, got)
		}
	}
}
