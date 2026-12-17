package casework_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

type wfEnv struct {
	url   string
	pool  *pgxpool.Pool
	q     *sqlc.Queries
	audit func() []auditRow
}

func newWorkflowEnv(t *testing.T) *wfEnv {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	pool := testsupport.Postgres(t)
	srv := httptest.NewServer(casework.NewPostgresHandler(pool, logging.New(io.Discard, "test"), prometheus.NewRegistry()))
	t.Cleanup(srv.Close)
	e := &wfEnv{url: srv.URL, pool: pool, q: sqlc.New(pool)}
	e.audit = func() []auditRow {
		t.Helper()
		rows, err := pool.Query(context.Background(), `SELECT actor, actor_kind, action, target, before, after, at FROM audit_log ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []auditRow
		for rows.Next() {
			var a auditRow
			var before, after []byte
			if err := rows.Scan(&a.Actor, &a.ActorKind, &a.Action, &a.Target, &before, &after, &a.At); err != nil {
				t.Fatal(err)
			}
			_ = json.Unmarshal(before, &a.Before)
			_ = json.Unmarshal(after, &a.After)
			out = append(out, a)
		}
		return out
	}
	return e
}

func (e *wfEnv) request(t *testing.T, caseID string, as devusers.User, kind string) (int, casework.Action, string) {
	t.Helper()
	status, body := call(t, http.MethodPost, e.url+"/v1/cases/"+caseID+"/actions", as.Token, `{"kind":"`+kind+`"}`)
	var a casework.Action
	_ = json.Unmarshal([]byte(body), &a)
	return status, a, body
}

func (e *wfEnv) decide(t *testing.T, verb, actionID string, as devusers.User, reason string) (int, casework.Action, string) {
	t.Helper()
	status, body := call(t, http.MethodPost, e.url+"/v1/actions/"+actionID+"/"+verb, as.Token, `{"reason":"`+reason+`"}`)
	var a casework.Action
	_ = json.Unmarshal([]byte(body), &a)
	return status, a, body
}

func (e *wfEnv) mustRequest(t *testing.T, caseID string, as devusers.User, kind string) casework.Action {
	t.Helper()
	status, a, body := e.request(t, caseID, as, kind)
	if status != http.StatusCreated {
		t.Fatalf("request %s: %d %s", kind, status, body)
	}
	return a
}

func (e *wfEnv) accountStatus(t *testing.T, caseID string) string {
	t.Helper()
	status, body := call(t, http.MethodGet, e.url+"/v1/cases/"+caseID+"/account", devusers.Analyst1.Token, "")
	if status != http.StatusOK {
		t.Fatalf("account: %d %s", status, body)
	}
	var ctxt casework.AccountContext
	_ = json.Unmarshal([]byte(body), &ctxt)
	return ctxt.Status
}

func (e *wfEnv) outbox(t *testing.T) (n int, topic, key string) {
	t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT topic, key FROM outbox WHERE topic = 'actions.events'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		n++
		_ = rows.Scan(&topic, &key)
	}
	return n, topic, key
}

func types(events []casework.TimelineEvent) string {
	var out []string
	for _, ev := range events {
		out = append(out, ev.Type)
	}
	return strings.Join(out, ",")
}

func TestFreezeUnfreezeFullFlow(t *testing.T) {
	e := newWorkflowEnv(t)
	id := openCase(t, e.q, "acc-1")

	a := e.mustRequest(t, id, devusers.Analyst1, "freeze")
	if a.State != "requested" || a.Kind != "freeze" || a.RequestedBy != "analyst-1" || a.AccountID != "acc-1" || a.CaseID != id {
		t.Fatalf("requested action = %+v", a)
	}
	if got := e.accountStatus(t, id); got != "active" {
		t.Fatalf("status before approval = %s", got)
	}

	// The approvals list shows it.
	_, body := call(t, http.MethodGet, e.url+"/v1/actions?state=requested", devusers.Lead.Token, "")
	var list struct{ Actions []casework.Action }
	_ = json.Unmarshal([]byte(body), &list)
	if len(list.Actions) != 1 || list.Actions[0].ID != a.ID {
		t.Fatalf("approvals list = %s", body)
	}

	status, done, body := e.decide(t, "approve", a.ID, devusers.Lead, "confirmed by call")
	if status != http.StatusOK || done.State != "executed" || done.DecidedBy == nil || *done.DecidedBy != "lead-1" || done.ExecutedAt == nil {
		t.Fatalf("approve: %d %s", status, body)
	}
	if got := e.accountStatus(t, id); got != "frozen" {
		t.Fatalf("status after freeze = %s", got)
	}
	if n, topic, key := e.outbox(t); n != 1 || topic != "actions.events" || key != "acc-1" {
		t.Fatalf("outbox = %d rows, topic %q key %q", n, topic, key)
	}

	// Unfreeze goes back to active, via admin.
	u := e.mustRequest(t, id, devusers.Analyst2, "unfreeze")
	if status, _, body := e.decide(t, "approve", u.ID, devusers.Admin, "customer verified"); status != http.StatusOK {
		t.Fatalf("approve unfreeze: %d %s", status, body)
	}
	if got := e.accountStatus(t, id); got != "active" {
		t.Fatalf("status after unfreeze = %s", got)
	}
	if n, _, _ := e.outbox(t); n != 2 {
		t.Fatalf("outbox rows = %d, want 2", n)
	}

	// Case actions endpoint.
	_, body = call(t, http.MethodGet, e.url+"/v1/cases/"+id+"/actions", devusers.Analyst1.Token, "")
	list.Actions = nil
	_ = json.Unmarshal([]byte(body), &list)
	if len(list.Actions) != 2 || list.Actions[0].State != "executed" || list.Actions[1].State != "executed" {
		t.Fatalf("case actions = %s", body)
	}

	if got, want := types(timelineOf(t, e.url, id)), strings.Repeat("action_requested,action_approved,action_executed,", 2); got+"," != want {
		t.Errorf("timeline = %s", got)
	}
	var actions []string
	for _, r := range e.audit() {
		actions = append(actions, r.Action)
	}
	if got, want := strings.Join(actions, ","), strings.TrimSuffix(strings.Repeat("action.requested,action.approved,action.executed,", 2), ","); got != want {
		t.Errorf("audit = %s", got)
	}
}

func TestRejectionWritesNoEvent(t *testing.T) {
	e := newWorkflowEnv(t)
	id := openCase(t, e.q, "acc-1")
	a := e.mustRequest(t, id, devusers.Analyst1, "freeze")

	status, r, body := e.decide(t, "reject", a.ID, devusers.Lead, "looks legitimate")
	if status != http.StatusOK || r.State != "rejected" || r.DecisionReason == nil || *r.DecisionReason != "looks legitimate" || r.ExecutedAt != nil {
		t.Fatalf("reject: %d %s", status, body)
	}
	if got := e.accountStatus(t, id); got != "active" {
		t.Fatalf("status = %s", got)
	}
	if n, _, _ := e.outbox(t); n != 0 {
		t.Fatalf("outbox rows = %d, want none", n)
	}
	if got, want := types(timelineOf(t, e.url, id)), "action_requested,action_rejected"; got != want {
		t.Errorf("timeline = %s", got)
	}
	// A decided action cannot be decided again.
	if status, _, _ := e.decide(t, "approve", a.ID, devusers.Admin, "second thoughts"); status != http.StatusConflict {
		t.Errorf("approve a rejected action = %d, want 409", status)
	}
	// After a rejection a new request is allowed.
	e.mustRequest(t, id, devusers.Analyst1, "freeze")
}

func TestSelfApprovalAndAnalystApprovalRefusedAndAudited(t *testing.T) {
	e := newWorkflowEnv(t)
	id := openCase(t, e.q, "acc-1")

	// A lead requests, then tries to approve their own request.
	a := e.mustRequest(t, id, devusers.Lead, "freeze")
	status, _, body := e.decide(t, "approve", a.ID, devusers.Lead, "me again")
	if status != http.StatusForbidden || !strings.Contains(body, "requested") {
		t.Fatalf("self-approval: %d %s", status, body)
	}
	// An analyst, even a different one, cannot approve.
	if status, _, body := e.decide(t, "approve", a.ID, devusers.Analyst2, "ok"); status != http.StatusForbidden {
		t.Fatalf("analyst approve: %d %s", status, body)
	}
	if status, _, body := e.decide(t, "reject", a.ID, devusers.Analyst2, "no"); status != http.StatusForbidden {
		t.Fatalf("analyst reject: %d %s", status, body)
	}
	if got := e.accountStatus(t, id); got != "active" {
		t.Fatalf("status = %s", got)
	}
	if n, _, _ := e.outbox(t); n != 0 {
		t.Fatalf("outbox rows = %d", n)
	}
	var denials []auditRow
	for _, r := range e.audit() {
		if r.Action == "permission.denied" {
			denials = append(denials, r)
		}
	}
	if len(denials) != 3 || denials[0].Actor != "lead-1" || denials[0].After["operation"] != "approve" || denials[0].After["action_id"] != a.ID ||
		denials[1].Actor != "analyst-2" || denials[2].After["operation"] != "reject" {
		t.Fatalf("denials = %+v", denials)
	}
	// The denial's own reason is kept, and the caller's decision reason sits beside
	// it instead of overwriting it.
	if r, _ := denials[0].After["reason"].(string); !strings.Contains(r, "may not approve an action they requested") || denials[0].After["attempted_reason"] != "me again" {
		t.Errorf("denial after = %+v, want the denial reason and attempted_reason", denials[0].After)
	}
	// Still pending; another lead-level user (admin) can approve it.
	if status, _, body := e.decide(t, "approve", a.ID, devusers.Admin, "ok"); status != http.StatusOK {
		t.Fatalf("admin approve: %d %s", status, body)
	}
	// Unknown action: 404 before the permission check.
	if status, _, _ := e.decide(t, "approve", "00000000-0000-0000-0000-000000000001", devusers.Analyst1, "x"); status != http.StatusNotFound {
		t.Errorf("unknown action = %d, want 404", status)
	}
}

func TestNonsenseRequestsAndValidation(t *testing.T) {
	e := newWorkflowEnv(t)
	id := openCase(t, e.q, "acc-1")

	if status, _, body := e.request(t, id, devusers.Analyst1, "unfreeze"); status != http.StatusConflict {
		t.Errorf("unfreeze an active account = %d %s, want 409", status, body)
	}
	if status, _, _ := e.request(t, id, devusers.Analyst1, "explode"); status != http.StatusUnprocessableEntity {
		t.Errorf("bad kind = %d, want 422", status)
	}
	a := e.mustRequest(t, id, devusers.Analyst1, "freeze")
	if status, _, body := e.request(t, id, devusers.Analyst2, "freeze"); status != http.StatusConflict {
		t.Errorf("second pending freeze = %d %s, want 409", status, body)
	}
	if status, _, _ := e.decide(t, "approve", a.ID, devusers.Lead, "  "); status != http.StatusUnprocessableEntity {
		t.Errorf("approve without a reason = %d, want 422", status)
	}
	if status, _, _ := e.decide(t, "approve", a.ID, devusers.Lead, "ok"); status != http.StatusOK {
		t.Fatal("approve failed")
	}
	if status, _, body := e.request(t, id, devusers.Analyst1, "freeze"); status != http.StatusConflict {
		t.Errorf("freeze a frozen account = %d %s, want 409", status, body)
	}
	if status, _, _ := e.decide(t, "approve", a.ID, devusers.Admin, "again"); status != http.StatusConflict {
		t.Errorf("approve an executed action = %d, want 409", status)
	}
	// A request needs an unclosed case; a pending request may be decided after close.
	u := e.mustRequest(t, id, devusers.Analyst1, "unfreeze")
	if status, _ := post(t, e.url, id, "close", devusers.Analyst1, `{"resolution":"legitimate"}`); status != http.StatusOK {
		t.Fatal("close failed")
	}
	if status, _, body := e.request(t, id, devusers.Analyst1, "freeze"); status != http.StatusConflict {
		t.Errorf("request on a closed case = %d %s, want 409", status, body)
	}
	if status, _, body := e.decide(t, "approve", u.ID, devusers.Lead, "ok"); status != http.StatusOK {
		t.Errorf("decide after close = %d %s, want 200", status, body)
	}
	// Unknown case: 404 before the permission check, and no token is 401.
	if status, _, _ := e.request(t, "00000000-0000-0000-0000-000000000001", devusers.Analyst1, "freeze"); status != http.StatusNotFound {
		t.Errorf("unknown case = %d, want 404", status)
	}
	if status, _ := call(t, http.MethodPost, e.url+"/v1/cases/"+id+"/actions", "", `{"kind":"freeze"}`); status != http.StatusUnauthorized {
		t.Errorf("no token = %d, want 401", status)
	}
}

// The agent's service credentials (the real dev agent identity, loaded like every
// dev user) are refused on every action, approval and case-change endpoint, and
// the refusals are audited as agent entries. It may still read.
func TestAgentCredentialsRefusedOnActionEndpoints(t *testing.T) {
	e := newWorkflowEnv(t)
	ctx := context.Background()
	token := devusers.TriageAgent.Token
	id := openCase(t, e.q, "acc-1")
	a, err := e.q.InsertAction(ctx, sqlc.InsertActionParams{TenantID: "northwind-pay", CaseID: uuid.MustParse(id), AccountID: "acc-1", Kind: "freeze", RequestedBy: "analyst-1"})
	if err != nil {
		t.Fatal(err)
	}
	attempts := []struct{ method, path, body string }{
		{http.MethodPost, "/v1/cases/" + id + "/actions", `{"kind":"freeze"}`},
		{http.MethodPost, "/v1/actions/" + a.ID.String() + "/approve", `{"reason":"x"}`},
		{http.MethodPost, "/v1/actions/" + a.ID.String() + "/reject", `{"reason":"x"}`},
		{http.MethodPut, "/v1/cases/" + id + "/assignee", `{"assignee":"analyst-1"}`},
		{http.MethodPost, "/v1/cases/" + id + "/comments", `{"text":"hello"}`},
		{http.MethodPost, "/v1/cases/" + id + "/close", `{"resolution":"fraud"}`},
		{http.MethodPost, "/v1/cases/" + id + "/reopen", `{}`},
	}
	for _, at := range attempts {
		if status, body := call(t, at.method, e.url+at.path, token, at.body); status != http.StatusForbidden {
			t.Errorf("agent %s %s = %d %s, want 403", at.method, at.path, status, body)
		}
	}
	var n int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'permission.denied' AND actor = 'triage-agent' AND actor_kind = 'agent'`).Scan(&n); err != nil || n != len(attempts) {
		t.Errorf("agent denials audited = %d, %v; want %d", n, err, len(attempts))
	}
	// Nothing changed.
	if status, body := call(t, http.MethodGet, e.url+"/v1/cases/"+id, token, ""); status != http.StatusOK || !strings.Contains(body, `"status":"open"`) {
		t.Errorf("agent read: %d %s", status, body)
	}
	if status, body := call(t, http.MethodGet, e.url+"/v1/me", token, ""); status != http.StatusOK || !strings.Contains(body, `"kind":"agent"`) {
		t.Errorf("agent /v1/me: %d %s", status, body)
	}
}

func TestConcurrentDecisionsExactlyOneWins(t *testing.T) {
	e := newWorkflowEnv(t)
	id := openCase(t, e.q, "acc-1")

	run := func(name string, verbs []string, as []devusers.User) {
		a := e.mustRequest(t, id, devusers.Analyst1, "freeze")
		var wg sync.WaitGroup
		codes := make([]int, len(verbs))
		start := make(chan struct{})
		for i := range verbs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				codes[i], _, _ = e.decide(t, verbs[i], a.ID, as[i], "racing")
			}()
		}
		close(start)
		wg.Wait()
		ok, conflict := 0, 0
		for _, c := range codes {
			switch c {
			case http.StatusOK:
				ok++
			case http.StatusConflict:
				conflict++
			}
		}
		if ok != 1 || conflict != len(codes)-1 {
			t.Fatalf("%s: codes = %v, want one 200 and the rest 409", name, codes)
		}
	}

	// Two approvers.
	run("double approve", []string{"approve", "approve"}, []devusers.User{devusers.Lead, devusers.Admin})
	if n, _, _ := e.outbox(t); n != 1 {
		t.Fatalf("after double approve: outbox rows = %d, want 1", n)
	}
	if got := e.accountStatus(t, id); got != "frozen" {
		t.Fatalf("status = %s", got)
	}
	// Approve against reject, on a fresh unfreeze request.
	a := e.mustRequest(t, id, devusers.Analyst1, "unfreeze")
	var wg sync.WaitGroup
	codes := make([]int, 2)
	start := make(chan struct{})
	for i, verb := range []string{"approve", "reject"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			codes[i], _, _ = e.decide(t, verb, a.ID, []devusers.User{devusers.Lead, devusers.Admin}[i], "racing")
		}()
	}
	close(start)
	wg.Wait()
	if (codes[0] != 200 || codes[1] != 409) && (codes[0] != 409 || codes[1] != 200) {
		t.Fatalf("approve vs reject codes = %v, want exactly one 200", codes)
	}
	n, _, _ := e.outbox(t)
	status := e.accountStatus(t, id)
	switch {
	case codes[0] == 200 && (n != 2 || status != "active"):
		t.Fatalf("approve won but outbox=%d status=%s", n, status)
	case codes[1] == 200 && (n != 1 || status != "frozen"):
		t.Fatalf("reject won but outbox=%d status=%s", n, status)
	}
}

