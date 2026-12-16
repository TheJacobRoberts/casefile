package claude_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/TheJacobRoberts/casefile/internal/triage"
	"github.com/TheJacobRoberts/casefile/internal/triage/claude"
)

// secret is a fake API key. No test calls the network: every request goes to an
// httptest server that replays recorded JSON.
const secret = "sk-ant-test-0123456789-SECRET"

const caseID = "11111111-1111-1111-1111-111111111111"

// fakeAPI is a fake of the Anthropic endpoint: it records each request and
// replies with the next canned answer.
type fakeAPI struct {
	*httptest.Server
	mu      sync.Mutex
	bodies  []map[string]any
	headers []http.Header
	replies []reply
}

type reply struct {
	status int
	body   string
}

func newFakeAPI(t *testing.T, replies ...reply) *fakeAPI {
	t.Helper()
	f := &fakeAPI{replies: replies}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		f.headers = append(f.headers, r.Header.Clone())
		if !strings.HasPrefix(r.URL.Path, "/v1/messages") {
			f.mu.Unlock()
			http.NotFound(w, r)
			return
		}
		if len(f.replies) == 0 {
			f.mu.Unlock()
			http.Error(w, `{"type":"error","error":{"type":"api_error","message":"script exhausted"}}`, 500)
			return
		}
		rep := f.replies[0]
		f.replies = f.replies[1:]
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("request-id", "req_test")
		w.WriteHeader(rep.status)
		_, _ = io.WriteString(w, rep.body)
	}))
	t.Cleanup(f.Close)
	return f
}

func noRetries() *int { n := 0; return &n }

