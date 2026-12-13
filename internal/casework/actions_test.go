package casework_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/authz"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

func post(t *testing.T, base, id, action string, as devusers.User, body string) (int, string) {
	t.Helper()
	return call(t, http.MethodPost, base+"/v1/cases/"+id+"/"+action, as.Token, body)
}

type timelineBody struct {
	Events []casework.TimelineEvent `json:"events"`
}

func timelineOf(t *testing.T, base, id string) []casework.TimelineEvent {
	t.Helper()
	status, body := call(t, http.MethodGet, base+"/v1/cases/"+id+"/events", devusers.Analyst1.Token, "")
	if status != http.StatusOK {
		t.Fatalf("timeline: %d %s", status, body)
	}
	var tl timelineBody
	if err := json.Unmarshal([]byte(body), &tl); err != nil {
		t.Fatal(err)
	}
	return tl.Events
}

func getCase(t *testing.T, base, id string) casework.Case {
	t.Helper()
	_, body := call(t, http.MethodGet, base+"/v1/cases/"+id, devusers.Analyst1.Token, "")
	var c casework.Case
	_ = json.Unmarshal([]byte(body), &c)
	return c
}

func TestCommentCloseReopenTimelineAndAudit(t *testing.T) {
	url, q, auditRows := newServer(t)
	id := openCase(t, q, "acc-1")

	if status, body := assign(t, url, id, devusers.Analyst1, devusers.Analyst1.ID); status != http.StatusOK {
		t.Fatalf("assign: %d %s", status, body)
	}
	if status, body := post(t, url, id, "comments", devusers.Analyst1, `{"text":"  card used in 3 countries "}`); status != http.StatusCreated {
		t.Fatalf("comment: %d %s", status, body)
	}
	status, body := post(t, url, id, "close", devusers.Analyst1, `{"resolution":"fraud"}`)
	if status != http.StatusOK {
		t.Fatalf("close: %d %s", status, body)
	}
	var closed casework.Case
	_ = json.Unmarshal([]byte(body), &closed)
	if closed.Status != "closed" || closed.Resolution == nil || *closed.Resolution != "fraud" {
		t.Fatalf("closed case = %+v", closed)
	}
	// The queue shows it under status=closed, with its resolution.
	_, list := call(t, http.MethodGet, url+"/v1/cases?status=closed", devusers.Analyst1.Token, "")
	var l struct{ Cases []casework.Case }
	_ = json.Unmarshal([]byte(list), &l)
	if len(l.Cases) != 1 || l.Cases[0].ID != id || *l.Cases[0].Resolution != "fraud" {
		t.Fatalf("closed queue = %s", list)
	}
	// Reopening is allowed to an analyst and clears the resolution.
	if status, body := post(t, url, id, "reopen", devusers.Analyst2, `{"reason":"new chargeback"}`); status != http.StatusOK {
		t.Fatalf("reopen: %d %s", status, body)
	}
	if c := getCase(t, url, id); c.Status != "open" || c.Resolution != nil {
		t.Fatalf("reopened case = %+v", c)
	}

	var types, actors []string
	for _, e := range timelineOf(t, url, id) {
		types = append(types, e.Type)
		actors = append(actors, e.Actor)
	}
	if got, want := strings.Join(types, ","), "assigned,commented,closed,reopened"; got != want {
		t.Errorf("timeline types = %s, want %s", got, want)
	}
	if got, want := strings.Join(actors, ","), "analyst-1,analyst-1,analyst-1,analyst-2"; got != want {
		t.Errorf("timeline actors = %s, want %s", got, want)
	}

	var actions []string
	for _, e := range auditRows() {
		actions = append(actions, e.Action)
		if e.Target != "case:"+id {
			t.Errorf("audit target %s", e.Target)
		}
	}
	if got, want := strings.Join(actions, ","), "case.assigned,case.commented,case.closed,case.reopened"; got != want {
		t.Errorf("audit actions = %s, want %s", got, want)
	}
	if e := auditRows()[2]; e.After["resolution"] != "fraud" || e.After["status"] != "closed" || e.Before["status"] != "open" {
		t.Errorf("close audit before/after = %v / %v", e.Before, e.After)
	}
}

