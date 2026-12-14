package casework_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
)

const goodRecommendation = `{"verdict":"fraud","confidence":0.8,"reasoning":"Small payments in a run.","evidence_ids":["e1","e2"],"model":"stub-triage-1","prompt_version":"triage-v1"}`

func TestAgentWritesRecommendationOnceAndItIsAdviceOnly(t *testing.T) {
	e := newWorkflowEnv(t)
	id := openCase(t, e.q, "acc-1")
	agent := devusers.TriageAgent.Token

	// No recommendation yet: a normal answer, not an error.
	status, body := call(t, http.MethodGet, e.url+"/v1/cases/"+id+"/recommendation", devusers.Analyst1.Token, "")
	if status != http.StatusOK || !strings.Contains(body, `"recommendation":null`) {
		t.Fatalf("before: %d %s", status, body)
	}

	status, body = call(t, http.MethodPost, e.url+"/v1/cases/"+id+"/recommendation", agent, goodRecommendation)
	if status != http.StatusCreated {
		t.Fatalf("write: %d %s", status, body)
	}
	var first casework.Recommendation
	if err := json.Unmarshal([]byte(body), &first); err != nil {
		t.Fatal(err)
	}
	if first.Verdict != "fraud" || first.CreatedBy != "triage-agent" || first.Model != "stub-triage-1" || first.PromptVersion != "triage-v1" ||
		len(first.EvidenceIDs) != 2 {
		t.Errorf("recommendation = %+v", first)
	}

	// A second write (a redelivered event) changes nothing: 200 and the first one.
	status, body = call(t, http.MethodPost, e.url+"/v1/cases/"+id+"/recommendation", agent,
		strings.Replace(goodRecommendation, `"fraud"`, `"legitimate"`, 1))
	var second casework.Recommendation
	if status != http.StatusOK || json.Unmarshal([]byte(body), &second) != nil || second.ID != first.ID || second.Verdict != "fraud" {
		t.Fatalf("duplicate write: %d %s", status, body)
	}

	// Analysts read it, and it is on the timeline exactly once.
	status, body = call(t, http.MethodGet, e.url+"/v1/cases/"+id+"/recommendation", devusers.Analyst1.Token, "")
	if status != http.StatusOK || !strings.Contains(body, first.ID) {
		t.Fatalf("read: %d %s", status, body)
	}
	_, body = call(t, http.MethodGet, e.url+"/v1/cases/"+id+"/events", devusers.Analyst1.Token, "")
	if n := strings.Count(body, `"type":"recommendation"`); n != 1 {
		t.Errorf("timeline has %d recommendation entries, want 1: %s", n, body)
	}

	// Audited once, as an agent entry; the case itself is untouched.
	var n int
	if err := e.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM audit_log WHERE action = 'recommendation.written' AND actor = 'triage-agent' AND actor_kind = 'agent' AND case_id = $1`, id).Scan(&n); err != nil || n != 1 {
		t.Errorf("recommendation.written entries = %d, %v; want 1", n, err)
	}
	_, body = call(t, http.MethodGet, e.url+"/v1/cases/"+id, devusers.Analyst1.Token, "")
	if !strings.Contains(body, `"status":"open"`) || !strings.Contains(body, `"assignee":null`) {
		t.Errorf("case changed: %s", body)
	}
}

func TestConcurrentRecommendationWritesStoreOne(t *testing.T) {
	e := newWorkflowEnv(t)
	id := openCase(t, e.q, "acc-1")
	var wg sync.WaitGroup
	statuses := make([]int, 6)
	for i := range statuses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses[i], _ = call(t, http.MethodPost, e.url+"/v1/cases/"+id+"/recommendation", devusers.TriageAgent.Token, goodRecommendation)
		}()
	}
	wg.Wait()
	created := 0
	for _, s := range statuses {
		switch s {
		case http.StatusCreated:
			created++
		case http.StatusOK:
		default:
			t.Errorf("status %d", s)
		}
	}
	if created != 1 {
		t.Errorf("%d writes created a recommendation, want 1 (%v)", created, statuses)
	}
	var n int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM recommendations WHERE case_id = $1`, id).Scan(&n); err != nil || n != 1 {
		t.Errorf("recommendations = %d, %v", n, err)
	}
}

