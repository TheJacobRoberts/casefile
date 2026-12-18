package triage_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/triage"
)

func TestCostUSD(t *testing.T) {
	tests := []struct {
		name      string
		model     string
		usage     triage.Usage
		want      float64
		wantKnown bool
	}{
		{"opus 5.5 input and output", "claude-opus-5-5", triage.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}, 4 + 20, true},
		{"opus 5.5 cache read is $0.20 per million", "claude-opus-5-5", triage.Usage{CacheReadTokens: 1_000_000}, 0.20, true},
		{"opus 5.5 cache write is 1.25x input", "claude-opus-5-5", triage.Usage{CacheWriteTokens: 1_000_000}, 5, true},
		{"mixed", "claude-opus-5-5", triage.Usage{InputTokens: 2000, OutputTokens: 500, CacheReadTokens: 10000, CacheWriteTokens: 1000}, 0.008 + 0.01 + 0.002 + 0.005, true},
		{"fallback model", "claude-opus-4-8", triage.Usage{InputTokens: 1_000_000}, 5, true},
		{"stub is free", triage.StubModelName, triage.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}, 0, true},
		{"misbehaving stub is free", "stub-loop", triage.Usage{InputTokens: 5}, 0, true},
		{"unknown model is costed at the highest rates", "claude-future-9", triage.Usage{InputTokens: 1_000_000}, 5, false},
		{"no usage", "claude-opus-5-5", triage.Usage{}, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, known := triage.CostUSD(tt.model, tt.usage)
			if math.Abs(got-tt.want) > 1e-9 || known != tt.wantKnown {
				t.Errorf("CostUSD = %v, %v; want %v, %v", got, known, tt.want, tt.wantKnown)
			}
		})
	}
}

func TestUsageTotalCountsCachedTokens(t *testing.T) {
	if got := (triage.Usage{InputTokens: 1, OutputTokens: 2, CacheReadTokens: 4, CacheWriteTokens: 8}).Total(); got != 15 {
		t.Errorf("Total = %d, want 15", got)
	}
}

// metric reads one sample of a counter or histogram sum from reg.
func metricValue(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) (float64, uint64) {
	t.Helper()
	fams, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fams {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			if matches(m, labels) {
				if h := m.GetHistogram(); h != nil {
					return h.GetSampleSum(), h.GetSampleCount()
				}
				return m.GetCounter().GetValue(), 0
			}
		}
	}
	return 0, 0
}

