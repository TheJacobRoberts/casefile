package casework_test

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

	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

type auditRow struct {
	Actor, ActorKind, Action, Target string
	Before, After                    map[string]any
	At                               time.Time
}

func newServer(t *testing.T) (url string, q *sqlc.Queries, auditRows func() []auditRow) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	pool := testsupport.Postgres(t)
	srv := httptest.NewServer(casework.NewPostgresHandler(pool, logging.New(io.Discard, "test"), prometheus.NewRegistry()))
	t.Cleanup(srv.Close)
	return srv.URL, sqlc.New(pool), func() []auditRow {
		t.Helper()
		r, err := pool.Query(context.Background(),
			`SELECT actor, actor_kind, action, target, before, after, at FROM audit_log ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		var out []auditRow
		for r.Next() {
			var a auditRow
			var before, after []byte
			if err := r.Scan(&a.Actor, &a.ActorKind, &a.Action, &a.Target, &before, &after, &a.At); err != nil {
				t.Fatal(err)
			}
			if before != nil {
				_ = json.Unmarshal(before, &a.Before)
			}
			if after != nil {
				_ = json.Unmarshal(after, &a.After)
			}
			out = append(out, a)
		}
		return out
	}
}

func openCase(t *testing.T, q *sqlc.Queries, account string) string {
	t.Helper()
	ctx := context.Background()
	if err := q.UpsertAccount(ctx, sqlc.UpsertAccountParams{TenantID: tenant.NorthwindPay, ID: account}); err != nil {
		t.Fatal(err)
	}
	c, err := q.OpenCase(ctx, sqlc.OpenCaseParams{TenantID: tenant.NorthwindPay, AccountID: account, Rule: "card_testing", Score: 60})
	if err != nil {
		t.Fatal(err)
	}
	return c.ID.String()
}

func call(t *testing.T, method, url, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body)) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // test URL
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func assign(t *testing.T, base, caseID string, as devusers.User, assignee string) (int, string) {
	t.Helper()
	return call(t, http.MethodPut, base+"/v1/cases/"+caseID+"/assignee", as.Token, `{"assignee":"`+assignee+`"}`)
}

func TestRequestsWithoutValidIdentityAreRejected(t *testing.T) {
	url, q, _ := newServer(t)
	id := openCase(t, q, "acc-1")
	for _, tc := range []struct{ name, method, path, token string }{
		{"list, no token", http.MethodGet, "/v1/cases", ""},
		{"get, no token", http.MethodGet, "/v1/cases/" + id, ""},
		{"list, unknown token", http.MethodGet, "/v1/cases", "not-a-real-token"},
		{"assign, unknown token", http.MethodPut, "/v1/cases/" + id + "/assignee", "not-a-real-token"},
	} {
		if status, _ := call(t, tc.method, url+tc.path, tc.token, `{"assignee":"analyst-1"}`); status != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", tc.name, status)
		}
	}
	// A token is not accepted in other schemes.
	req, _ := http.NewRequest(http.MethodGet, url+"/v1/cases", nil) //nolint:noctx // test
	req.Header.Set("Authorization", "Basic "+devusers.Analyst1.Token)
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // test URL
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("basic scheme: status %d, want 401", resp.StatusCode)
	}
	if status, _ := call(t, http.MethodGet, url+"/healthz", "", ""); status != http.StatusOK {
		t.Errorf("healthz needs no identity, got %d", status)
	}
}

func TestSelfAssignmentSecondAnalystRefusedAndLeadReassigns(t *testing.T) {
	url, q, auditRows := newServer(t)
	id := openCase(t, q, "acc-1")
	target := "case:" + id

	// An analyst takes an unassigned case.
	status, body := assign(t, url, id, devusers.Analyst1, devusers.Analyst1.ID)
	if status != http.StatusOK {
		t.Fatalf("self-assign: %d %s", status, body)
	}
	var c casework.Case
	_ = json.Unmarshal([]byte(body), &c)
	if c.Assignee == nil || *c.Assignee != "analyst-1" {
		t.Fatalf("assignee after self-assign = %v", c.Assignee)
	}

	// A second analyst cannot take it.
	if status, body := assign(t, url, id, devusers.Analyst2, devusers.Analyst2.ID); status != http.StatusForbidden {
		t.Fatalf("second analyst: %d %s, want 403", status, body)
	}
	// An analyst cannot reassign, not even their own case to someone else.
	if status, _ := assign(t, url, id, devusers.Analyst1, devusers.Analyst2.ID); status != http.StatusForbidden {
		t.Fatalf("analyst reassign: %d, want 403", status)
	}
	// The case still belongs to the first analyst.
	var got casework.Case
	_, body = call(t, http.MethodGet, url+"/v1/cases/"+id, devusers.Analyst2.Token, "")
	_ = json.Unmarshal([]byte(body), &got)
	if got.Assignee == nil || *got.Assignee != "analyst-1" {
		t.Fatalf("assignee after refused attempts = %v", got.Assignee)
	}

	// A lead reassigns.
	if status, body := assign(t, url, id, devusers.Lead, devusers.Analyst2.ID); status != http.StatusOK {
		t.Fatalf("lead reassign: %d %s", status, body)
	}

	// The audit log holds each step, with actor kind and before and after.
	entries := auditRows()
	if len(entries) != 4 {
		t.Fatalf("audit has %d entries, want 4: %+v", len(entries), entries)
	}
	type want struct{ actor, action string }
	for i, w := range []want{
		{"analyst-1", "case.assigned"}, {"analyst-2", "permission.denied"},
		{"analyst-1", "permission.denied"}, {"lead-1", "case.reassigned"},
	} {
		e := entries[i]
		if e.Actor != w.actor || e.Action != w.action || e.ActorKind != "human" || e.Target != target || e.At.IsZero() {
			t.Errorf("entry %d = %+v, want actor %s action %s kind human target %s", i, e, w.actor, w.action, target)
		}
	}
	if e := entries[0]; e.Before["assignee"] != nil || e.After["assignee"] != "analyst-1" {
		t.Errorf("assign before/after = %v / %v", e.Before, e.After)
	}
	if e := entries[1]; e.After["operation"] != "assign" || e.After["assignee"] != "analyst-2" || e.After["current_assignee"] != "analyst-1" || e.After["reason"] == "" {
		t.Errorf("denial of second analyst records %v", e.After)
	}
	if e := entries[2]; e.After["operation"] != "reassign" {
		t.Errorf("denial of analyst reassign records %v", e.After)
	}
	if e := entries[3]; e.Before["assignee"] != "analyst-1" || e.After["assignee"] != "analyst-2" {
		t.Errorf("reassign before/after = %v / %v", e.Before, e.After)
	}
}

func TestAssignmentEdgeCases(t *testing.T) {
	url, q, auditRows := newServer(t)
	id := openCase(t, q, "acc-1")

	if status, _ := assign(t, url, id, devusers.Lead, "nobody"); status != http.StatusUnprocessableEntity {
		t.Errorf("unknown assignee: %d, want 422", status)
	}
	if status, _ := assign(t, url, "00000000-0000-0000-0000-000000000000", devusers.Analyst1, devusers.Analyst1.ID); status != http.StatusNotFound {
		t.Errorf("unknown case: %d, want 404", status)
	}
	if status, _ := call(t, http.MethodPut, url+"/v1/cases/"+id+"/assignee", devusers.Analyst1.Token, `{}`); status != http.StatusBadRequest {
		t.Errorf("empty body: %d, want 400", status)
	}
	// Taking a case already yours is fine and writes nothing more.
	assign(t, url, id, devusers.Analyst1, devusers.Analyst1.ID)
	before := len(auditRows())
	if status, _ := assign(t, url, id, devusers.Analyst1, devusers.Analyst1.ID); status != http.StatusOK {
		t.Errorf("repeat self-assign: %d, want 200", status)
	}
	if n := len(auditRows()); n != before {
		t.Errorf("repeat self-assign wrote %d audit entries", n-before)
	}
	// A lead can take over a case someone else holds.
	if status, _ := assign(t, url, id, devusers.Lead, devusers.Lead.ID); status != http.StatusOK {
		t.Errorf("lead takes assigned case: %d, want 200", status)
	}
	// A closed case cannot be assigned.
	closed := openCase(t, q, "acc-closed")
	res := "legitimate"
	cid := uuid.MustParse(closed)
	if _, err := q.CloseCase(context.Background(), sqlc.CloseCaseParams{TenantID: tenant.NorthwindPay, ID: cid, Resolution: &res}); err != nil {
		t.Fatal(err)
	}
	if status, _ := assign(t, url, closed, devusers.Lead, devusers.Analyst1.ID); status != http.StatusConflict {
		t.Errorf("closed case: %d, want 409", status)
	}
}

func TestQueueFilteredByAssignee(t *testing.T) {
	url, q, _ := newServer(t)
	a, b, c := openCase(t, q, "acc-a"), openCase(t, q, "acc-b"), openCase(t, q, "acc-c")
	assign(t, url, a, devusers.Analyst1, devusers.Analyst1.ID)
	assign(t, url, b, devusers.Analyst2, devusers.Analyst2.ID)

	ids := func(query string) map[string]bool {
		status, body := call(t, http.MethodGet, url+"/v1/cases"+query, devusers.Analyst1.Token, "")
		if status != http.StatusOK {
			t.Fatalf("%s: %d %s", query, status, body)
		}
		var l struct{ Cases []casework.Case }
		_ = json.Unmarshal([]byte(body), &l)
		out := map[string]bool{}
		for _, c := range l.Cases {
			out[c.ID] = true
		}
		return out
	}
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"?assignee=analyst-1", []string{a}},
		{"?assignee=analyst-2", []string{b}},
		{"?assignee=unassigned", []string{c}},
		{"?assignee=lead-1", nil},
		{"", []string{a, b, c}},
	} {
		got := ids(tc.query)
		if len(got) != len(tc.want) {
			t.Errorf("%q: got %v, want %v", tc.query, got, tc.want)
			continue
		}
		for _, id := range tc.want {
			if !got[id] {
				t.Errorf("%q: missing %s in %v", tc.query, id, got)
			}
		}
	}
}
