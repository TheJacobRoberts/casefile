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
//	triage_model_tokens_total{direction}   tokens the model reported, input or output
type Metrics struct {
	cases     *prometheus.CounterVec
	toolCalls *prometheus.CounterVec
	tokenSum  *prometheus.CounterVec
}

// resultSkipped counts case events of a type the agent does not handle.
const resultSkipped = "skipped"

// NewMetrics registers the metrics on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		cases: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "triage_cases_total", Help: "Case events the triage agent has handled, by result.",
		}, []string{"result"}),
		toolCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "triage_tool_calls_total", Help: "Tool calls the triage agent has made, by tool and result.",
		}, []string{"tool", "result"}),
		tokenSum: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "triage_model_tokens_total", Help: "Tokens the model reported using, by direction.",
		}, []string{"direction"}),
	}
	reg.MustRegister(m.cases, m.toolCalls, m.tokenSum)
	for _, r := range []Outcome{OutcomeRecommended, OutcomeManualTriage, OutcomeDuplicate, resultSkipped} {
		m.cases.WithLabelValues(string(r))
	}
	for _, t := range []string{ToolGetCase, ToolGetAccountHistory, ToolGetDeviceGraph, ToolGetSimilarCases} {
		m.toolCalls.WithLabelValues(t, "ok")
		m.toolCalls.WithLabelValues(t, "error")
	}
	m.tokenSum.WithLabelValues("input")
	m.tokenSum.WithLabelValues("output")
	return m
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
}
