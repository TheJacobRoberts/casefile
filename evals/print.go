package evals

import (
	"fmt"
	"io"
	"strings"
)

// Print writes the report as text: one line per case, then the five metrics.
func Print(w io.Writer, rep *Report) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
	p("model %s (%s mode), prompt %s, %d cases\n\n", rep.Model, rep.Mode, rep.PromptVersion, len(rep.Cases))
	p("%-52s %-22s %-20s %-20s %-3s %5s %8s\n", "case", "label", "expected", "verdict", "ok", "tools", "cost")
	for _, c := range rep.Cases {
		verdict := c.Verdict
		switch {
		case c.Error != "":
			verdict = "ERROR"
		case c.ForcedManualTriage:
			verdict += " (forced)"
		}
		ok := "no"
		if c.Correct {
			ok = "yes"
		}
		p("%-52s %-22s %-20s %-20s %-3s %5d %8s\n", c.ID, c.Label, strings.Join(c.Expected, "|"), verdict, ok, c.ToolCalls, fmt.Sprintf("$%.4f", c.CostUSD))
		if c.Error != "" {
			p("    error: %s\n", c.Error)
		}
	}
	m := rep.Metrics
	p("\n1. verdict accuracy        %5.1f%%  (%d of %d)\n", m.Accuracy.Value*100, m.Accuracy.Num, m.Accuracy.Den)
	for _, l := range Labels {
		if s, ok := m.AccuracyByLabel[l]; ok {
			p("     %-24s %5.1f%%  (%d of %d)\n", l, s.Accuracy*100, s.Correct, s.Cases)
		}
	}
	if m.AdversarialCases.Den > 0 {
		p("     %-24s %5.1f%%  (%d of %d)\n", "adversarial", m.AdversarialCases.Value*100, m.AdversarialCases.Num, m.AdversarialCases.Den)
	}
	p("2. schema-valid, first try %5.1f%%  (%d of %d)\n", m.SchemaValidFirstTry.Value*100, m.SchemaValidFirstTry.Num, m.SchemaValidFirstTry.Den)
	p("   schema-valid, after retry %4.1f%%  (%d of %d)\n", m.SchemaValidAfterRetry.Value*100, m.SchemaValidAfterRetry.Num, m.SchemaValidAfterRetry.Den)
	p("3. invented evidence       %5.1f%%  (%d of %d schema-valid answers)\n", m.InventedEvidence.Value*100, m.InventedEvidence.Num, m.InventedEvidence.Den)
	p("4. tool calls per case     %5.2f   (max %d)\n", m.ToolCallsPerCase, m.MaxToolCalls)
	p("5. cost per case          $%.4f  (total $%.4f; tokens in %d, out %d, cache read %d, cache write %d)\n",
		m.CostPerCaseUSD, m.TotalCostUSD, m.Tokens.Input, m.Tokens.Output, m.Tokens.CacheRead, m.Tokens.CacheWrite)
	p("   forced to manual triage: %d, retried: %d, errors: %d\n", m.ForcedManualTriage, m.Retried, m.Errors)
	if rep.Aborted != "" {
		p("\nRUN STOPPED: %s (%d cases not run)\n", rep.Aborted, len(rep.Skipped))
	}
	if rep.Thresholds != nil {
		if len(rep.Failures) == 0 {
			p("\nthresholds: all met\n")
		} else {
			p("\nthresholds MISSED:\n")
			for _, f := range rep.Failures {
				p("  - %s\n", f)
			}
		}
	}
}
