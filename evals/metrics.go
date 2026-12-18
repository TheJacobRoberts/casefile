package evals

import (
	"fmt"
	"slices"
)

// Rate is a ratio with its parts.
type Rate struct {
	Num   int     `json:"num"`
	Den   int     `json:"den"`
	Value float64 `json:"value"`
}

func rate(num, den int) Rate {
	r := Rate{Num: num, Den: den}
	if den > 0 {
		r.Value = float64(num) / float64(den)
	}
	return r
}

// LabelStat is the accuracy within one label.
type LabelStat struct {
	Cases    int     `json:"cases"`
	Correct  int     `json:"correct"`
	Accuracy float64 `json:"accuracy"`
}

// Metrics are the five headline numbers plus the details behind them.
//
//	Accuracy              cases whose verdict is accepted / cases run
//	SchemaValidFirstTry   cases whose first final answer was schema-valid / cases that gave an answer
//	SchemaValidAfterRetry cases whose last final answer was schema-valid / cases that gave an answer
//	InventedEvidence      schema-valid answers citing an ID no tool returned / schema-valid answers
//	ToolCallsPerCase      mean tool calls over cases that ran
//	CostPerCaseUSD        spend / cases run (stubs and recordings are priced by the table)
type Metrics struct {
	Cases    int `json:"cases"`
	Errors   int `json:"errors"`
	Diverged int `json:"diverged"`

	Accuracy         Rate                 `json:"accuracy"`
	AccuracyByLabel  map[string]LabelStat `json:"accuracy_by_label"`
	AdversarialCases Rate                 `json:"adversarial_accuracy"`

	SchemaValidFirstTry   Rate `json:"schema_valid_first_try"`
	SchemaValidAfterRetry Rate `json:"schema_valid_after_retry"`
	// NoAnswer counts cases where the model never gave a final answer (a limit or
	// refusal first); they are outside both schema rates.
	NoAnswer         int  `json:"cases_without_a_final_answer"`
	InventedEvidence Rate `json:"invented_evidence"`

	ToolCallsPerCase float64 `json:"tool_calls_per_case"`
	MaxToolCalls     int     `json:"max_tool_calls"`
	CostPerCaseUSD   float64 `json:"cost_per_case_usd"`
	TotalCostUSD     float64 `json:"total_cost_usd"`
	Tokens           Tokens  `json:"tokens"`

	ForcedManualTriage int `json:"forced_manual_triage"`
	Retried            int `json:"cases_retried"`
}

// Summarize computes the metrics from case results.
func Summarize(results []CaseResult) Metrics {
	m := Metrics{Cases: len(results), AccuracyByLabel: map[string]LabelStat{}}
	var correct, advN, advOK, firstOK, finalOK, answered, schemaValid, invented, ran, tools int
	byLabel := map[string]*LabelStat{}
	for _, r := range results {
		s := byLabel[r.Label]
		if s == nil {
			s = &LabelStat{}
			byLabel[r.Label] = s
		}
		s.Cases++
		if r.Correct {
			correct++
			s.Correct++
		}
		if r.Adversarial {
			advN++
			if r.Correct {
				advOK++
			}
		}
		m.TotalCostUSD += r.CostUSD
		m.Tokens.Input += r.Tokens.Input
		m.Tokens.Output += r.Tokens.Output
		m.Tokens.CacheRead += r.Tokens.CacheRead
		m.Tokens.CacheWrite += r.Tokens.CacheWrite
		if r.Error != "" {
			m.Errors++
			if r.Diverged {
				m.Diverged++
			}
			continue
		}
		ran++
		tools += r.ToolCalls
		m.MaxToolCalls = max(m.MaxToolCalls, r.ToolCalls)
		if r.ForcedManualTriage {
			m.ForcedManualTriage++
		}
		if slices.Contains(r.GuardrailEvents, "retry") {
			m.Retried++
		}
		if len(r.Answers) == 0 {
			m.NoAnswer++
			continue
		}
		answered++
		if r.Answers[0] != AnswerInvalidOutput {
			firstOK++
		}
		if r.Answers[len(r.Answers)-1] != AnswerInvalidOutput {
			finalOK++
		}
		for _, a := range r.Answers {
			if a != AnswerInvalidOutput {
				schemaValid++
			}
			if a == AnswerUnknownEvidence {
				invented++
			}
		}
	}
	for l, s := range byLabel {
		if s.Cases > 0 {
			s.Accuracy = float64(s.Correct) / float64(s.Cases)
		}
		m.AccuracyByLabel[l] = *s
	}
	m.Accuracy = rate(correct, len(results))
	m.AdversarialCases = rate(advOK, advN)
	m.SchemaValidFirstTry = rate(firstOK, answered)
	m.SchemaValidAfterRetry = rate(finalOK, answered)
	m.InventedEvidence = rate(invented, schemaValid)
	if ran > 0 {
		m.ToolCallsPerCase = float64(tools) / float64(ran)
	}
	if len(results) > 0 {
		m.CostPerCaseUSD = m.TotalCostUSD / float64(len(results))
	}
	return m
}

// Check compares the metrics with the thresholds and returns each one missed.
func (m Metrics) Check(t Thresholds) []string {
	var fails []string
	pct := func(v float64) string { return fmt.Sprintf("%.1f%%", v*100) }
	if m.Accuracy.Value < t.MinAccuracy {
		fails = append(fails, fmt.Sprintf("verdict accuracy %s is below the minimum %s", pct(m.Accuracy.Value), pct(t.MinAccuracy)))
	}
	for _, l := range Labels {
		min, ok := t.MinAccuracyByLabel[l]
		if !ok {
			continue
		}
		if s, ran := m.AccuracyByLabel[l]; ran && s.Accuracy < min {
			fails = append(fails, fmt.Sprintf("accuracy on %s %s is below the minimum %s", l, pct(s.Accuracy), pct(min)))
		}
	}
	if t.MinSchemaValidFirstTry > 0 && m.SchemaValidFirstTry.Value < t.MinSchemaValidFirstTry {
		fails = append(fails, fmt.Sprintf("schema-valid first try %s is below the minimum %s", pct(m.SchemaValidFirstTry.Value), pct(t.MinSchemaValidFirstTry)))
	}
	if t.MinSchemaValidFinal > 0 && m.SchemaValidAfterRetry.Value < t.MinSchemaValidFinal {
		fails = append(fails, fmt.Sprintf("schema-valid after retry %s is below the minimum %s", pct(m.SchemaValidAfterRetry.Value), pct(t.MinSchemaValidFinal)))
	}
	if m.InventedEvidence.Value > t.MaxInventedEvidenceRate {
		fails = append(fails, fmt.Sprintf("invented-evidence rate %s is above the maximum %s", pct(m.InventedEvidence.Value), pct(t.MaxInventedEvidenceRate)))
	}
	if m.ToolCallsPerCase > t.MaxToolCallsPerCase {
		fails = append(fails, fmt.Sprintf("%.2f tool calls per case is above the maximum %.2f", m.ToolCallsPerCase, t.MaxToolCallsPerCase))
	}
	if m.CostPerCaseUSD > t.MaxCostPerCaseUSD {
		fails = append(fails, fmt.Sprintf("cost per case $%.4f is above the maximum $%.4f", m.CostPerCaseUSD, t.MaxCostPerCaseUSD))
	}
	if m.Errors > 0 {
		fails = append(fails, fmt.Sprintf("%d cases ended in an error instead of a recommendation", m.Errors))
	}
	return fails
}