func TestInvalidTransitionsAndInputs(t *testing.T) {
	url, q, auditRows := newServer(t)
	id := openCase(t, q, "acc-1")

	for _, tc := range []struct {
		name, action, body string
		want               int
	}{
		{"reopen an open case", "reopen", ``, http.StatusConflict},
		{"close without a resolution", "close", `{}`, http.StatusUnprocessableEntity},
		{"close with no body", "close", ``, http.StatusUnprocessableEntity},
		{"close with a bad resolution", "close", `{"resolution":"maybe"}`, http.StatusUnprocessableEntity},
		{"close with malformed json", "close", `{`, http.StatusBadRequest},
		{"empty comment", "comments", `{"text":"   "}`, http.StatusUnprocessableEntity},
		{"huge comment", "comments", `{"text":"` + strings.Repeat("x", casework.MaxCommentLength+1) + `"}`, http.StatusUnprocessableEntity},
		{"comment with no body", "comments", ``, http.StatusBadRequest},
	} {
		if status, body := post(t, url, id, tc.action, devusers.Analyst1, tc.body); status != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.name, status, body, tc.want)
		}
	}
	if n := len(auditRows()); n != 0 {
		t.Errorf("rejected requests wrote %d audit entries", n)
	}
	if n := len(timelineOf(t, url, id)); n != 0 {
		t.Errorf("rejected requests wrote %d timeline entries", n)
	}
	if c := getCase(t, url, id); c.Status != "open" {
		t.Errorf("status = %s", c.Status)
	}

	if status, body := post(t, url, id, "close", devusers.Analyst1, `{"resolution":"legitimate"}`); status != http.StatusOK {
		t.Fatalf("close: %d %s", status, body)
	}
	if status, _ := post(t, url, id, "close", devusers.Analyst1, `{"resolution":"fraud"}`); status != http.StatusConflict {
		t.Errorf("close a closed case: %d, want 409", status)
	}
	if c := getCase(t, url, id); c.Resolution == nil || *c.Resolution != "legitimate" {
		t.Errorf("resolution changed by a refused close: %+v", c)
	}
	// Comments are still welcome on a closed case.
	if status, body := post(t, url, id, "comments", devusers.Analyst1, `{"text":"late note"}`); status != http.StatusCreated {
		t.Errorf("comment on closed case: %d %s", status, body)
	}
	// Unknown case: 404 for every action, before the permission check.
	const missing = "00000000-0000-0000-0000-000000000000"
	for a, body := range map[string]string{"comments": `{"text":"x"}`, "close": `{"resolution":"fraud"}`, "reopen": ``} {
		if status, _ := post(t, url, missing, a, devusers.Analyst1, body); status != http.StatusNotFound {
			t.Errorf("%s unknown case: %d, want 404", a, status)
		}
	}
	if status, _ := call(t, http.MethodGet, url+"/v1/cases/"+missing+"/events", devusers.Analyst1.Token, ""); status != http.StatusNotFound {
		t.Errorf("timeline unknown case: %d, want 404", status)
	}
	if status, _ := post(t, url, "nope", "close", devusers.Analyst1, `{}`); status != http.StatusBadRequest {
		t.Errorf("bad id: %d, want 400", status)
	}
	// No token: 401.
	if status, _ := call(t, http.MethodPost, url+"/v1/cases/"+id+"/reopen", "", ""); status != http.StatusUnauthorized {
		t.Errorf("reopen without token: %d, want 401", status)
	}
}

// A newer case may have opened for the account and rule since this one closed;
// reopening would make two unclosed cases, which the schema forbids.
func TestReopenRefusedWhenNewerCaseIsOpen(t *testing.T) {
	url, q, auditRows := newServer(t)
	id := openCase(t, q, "acc-1")
	if status, body := post(t, url, id, "close", devusers.Analyst1, `{"resolution":"fraud"}`); status != http.StatusOK {
		t.Fatalf("close: %d %s", status, body)
	}
	newer := openCase(t, q, "acc-1") // same account and rule: a new case now opens
	if newer == id {
		t.Fatal("expected a new case after close")
	}
	before := len(auditRows())
	if status, body := post(t, url, id, "reopen", devusers.Analyst1, ``); status != http.StatusConflict {
		t.Fatalf("reopen: %d %s, want 409", status, body)
	}
	if c := getCase(t, url, id); c.Status != "closed" || len(auditRows()) != before {
		t.Errorf("refused reopen changed state: %+v, %d audit entries", c, len(auditRows())-before)
	}
}

// Service identities have no credentials yet, so the store is called directly:
// a refusal is audited and committed, and nothing else is written.
func TestDeniedActionIsAuditedAndChangesNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	pool := testsupport.Postgres(t)
	id := openCase(t, sqlc.New(pool), "acc-1")
	store := casework.NewPostgresStore(pool)
	cid := uuid.MustParse(id)
	system := authz.Actor{ID: "svc", Kind: authz.KindSystem, Role: authz.RoleService}
	ctx := context.Background()

	var denied *casework.DeniedError
	if _, err := store.Close(ctx, system, cid, "fraud"); !errors.As(err, &denied) {
		t.Fatalf("close by system: %v, want denial", err)
	}
	if _, err := store.Reopen(ctx, system, cid, ""); !errors.As(err, &denied) {
		t.Fatalf("reopen by system: %v, want denial", err)
	}
	if _, err := store.Comment(ctx, system, cid, "hi"); !errors.As(err, &denied) {
		t.Fatalf("comment by system: %v, want denial", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'permission.denied' AND actor = 'svc' AND actor_kind = 'system'`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("denial audit entries = %d, %v; want 3", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("audit entries = %d, %v; want 3", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM case_events`).Scan(&n); err != nil || n != 0 {
		t.Errorf("timeline entries = %d, %v", n, err)
	}
	if c, err := store.Get(ctx, cid); err != nil || c.Status != "open" {
		t.Errorf("case = %+v, %v", c, err)
	}
}