func (f *fakeAPI) model(t *testing.T, mutate ...func(*claude.Options)) *claude.Model {
	t.Helper()
	o := claude.Options{APIKey: secret, BaseURL: f.URL, MaxRetries: noRetries()}
	for _, m := range mutate {
		m(&o)
	}
	m, err := claude.New(o)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func ok(content, stop, usage string) reply {
	return reply{200, fmt.Sprintf(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":%s,"stop_reason":%s,"stop_sequence":null,"usage":%s}`, content, stop, usage)}
}

const plainUsage = `{"input_tokens":100,"output_tokens":50}`

var thinkingBlock = `{"type":"thinking","thinking":"","signature":"EqQBCkYIAxgC-sig"}`

func toolUse(id, name string) string {
	return fmt.Sprintf(`{"type":"tool_use","id":"%s","name":"%s","input":{"case_id":"%s"}}`, id, name, caseID)
}

func request(msgs ...triage.Message) triage.Request {
	return triage.Request{System: triage.SystemPrompt, Tools: triage.Tools(), Messages: msgs, MaxOutputTokens: 60000}
}

var first = triage.Message{Role: triage.RoleUser, Text: `{"case_id":"` + caseID + `"}`}

// Spike: one tool-use call end to end, then the answer, through the real SDK
// over HTTP to the fake endpoint. Thinking blocks come back unchanged.
func TestSpikeToolUseRoundTripThroughTheSDK(t *testing.T) {
	assistant := `[` + thinkingBlock + `,` + toolUse("toolu_1", "get_case") + `]`
	f := newFakeAPI(t,
		ok(assistant, `"tool_use"`, plainUsage),
		ok(`[{"type":"text","text":"{\"verdict\":\"fraud\"}"}]`, `"end_turn"`, plainUsage))
	m := f.model(t)

	r1, err := m.Generate(context.Background(), request(first))
	if err != nil {
		t.Fatal(err)
	}
	if len(r1.ToolCalls) != 1 || r1.ToolCalls[0].ID != "toolu_1" || r1.ToolCalls[0].Name != "get_case" || !strings.Contains(string(r1.ToolCalls[0].Input), caseID) {
		t.Fatalf("tool calls = %+v", r1.ToolCalls)
	}
	r2, err := m.Generate(context.Background(), request(first,
		triage.Message{Role: triage.RoleAssistant, ToolCalls: r1.ToolCalls, ProviderData: r1.ProviderData},
		triage.Message{Role: triage.RoleTool, ToolResult: &triage.ToolResult{ToolCallID: "toolu_1", Name: "get_case", Content: `{"case":{}}`}}))
	if err != nil {
		t.Fatal(err)
	}
	if r2.Text != `{"verdict":"fraud"}` || len(r2.ToolCalls) != 0 {
		t.Errorf("answer = %+v", r2)
	}
	// The second request replays the assistant turn with its thinking block verbatim.
	msgs := f.bodies[1]["messages"].([]any)
	asst := msgs[1].(map[string]any)["content"].([]any)
	if len(asst) != 2 || asst[0].(map[string]any)["type"] != "thinking" || asst[0].(map[string]any)["signature"] != "EqQBCkYIAxgC-sig" {
		t.Errorf("assistant content = %v", asst)
	}
}

func TestRequestShape(t *testing.T) {
	f := newFakeAPI(t, ok(`[{"type":"text","text":"x"}]`, `"end_turn"`, plainUsage))
	m := f.model(t)
	req := request(first)
	req.MaxOutputTokens = 60000
	if _, err := m.Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	b := f.bodies[0]
	if b["model"] != "claude-opus-5-5" {
		t.Errorf("model = %v", b["model"])
	}
	if b["max_tokens"].(float64) != 16000 {
		t.Errorf("max_tokens = %v, want the 16000 ceiling", b["max_tokens"])
	}
	if _, set := b["thinking"]; set {
		t.Error("thinking must be unset: it cannot be disabled on this model")
	}
	for _, banned := range []string{"temperature", "top_p", "top_k"} {
		if _, set := b[banned]; set {
			t.Errorf("%s must not be sent", banned)
		}
	}
	if tc := b["tool_choice"].(map[string]any); tc["type"] != "auto" || tc["disable_parallel_tool_use"] != nil {
		t.Errorf("tool_choice = %v, want plain auto", tc)
	}
	if oc := b["output_config"].(map[string]any); oc["effort"] != "medium" {
		t.Errorf("output_config = %v", oc)
	}
	// System prompt: constant text, cache breakpoint on it.
	sys := b["system"].([]any)
	if len(sys) != 1 || sys[0].(map[string]any)["text"] != triage.SystemPrompt || sys[0].(map[string]any)["cache_control"].(map[string]any)["type"] != "ephemeral" {
		t.Errorf("system = %v", sys)
	}
	if cc, _ := b["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
		t.Errorf("top-level cache_control = %v", b["cache_control"])
	}
	// Tools carry their schema.
	tools := b["tools"].([]any)
	if len(tools) != 4 {
		t.Fatalf("%d tools", len(tools))
	}
	t0 := tools[0].(map[string]any)
	schema := t0["input_schema"].(map[string]any)
	if t0["name"] != "get_case" || schema["type"] != "object" || schema["additionalProperties"] != false ||
		schema["required"].([]any)[0] != "case_id" || schema["properties"].(map[string]any)["case_id"] == nil {
		t.Errorf("tool 0 = %v", t0)
	}
	// Server-side fallback.
	if b["fallbacks"] != "default" {
		t.Errorf("fallbacks = %v", b["fallbacks"])
	}
	if beta := f.headers[0].Get("anthropic-beta"); !strings.Contains(beta, "server-side-fallback-2026-07-01") {
		t.Errorf("anthropic-beta = %q", beta)
	}
	if h := f.headers[0]; h.Get("X-Api-Key") != secret && h.Get("Authorization") != "Bearer "+secret {
		t.Errorf("the key is not sent: %v", h)
	}
}

func TestMaxTokensIsTheRemainingBudgetWhenSmaller(t *testing.T) {
	f := newFakeAPI(t, ok(`[{"type":"text","text":"x"}]`, `"end_turn"`, plainUsage))
	req := request(first)
	req.MaxOutputTokens = 1234
	if _, err := f.model(t).Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := f.bodies[0]["max_tokens"].(float64); got != 1234 {
		t.Errorf("max_tokens = %v, want 1234", got)
	}
}

func TestEffortAndFallbackAreConfigurable(t *testing.T) {
	f := newFakeAPI(t, ok(`[{"type":"text","text":"x"}]`, `"end_turn"`, plainUsage))
	m := f.model(t, func(o *claude.Options) { o.Effort = "high"; o.DisableFallbacks = true; o.Model = "claude-opus-5-5" })
	if _, err := m.Generate(context.Background(), request(first)); err != nil {
		t.Fatal(err)
	}
	if f.bodies[0]["output_config"].(map[string]any)["effort"] != "high" {
		t.Errorf("output_config = %v", f.bodies[0]["output_config"])
	}
	if _, set := f.bodies[0]["fallbacks"]; set {
		t.Error("fallbacks sent although disabled")
	}
	if beta := f.headers[0].Get("anthropic-beta"); strings.Contains(beta, "fallback") {
		t.Errorf("anthropic-beta = %q", beta)
	}
}

func TestParallelToolResultsShareOneUserMessage(t *testing.T) {
	f := newFakeAPI(t, ok(`[{"type":"text","text":"x"}]`, `"end_turn"`, plainUsage))
	calls := []triage.ToolCall{
		{ID: "toolu_a", Name: "get_case", Input: json.RawMessage(`{"case_id":"` + caseID + `"}`)},
		{ID: "toolu_b", Name: "get_device_graph", Input: json.RawMessage(`{"case_id":"` + caseID + `"}`)},
	}
	_, err := f.model(t).Generate(context.Background(), request(first,
		triage.Message{Role: triage.RoleAssistant, ToolCalls: calls}, // no ProviderData: rebuilt from the calls
		triage.Message{Role: triage.RoleTool, ToolResult: &triage.ToolResult{ToolCallID: "toolu_a", Name: "get_case", Content: `{"a":1}`}},
		triage.Message{Role: triage.RoleTool, ToolResult: &triage.ToolResult{ToolCallID: "toolu_b", Name: "get_device_graph", Content: `{"error":"bad"}`, IsError: true}}))
	if err != nil {
		t.Fatal(err)
	}
	msgs := f.bodies[0]["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("%d messages, want user, assistant, one user with both results: %v", len(msgs), msgs)
	}
	asst := msgs[1].(map[string]any)["content"].([]any)
	if len(asst) != 2 || asst[0].(map[string]any)["type"] != "tool_use" || asst[1].(map[string]any)["id"] != "toolu_b" {
		t.Errorf("assistant content = %v", asst)
	}
	last := msgs[2].(map[string]any)
	results := last["content"].([]any)
	if last["role"] != "user" || len(results) != 2 {
		t.Fatalf("last message = %v", last)
	}
	r0, r1 := results[0].(map[string]any), results[1].(map[string]any)
	if r0["type"] != "tool_result" || r0["tool_use_id"] != "toolu_a" || r1["tool_use_id"] != "toolu_b" || r1["is_error"] != true {
		t.Errorf("results = %v", results)
	}
	// Tool output is only in tool_result blocks.
	raw, _ := json.Marshal(f.bodies[0]["system"])
	if strings.Contains(string(raw), `"a":1`) || strings.Contains(string(raw), "bad") {
		t.Error("tool output leaked into the system prompt")
	}
}

func TestRetryFeedbackAndEmptyAssistantTurn(t *testing.T) {
	f := newFakeAPI(t, ok(`[{"type":"text","text":"x"}]`, `"end_turn"`, plainUsage))
	_, err := f.model(t).Generate(context.Background(), request(first,
		triage.Message{Role: triage.RoleAssistant}, // a cut-off answer with no text is dropped
		triage.Message{Role: triage.RoleUser, Text: "Your answer was rejected"}))
	if err != nil {
		t.Fatal(err)
	}
	msgs := f.bodies[0]["messages"].([]any)
	if len(msgs) != 1 || len(msgs[0].(map[string]any)["content"].([]any)) != 2 {
		t.Errorf("messages = %v, want one user message holding both texts", msgs)
	}
}

func TestResponseMapping(t *testing.T) {
	usage := `{"input_tokens":100,"output_tokens":50,"cache_creation_input_tokens":2000,"cache_read_input_tokens":3000}`
	parallel := `[` + thinkingBlock + `,{"type":"text","text":"Checking."},` + toolUse("toolu_1", "get_case") + `,` + toolUse("toolu_2", "get_device_graph") + `]`
	tests := []struct {
		name  string
		reply reply
		check func(t *testing.T, r triage.Response)
	}{
		{"parallel tool_use with thinking and cache usage", ok(parallel, `"tool_use"`, usage), func(t *testing.T, r triage.Response) {
			if len(r.ToolCalls) != 2 || r.ToolCalls[1].ID != "toolu_2" || r.Text != "Checking." {
				t.Errorf("response = %+v", r)
			}
			if r.Usage != (triage.Usage{InputTokens: 100, OutputTokens: 50, CacheReadTokens: 3000, CacheWriteTokens: 2000}) {
				t.Errorf("usage = %+v", r.Usage)
			}
			var pd struct {
				Role    string
				Content []map[string]any
			}
			if err := json.Unmarshal(r.ProviderData, &pd); err != nil || pd.Role != "assistant" || len(pd.Content) != 4 || pd.Content[0]["signature"] != "EqQBCkYIAxgC-sig" {
				t.Errorf("provider data = %s (%v)", r.ProviderData, err)
			}
			if r.Model != "claude-opus-5-5" {
				t.Errorf("model = %q", r.Model)
			}
		}},
		{"end_turn text", ok(`[{"type":"text","text":"{\"a\":"},{"type":"text","text":"1}"}]`, `"end_turn"`, plainUsage), func(t *testing.T, r triage.Response) {
			if r.Text != `{"a":1}` || len(r.ToolCalls) != 0 || r.Truncated || r.Refusal != nil {
				t.Errorf("response = %+v", r)
			}
		}},
		{"max_tokens is truncated, tool calls dropped, nothing replayable", ok(`[{"type":"text","text":"{\"verd"},`+toolUse("toolu_x", "get_case")+`]`, `"max_tokens"`, plainUsage), func(t *testing.T, r triage.Response) {
			if !r.Truncated || r.Text != `{"verd` || len(r.ToolCalls) != 0 || len(r.ProviderData) != 0 {
				t.Errorf("response = %+v", r)
			}
		}},
		{"refusal", reply{200, `{"id":"m","type":"message","role":"assistant","model":"claude-opus-4-8","content":[],"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber","explanation":"declined"},"usage":{"input_tokens":7,"output_tokens":0}}`}, func(t *testing.T, r triage.Response) {
			if r.Refusal == nil || r.Refusal.Category != "cyber" || r.Refusal.Explanation != "declined" || len(r.ToolCalls) != 0 {
				t.Errorf("response = %+v", r)
			}
			if r.Model != "claude-opus-4-8" || r.Usage.InputTokens != 7 {
				t.Errorf("model/usage = %q %+v", r.Model, r.Usage)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeAPI(t, tt.reply)
			r, err := f.model(t).Generate(context.Background(), request(first))
			if err != nil {
				t.Fatal(err)
			}
			tt.check(t, r)
		})
	}
}

func TestUnexpectedStopReasonIsRejected(t *testing.T) {
	f := newFakeAPI(t, ok(`[]`, `"pause_turn"`, plainUsage))
	_, err := f.model(t).Generate(context.Background(), request(first))
	var me *triage.ModelError
	if !errors.As(err, &me) || me.Kind != triage.ModelErrRejected {
		t.Errorf("err = %v", err)
	}
}

func errBody(typ, msg string) string {
	return fmt.Sprintf(`{"type":"error","error":{"type":"%s","message":"%s"},"request_id":"req_test"}`, typ, msg)
}

func TestErrorMapping(t *testing.T) {
	tests := []struct {
		status int
		typ    string
		want   triage.ModelErrorKind
	}{
		{400, "invalid_request_error", triage.ModelErrRejected},
		{413, "request_too_large", triage.ModelErrRejected},
		{401, "authentication_error", triage.ModelErrConfig},
		{402, "billing_error", triage.ModelErrConfig},
		{403, "permission_error", triage.ModelErrConfig},
		{404, "not_found_error", triage.ModelErrConfig},
		{429, "rate_limit_error", triage.ModelErrTransient},
		{500, "api_error", triage.ModelErrTransient},
		{504, "timeout_error", triage.ModelErrTransient},
		{529, "overloaded_error", triage.ModelErrTransient},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.status), func(t *testing.T) {
			// The server echoes the key in its message, as a hostile or buggy one could.
			f := newFakeAPI(t, reply{tt.status, errBody(tt.typ, "x-api-key "+secret+" rejected")})
			_, err := f.model(t).Generate(context.Background(), request(first))
			var me *triage.ModelError
			if !errors.As(err, &me) || me.Kind != tt.want || me.Status != tt.status {
				t.Fatalf("err = %v, want kind %s status %d", err, tt.want, tt.status)
			}
			if strings.Contains(err.Error(), secret) || strings.Contains(me.Message, "rejected") {
				t.Errorf("error text carries the response message: %q", err)
			}
			if !strings.Contains(err.Error(), tt.typ) || !strings.Contains(err.Error(), "req_test") {
				t.Errorf("error text = %q, want the type and request ID", err)
			}
		})
	}
}

func TestTransientErrorsAreRetriedByTheSDKNotByTheAdapter(t *testing.T) {
	f := newFakeAPI(t,
		reply{529, errBody("overloaded_error", "busy")},
		ok(`[{"type":"text","text":"x"}]`, `"end_turn"`, plainUsage))
	two := 2
	m := f.model(t, func(o *claude.Options) { o.MaxRetries = &two })
	if _, err := m.Generate(context.Background(), request(first)); err != nil {
		t.Fatalf("the SDK retries a 529: %v", err)
	}
	if len(f.bodies) != 2 {
		t.Errorf("%d requests, want 2", len(f.bodies))
	}
}

func TestConnectionFailureIsTransientAndCancellationIsNot(t *testing.T) {
	f := newFakeAPI(t)
	m := f.model(t)
	f.Close()
	_, err := m.Generate(context.Background(), request(first))
	var me *triage.ModelError
	if !errors.As(err, &me) || me.Kind != triage.ModelErrTransient || me.Status != 0 {
		t.Errorf("connection failure = %v", err)
	}
	if err != nil && strings.Contains(err.Error(), secret) {
		t.Error("error carries the key")
	}

	f2 := newFakeAPI(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = f2.model(t).Generate(ctx, request(first))
	if !errors.Is(err, context.Canceled) || errors.As(err, &me) && me.Kind == triage.ModelErrTransient && me.Err == nil {
		t.Errorf("cancelled call = %v, want context.Canceled", err)
	}
}

func TestNewWithoutAKeyNamesOnlyTheVariable(t *testing.T) {
	_, err := claude.New(claude.Options{})
	if err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
		t.Fatalf("err = %v", err)
	}
	if _, err := claude.New(claude.Options{APIKey: secret, Effort: "turbo"}); err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("bad effort err = %v", err)
	}
}

func TestTheKeyNeverAppearsWhenConfigIsPrinted(t *testing.T) {
	o := claude.Options{APIKey: secret, Model: "claude-opus-5-5"}
	m, err := claude.New(o)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{fmt.Sprintf("%v", o), fmt.Sprintf("%+v", o), fmt.Sprintf("%#v", o), o.String(), m.Name()} {
		if strings.Contains(s, secret) {
			t.Errorf("printed config contains the key: %q", s)
		}
	}
}