func TestOnlyTheAgentMayWriteRecommendationsAndInputIsValidated(t *testing.T) {
	e := newWorkflowEnv(t)
	id := openCase(t, e.q, "acc-1")
	url := e.url + "/v1/cases/" + id + "/recommendation"

	// Humans, whatever their role, are refused and audited; no token is 401.
	for _, u := range devusers.All {
		if status, body := call(t, http.MethodPost, url, u.Token, goodRecommendation); status != http.StatusForbidden {
			t.Errorf("%s: %d %s, want 403", u.ID, status, body)
		}
	}
	if status, _ := call(t, http.MethodPost, url, "", goodRecommendation); status != http.StatusUnauthorized {
		t.Errorf("no token: %d", status)
	}
	var denied int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = 'permission.denied' AND target = $1`, "case:"+id).Scan(&denied); err != nil || denied != len(devusers.All) {
		t.Errorf("denials = %d, %v; want %d", denied, err, len(devusers.All))
	}
	// Unknown case.
	if status, _ := call(t, http.MethodPost, e.url+"/v1/cases/00000000-0000-0000-0000-000000000000/recommendation", devusers.TriageAgent.Token, goodRecommendation); status != http.StatusNotFound {
		t.Errorf("unknown case: %d, want 404", status)
	}

	for name, body := range map[string]string{
		"bad verdict":       strings.Replace(goodRecommendation, `"fraud"`, `"maybe"`, 1),
		"confidence high":   strings.Replace(goodRecommendation, `0.8`, `1.5`, 1),
		"empty reasoning":   strings.Replace(goodRecommendation, `Small payments in a run.`, ` `, 1),
		"no model":          strings.Replace(goodRecommendation, `"stub-triage-1"`, `""`, 1),
		"empty evidence id": strings.Replace(goodRecommendation, `"e1"`, `""`, 1),
	} {
		if status, out := call(t, http.MethodPost, url, devusers.TriageAgent.Token, body); status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s, want 422", name, status, out)
		}
	}
	if status, _ := call(t, http.MethodPost, url, devusers.TriageAgent.Token, `{"verdict":`); status != http.StatusBadRequest {
		t.Errorf("malformed body: %d, want 400", status)
	}
	var n int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM recommendations`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rejected input stored %d recommendations, %v", n, err)
	}
}

func TestToolCallsAreAuditedAsAgentEntries(t *testing.T) {
	e := newWorkflowEnv(t)
	id := openCase(t, e.q, "acc-1")
	url := e.url + "/v1/cases/" + id + "/tool-calls"
	agent := devusers.TriageAgent.Token

	status, body := call(t, http.MethodPost, url, agent,
		`{"tool":"get_case","input":{"case_id":"`+id+`"},"output":{"case":{"rule":"card_testing"}},"model":"stub-triage-1","prompt_version":"triage-v1"}`)
	if status != http.StatusCreated {
		t.Fatalf("tool call: %d %s", status, body)
	}
	var found bool
	for _, a := range e.audit() {
		if a.Action == "agent.tool_called" {
			found = true
			if a.Actor != "triage-agent" || a.ActorKind != "agent" || a.Target != "case:"+id ||
				a.After["tool"] != "get_case" || a.After["model"] != "stub-triage-1" || a.After["prompt_version"] != "triage-v1" ||
				a.After["input"] == nil || a.After["output"] == nil {
				t.Errorf("entry = %+v", a)
			}
		}
	}
	if !found {
		t.Fatal("no agent.tool_called entry")
	}

	// Only the four read-only tools can be reported; humans cannot use the endpoint.
	for _, tool := range []string{"approve_action", "freeze_account", ""} {
		if status, out := call(t, http.MethodPost, url, agent,
			`{"tool":"`+tool+`","input":{},"output":{},"model":"m","prompt_version":"p"}`); status != http.StatusUnprocessableEntity {
			t.Errorf("tool %q: %d %s, want 422", tool, status, out)
		}
	}
	if status, _ := call(t, http.MethodPost, url, devusers.Lead.Token,
		`{"tool":"get_case","input":{},"output":{},"model":"m","prompt_version":"p"}`); status != http.StatusForbidden {
		t.Errorf("lead: %d, want 403", status)
	}
}

// Recording a tool call only inserts an audit row, so it must not wait for a
// writer that is updating the case (the scorer holds FOR NO KEY UPDATE while it
// absorbs a hit).
func TestToolCallDoesNotWaitForAWriterOfTheCase(t *testing.T) {
	e := newWorkflowEnv(t)
	id := openCase(t, e.q, "acc-1")
	ctx := context.Background()
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM cases WHERE id = $1 FOR NO KEY UPDATE`, id); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		status, _ := call(t, http.MethodPost, e.url+"/v1/cases/"+id+"/tool-calls", devusers.TriageAgent.Token,
			`{"tool":"get_case","input":{},"output":{},"model":"m","prompt_version":"p"}`)
		done <- status
	}()
	select {
	case status := <-done:
		if status != http.StatusCreated {
			t.Errorf("tool call = %d, want 201", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the tool call is blocked behind a writer of the case")
	}
}
