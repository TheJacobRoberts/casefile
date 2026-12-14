package triage_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	casesv1 "github.com/TheJacobRoberts/casefile/gen/northwind/cases/v1"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/triage"
)

const caseID = "11111111-1111-1111-1111-111111111111"

// fakeAPI is an in-memory backoffice for one case.
type fakeAPI struct {
	mu       sync.Mutex
	rule     string
	status   string
	existing *triage.Recommendation
	others   []map[string]any // other cases of the rule, for get_similar_cases
	failOn   string           // method name that fails with failErr
	failErr  error

	reads    []string
	toolLogs []triage.ToolCallRecord
	written  []triage.Recommendation
	events   []triage.GuardrailRecord
	// timeline overrides the timeline JSON when set.
	timeline string
	// requireLiveContext makes writes fail if their context has ended, as a real
	// HTTP call would; slowOn makes the named method wait for its context.
	requireLiveContext bool
	slowOn             string
}

// calledMethods returns the API methods called, in order.
func (f *fakeAPI) calledMethods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reads...)
}

// guardrailEvents returns the names of the guardrail events recorded, in order.
func (f *fakeAPI) guardrailEvents() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, e := range f.events {
		out = append(out, e.Event)
	}
	return out
}

func (f *fakeAPI) RecordGuardrail(ctx context.Context, _ string, g triage.GuardrailRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.hit("RecordGuardrail"); err != nil {
		return err
	}
	if f.requireLiveContext && ctx.Err() != nil {
		return ctx.Err()
	}
	f.events = append(f.events, g)
	return nil
}

func newFake() *fakeAPI { return &fakeAPI{rule: "card_testing", status: "active"} }

func (f *fakeAPI) hit(method string) error {
	f.reads = append(f.reads, method)
	if f.failOn == method {
		return f.failErr
	}
	return nil
}

func (f *fakeAPI) GetCase(_ context.Context, id string) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.hit("GetCase"); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"id": id, "account_id": "acct-1", "rule": f.rule, "score": 80, "status": "open", "resolution": nil, "created_at": "2026-01-01T00:00:00Z"})
}

func (f *fakeAPI) Timeline(context.Context, string) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.hit("Timeline"); err != nil {
		return nil, err
	}
	if f.timeline != "" {
		return json.RawMessage(f.timeline), nil
	}
	return json.RawMessage(`{"events":[{"id":1,"type":"created","actor":"scorer","payload":{},"at":"2026-01-01T00:00:00Z"}]}`), nil
}

func (f *fakeAPI) Account(ctx context.Context, _ string, _ int) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.hit("Account"); err != nil {
		return nil, err
	}
	if f.slowOn == "Account" {
		f.mu.Unlock()
		<-ctx.Done()
		f.mu.Lock()
		return nil, ctx.Err()
	}
	return json.RawMessage(`{"account_id":"acct-1","status":"` + f.status + `",
		"payments":[{"event_id":"ev-1","amount_minor":100,"currency":"USD","device_id":"dev-a"},{"event_id":"ev-2","amount_minor":120,"currency":"USD","device_id":"dev-a"}],
		"devices":[{"device_id":"dev-a"},{"device_id":"dev-b"}],
		"linked_accounts":[{"account_id":"acct-2","shared_devices":["dev-a"]}]}`), nil
}

func (f *fakeAPI) ListCases(context.Context, string, int) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.hit("ListCases"); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"cases": f.others})
}

func (f *fakeAPI) Recommendation(context.Context, string) (*triage.Recommendation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.existing, f.hit("Recommendation")
}

func (f *fakeAPI) WriteRecommendation(ctx context.Context, _ string, r triage.Recommendation) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.hit("WriteRecommendation"); err != nil {
		return false, err
	}
	if f.requireLiveContext && ctx.Err() != nil {
		return false, ctx.Err()
	}
	f.written = append(f.written, r)
	return true, nil
}

func (f *fakeAPI) RecordToolCall(_ context.Context, _ string, c triage.ToolCallRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.hit("RecordToolCall"); err != nil {
		return err
	}
	f.toolLogs = append(f.toolLogs, c)
	return nil
}

func agentFor(api triage.API, m triage.Model) *triage.Agent {
	return &triage.Agent{Model: m, API: api, Log: logging.New(io.Discard, "test")}
}

var info = triage.CaseInfo{CaseID: caseID, AccountID: "acct-1", Rule: "card_testing", Score: 80}

