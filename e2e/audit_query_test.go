package e2e_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/TheJacobRoberts/casefile/internal/audit"
	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
	"github.com/TheJacobRoberts/casefile/internal/scoring"
)

func do(t *testing.T, method, u string, as devusers.User, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, u, strings.NewReader(body)) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	if as.Token != "" {
		req.Header.Set("Authorization", "Bearer "+as.Token)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // test URL
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// A mix of actions made through the casework API is found again through the
// audit API by case, account, actor and time range, alone and combined, and a
// non-reader's attempt is itself in the log.
func TestAuditQueryFiltersOverRealActions(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	pool := testsupport.Postgres(t)
	log := logging.New(io.Discard, "test")
	srv := httptest.NewServer(casework.NewPostgresHandler(pool, log, prometheus.NewRegistry()))
	t.Cleanup(srv.Close)
	auditSrv := httptest.NewServer(audit.NewPostgresHandler(pool, log))
	t.Cleanup(auditSrv.Close)

	ctx := context.Background()
	q := sqlc.New(pool)
	open := func(account string) string {
		if err := q.UpsertAccount(ctx, sqlc.UpsertAccountParams{TenantID: tenant.NorthwindPay, ID: account}); err != nil {
			t.Fatal(err)
		}
		c, err := q.OpenCase(ctx, sqlc.OpenCaseParams{TenantID: tenant.NorthwindPay, AccountID: account, Rule: "card_testing", Score: 60})
		if err != nil {
			t.Fatal(err)
		}
		return c.ID.String()
	}
	// Case A is opened by the scorer's own write path, so its system audit entry
	// sits next to the human ones; case B is opened directly and has none.
	caseB := open("acc-audit-B")
	_, hits, err := scoring.NewPostgresCases(pool, 24*time.Hour).RecordEvent(ctx, tenant.NorthwindPay, "acc-audit-A", "evt-audit-A", time.Now(),
		[]scoring.RuleHit{{Rule: "card_testing", Score: 60}})
	if err != nil || len(hits) != 1 || !hits[0].Opened {
		t.Fatalf("scorer open: %+v, %v", hits, err)
	}
	caseA := hits[0].CaseID
	must := func(want int, method, path string, as devusers.User, body string) []byte {
		t.Helper()
		status, b := do(t, method, srv.URL+path, as, body)
		if status != want {
			t.Fatalf("%s %s as %s: %d %s, want %d", method, path, as.ID, status, b, want)
		}
		return b
	}

	must(200, http.MethodPut, "/v1/cases/"+caseA+"/assignee", devusers.Analyst1, `{"assignee":"analyst-1"}`)
	must(201, http.MethodPost, "/v1/cases/"+caseA+"/comments", devusers.Analyst1, `{"text":"odd pattern"}`)
	must(200, http.MethodPut, "/v1/cases/"+caseB+"/assignee", devusers.Analyst2, `{"assignee":"analyst-2"}`)
	must(201, http.MethodPost, "/v1/cases/"+caseB+"/comments", devusers.Analyst2, `{"text":"looks fine"}`)
	var act casework.Action
	if err := json.Unmarshal(must(201, http.MethodPost, "/v1/cases/"+caseA+"/actions", devusers.Analyst1, `{"kind":"freeze"}`), &act); err != nil {
		t.Fatal(err)
	}
	// The denial: an analyst may not approve.
	must(403, http.MethodPost, "/v1/actions/"+act.ID+"/approve", devusers.Analyst1, `{"reason":"self"}`)
	must(200, http.MethodPost, "/v1/actions/"+act.ID+"/approve", devusers.Lead, `{"reason":"confirmed"}`)
	must(200, http.MethodPost, "/v1/cases/"+caseA+"/close", devusers.Lead, `{"resolution":"fraud"}`)

	query := func(as devusers.User, params url.Values) audit.Page {
		t.Helper()
		status, b := do(t, http.MethodGet, auditSrv.URL+"/v1/audit/log?"+params.Encode(), as, "")
		if status != http.StatusOK {
			t.Fatalf("query %v as %s: %d %s", params, as.ID, status, b)
		}
		var p audit.Page
		if err := json.Unmarshal(b, &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	actions := func(p audit.Page) []string {
		out := make([]string, len(p.Entries))
		for i, e := range p.Entries {
			out[i] = e.Action
		}
		return out
	}
	expect := func(name string, p audit.Page, want ...string) {
		t.Helper()
		if got := actions(p); !slices.Equal(got, want) {
			t.Errorf("%s: actions = %v, want %v", name, got, want)
		}
	}
	lead := devusers.Lead
	caseAActions := []string{"case.opened", "case.assigned", "case.commented", "action.requested", "permission.denied", "action.approved", "action.executed", "case.closed"}

	// By case: everything about case A, including the action steps whose target
	// is the action, in time order.
	byCase := query(lead, url.Values{"case_id": {caseA}})
	expect("case A", byCase, caseAActions...)
	expect("case B", query(lead, url.Values{"case_id": {caseB}}), "case.assigned", "case.commented")
	for _, e := range byCase.Entries {
		if e.CaseID == nil || *e.CaseID != caseA || e.AccountID == nil || *e.AccountID != "acc-audit-A" {
			t.Errorf("entry %s: case/account = %v/%v", e.Action, e.CaseID, e.AccountID)
		}
	}
	// Fields: actor kind, target, before and after.
	opened := byCase.Entries[0]
	if opened.ActorKind != "system" || opened.Actor != "scorer" || opened.Target != "case:"+caseA ||
		!strings.Contains(string(opened.After), `"card_testing"`) || !strings.Contains(string(opened.After), `"evt-audit-A"`) {
		t.Errorf("scorer entry = %+v", opened)
	}
	if got := query(lead, url.Values{"actor": {"scorer"}}); !slices.Equal(actions(got), []string{"case.opened"}) {
		t.Errorf("actor scorer: %v", actions(got))
	}
	closed := byCase.Entries[7]
	if closed.ActorKind != "human" || closed.Actor != "lead-1" || closed.Target != "case:"+caseA ||
		!strings.Contains(string(closed.Before), `"open"`) || !strings.Contains(string(closed.After), `"fraud"`) || closed.At.IsZero() {
		t.Errorf("close entry = %+v", closed)
	}
	if exec := byCase.Entries[6]; exec.Target != "action:"+act.ID {
		t.Errorf("executed target = %s, want action:%s", exec.Target, act.ID)
	}

	// By account.
	expect("account A", query(lead, url.Values{"account_id": {"acc-audit-A"}}), caseAActions...)
	expect("account B", query(lead, url.Values{"account_id": {"acc-audit-B"}}), "case.assigned", "case.commented")
	expect("unknown account", query(lead, url.Values{"account_id": {"nobody"}}))

	// By actor.
	expect("analyst-1", query(lead, url.Values{"actor": {"analyst-1"}}), "case.assigned", "case.commented", "action.requested", "permission.denied")
	expect("lead-1", query(lead, url.Values{"actor": {"lead-1"}}), "action.approved", "action.executed", "case.closed")

	// By time range: from is inclusive, to is exclusive.
	denied := byCase.Entries[4].At
	expect("from denial", query(lead, url.Values{"case_id": {caseA}, "from": {denied.Format(time.RFC3339Nano)}}),
		"permission.denied", "action.approved", "action.executed", "case.closed")
	expect("before denial", query(lead, url.Values{"case_id": {caseA}, "to": {denied.Format(time.RFC3339Nano)}}),
		"case.opened", "case.assigned", "case.commented", "action.requested")
	expect("window", query(lead, url.Values{"account_id": {"acc-audit-A"}, "from": {byCase.Entries[2].At.Format(time.RFC3339Nano)}, "to": {byCase.Entries[4].At.Format(time.RFC3339Nano)}}),
		"case.commented", "action.requested")

	// Combinations.
	expect("case A + analyst-1", query(lead, url.Values{"case_id": {caseA}, "actor": {"analyst-1"}}),
		"case.assigned", "case.commented", "action.requested", "permission.denied")
	expect("case A + analyst-2", query(lead, url.Values{"case_id": {caseA}, "actor": {"analyst-2"}}))
	expect("account B + case A", query(lead, url.Values{"account_id": {"acc-audit-B"}, "case_id": {caseA}}))
	expect("all four", query(lead, url.Values{"case_id": {caseA}, "account_id": {"acc-audit-A"}, "actor": {"lead-1"},
		"from": {denied.Format(time.RFC3339Nano)}, "to": {time.Now().Add(time.Hour).Format(time.RFC3339Nano)}}),
		"action.approved", "action.executed", "case.closed")

	// An analyst cannot query, and the attempt is recorded and then visible.
	status, b := do(t, http.MethodGet, auditSrv.URL+"/v1/audit/log?actor=lead-1", devusers.Analyst1, "")
	if status != http.StatusForbidden {
		t.Fatalf("analyst query: %d %s, want 403", status, b)
	}
	attempts := query(lead, url.Values{"actor": {"analyst-1"}, "from": {denied.Format(time.RFC3339Nano)}})
	last := attempts.Entries[len(attempts.Entries)-1]
	if last.Action != "permission.denied" || last.Target != "audit:log" || last.ActorKind != "human" ||
		!strings.Contains(string(last.After), `"read_audit"`) || !strings.Contains(string(last.After), "actor=lead-1") {
		t.Errorf("recorded attempt = %+v (after %s)", last, last.After)
	}
	if n := len(attempts.Entries); n != 2 {
		t.Errorf("analyst-1 entries from the case denial on = %d, want 2 (case denial, audit denial)", n)
	}
	if status, _ := do(t, http.MethodGet, auditSrv.URL+"/v1/audit/log", devusers.User{}, ""); status != http.StatusUnauthorized {
		t.Errorf("no token: %d, want 401", status)
	}
	if status, _ := do(t, http.MethodGet, auditSrv.URL+"/v1/audit/log", devusers.Admin, ""); status != http.StatusOK {
		t.Errorf("admin: %d, want 200", status)
	}

	// Paging with a small limit visits every row once, in order, and matches the
	// unpaged result.
	all := query(lead, url.Values{"limit": {"500"}})
	var paged []audit.Entry
	cursor, pages := "", 0
	for {
		p := query(lead, url.Values{"limit": {"4"}, "cursor": {cursor}})
		paged = append(paged, p.Entries...)
		pages++
		if p.Next == "" {
			break
		}
		cursor = p.Next
	}
	if pages < 3 || len(paged) != len(all.Entries) {
		t.Fatalf("paged %d rows in %d pages, want %d rows", len(paged), pages, len(all.Entries))
	}
	for i := range paged {
		if paged[i].ID != all.Entries[i].ID {
			t.Fatalf("row %d: paged id %d, unpaged id %d", i, paged[i].ID, all.Entries[i].ID)
		}
	}
}
