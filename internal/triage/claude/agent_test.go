package claude_test

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/triage"
)

// memAPI is a minimal in-memory backoffice for one case.
type memAPI struct {
	mu     sync.Mutex
	tools  []triage.ToolCallRecord
	events []triage.GuardrailRecord
	recs   []triage.Recommendation
}

func (m *memAPI) GetCase(context.Context, string) (json.RawMessage, error) {
	return json.RawMessage(`{"id":"` + caseID + `","account_id":"acct-1","rule":"card_testing","score":80,"status":"open","created_at":"2026-01-01T00:00:00Z"}`), nil
}
func (m *memAPI) Timeline(context.Context, string) (json.RawMessage, error) {
	return json.RawMessage(`{"events":[{"id":1,"type":"created","actor":"scorer","payload":{},"at":"2026-01-01T00:00:00Z"}]}`), nil
}
func (m *memAPI) Account(context.Context, string, int) (json.RawMessage, error) {
	return json.RawMessage(`{"account_id":"acct-1","status":"active","payments":[{"event_id":"ev-1","amount_minor":100,"currency":"USD","device_id":"dev-a"}],"devices":[{"device_id":"dev-a"}],"linked_accounts":[]}`), nil
}
func (m *memAPI) ListCases(context.Context, string, int) (json.RawMessage, error) {
	return json.RawMessage(`{"cases":[]}`), nil
}
func (m *memAPI) Recommendation(context.Context, string) (*triage.Recommendation, error) {
	return nil, nil
}
func (m *memAPI) WriteRecommendation(_ context.Context, _ string, r triage.Recommendation) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recs = append(m.recs, r)
	return true, nil
}
func (m *memAPI) RecordToolCall(_ context.Context, _ string, c triage.ToolCallRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tools = append(m.tools, c)
	return nil
}
func (m *memAPI) RecordGuardrail(_ context.Context, _ string, g triage.GuardrailRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, g)
	return nil
}

func newAgent(api triage.API, m triage.Model) *triage.Agent {
	return &triage.Agent{Model: m, API: api, Log: logging.New(io.Discard, "test")}
}

var triageInfo = triage.CaseInfo{CaseID: caseID, AccountID: "acct-1", Rule: "card_testing", Score: 80}

// The whole agent over the adapter and a fake endpoint: two parallel tool calls,
// the next request returns both results in one user message and replays the
// thinking block, the answer cites evidence from the results, and the stored
// recommendation names the model that answered (here a fallback).
func TestAgentOverTheAdapterWithParallelCallsAndPreservedThinking(t *testing.T) {
	turn1 := `[` + thinkingBlock + `,` + toolUse("toolu_1", "get_case") + `,` + toolUse("toolu_2", "get_device_graph") + `]`
	answer := `{\"verdict\":\"fraud\",\"confidence\":0.9,\"reasoning\":\"Many small payments.\",\"evidence_ids\":[\"` + caseID + `\"]}`
	f := newFakeAPI(t,
		ok(turn1, `"tool_use"`, `{"input_tokens":1000,"output_tokens":100,"cache_creation_input_tokens":2000,"cache_read_input_tokens":0}`),
		reply{200, `{"id":"m2","type":"message","role":"assistant","model":"claude-opus-4-8","content":[{"type":"text","text":"` + answer + `"}],"stop_reason":"end_turn","usage":{"input_tokens":200,"output_tokens":80,"cache_read_input_tokens":2000,"cache_creation_input_tokens":300}}`})
	api := &memAPI{}
	out, err := newAgent(api, f.model(t)).Triage(context.Background(), triageInfo)
	if err != nil || out != triage.OutcomeRecommended {
		t.Fatalf("Triage = %v, %v", out, err)
	}
	if len(api.tools) != 2 || api.tools[0].ToolCallID != "toolu_1" || api.tools[1].ToolCallID != "toolu_2" {
		t.Errorf("audited tool calls = %+v", api.tools)
	}
	if len(api.events) != 0 {
		t.Errorf("guardrail events = %+v, want none", api.events)
	}
	if len(api.recs) != 1 || api.recs[0].Verdict != "fraud" || api.recs[0].Model != "claude-opus-4-8" || api.recs[0].PromptVersion != triage.PromptVersion {
		t.Errorf("recommendation = %+v", api.recs)
	}
	msgs := f.bodies[1]["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("second request has %d messages: %v", len(msgs), msgs)
	}
	if asst := msgs[1].(map[string]any)["content"].([]any); asst[0].(map[string]any)["type"] != "thinking" {
		t.Errorf("thinking block not replayed: %v", asst)
	}
	if res := msgs[2].(map[string]any)["content"].([]any); len(res) != 2 {
		t.Errorf("tool results = %v", res)
	}
	// The system prompt never changes and never holds tool output.
	if sys, _ := json.Marshal(f.bodies[1]["system"]); !strings.Contains(string(sys), "untrusted data") || strings.Contains(string(sys), "acct-1") {
		t.Errorf("system = %s", sys)
	}
}

func TestAgentRefusalAndRejectedRequestBecomeManualTriage(t *testing.T) {
	t.Run("refusal", func(t *testing.T) {
		f := newFakeAPI(t, reply{200, `{"id":"m","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":"refusal","stop_details":{"type":"refusal","category":"general_harms","explanation":"no"},"usage":{"input_tokens":5,"output_tokens":0}}`})
		api := &memAPI{}
		out, err := newAgent(api, f.model(t)).Triage(context.Background(), triageInfo)
		if err != nil || out != triage.OutcomeManualTriage {
			t.Fatalf("Triage = %v, %v", out, err)
		}
		if len(api.events) != 1 || api.events[0].Event != "manual_triage" || !strings.Contains(string(api.events[0].Detail), "general_harms") {
			t.Errorf("events = %+v", api.events)
		}
	})
	t.Run("400 is not retried forever", func(t *testing.T) {
		f := newFakeAPI(t, reply{400, errBody("invalid_request_error", "prompt is too long")})
		api := &memAPI{}
		out, err := newAgent(api, f.model(t)).Triage(context.Background(), triageInfo)
		if err != nil || out != triage.OutcomeManualTriage || len(api.events) != 1 || !strings.Contains(string(api.events[0].Detail), "model_rejected") {
			t.Fatalf("Triage = %v, %v; events %+v", out, err, api.events)
		}
	})
	t.Run("401 fails the run and stores nothing", func(t *testing.T) {
		f := newFakeAPI(t, reply{401, errBody("authentication_error", "invalid x-api-key")})
		api := &memAPI{}
		_, err := newAgent(api, f.model(t)).Triage(context.Background(), triageInfo)
		if err == nil || len(api.recs) != 0 || len(api.events) != 0 || strings.Contains(err.Error(), secret) {
			t.Fatalf("err = %v; recs %d events %d", err, len(api.recs), len(api.events))
		}
	})
}