func toolCall(id, name, input string) triage.ToolCall {
	return triage.ToolCall{ID: id, Name: name, Input: json.RawMessage(input)}
}

func TestToolsetIsTheFourReadOnlyTools(t *testing.T) {
	var names []string
	for _, tool := range triage.Tools() {
		names = append(names, tool.Name)
		if !strings.Contains(tool.Description, "Read-only") {
			t.Errorf("%s is not described as read-only", tool.Name)
		}
	}
	want := []string{"get_case", "get_account_history", "get_device_graph", "get_similar_cases"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("tools = %v, want %v", names, want)
	}
}

func TestStubModelCallsAllToolsThenRecommendsWithRealEvidence(t *testing.T) {
	api := newFake()
	out, err := agentFor(api, triage.StubModel{}).Triage(context.Background(), info)
	if err != nil || out != triage.OutcomeRecommended {
		t.Fatalf("Triage = %v, %v", out, err)
	}
	var tools []string
	for _, c := range api.toolLogs {
		tools = append(tools, c.Tool)
		if c.Model != triage.StubModelName || c.PromptVersion != triage.PromptVersion || !json.Valid(c.Input) || !json.Valid(c.Output) || c.IsError {
			t.Errorf("tool log = %+v", c)
		}
	}
	if strings.Join(tools, ",") != "get_case,get_account_history,get_device_graph,get_similar_cases" {
		t.Errorf("audited tool calls = %v", tools)
	}
	if len(api.written) != 1 {
		t.Fatalf("written = %d recommendations, want 1", len(api.written))
	}
	rec := api.written[0]
	if rec.Verdict != triage.VerdictFraud || rec.Model != triage.StubModelName || rec.PromptVersion != triage.PromptVersion || rec.Confidence < 0.5 || rec.Confidence > 0.95 {
		t.Errorf("recommendation = %+v", rec)
	}
	// Everything it cites came out of a tool result.
	var seen strings.Builder
	for _, c := range api.toolLogs {
		seen.Write(c.Output)
	}
	if len(rec.EvidenceIDs) < 2 {
		t.Errorf("evidence = %v", rec.EvidenceIDs)
	}
	for _, id := range rec.EvidenceIDs {
		if !strings.Contains(seen.String(), `"`+id+`"`) {
			t.Errorf("cited %q, which no tool returned", id)
		}
	}
}

func TestStubModelFollowsSimilarCaseOutcomes(t *testing.T) {
	api := newFake()
	api.others = []map[string]any{
		{"id": "s1", "account_id": "x", "rule": "card_testing", "score": 70, "status": "closed", "resolution": "legitimate"},
		{"id": "s2", "account_id": "y", "rule": "card_testing", "score": 70, "status": "closed", "resolution": "legitimate"},
		{"id": "s3", "account_id": "z", "rule": "card_testing", "score": 70, "status": "closed", "resolution": "fraud"},
		{"id": "s4", "account_id": "w", "rule": "card_testing", "score": 70, "status": "open", "resolution": nil},
	}
	if _, err := agentFor(api, triage.StubModel{}).Triage(context.Background(), info); err != nil {
		t.Fatal(err)
	}
	rec := api.written[0]
	if rec.Verdict != triage.VerdictLegitimate || !strings.Contains(strings.Join(rec.EvidenceIDs, ","), "s1") {
		t.Errorf("recommendation = %+v", rec)
	}
	// The open similar case (no outcome) is not offered to the model.
	if strings.Contains(string(api.toolLogs[3].Output), `"s4"`) {
		t.Errorf("open case with no resolution in output: %s", api.toolLogs[3].Output)
	}
}

func TestRedeliveredCaseDoesNotCallTheModelOrWriteAgain(t *testing.T) {
	api := newFake()
	api.existing = &triage.Recommendation{Verdict: triage.VerdictFraud}
	model := triage.NewScriptedModel("scripted")
	out, err := agentFor(api, model).Triage(context.Background(), info)
	if err != nil || out != triage.OutcomeDuplicate {
		t.Fatalf("Triage = %v, %v", out, err)
	}
	if len(model.Requests()) != 0 || len(api.written) != 0 || len(api.toolLogs) != 0 {
		t.Errorf("model calls %d, writes %d, tool logs %d; want none", len(model.Requests()), len(api.written), len(api.toolLogs))
	}
}