// Requests of one kind per account are unique, and a freeze cannot be approved
// once the account is already frozen by another path: the stale approval is
// refused and stays pending to be rejected.
func TestStaleApprovalIsRefused(t *testing.T) {
	e := newWorkflowEnv(t)
	id := openCase(t, e.q, "acc-1")
	a := e.mustRequest(t, id, devusers.Analyst1, "freeze")
	if _, err := e.pool.Exec(context.Background(), `UPDATE accounts SET status = 'frozen' WHERE id = 'acc-1'`); err != nil {
		t.Fatal(err)
	}
	if status, _, body := e.decide(t, "approve", a.ID, devusers.Lead, "ok"); status != http.StatusConflict {
		t.Fatalf("stale approve = %d %s, want 409", status, body)
	}
	if n, _, _ := e.outbox(t); n != 0 {
		t.Fatalf("outbox rows = %d, want 0", n)
	}
	if status, r, _ := e.decide(t, "reject", a.ID, devusers.Lead, "already frozen"); status != http.StatusOK || r.State != "rejected" {
		t.Fatalf("reject stale = %d %+v", status, r)
	}
}

// The scorer opens a case (the foreign key takes FOR KEY SHARE on the account)
// and then absorbs a hit into an existing case (locks that case row) in one
// transaction. Actions lock the case then the account. The account lock must not
// conflict with the key share, or the two deadlock (40P01, a 500 for the lead).
// The scorer's transaction is held open between its two steps until the action
// has either finished or is seen waiting on a lock, so the interleaving is forced.
func TestActionsDoNotDeadlockWithScorerOpeningAndAbsorbingCases(t *testing.T) {
	for _, verb := range []string{"request", "approve"} {
		t.Run(verb, func(t *testing.T) {
			e := newWorkflowEnv(t)
			ctx := context.Background()
			id := openCase(t, e.q, "acc-1") // card_testing, the case that will be absorbed into
			var actionID string
			if verb == "approve" {
				actionID = e.mustRequest(t, id, devusers.Analyst1, "freeze").ID
			}

			tx, err := e.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			qt := sqlc.New(tx)
			if _, err := qt.OpenCase(ctx, sqlc.OpenCaseParams{TenantID: "northwind-pay", AccountID: "acc-1", Rule: "device_sharing", Score: 70}); err != nil {
				t.Fatal(err)
			}

			done := make(chan int, 1)
			go func() {
				var status int
				if verb == "request" {
					status, _, _ = e.request(t, id, devusers.Analyst2, "freeze")
				} else {
					status, _, _ = e.decide(t, "approve", actionID, devusers.Lead, "ok")
				}
				done <- status
			}()

			// Wait for a positive signal: the action finished, or it is blocked on a lock.
			var status int
			finished := false
			for i := 0; i < 500 && !finished; i++ {
				select {
				case status = <-done:
					finished = true
				default:
					var waiting int
					if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
						t.Fatal(err)
					}
					if waiting > 0 {
						i = 500
					} else {
						time.Sleep(10 * time.Millisecond) //nolint:forbidigo // poll interval while waiting for the lock waiter to appear
					}
				}
			}

			// Now the scorer's second step: absorb into the existing case.
			if _, err := qt.OpenCase(ctx, sqlc.OpenCaseParams{TenantID: "northwind-pay", AccountID: "acc-1", Rule: "card_testing", Score: 80}); err != nil {
				t.Fatalf("scorer absorb: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("scorer commit: %v", err)
			}
			if !finished {
				select {
				case status = <-done:
				case <-time.After(30 * time.Second):
					t.Fatal("action did not complete")
				}
			}
			if want := map[string]int{"request": http.StatusCreated, "approve": http.StatusOK}[verb]; status != want {
				t.Fatalf("%s = %d, want %d (no deadlock)", verb, status, want)
			}
		})
	}
}
