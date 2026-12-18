package e2e_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/protobuf/proto"

	actionsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/actions/v1"
	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/outbox"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

func postAs(t *testing.T, as devusers.User, url, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body)) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+as.Token)
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // test URL
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// An executed freeze produces exactly one record on actions.events, keyed by the
// account ID with a decodable payload, published by the relay; a rejected request
// produces none.
func TestExecutedFreezeReachesActionsEventsOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	pool := testsupport.Postgres(t)
	log := logging.New(io.Discard, "test")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := kafka.EnsureTopic(ctx, brokers, kafka.TopicActionsEvents, 3); err != nil {
		t.Fatal(err)
	}
	start, err := kafka.EndOffsets(ctx, brokers, kafka.TopicActionsEvents)
	if err != nil {
		t.Fatal(err)
	}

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
	srv := httptest.NewServer(casework.NewPostgresHandler(pool, log, prometheus.NewRegistry()))
	t.Cleanup(srv.Close)

	q := sqlc.New(pool)
	// Unique per run: actions.events is shared and read from the start, so a
	// fixed key would match an earlier run's event under -count=2.
	account := "acc-actions-e2e-" + uuid.NewString()
	if err := q.UpsertAccount(ctx, sqlc.UpsertAccountParams{TenantID: tenant.NorthwindPay, ID: account}); err != nil {
		t.Fatal(err)
	}
	c, err := q.OpenCase(ctx, sqlc.OpenCaseParams{TenantID: tenant.NorthwindPay, AccountID: account, Rule: "card_testing", Score: 60})
	if err != nil {
		t.Fatal(err)
	}
	caseID := c.ID.String()

	// A rejected request first: no event.
	status, body := postAs(t, devusers.Analyst1, srv.URL+"/v1/cases/"+caseID+"/actions", `{"kind":"freeze"}`)
	var rejected casework.Action
	if status != http.StatusCreated || json.Unmarshal(body, &rejected) != nil {
		t.Fatalf("request: %d %s", status, body)
	}
	if status, body := postAs(t, devusers.Lead, srv.URL+"/v1/actions/"+rejected.ID+"/reject", `{"reason":"not yet"}`); status != http.StatusOK {
		t.Fatalf("reject: %d %s", status, body)
	}

	status, body = postAs(t, devusers.Analyst1, srv.URL+"/v1/cases/"+caseID+"/actions", `{"kind":"freeze"}`)
	var act casework.Action
	if status != http.StatusCreated || json.Unmarshal(body, &act) != nil {
		t.Fatalf("request: %d %s", status, body)
	}
	if status, body := postAs(t, devusers.Lead, srv.URL+"/v1/actions/"+act.ID+"/approve", `{"reason":"confirmed"}`); status != http.StatusOK {
		t.Fatalf("approve: %d %s", status, body)
	}
	var ctxt casework.AccountContext
	getJSON(t, srv.URL+"/v1/cases/"+caseID+"/account", &ctxt)
	if ctxt.Status != "frozen" {
		t.Fatalf("account status = %s, want frozen", ctxt.Status)
	}

	rec := consumeByKey(t, brokers, kafka.TopicActionsEvents, account)
	var ev actionsv1.ActionEvent
	if err := proto.Unmarshal(rec.Value, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.GetKind() != actionsv1.ActionEvent_KIND_FREEZE || ev.GetActionId() != act.ID || ev.GetCaseId() != caseID || ev.GetAccountId() != account ||
		ev.GetRequestedBy() != "analyst-1" || ev.GetApprovedBy() != "lead-1" || ev.GetTenantId() != tenant.NorthwindPay {
		t.Errorf("event = %v", &ev)
	}
	// executed_at is stamped by the database's clock, which in a container can
	// drift from the host's (after the host sleeps, for one), so compare it with
	// the database's own now() and not time.Now().
	var dbNow time.Time
	if err := pool.QueryRow(ctx, "SELECT now()").Scan(&dbNow); err != nil {
		t.Fatal(err)
	}
	if d := dbNow.Sub(ev.GetExecutedAt().AsTime()); d > time.Minute || d < -time.Minute {
		t.Errorf("executed_at = %v, want within a minute of the database's now() %v", ev.GetExecutedAt().AsTime(), dbNow)
	}

	eventually(t, "outbox drained", func() bool {
		b, err := q.OutboxBacklog(ctx)
		return err == nil && b.Unpublished == 0
	})
	end, err := kafka.EndOffsets(ctx, brokers, kafka.TopicActionsEvents)
	if err != nil || end-start != 1 {
		t.Fatalf("actions.events gained %d records, %v; want exactly 1", end-start, err)
	}
}