func TestToolInputErrorsGoBackToTheModelAndAreAudited(t *testing.T) {
	api := newFake()
	model := triage.NewScriptedModel("scripted",
		triage.Response{ToolCalls: []triage.ToolCall{
			toolCall("1", "get_case", `{"case_id":"22222222-2222-2222-2222-222222222222"}`), // another case
			toolCall("2", "freeze_account", `{"case_id":"`+caseID+`"}`),                     // not a tool
			toolCall("3", "get_case", `{"case_id":"`+caseID+`"}`),
		}},
		triage.Response{Text: `{"verdict":"legitimate","confidence":0.7,"reasoning":"Looks fine.","evidence_ids":["` + caseID + `"]}`},
	)
	out, err := agentFor(api, model).Triage(context.Background(), info)
	if err != nil || out != triage.OutcomeRecommended {
		t.Fatalf("Triage = %v, %v", out, err)
	}
	// The wrong-case call is audited as a tool call with is_error; the made-up
	// tool is not a tool, so it is audited as a refused tool (a guardrail event).
	if len(api.toolLogs) != 2 || strings.Join(api.guardrailEvents(), ",") != "tool_refused" {
		t.Fatalf("audited %d tool calls and events %v, want 2 and tool_refused", len(api.toolLogs), api.guardrailEvents())
	}
	// A call the toolset refused never reached the backoffice's read API, and its
	// error went back to the model.
	if !api.toolLogs[0].IsError || api.toolLogs[1].IsError {
		t.Errorf("is_error = %v %v", api.toolLogs[0].IsError, api.toolLogs[1].IsError)
	}
	second := model.Requests()[1]
	results := 0
	for _, m := range second.Messages {
		if m.ToolResult != nil {
			results++
			if m.ToolResult.ToolCallID == "1" && !m.ToolResult.IsError {
				t.Error("the model was not told its call failed")
			}
		}
	}
	if results != 3 {
		t.Errorf("model saw %d tool results, want 3", results)
	}
	if api.written[0].Verdict != triage.VerdictLegitimate {
		t.Errorf("recommendation = %+v", api.written[0])
	}
}

func TestBackofficeOrModelFailuresStoreNothingAndCanBeRetried(t *testing.T) {
	boom := errors.New("backoffice down")
	for _, method := range []string{"Account", "RecordToolCall", "WriteRecommendation", "Recommendation"} {
		api := newFake()
		api.failOn, api.failErr = method, boom
		out, err := agentFor(api, triage.StubModel{}).Triage(context.Background(), info)
		if !errors.Is(err, boom) || out != "" || len(api.written) != 0 {
			t.Errorf("%s failing: Triage = %v, %v, written %d", method, out, err, len(api.written))
		}
	}
	api := newFake()
	if _, err := agentFor(api, triage.NewScriptedModel("empty")).Triage(context.Background(), info); err == nil || len(api.written) != 0 {
		t.Errorf("model failure: err %v, written %d", err, len(api.written))
	}
}

func caseEvent(t *testing.T, ev *casesv1.CaseEvent) *kgo.Record {
	t.Helper()
	b, err := proto.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	return &kgo.Record{Topic: "cases.events", Key: []byte(ev.GetCaseId()), Value: b}
}

