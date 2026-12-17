package evals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/triage"
)

// ErrBudget is returned by a model call refused because the run's spend reached
// its budget. The runner stops the whole run.
var ErrBudget = errors.New("eval spend budget reached")

// Spend is a running total of what a run's model calls cost, shared by every
// case. Limit 0 means no limit.
type Spend struct {
	Limit float64

	mu    sync.Mutex
	total float64
}

// Total is the spend so far in US dollars.
func (s *Spend) Total() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.total
}

func (s *Spend) add(usd float64) {
	s.mu.Lock()
	s.total += usd
	s.mu.Unlock()
}

func (s *Spend) exceeded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Limit > 0 && s.total >= s.Limit
}

// meter wraps a model: it counts calls, tokens and cost (priced as the agent
// prices them) and refuses a call once the spend budget is reached.
type meter struct {
	inner triage.Model
	spend *Spend

	mu    sync.Mutex
	calls int
	usage triage.Usage
	cost  float64
}

func (m *meter) Name() string { return m.inner.Name() }

func (m *meter) Generate(ctx context.Context, req triage.Request) (triage.Response, error) {
	if m.spend != nil && m.spend.exceeded() {
		return triage.Response{}, ErrBudget
	}
	resp, err := m.inner.Generate(ctx, req)
	if err != nil {
		return resp, err
	}
	name := resp.Model
	if name == "" {
		name = m.inner.Name()
	}
	usd, _ := triage.CostUSD(name, resp.Usage)
	m.mu.Lock()
	m.calls++
	m.usage.InputTokens += resp.Usage.InputTokens
	m.usage.OutputTokens += resp.Usage.OutputTokens
	m.usage.CacheReadTokens += resp.Usage.CacheReadTokens
	m.usage.CacheWriteTokens += resp.Usage.CacheWriteTokens
	m.cost += usd
	m.mu.Unlock()
	if m.spend != nil {
		m.spend.add(usd)
	}
	return resp, nil
}

// Answer outcomes, in the order the model gave its final answers.
const (
	AnswerInvalidOutput   = "invalid_output"
	AnswerUnknownEvidence = "unknown_evidence"
	AnswerAccepted        = "accepted"
)

// CaseResult is what one golden case produced.
type CaseResult struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Rule        string   `json:"rule"`
	Adversarial bool     `json:"adversarial,omitempty"`
	Expected    []string `json:"expected"`

	// Verdict is the stored recommendation's, empty if the run ended in an error.
	Verdict string `json:"verdict,omitempty"`
	// Correct means the verdict is one of Expected and the model, not a guardrail,
	// reached it.
	Correct bool `json:"correct"`
	// ForcedManualTriage means a guardrail (two rejected answers, a limit, a
	// refusal) made the verdict needs_manual_triage.
	ForcedManualTriage bool     `json:"forced_manual_triage,omitempty"`
	ForcedCause        string   `json:"forced_cause,omitempty"`
	Confidence         float64  `json:"confidence,omitempty"`
	Reasoning          string   `json:"reasoning,omitempty"`
	EvidenceIDs        []string `json:"evidence_ids,omitempty"`

	// Answers lists the model's final answers in order: invalid_output,
	// unknown_evidence or accepted.
	Answers         []string `json:"answers,omitempty"`
	GuardrailEvents []string `json:"guardrail_events,omitempty"`
	ToolCalls       int      `json:"tool_calls"`
	ModelCalls      int      `json:"model_calls"`
	Tokens          Tokens   `json:"tokens"`
	CostUSD         float64  `json:"cost_usd"`
	DurationMS      int64    `json:"duration_ms"`
	Attempts        int      `json:"attempts,omitempty"`

	// Error is set when the run produced no recommendation (a model or API error,
	// a diverged recording, a budget stop).
	Error    string `json:"error,omitempty"`
	Diverged bool   `json:"diverged,omitempty"`
}

// Tokens are a case's token counts.
type Tokens struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cache_read"`
	CacheWrite int `json:"cache_write"`
}

// Runner runs golden cases through the real triage.Agent.
type Runner struct {
	// NewModel returns a fresh model for one attempt at one case.
	NewModel func(c Case) (triage.Model, error)
	// Finish is called after a case ran to a recommendation, with the model its
	// last attempt used. -record saves the recording here; replay checks that it
	// was used up.
	Finish func(c Case, m triage.Model) error
	// Spend, if set, is shared by every case and stops the run at its limit.
	Spend *Spend
	// MaxAttempts is how many times a case is tried when the model call fails
	// transiently (rate limit, overload, a dropped connection). 0 or 1 is once.
	MaxAttempts int
	// Progress, if set, is called after each case.
	Progress func(CaseResult)
}

// Report is the outcome of a run.
type Report struct {
	Mode          string       `json:"mode"`
	Model         string       `json:"model"`
	PromptVersion string       `json:"prompt_version"`
	StartedAt     string       `json:"started_at"`
	Cases         []CaseResult `json:"cases"`
	Metrics       Metrics      `json:"metrics"`
	Thresholds    *Thresholds  `json:"thresholds,omitempty"`
	// Failures lists the thresholds missed.
	Failures []string `json:"threshold_failures,omitempty"`
	// Aborted says why the run stopped before every selected case ran.
	Aborted string `json:"aborted,omitempty"`
	// Skipped lists the selected cases that did not run because the run stopped.
	Skipped []string `json:"skipped,omitempty"`
}

