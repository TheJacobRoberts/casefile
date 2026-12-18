package casework_test

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
)

func callWith(t *testing.T, method, url, token, body string, headers map[string]string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body)) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // test URL
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// Every request made with an agent credential leaves an agent.request entry:
// reads, the agent's writes and the requests it is refused, with what the
// response was and the correlation headers the agent sent. Humans' reads leave
// none.
func TestEveryAgentRequestIsAudited(t *testing.T) {
	e := newWorkflowEnv(t)
	id := openCase(t, e.q, "acc-1")
	agent := devusers.TriageAgent.Token
	hdr := map[string]string{"X-Tool-Call-Id": "toolu_1", "X-Agent-Model": "stub-triage-1", "X-Agent-Prompt-Version": "triage-v2"}

	// A human reading the case leaves no request entry.
	call(t, http.MethodGet, e.url+"/v1/cases/"+id, devusers.Analyst1.Token, "")

	status, body := callWith(t, http.MethodGet, e.url+"/v1/cases/"+id+"/account?limit=5", agent, "", hdr)
	if status != http.StatusOK {
		t.Fatalf("read: %d %s", status, body)
	}
	sum := sha256.Sum256([]byte(body))
	callWith(t, http.MethodPost, e.url+"/v1/cases/"+id+"/tool-calls", agent,
		`{"tool":"get_case","input":{},"output":{},"model":"stub-triage-1","prompt_version":"triage-v2","tool_call_id":"toolu_1"}`, hdr)
	// An off-tool request (not something the agent's toolset does) and a refusal.
	callWith(t, http.MethodGet, e.url+"/v1/actions?state=requested", agent, "", nil)
	if status, _ := callWith(t, http.MethodPost, e.url+"/v1/cases/"+id+"/actions", agent, `{"kind":"freeze"}`, nil); status != http.StatusForbidden {
		t.Fatalf("agent action request: %d, want 403", status)
	}

	var reqs []auditRow
	for _, a := range e.audit() {
		if a.Action == "agent.request" {
			reqs = append(reqs, a)
		}
	}
	if len(reqs) != 4 {
		t.Fatalf("%d agent.request entries, want 4: %+v", len(reqs), reqs)
	}
	for _, r := range reqs {
		if r.Actor != "triage-agent" || r.ActorKind != "agent" {
			t.Errorf("entry = %+v", r)
		}
	}
	read := reqs[0]
	if read.Target != "case:"+id || read.After["method"] != "GET" || read.After["path"] != "/v1/cases/"+id+"/account" ||
		read.After["query"] != "limit=5" || read.After["status"] != float64(200) ||
		read.After["response_bytes"] != float64(len(body)) || read.After["response_sha256"] != hex.EncodeToString(sum[:]) ||
		read.After["tool_call_id"] != "toolu_1" || read.After["model"] != "stub-triage-1" || read.After["prompt_version"] != "triage-v2" {
		t.Errorf("read entry = %+v", read.After)
	}
	// Exactly these keys: the response is recorded as a size and a hash, never as a body.
	wantKeys := []string{"method", "model", "path", "prompt_version", "query", "response_bytes", "response_sha256", "status", "tool_call_id"}
	for _, r := range reqs {
		var keys []string
		for k := range r.After {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if !slices.Equal(keys, wantKeys) {
			t.Errorf("agent.request keys = %v, want %v", keys, wantKeys)
		}
	}
	if reqs[1].After["method"] != "POST" || reqs[1].After["status"] != float64(201) {
		t.Errorf("tool-call entry = %+v", reqs[1].After)
	}
	if off := reqs[2]; off.Target != "request:/v1/actions" || off.After["tool_call_id"] != nil || off.After["status"] != float64(200) {
		t.Errorf("off-tool entry = %+v", off)
	}
	if denied := reqs[3]; denied.After["status"] != float64(403) || denied.Target != "case:"+id {
		t.Errorf("refused entry = %+v", denied)
	}
	// The refusal is still audited as a denial too.
	var denials int
	for _, a := range e.audit() {
		if a.Action == "permission.denied" && a.ActorKind == "agent" {
			denials++
		}
	}
	if denials != 1 {
		t.Errorf("denials = %d, want 1", denials)
	}
}

// The backoffice cannot be made to ignore the request audit by the agent's own
// headers, which are recorded as claims and bounded.
func TestAgentCorrelationHeadersAreBounded(t *testing.T) {
	e := newWorkflowEnv(t)
	id := openCase(t, e.q, "acc-1")
	callWith(t, http.MethodGet, e.url+"/v1/cases/"+id, devusers.TriageAgent.Token, "", map[string]string{"X-Tool-Call-Id": strings.Repeat("a", 5000)})
	for _, a := range e.audit() {
		if a.Action == "agent.request" {
			if s, _ := a.After["tool_call_id"].(string); len(s) != 200 {
				t.Errorf("tool_call_id length = %d, want clipped to 200", len(s))
			}
			return
		}
	}
	t.Fatal("no agent.request entry")
}

func TestGuardrailEventsAreAuditedAsAgentEntries(t *testing.T) {
	e := newWorkflowEnv(t)
	id := openCase(t, e.q, "acc-1")
	url := e.url + "/v1/cases/" + id + "/guardrail-events"
	agent := devusers.TriageAgent.Token

	for _, ev := range []string{"invalid_output", "unknown_evidence", "retry", "limit_exceeded", "manual_triage", "tool_refused"} {
		status, body := call(t, http.MethodPost, url, agent,
			`{"event":"`+ev+`","detail":{"kind":"tokens","limit":100},"model":"stub-triage-1","prompt_version":"triage-v2"}`)
		if status != http.StatusCreated {
			t.Fatalf("%s: %d %s", ev, status, body)
		}
	}
	got := map[string]auditRow{}
	for _, a := range e.audit() {
		if strings.HasPrefix(a.Action, "agent.guardrail.") {
			got[strings.TrimPrefix(a.Action, "agent.guardrail.")] = a
		}
	}
	if len(got) != 6 {
		t.Fatalf("guardrail entries = %v", got)
	}
	a := got["limit_exceeded"]
	detail, _ := a.After["detail"].(map[string]any)
	if a.Actor != "triage-agent" || a.ActorKind != "agent" || a.Target != "case:"+id || detail["kind"] != "tokens" ||
		a.After["model"] != "stub-triage-1" || a.After["prompt_version"] != "triage-v2" {
		t.Errorf("entry = %+v", a)
	}

	// Closed set of events, an object for detail, humans refused, unknown case 404.
	for name, body := range map[string]string{
		"unknown event": `{"event":"approved_it","detail":{},"model":"m","prompt_version":"p"}`,
		"no event":      `{"detail":{},"model":"m","prompt_version":"p"}`,
		"no detail":     `{"event":"retry","model":"m","prompt_version":"p"}`,
		"array detail":  `{"event":"retry","detail":[1],"model":"m","prompt_version":"p"}`,
		"no model":      `{"event":"retry","detail":{},"prompt_version":"p"}`,
	} {
		if status, out := call(t, http.MethodPost, url, agent, body); status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s, want 422", name, status, out)
		}
	}
	if status, _ := call(t, http.MethodPost, url, agent, `{"event":`); status != http.StatusBadRequest {
		t.Errorf("malformed: %d, want 400", status)
	}
	for _, u := range devusers.All {
		if status, _ := call(t, http.MethodPost, url, u.Token, `{"event":"retry","detail":{},"model":"m","prompt_version":"p"}`); status != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", u.ID, status)
		}
	}
	if status, _ := call(t, http.MethodPost, e.url+"/v1/cases/00000000-0000-0000-0000-000000000000/guardrail-events", agent,
		`{"event":"retry","detail":{},"model":"m","prompt_version":"p"}`); status != http.StatusNotFound {
		t.Errorf("unknown case: %d, want 404", status)
	}
}
