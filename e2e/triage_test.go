package e2e_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	casesv1 "github.com/TheJacobRoberts/casefile/gen/northwind/cases/v1"
	"github.com/TheJacobRoberts/casefile/internal/audit"
	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/outbox"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
	"github.com/TheJacobRoberts/casefile/internal/triage"
)

type auditEntry struct {
	Actor     string         `json:"actor"`
	ActorKind string         `json:"actor_kind"`
	Action    string         `json:"action"`
	Target    string         `json:"target"`
	After     map[string]any `json:"after"`
}

// A case-created event published by the outbox relay leads the triage agent, over
// the real backoffice HTTP API with the agent's own token, to one stored
// recommendation. It is asserted through the API: the recommendation, the
// timeline, and an agent audit entry for each tool call. A redelivered event
// stores nothing more, a malformed event is dead-lettered, and the agent cannot
// act on the case.
func TestCaseCreatedEventLeadsToOneRecommendation(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	pool := testsupport.Postgres(t)
	log := logging.New(io.Discard, "test")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	// The topics are this test's own: the broker is shared and other tests'
	// events name cases that do not exist in this database.
	casesTopic, dlqTopic := testsupport.Topic(kafka.TopicCasesEvents), testsupport.Topic(kafka.TopicCasesDLQ)
	if err := kafka.EnsureTopic(ctx, brokers, casesTopic, 3); err != nil {
		t.Fatal(err)
	}
	if err := kafka.EnsureTopic(ctx, brokers, dlqTopic, 1); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.Handle("/v1/audit/", audit.NewPostgresHandler(pool, log))
	mux.Handle("/", casework.NewPostgresHandler(pool, log, prometheus.NewRegistry()))
	backoffice := httptest.NewServer(mux)
	t.Cleanup(backoffice.Close)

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

	// The agent, as cmd/triage-agent builds it.
	agent := &triage.Agent{
		Model: triage.StubModel{}, API: triage.NewClient(backoffice.URL, devusers.TriageAgent.Token), Log: log,
		Metrics: triage.NewMetrics(prometheus.NewRegistry()),
	}
	var handled atomic.Int64
	handle := agent.Handler()
	startConsumer(t, ctx, log, brokers, testsupport.Group("triage-e2e"), casesTopic, func(ctx context.Context, rec *kgo.Record) error {
		err := handle(ctx, rec)
		if err == nil {
			handled.Add(1)
		}
		return err
	}, kafka.WithDeadLetterTopic(dlqTopic))

	// A case with some account context, and its case-created event in the outbox.
	q := sqlc.New(pool)
	account := "acc-triage-" + uuid.NewString()
	if err := q.UpsertAccount(ctx, sqlc.UpsertAccountParams{TenantID: tenant.NorthwindPay, ID: account}); err != nil {
		t.Fatal(err)
	}
	c, err := q.OpenCase(ctx, sqlc.OpenCaseParams{TenantID: tenant.NorthwindPay, AccountID: account, Rule: "card_testing", Score: 70})
	if err != nil {
		t.Fatal(err)
	}
	caseID := c.ID.String()
	publishCreated := func() {
		t.Helper()
		payload, err := proto.Marshal(&casesv1.CaseEvent{
			Type: casesv1.CaseEvent_TYPE_CASE_CREATED, CaseId: caseID, TenantId: tenant.NorthwindPay, AccountId: account, Rule: "card_testing", Score: 70,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := outbox.Add(ctx, pool, outbox.Message{TenantID: tenant.NorthwindPay, Topic: casesTopic, Key: caseID, Payload: payload}); err != nil {
			t.Fatal(err)
		}
	}
	publishCreated()

	var rec struct {
		Recommendation *casework.Recommendation `json:"recommendation"`
	}
	eventually(t, "recommendation stored", func() bool {
		rec.Recommendation = nil
		getJSON(t, backoffice.URL+"/v1/cases/"+caseID+"/recommendation", &rec)
		return rec.Recommendation != nil
	})
	r := rec.Recommendation
	if r.CaseID != caseID || r.Verdict != "fraud" || r.CreatedBy != "triage-agent" || r.Model != triage.StubModelName ||
		r.PromptVersion != triage.PromptVersion || len(r.EvidenceIDs) == 0 || r.EvidenceIDs[0] != caseID {
		t.Errorf("recommendation = %+v", r)
	}

	// On the timeline, after the case was opened.
	var tl struct {
		Events []casework.TimelineEvent `json:"events"`
	}
	getJSON(t, backoffice.URL+"/v1/cases/"+caseID+"/events", &tl)
	if len(tl.Events) != 1 || tl.Events[0].Type != "recommendation" || tl.Events[0].Actor != "triage-agent" {
		t.Errorf("timeline = %+v", tl.Events)
	}

	// The audit log, read as a lead: one agent entry per tool call, with the
	// model and prompt version, and the recommendation.
	auditEntries := func() []auditEntry {
		t.Helper()
		status, body := do(t, http.MethodGet, backoffice.URL+"/v1/audit/log?actor=triage-agent&limit=500", devusers.Lead, "")
		if status != http.StatusOK {
			t.Fatalf("audit: %d %s", status, body)
		}
		var out struct {
			Entries []auditEntry `json:"entries"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		return out.Entries
	}
	summarize := func() (tools []string, written int) {
		for _, e := range auditEntries() {
			// agent.request entries (the backoffice's record of each request) have a
			// request target when the path names no case, like the similar-cases list.
			if e.ActorKind != "agent" || (e.Target != "case:"+caseID && e.Action != "agent.request") {
				t.Errorf("unexpected agent entry %+v", e)
			}
			switch e.Action {
			case "agent.tool_called":
				tools = append(tools, e.After["tool"].(string))
				if e.After["model"] != triage.StubModelName || e.After["prompt_version"] != triage.PromptVersion || e.After["input"] == nil || e.After["output"] == nil {
					t.Errorf("tool entry = %+v", e)
				}
			case "recommendation.written":
				written++
			}
		}
		return tools, written
	}
	tools, written := summarize()
	if strings.Join(tools, ",") != "get_case,get_account_history,get_device_graph,get_similar_cases" || written != 1 {
		t.Errorf("agent audit: tools %v, recommendations written %d", tools, written)
	}

	// The same event delivered again, then a malformed one, then the handler has
	// gone past both: still one recommendation and no new model calls.
	before := handled.Load()
	publishCreated()
	if err := relayProd.PublishTo(ctx, casesTopic, []byte("junk"), []byte("not protobuf \xff\xff"), nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "redelivery handled", func() bool { return handled.Load() > before })
	if tools2, written2 := summarize(); len(tools2) != 4 || written2 != 1 {
		t.Errorf("after redelivery: tools %v, written %d; want 4 and 1", tools2, written2)
	}
	getJSON(t, backoffice.URL+"/v1/cases/"+caseID+"/events", &tl)
	if len(tl.Events) != 1 {
		t.Errorf("timeline after redelivery = %+v", tl.Events)
	}
	if dl := readFirst(t, brokers, dlqTopic); string(dl.Key) != "junk" {
		t.Errorf("dead letter key = %q, want junk", dl.Key)
	}

	// The agent only advises: the case and the account are untouched, and its
	// credential is refused on the action endpoint (and the refusal is audited).
	status, body := do(t, http.MethodPost, backoffice.URL+"/v1/cases/"+caseID+"/actions", devusers.TriageAgent, `{"kind":"freeze"}`)
	if status != http.StatusForbidden {
		t.Errorf("agent freeze request: %d %s, want 403", status, body)
	}
	var kase casework.Case
	getJSON(t, backoffice.URL+"/v1/cases/"+caseID, &kase)
	if kase.Status != "open" || kase.Assignee != nil {
		t.Errorf("case changed: %+v", kase)
	}
	denied := false
	for _, e := range auditEntries() {
		denied = denied || (e.Action == "permission.denied" && e.ActorKind == "agent")
	}
	if !denied {
		t.Error("the agent's refused freeze request is not in the audit log")
	}
}