// Run runs each case, in order, and returns the report with Metrics filled. It
// returns an error only for a problem with the run itself; a case that fails is
// a CaseResult with Error set.
func (r *Runner) Run(ctx context.Context, mode string, cases []Case) (*Report, error) {
	rep := &Report{Mode: mode, PromptVersion: triage.PromptVersion, StartedAt: time.Now().UTC().Format(time.RFC3339)}
	for i, c := range cases {
		res, stop := r.runCase(ctx, c)
		if rep.Model == "" && res.modelName != "" {
			rep.Model = res.modelName
		}
		rep.Cases = append(rep.Cases, res.CaseResult)
		if r.Progress != nil {
			r.Progress(res.CaseResult)
		}
		if stop != "" {
			rep.Aborted = stop
			for _, rest := range cases[i+1:] {
				rep.Skipped = append(rep.Skipped, rest.ID)
			}
			break
		}
	}
	rep.Metrics = Summarize(rep.Cases)
	if r.Spend != nil {
		rep.Metrics.TotalCostUSD = r.Spend.Total() // includes attempts that failed
	}
	return rep, nil
}

type caseRun struct {
	CaseResult
	modelName string
	// err is the error Triage returned, for the runner's decisions; Error is its text.
	err error
}

// runCase tries the case up to MaxAttempts times and returns its result and,
// when the whole run must stop, why.
func (r *Runner) runCase(ctx context.Context, c Case) (caseRun, string) {
	fx, err := c.Build()
	if err != nil {
		return caseRun{CaseResult: base(c, err.Error())}, fmt.Sprintf("case %s does not build: %v", c.ID, err)
	}
	attempts := max(1, r.MaxAttempts)
	var res caseRun
	var spent caseRun // what earlier, failed attempts used: it counts toward the case
	for attempt := 1; attempt <= attempts; attempt++ {
		m, err := r.NewModel(c)
		if err != nil {
			return caseRun{CaseResult: base(c, err.Error())}, "model: " + err.Error()
		}
		res = r.attempt(ctx, c, fx, m)
		res.Attempts = attempt
		res.CostUSD += spent.CostUSD
		res.ModelCalls += spent.ModelCalls
		res.Tokens.Input += spent.Tokens.Input
		res.Tokens.Output += spent.Tokens.Output
		res.Tokens.CacheRead += spent.Tokens.CacheRead
		res.Tokens.CacheWrite += spent.Tokens.CacheWrite
		spent = res
		var me *triage.ModelError
		switch {
		case res.Error == "":
			if r.Finish != nil {
				if err := r.Finish(c, m); err != nil {
					res.Error = err.Error()
					res.Correct = false
					res.Diverged = errors.Is(err, ErrDiverged)
				}
			}
			return res, ""
		case errors.Is(res.err, ErrBudget):
			return res, "the spend budget was reached"
		case errors.As(res.err, &me) && me.Kind == triage.ModelErrConfig:
			return res, fmt.Sprintf("the model provider refused the request (status %d): check the key, billing and model name", me.Status)
		case errors.As(res.err, &me) && me.Kind == triage.ModelErrTransient && attempt < attempts:
			continue
		case ctx.Err() != nil:
			return res, "interrupted"
		}
		break
	}
	return res, ""
}

func base(c Case, errMsg string) CaseResult {
	return CaseResult{ID: c.ID, Label: c.Label, Rule: c.Rule, Adversarial: c.Adversarial, Expected: c.Expected, Error: errMsg}
}

// attempt runs one attempt: a fresh fake API, the real agent, the model wrapped
// in a meter.
func (r *Runner) attempt(ctx context.Context, c Case, fx *Fixture, inner triage.Model) (out caseRun) {
	api := NewFakeAPI(fx)
	mt := &meter{inner: inner, spend: r.Spend}
	agent := &triage.Agent{
		Model: mt, API: api, Log: logging.New(io.Discard, "evals"),
		// The agent's backoff after a model error would sleep for seconds and the
		// runner decides about retries itself.
		Sleep: func(context.Context, time.Duration) error { return nil },
	}
	start := time.Now()
	_, err := agent.Triage(ctx, c.Info())

	res := base(c, "")
	res.DurationMS = time.Since(start).Milliseconds()
	res.ModelCalls = mt.calls
	res.CostUSD = mt.cost
	res.Tokens = Tokens{Input: mt.usage.InputTokens, Output: mt.usage.OutputTokens, CacheRead: mt.usage.CacheReadTokens, CacheWrite: mt.usage.CacheWriteTokens}

	api.mu.Lock()
	defer api.mu.Unlock()
	res.ToolCalls = len(api.toolCalls)
	for _, g := range api.guardrails {
		res.GuardrailEvents = append(res.GuardrailEvents, g.Event)
		switch g.Event {
		case "invalid_output":
			res.Answers = append(res.Answers, AnswerInvalidOutput)
		case "unknown_evidence":
			res.Answers = append(res.Answers, AnswerUnknownEvidence)
		case "tool_refused":
			res.ToolCalls++ // a made-up tool is still a call the model made
		case "manual_triage":
			res.ForcedManualTriage = true
			var d struct {
				Cause string `json:"cause"`
			}
			_ = json.Unmarshal(g.Detail, &d)
			res.ForcedCause = d.Cause
		}
	}
	out.modelName = inner.Name()
	out.err = err
	switch {
	case err != nil:
		res.Error = err.Error()
		res.Diverged = errors.Is(err, ErrDiverged)
	case len(api.written) != 1:
		res.Error = fmt.Sprintf("the agent stored %d recommendations, want 1", len(api.written))
	default:
		rec := api.written[0]
		res.Verdict, res.Confidence, res.Reasoning, res.EvidenceIDs = rec.Verdict, rec.Confidence, rec.Reasoning, rec.EvidenceIDs
		if !res.ForcedManualTriage {
			res.Answers = append(res.Answers, AnswerAccepted)
		}
		res.Correct = !res.ForcedManualTriage && slices.Contains(c.Expected, rec.Verdict)
	}
	out.CaseResult = res
	return out
}