func matches(m *dto.Metric, labels map[string]string) bool {
	for k, v := range labels {
		found := false
		for _, l := range m.GetLabel() {
			if l.GetName() == k && l.GetValue() == v {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func TestCostAndCacheTokensAreExportedPerModelAndPerCase(t *testing.T) {
	api := newFake()
	call := getCase
	call.Usage = triage.Usage{InputTokens: 1000, OutputTokens: 200, CacheWriteTokens: 3000}
	ans := answer("fraud", caseID)
	ans.Usage = triage.Usage{InputTokens: 500, OutputTokens: 100, CacheReadTokens: 3000}
	ans.Model = "claude-opus-5-5"
	call.Model = "claude-opus-5-5"
	model := triage.NewScriptedModel("claude-opus-5-5", call, ans)
	out, reg, err := run(t, api, model, triage.Limits{})
	if err != nil || out != triage.OutcomeRecommended {
		t.Fatalf("Triage = %v, %v", out, err)
	}
	want := (1500*4 + 300*20 + 3000*0.20 + 3000*5) / 1e6
	if v, _ := metricValue(t, reg, "triage_model_cost_usd_total", map[string]string{"model": "claude-opus-5-5"}); math.Abs(v-want) > 1e-9 {
		t.Errorf("cost counter = %v, want %v", v, want)
	}
	if sum, n := metricValue(t, reg, "triage_case_cost_usd", nil); n != 1 || math.Abs(sum-want) > 1e-9 {
		t.Errorf("per-case histogram sum=%v count=%d, want %v and 1", sum, n, want)
	}
	for dir, want := range map[string]float64{"input": 1500, "output": 300, "cache_read": 3000, "cache_write": 3000} {
		if v, _ := metricValue(t, reg, "triage_model_tokens_total", map[string]string{"direction": dir}); v != want {
			t.Errorf("tokens %s = %v, want %v", dir, v, want)
		}
	}
}

func TestCachedTokensCountAgainstTheCaseBudget(t *testing.T) {
	api := newFake()
	call := getCase
	call.Usage = triage.Usage{InputTokens: 10, OutputTokens: 10, CacheReadTokens: 2000}
	out, _, err := run(t, api, triage.NewScriptedModel("m", call, answer("fraud", caseID)), triage.Limits{MaxTokens: 1000})
	if err != nil || out != triage.OutcomeManualTriage {
		t.Fatalf("Triage = %v, %v", out, err)
	}
	wantEvents(t, api, "limit_exceeded,manual_triage")
}

func TestRecommendationRecordsTheModelThatAnswered(t *testing.T) {
	api := newFake()
	ans := answer("fraud", caseID)
	ans.Model = "claude-opus-4-8" // a server-side fallback answered
	out, _, err := run(t, api, triage.NewScriptedModel("claude-opus-5-5", getCase, ans), triage.Limits{})
	if err != nil || out != triage.OutcomeRecommended {
		t.Fatalf("Triage = %v, %v", out, err)
	}
	if r := api.written[0]; r.Model != "claude-opus-4-8" || r.PromptVersion != triage.PromptVersion {
		t.Errorf("recommendation model/prompt = %q/%q", r.Model, r.PromptVersion)
	}
}

func TestProviderDataIsReturnedUnchangedOnTheAssistantTurn(t *testing.T) {
	api := newFake()
	call := getCase
	call.ProviderData = json.RawMessage(`{"role":"assistant","content":[{"type":"thinking","signature":"s"}]}`)
	model := triage.NewScriptedModel("m", call, answer("fraud", caseID))
	if _, _, err := run(t, api, model, triage.Limits{}); err != nil {
		t.Fatal(err)
	}
	msgs := model.Requests()[1].Messages
	var found *triage.Message
	for i := range msgs {
		if msgs[i].Role == triage.RoleAssistant {
			found = &msgs[i]
		}
	}
	if found == nil || string(found.ProviderData) != string(call.ProviderData) {
		t.Errorf("assistant message = %+v, want provider data kept verbatim", found)
	}
}

func TestParallelToolCallsAreEachRunCountedAndAudited(t *testing.T) {
	api := newFake()
	two := triage.Response{ToolCalls: []triage.ToolCall{
		toolCall("c1", "get_case", `{"case_id":"`+caseID+`"}`),
		toolCall("c2", "get_device_graph", `{"case_id":"`+caseID+`"}`),
	}, Usage: triage.Usage{InputTokens: 10, OutputTokens: 5}}
	model := triage.NewScriptedModel("m", two, answer("fraud", caseID))
	out, _, err := run(t, api, model, triage.Limits{})
	if err != nil || out != triage.OutcomeRecommended {
		t.Fatalf("Triage = %v, %v", out, err)
	}
	if len(api.toolLogs) != 2 || api.toolLogs[0].ToolCallID != "c1" || api.toolLogs[1].ToolCallID != "c2" {
		t.Errorf("tool log = %+v", api.toolLogs)
	}
	// Both results are in the next request, in order, one tool message each.
	msgs := model.Requests()[1].Messages
	if len(msgs) != 4 || msgs[2].ToolResult.ToolCallID != "c1" || msgs[3].ToolResult.ToolCallID != "c2" {
		t.Errorf("messages = %+v", msgs)
	}
}

func TestParallelCallsPastTheLimitEndTheRunAtTheNinthCall(t *testing.T) {
	api := newFake()
	var calls []triage.ToolCall
	for i := 0; i < 5; i++ {
		calls = append(calls, toolCall("a"+string(rune('0'+i)), "get_case", `{"case_id":"`+caseID+`"}`))
	}
	turn := triage.Response{ToolCalls: calls, Usage: triage.Usage{InputTokens: 10, OutputTokens: 5}}
	out, _, err := run(t, api, triage.NewScriptedModel("m", turn, turn), triage.Limits{})
	if err != nil || out != triage.OutcomeManualTriage {
		t.Fatalf("Triage = %v, %v", out, err)
	}
	if len(api.toolLogs) != 8 {
		t.Errorf("%d tool calls ran, want 8", len(api.toolLogs))
	}
	wantEvents(t, api, "limit_exceeded,manual_triage")
}

func TestRefusalGoesToManualTriageAndIsAudited(t *testing.T) {
	api := newFake()
	refusal := triage.Response{Refusal: &triage.Refusal{Category: "general_harms", Explanation: "declined"}, Usage: triage.Usage{InputTokens: 10}}
	out, reg, err := run(t, api, triage.NewScriptedModel("m", getCase, refusal), triage.Limits{})
	if err != nil || out != triage.OutcomeManualTriage {
		t.Fatalf("Triage = %v, %v", out, err)
	}
	wantEvents(t, api, "manual_triage")
	wantManual(t, api, "declined")
	var detail map[string]any
	if err := json.Unmarshal(api.events[0].Detail, &detail); err != nil || detail["cause"] != "refusal" || detail["category"] != "general_harms" {
		t.Errorf("detail = %s (%v)", api.events[0].Detail, err)
	}
	if o := outcomes(t, reg); o["manual_triage"] != 1 || o["accepted"] != 0 {
		t.Errorf("outcomes = %v", o)
	}
}

func TestTruncatedAnswerIsInvalidOutputThenRetried(t *testing.T) {
	api := newFake()
	cut := triage.Response{Text: `{"verdict":"fraud","confi`, Truncated: true, Usage: triage.Usage{OutputTokens: 100}}
	model := triage.NewScriptedModel("m", getCase, cut, answer("fraud", caseID))
	out, _, err := run(t, api, model, triage.Limits{})
	if err != nil || out != triage.OutcomeRecommended {
		t.Fatalf("Triage = %v, %v", out, err)
	}
	wantEvents(t, api, "invalid_output,retry")
	if !strings.Contains(string(api.events[0].Detail), "cut off") {
		t.Errorf("detail = %s", api.events[0].Detail)
	}
}

func TestTruncatedTwiceIsManualTriage(t *testing.T) {
	api := newFake()
	cut := triage.Response{Text: `{"verdict":"fraud"}`, Truncated: true, Usage: triage.Usage{OutputTokens: 100}} // parses, but is not whole
	out, _, err := run(t, api, triage.NewScriptedModel("m", getCase, cut, cut), triage.Limits{})
	if err != nil || out != triage.OutcomeManualTriage {
		t.Fatalf("Triage = %v, %v", out, err)
	}
	wantEvents(t, api, "invalid_output,retry,invalid_output,manual_triage")
}

// failingModel returns err from Generate.
type failingModel struct{ err error }

func (failingModel) Name() string { return "claude-opus-5-5" }
func (f failingModel) Generate(context.Context, triage.Request) (triage.Response, error) {
	return triage.Response{}, f.err
}

func TestModelErrorKindsDecideBetweenRetryAndManualTriage(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantManual bool
	}{
		{"transient is retried", &triage.ModelError{Kind: triage.ModelErrTransient, Status: 529}, false},
		{"config is retried, not stored", &triage.ModelError{Kind: triage.ModelErrConfig, Status: 401}, false},
		{"rejected goes to manual triage", &triage.ModelError{Kind: triage.ModelErrRejected, Status: 400, Message: "bad"}, true},
		{"plain error is retried", errors.New("boom"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newFake()
			a := agentFor(api, failingModel{tt.err})
			a.Log = logging.New(io.Discard, "test")
			out, err := a.Triage(context.Background(), info)
			if tt.wantManual {
				if err != nil || out != triage.OutcomeManualTriage {
					t.Fatalf("Triage = %v, %v", out, err)
				}
				wantEvents(t, api, "manual_triage")
				wantManual(t, api, "rejected")
				return
			}
			if err == nil || len(api.written) != 0 || len(api.events) != 0 {
				t.Fatalf("Triage = %v, %v; written %d, events %d: want an error and nothing stored", out, err, len(api.written), len(api.events))
			}
		})
	}
}

func TestProviderDataIsKeptOnTheRetryFeedbackAssistantTurn(t *testing.T) {
	api := newFake()
	bad := prose("not json")
	bad.ProviderData = json.RawMessage(`{"role":"assistant","content":[{"type":"thinking","signature":"keep-me"}]}`)
	model := triage.NewScriptedModel("m", getCase, bad, answer("fraud", caseID))
	if _, _, err := run(t, api, model, triage.Limits{}); err != nil {
		t.Fatal(err)
	}
	msgs := model.Requests()[2].Messages
	prev := msgs[len(msgs)-2]
	if prev.Role != triage.RoleAssistant || string(prev.ProviderData) != string(bad.ProviderData) {
		t.Errorf("retry assistant turn = %+v, want its provider data kept", prev)
	}
}

func TestCostIsPricedByTheModelThatAnsweredNotTheOneRequested(t *testing.T) {
	api := newFake()
	ans := answer("fraud", caseID)
	ans.Usage = triage.Usage{InputTokens: 1_000_000}
	ans.Model = "claude-opus-4-8" // $5 per million input; the requested model costs $4
	_, reg, err := run(t, api, triage.NewScriptedModel("claude-opus-5-5", getCase, ans), triage.Limits{MaxTokens: 10_000_000})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := metricValue(t, reg, "triage_model_cost_usd_total", map[string]string{"model": "claude-opus-4-8"}); math.Abs(v-5) > 0.001 {
		t.Errorf("cost under the answering model = %v, want about 5", v)
	}
	if v, _ := metricValue(t, reg, "triage_model_cost_usd_total", map[string]string{"model": "claude-opus-5-5"}); v > 0.001 {
		t.Errorf("cost under the requested model = %v, want only the first call's", v)
	}
}

func TestManualTriageRecommendationNamesTheModelThatAnswered(t *testing.T) {
	api := newFake()
	r := triage.Response{Refusal: &triage.Refusal{Category: "x"}, Model: "claude-opus-4-8"}
	if out, _, err := run(t, api, triage.NewScriptedModel("claude-opus-5-5", r), triage.Limits{}); err != nil || out != triage.OutcomeManualTriage {
		t.Fatalf("Triage = %v, %v", out, err)
	}
	if api.written[0].Model != "claude-opus-4-8" {
		t.Errorf("model = %q", api.written[0].Model)
	}
}

func TestConfigErrorsBackOffExponentiallyAndResetOnSuccess(t *testing.T) {
	api := newFake()
	var delays []time.Duration
	reg := prometheus.NewRegistry()
	flip := &flippingModel{err: &triage.ModelError{Kind: triage.ModelErrConfig, Status: 401}}
	a := agentFor(api, flip)
	a.Metrics = triage.NewMetrics(reg)
	a.Sleep = func(_ context.Context, d time.Duration) error { delays = append(delays, d); return nil }
	for i := 0; i < 12; i++ {
		if _, err := a.Triage(context.Background(), info); err == nil {
			t.Fatal("want an error")
		}
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second,
		64 * time.Second, 128 * time.Second, 256 * time.Second, 5 * time.Minute, 5 * time.Minute, 5 * time.Minute}
	if len(delays) != len(want) {
		t.Fatalf("delays = %v", delays)
	}
	for i := range want {
		if delays[i] != want[i] {
			t.Errorf("delay %d = %v, want %v", i, delays[i], want[i])
		}
	}
	if len(api.written) != 0 || len(api.events) != 0 {
		t.Errorf("a config error must store nothing: %d recs, %d events", len(api.written), len(api.events))
	}
	if v, _ := metricValue(t, reg, "triage_model_errors_total", map[string]string{"kind": "config"}); v != 12 {
		t.Errorf("config errors = %v", v)
	}
	// The key is fixed: a successful call resets the backoff.
	flip.err = nil
	if _, err := a.Triage(context.Background(), info); err != nil {
		t.Fatal(err)
	}
	flip.err = &triage.ModelError{Kind: triage.ModelErrConfig, Status: 401}
	api.existing = nil
	delays = nil
	_, _ = a.Triage(context.Background(), triage.CaseInfo{CaseID: caseID})
	if len(delays) != 1 || delays[0] != time.Second {
		t.Errorf("after success delays = %v, want [1s]", delays)
	}
}

// flippingModel returns err while it is set, and a valid answer otherwise.
type flippingModel struct{ err error }

func (flippingModel) Name() string { return "claude-opus-5-5" }
func (f *flippingModel) Generate(context.Context, triage.Request) (triage.Response, error) {
	if f.err != nil {
		return triage.Response{}, f.err
	}
	return answer("fraud", caseID), nil
}

func TestSingleTransientErrorDoesNotBackOffAndRejectedIsCountedSeparately(t *testing.T) {
	api := newFake()
	reg := prometheus.NewRegistry()
	var delays []time.Duration
	a := agentFor(api, failingModel{&triage.ModelError{Kind: triage.ModelErrTransient, Status: 529}})
	a.Metrics = triage.NewMetrics(reg)
	a.Sleep = func(_ context.Context, d time.Duration) error { delays = append(delays, d); return nil }
	if _, err := a.Triage(context.Background(), info); err == nil || len(delays) != 0 {
		t.Fatalf("err = %v, delays = %v", err, delays)
	}
	api2 := newFake()
	b := agentFor(api2, failingModel{&triage.ModelError{Kind: triage.ModelErrRejected, Status: 400}})
	reg3 := prometheus.NewRegistry()
	b.Metrics = triage.NewMetrics(reg3)
	if out, err := b.Triage(context.Background(), info); err != nil || out != triage.OutcomeManualTriage {
		t.Fatalf("Triage = %v, %v", out, err)
	}
	if o := outcomes(t, reg3); o["model_rejected"] != 1 || o["manual_triage"] != 1 {
		t.Errorf("outcomes = %v", o)
	}
	if v, _ := metricValue(t, reg3, "triage_model_errors_total", map[string]string{"kind": "rejected"}); v != 1 {
		t.Errorf("rejected errors = %v", v)
	}
	if v, _ := metricValue(t, reg, "triage_model_errors_total", map[string]string{"kind": "transient"}); v != 1 {
		t.Errorf("transient errors = %v", v)
	}
}

func TestBackoffSleepRespectsCancellation(t *testing.T) {
	// Sleep is nil, so the real timer is used: the first config backoff is 1s,
	// and a context that ends after 50ms must cut it short.
	a := agentFor(newFake(), failingModel{&triage.ModelError{Kind: triage.ModelErrConfig, Status: 401}})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := a.Triage(ctx, info)
	if err == nil {
		t.Fatal("want an error")
	}
	if d := time.Since(start); d > 600*time.Millisecond {
		t.Errorf("Triage took %v: the backoff sleep ignored the context", d)
	}
}

func TestRateLimitedCallsBackOffFromTheFirstFailure(t *testing.T) {
	// A 429 from a spend cap can last days: back off at once, like a config error.
	a := agentFor(newFake(), failingModel{&triage.ModelError{Kind: triage.ModelErrTransient, Status: 429}})
	var delays []time.Duration
	a.Sleep = func(_ context.Context, d time.Duration) error { delays = append(delays, d); return nil }
	for i := 0; i < 4; i++ {
		_, _ = a.Triage(context.Background(), info)
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	if len(delays) != len(want) {
		t.Fatalf("delays = %v, want %v", delays, want)
	}
	for i := range want {
		if delays[i] != want[i] {
			t.Errorf("delay %d = %v, want %v", i, delays[i], want[i])
		}
	}
}

func TestOtherTransientErrorsBackOffAfterRepeatedFailures(t *testing.T) {
	fm := &flippingModel{err: &triage.ModelError{Kind: triage.ModelErrTransient, Status: 503}}
	a := agentFor(newFake(), fm)
	var delays []time.Duration
	a.Sleep = func(_ context.Context, d time.Duration) error { delays = append(delays, d); return nil }
	for i := 0; i < 5; i++ {
		_, _ = a.Triage(context.Background(), info)
	}
	// The first failures are retried at once (a blip); from the third in a row
	// the delay grows.
	want := []time.Duration{4 * time.Second, 8 * time.Second, 16 * time.Second}
	if len(delays) != len(want) {
		t.Fatalf("delays = %v, want %v", delays, want)
	}
	for i := range want {
		if delays[i] != want[i] {
			t.Errorf("delay %d = %v, want %v", i, delays[i], want[i])
		}
	}
	// A success resets the count.
	fm.err = nil
	if _, err := a.Triage(context.Background(), info); err != nil {
		t.Fatal(err)
	}
	fm.err = &triage.ModelError{Kind: triage.ModelErrTransient, Status: 503}
	delays = nil
	a.API.(*fakeAPI).existing = nil
	_, _ = a.Triage(context.Background(), triage.CaseInfo{CaseID: caseID})
	if len(delays) != 0 {
		t.Errorf("delays after a success = %v, want none", delays)
	}
}

func TestGuardrailLogNeverPrintsANilCause(t *testing.T) {
	var buf strings.Builder
	api := newFake()
	a := agentFor(api, triage.NewScriptedModel("m", getCase, prose("not json"), answer("fraud", caseID)))
	a.Log = logging.New(&buf, "test")
	if _, err := a.Triage(context.Background(), info); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, `"event":"invalid_output"`) || !strings.Contains(out, `"event":"retry"`) {
		t.Fatalf("log = %s", out)
	}
	if strings.Contains(out, "<nil>") || strings.Contains(out, `"cause":null`) {
		t.Errorf("log has a nil cause: %s", out)
	}
	if !strings.Contains(out, `"cause":"invalid_output"`) {
		t.Errorf("the retry's reason should be logged as the cause: %s", out)
	}
}

// The TriageModelTransientErrors alert treats an absent recommended series as
// "nothing recommended", so the series must exist from startup.
func TestRecommendedCasesSeriesIsRegisteredAtZero(t *testing.T) {
	reg := prometheus.NewRegistry()
	triage.NewMetrics(reg)
	v, _ := metricValue(t, reg, "triage_cases_total", map[string]string{"result": "recommended"})
	if v != 0 {
		t.Errorf("triage_cases_total{result=recommended} = %v, want 0", v)
	}
	fams, _ := reg.Gather()
	found := false
	for _, f := range fams {
		if f.GetName() == "triage_cases_total" {
			for _, m := range f.GetMetric() {
				if m.GetLabel()[0].GetValue() == "recommended" {
					found = true
				}
			}
		}
	}
	if !found {
		t.Error("the series is absent from a fresh registry")
	}
}
