package triage

import (
	"fmt"
	"time"
)

// Defaults for the per-case limits. cmd/triage-agent reads them from the
// environment as MAX_TOOL_CALLS, MAX_CASE_TOKENS and CASE_TIMEOUT.
const (
	// DefaultMaxToolCalls is the spec's cap: a run may make at most 8 tool calls
	// and the 9th ends it as manual triage.
	DefaultMaxToolCalls = 8
	// DefaultMaxTokens is the token budget of one case: input plus output tokens
	// summed over every model call of the run (each call resends the history, so
	// a long run costs more than its answer suggests).
	DefaultMaxTokens = 60000
	// DefaultTimeout is the wall-clock limit of one case: its model calls, tool
	// calls and the backoffice requests they make.
	DefaultTimeout = 60 * time.Second
)

// Limits bound what one case may cost. A zero field takes its default. Hitting
// any of them ends the run as a needs_manual_triage recommendation, audited,
// and the consumer moves on: no limit stalls it.
type Limits struct {
	MaxToolCalls int
	MaxTokens    int
	Timeout      time.Duration
}

func (l Limits) withDefaults() Limits {
	if l.MaxToolCalls <= 0 {
		l.MaxToolCalls = DefaultMaxToolCalls
	}
	if l.MaxTokens <= 0 {
		l.MaxTokens = DefaultMaxTokens
	}
	if l.Timeout <= 0 {
		l.Timeout = DefaultTimeout
	}
	return l
}

// LimitKind names the limit that ended a run.
type LimitKind string

// Limit kinds, as they appear in the audit detail ("kind") and metric names.
const (
	LimitToolCalls LimitKind = "tool_calls"
	LimitTokens    LimitKind = "tokens"
	LimitTimeout   LimitKind = "timeout"
)

func (k LimitKind) outcome() GuardrailOutcome { return GuardrailOutcome("limit_" + string(k)) }

// reason is the human-readable cause put in the manual-triage recommendation.
func (k LimitKind) reason(detail map[string]any) string {
	switch k {
	case LimitToolCalls:
		return fmt.Sprintf("the model asked for more than %v tool calls", detail["limit"])
	case LimitTokens:
		return fmt.Sprintf("the run used more than its budget of %v tokens", detail["limit"])
	default:
		return fmt.Sprintf("the run did not finish within %v", detail["limit"])
	}
}