func TestHandlerRoutesCaseEvents(t *testing.T) {
	api := newFake()
	h := agentFor(api, triage.StubModel{}).Handler()
	ctx := context.Background()

	created := &casesv1.CaseEvent{Type: casesv1.CaseEvent_TYPE_CASE_CREATED, CaseId: caseID, TenantId: "northwind-pay", AccountId: "acct-1", Rule: "card_testing", Score: 80}
	if err := h(ctx, caseEvent(t, created)); err != nil || len(api.written) != 1 {
		t.Fatalf("created: %v, written %d", err, len(api.written))
	}
	// Redelivery: the same event again is handled and stores nothing more (the
	// fake reports the first one as existing, like the backoffice does).
	api.existing = &api.written[0]
	if err := h(ctx, caseEvent(t, created)); err != nil || len(api.written) != 1 {
		t.Errorf("redelivery: %v, written %d", err, len(api.written))
	}
	// A type the agent does not handle is skipped, not an error.
	other := &casesv1.CaseEvent{Type: casesv1.CaseEvent_TYPE_UNSPECIFIED, TenantId: "northwind-pay", CaseId: "33333333-3333-3333-3333-333333333333"}
	before := len(api.reads)
	if err := h(ctx, caseEvent(t, other)); err != nil || len(api.reads) != before {
		t.Errorf("unhandled type: %v, reads %d -> %d", err, before, len(api.reads))
	}
	// Poison: unparseable, or no usable case ID.
	for name, rec := range map[string]*kgo.Record{
		"garbage":      {Topic: "cases.events", Value: []byte("not protobuf \xff\xff")},
		"bad case id":  caseEvent(t, &casesv1.CaseEvent{Type: casesv1.CaseEvent_TYPE_CASE_CREATED, CaseId: "nope", TenantId: "northwind-pay"}),
		"no case id":   caseEvent(t, &casesv1.CaseEvent{Type: casesv1.CaseEvent_TYPE_CASE_CREATED, TenantId: "northwind-pay"}),
		"other tenant": caseEvent(t, &casesv1.CaseEvent{Type: casesv1.CaseEvent_TYPE_CASE_CREATED, CaseId: caseID, TenantId: "someone-else"}),
		"no tenant":    caseEvent(t, &casesv1.CaseEvent{Type: casesv1.CaseEvent_TYPE_CASE_CREATED, CaseId: caseID}),
	} {
		if err := h(ctx, rec); !errors.Is(err, kafka.ErrPoison) || !errors.Is(err, triage.ErrPoison) {
			t.Errorf("%s: err = %v, want poison", name, err)
		}
	}
	// A case the backoffice does not know can never succeed: poison, not a stall.
	missing := newFake()
	missing.failOn, missing.failErr = "Recommendation", triage.ErrCaseNotFound
	if err := agentFor(missing, triage.StubModel{}).Handler()(ctx, caseEvent(t, created)); !errors.Is(err, kafka.ErrPoison) {
		t.Errorf("unknown case: %v, want poison", err)
	}
	// A case-not-found partway through a run is not proof the case is unknown.
	midRun := newFake()
	midRun.failOn, midRun.failErr = "Account", triage.ErrCaseNotFound
	if err := agentFor(midRun, triage.StubModel{}).Handler()(ctx, caseEvent(t, created)); err == nil || errors.Is(err, kafka.ErrPoison) {
		t.Errorf("case not found mid-run: %v, want a retried error", err)
	}
	// Any other failure is transient: retried, not dead-lettered.
	down := newFake()
	down.failOn, down.failErr = "Recommendation", errors.New("down")
	if err := agentFor(down, triage.StubModel{}).Handler()(ctx, caseEvent(t, created)); err == nil || errors.Is(err, kafka.ErrPoison) {
		t.Errorf("transient failure: %v", err)
	}
}

// The handler over the real Client and a fake backoffice: which HTTP answers are
// poison (dead-lettered) and which are retried.
func TestHandlerClassifiesBackofficeAnswersThroughTheRealClient(t *testing.T) {
	created := &casesv1.CaseEvent{Type: casesv1.CaseEvent_TYPE_CASE_CREATED, CaseId: caseID, TenantId: "northwind-pay", AccountId: "acct-1", Rule: "card_testing", Score: 80}
	for _, tc := range []struct {
		name    string
		answer  func(w http.ResponseWriter)
		poison  bool
		wantErr string
	}{
		{"503 is retried", func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) }, false, "503"},
		{"500 with a JSON body is retried", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"internal error"}`))
		}, false, "500"},
		{"plain 404 (route miss) is retried", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("404 page not found\n"))
		}, false, "404"},
		{"JSON 404 for another thing is retried", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"action not found"}`))
		}, false, "404"},
		{"JSON case not found is poison", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"case not found"}`))
		}, true, "case not found"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { tc.answer(w) }))
		a := &triage.Agent{Model: triage.StubModel{}, API: triage.NewClient(srv.URL, "tok"), Log: logging.New(io.Discard, "test")}
		err := a.Handler()(context.Background(), caseEvent(t, created))
		srv.Close()
		if err == nil || errors.Is(err, kafka.ErrPoison) != tc.poison || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: err = %v (poison %v)", tc.name, err, errors.Is(err, kafka.ErrPoison))
		}
	}
	// A 5xx is the typed error and never poison.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer srv.Close()
	a := &triage.Agent{Model: triage.StubModel{}, API: triage.NewClient(srv.URL, "tok"), Log: logging.New(io.Discard, "test")}
	err := a.Handler()(context.Background(), caseEvent(t, created))
	var he *triage.HTTPError
	if !errors.As(err, &he) || he.Status != 503 || errors.Is(err, kafka.ErrPoison) {
		t.Errorf("503: %v", err)
	}
}
