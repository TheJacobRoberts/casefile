package triage

import (
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

func traceAttrs(attrs ...attribute.KeyValue) trace.SpanStartOption {
	return trace.WithAttributes(attrs...)
}

// Metrics are the agent's counters. A nil *Metrics records nothing.
//
//	triage_cases_total{result}             cases handled: recommended, manual_triage, duplicate, skipped
//	triage_tool_calls_total{tool,result}   tool calls, result ok or error
//	triage_model_tokens_total{direction}   tokens the model reported: input (uncached), output, cache_read, cache_write
//	triage_model_cost_usd_total{model}     estimated spend in US dollars (pricing.go); 0 for the stubs
//	triage_case_cost_usd                   histogram of the estimated spend of one run
//	triage_model_errors_total{kind}        failed model calls: transient, config, rejected
//	triage_outcomes_total{outcome}         guardrail outcomes (GuardrailOutcome): accepted, retried, invalid_output,
//	                                       unknown_evidence, tool_refused, limit_tool_calls, limit_tokens,
//	                                       limit_timeout, manual_triage. invalid_output and unknown_evidence count
//	                                       every rejected answer, so a case that fails twice counts two.
type Metrics struct {
	outcomes  *prometheus.CounterVec
	cases     *prometheus.CounterVec
	toolCalls *prometheus.CounterVec
	tokenSum  *prometheus.CounterVec
	costSum   *prometheus.CounterVec
	caseCost  prometheus.Histogram
	modelErrs *prometheus.CounterVec
}

// resultSkipped counts case events of a type the agent does not handle.
const resultSkipped = "skipped"

// NewMetrics registers the metrics on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		outcomes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "triage_outcomes_total", Help: "Guardrail outcomes of the triage agent's runs, by outcome.",
		}, []string{"outcome"}),
		cases: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "triage_cases_total", Help: "Case events the triage agent has handled, by result.",
		}, []string{"result"}),
		toolCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "triage_tool_calls_total", Help: "Tool calls the triage agent has made, by tool and result.",
		}, []string{"tool", "result"}),
		tokenSum: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "triage_model_tokens_total", Help: "Tokens the model reported using, by direction.",
		}, []string{"direction"}),
		costSum: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "triage_model_cost_usd_total", Help: "Estimated model spend of the triage agent in US dollars, by the model that answered.",
		}, []string{"model"}),
		modelErrs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "triage_model_errors_total", Help: "Failed model calls, by kind: transient (retried), config (bad key, billing or model name; retried with backoff) or rejected (sent to manual triage).",
		}, []string{"kind"}),
		caseCost: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "triage_case_cost_usd", Help: "Estimated model spend of one triage run in US dollars.",
			Buckets: []float64{0, 0.001, 0.005, 0.01, 0.02, 0.03, 0.05, 0.075, 0.1, 0.25, 0.5, 1},
		}),
	}
	reg.MustRegister(m.outcomes, m.cases, m.toolCalls, m.tokenSum, m.costSum, m.caseCost, m.modelErrs)
	for _, k := range []ModelErrorKind{ModelErrTransient, ModelErrConfig, ModelErrRejected} {
		m.modelErrs.WithLabelValues(string(k))
	}
	for _, r := range []Outcome{OutcomeRecommended, OutcomeManualTriage, OutcomeDuplicate, resultSkipped} {
		m.cases.WithLabelValues(string(r))
	}
	for _, o := range GuardrailOutcomes {
		m.outcomes.WithLabelValues(string(o))
	}
	for _, t := range []string{ToolGetCase, ToolGetAccountHistory, ToolGetDeviceGraph, ToolGetSimilarCases} {
		m.toolCalls.WithLabelValues(t, "ok")
		m.toolCalls.WithLabelValues(t, "error")
	}
	m.toolCalls.WithLabelValues("unknown", "error") // a tool name the model made up
	m.tokenSum.WithLabelValues("input")
	m.tokenSum.WithLabelValues("output")
	m.tokenSum.WithLabelValues("cache_read")
	m.tokenSum.WithLabelValues("cache_write")
	return m
}

// InitModel registers the cost series of the configured model at 0, so a
// dashboard shows it before the first case.
func (m *Metrics) InitModel(name string) {
	if m != nil {
		m.costSum.WithLabelValues(name)
	}
}

// GuardrailOutcome is the label of triage_outcomes_total.
type GuardrailOutcome string

// Guardrail outcomes. GuardrailAccepted is an answer that passed both output
// checks; the rest are guardrails acting.
const (
	GuardrailAccepted        GuardrailOutcome = "accepted"
	GuardrailRetried         GuardrailOutcome = "retried"
	GuardrailInvalidOutput   GuardrailOutcome = "invalid_output"
	GuardrailUnknownEvidence GuardrailOutcome = "unknown_evidence"
	GuardrailToolRefused     GuardrailOutcome = "tool_refused"
	GuardrailLimitToolCalls  GuardrailOutcome = "limit_tool_calls"
	GuardrailLimitTokens     GuardrailOutcome = "limit_tokens"
	GuardrailLimitTimeout    GuardrailOutcome = "limit_timeout"
	GuardrailManualTriage    GuardrailOutcome = "manual_triage"
	// GuardrailModelRejected: the provider refused the request itself (400, 413)
	// and the case went to manual triage. Also counted as manual_triage.
	GuardrailModelRejected GuardrailOutcome = "model_rejected"
)

// GuardrailOutcomes lists every outcome, so each series exists from startup.
var GuardrailOutcomes = []GuardrailOutcome{
	GuardrailAccepted, GuardrailRetried, GuardrailInvalidOutput, GuardrailUnknownEvidence, GuardrailToolRefused,
	GuardrailLimitToolCalls, GuardrailLimitTokens, GuardrailLimitTimeout, GuardrailManualTriage, GuardrailModelRejected,
}

func (m *Metrics) outcome(o GuardrailOutcome) {
	if m != nil {
		m.outcomes.WithLabelValues(string(o)).Inc()
	}
}

func (m *Metrics) caseDone(o Outcome) {
	if m != nil {
		m.cases.WithLabelValues(string(o)).Inc()
	}
}

func (m *Metrics) skipped() {
	if m != nil {
		m.cases.WithLabelValues(resultSkipped).Inc()
	}
}

func (m *Metrics) toolCalled(tool string, isError bool) {
	if m == nil {
		return
	}
	result := "ok"
	if isError {
		result = "error"
	}
	m.toolCalls.WithLabelValues(tool, result).Inc()
}

func (m *Metrics) tokens(u Usage) {
	if m == nil {
		return
	}
	m.tokenSum.WithLabelValues("input").Add(float64(u.InputTokens))
	m.tokenSum.WithLabelValues("output").Add(float64(u.OutputTokens))
	m.tokenSum.WithLabelValues("cache_read").Add(float64(u.CacheReadTokens))
	m.tokenSum.WithLabelValues("cache_write").Add(float64(u.CacheWriteTokens))
}

// modelCost counts one call's spend against the model that answered.
func (m *Metrics) modelCost(model string, usd float64) {
	if m != nil {
		m.costSum.WithLabelValues(model).Add(usd)
	}
}

// runCost records the spend of one whole run.
func (m *Metrics) runCost(usd float64) {
	if m != nil {
		m.caseCost.Observe(usd)
	}
}

func (m *Metrics) modelError(k ModelErrorKind) {
	if m != nil {
		m.modelErrs.WithLabelValues(string(k)).Inc()
	}
}
