package triage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

// DefaultMaxToolCalls bounds how many tools one run may call. It keeps a model
// that never answers from looping forever; the per-case limits proper (a token
// budget, a timeout, and the spec's cap with its own tests) are ticket #22's.
const DefaultMaxToolCalls = 8

// SystemPrompt is the instruction the model gets, at PromptVersion.
const SystemPrompt = `You are a fraud triage assistant for Northwind Pay. A rule has opened a case on an account. Gather evidence with the read-only tools (get_case, get_account_history, get_device_graph, get_similar_cases), then give advice to the analyst who will decide. You cannot act on accounts or cases.

When you have enough evidence, answer with only a JSON object:
{"verdict": "fraud" | "legitimate" | "needs_manual_triage", "confidence": <number from 0 to 1>, "reasoning": "<a few sentences>", "evidence_ids": ["<ids taken from tool results>"]}
Cite only IDs that appeared in tool results (case IDs, payment event_ids, device_ids, account_ids). If you cannot tell, say needs_manual_triage.`

// Outcome is how a Triage call ended.
type Outcome string

// Outcomes.
const (
	// OutcomeRecommended: a recommendation was stored.
	OutcomeRecommended Outcome = "recommended"
	// OutcomeManualTriage: the model gave no usable answer and a
	// needs_manual_triage recommendation was stored instead.
	OutcomeManualTriage Outcome = "manual_triage"
	// OutcomeDuplicate: the case already had a recommendation, so the model was
	// not called.
	OutcomeDuplicate Outcome = "duplicate"
)

// ErrUnknownCase is returned by Triage when the backoffice has no such case,
// found on the first call of the run. The event handler dead-letters it.
var ErrUnknownCase = errors.New("case is unknown to the backoffice")

// Agent triages one case at a time.
type Agent struct {
	Model Model
	API   API
	Log   *slog.Logger
	// MaxToolCalls is DefaultMaxToolCalls when zero.
	MaxToolCalls int
	Metrics      *Metrics
}

// CaseInfo is what the case-created event says about the case; the model is
// told it as the first message and reads the rest through the tools.
type CaseInfo struct {
	CaseID    string `json:"case_id"`
	AccountID string `json:"account_id"`
	Rule      string `json:"rule"`
	Score     int    `json:"score"`
}

// Triage produces the case's recommendation: it returns early with
// OutcomeDuplicate if one exists, otherwise runs the model loop and stores the
// result. Calling it again for the same case (a redelivered event) therefore
// stores nothing new. An error means nothing was stored and the call can be
// retried (a backoffice or model failure).
func (a *Agent) Triage(ctx context.Context, info CaseInfo) (out Outcome, err error) {
	ctx, span := otel.Tracer("github.com/TheJacobRoberts/casefile/internal/triage").Start(ctx, "triage case",
		traceAttrs(attribute.String("case.id", info.CaseID), attribute.String("model.name", a.Model.Name()), attribute.String("prompt.version", PromptVersion)))
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.SetAttributes(attribute.String("triage.outcome", string(out)))
		span.End()
	}()

	existing, err := a.API.Recommendation(ctx, info.CaseID)
	if errors.Is(err, ErrCaseNotFound) {
		// Only this first call decides that the case is unknown. A case-not-found
		// later in a run means something else is wrong, and is retried.
		return "", fmt.Errorf("%w: %w", ErrUnknownCase, err)
	}
	if err != nil {
		return "", fmt.Errorf("check existing recommendation: %w", err)
	}
	if existing != nil {
		a.Metrics.caseDone(OutcomeDuplicate)
		return OutcomeDuplicate, nil
	}

	rec, err := a.run(ctx, info)
	if err != nil {
		return "", err
	}
	created, err := a.API.WriteRecommendation(ctx, info.CaseID, rec)
	if err != nil {
		return "", fmt.Errorf("write recommendation: %w", err)
	}
	out = OutcomeRecommended
	if rec.Verdict == VerdictNeedsManualTriage {
		out = OutcomeManualTriage
	}
	if !created {
		// Another delivery of the event won the race between our check and write.
		out = OutcomeDuplicate
	}
	a.Metrics.caseDone(out)
	return out, nil
}

// run drives the model until it gives its answer.
func (a *Agent) run(ctx context.Context, info CaseInfo) (Recommendation, error) {
	maxCalls := a.MaxToolCalls
	if maxCalls <= 0 {
		maxCalls = DefaultMaxToolCalls
	}
	first, err := json.Marshal(info)
	if err != nil {
		return Recommendation{}, err
	}
	req := Request{
		System:   SystemPrompt,
		Messages: []Message{{Role: RoleUser, Text: string(first)}},
		Tools:    Tools(),
	}
	calls := 0
	for {
		resp, err := a.Model.Generate(ctx, req)
		if err != nil {
			return Recommendation{}, fmt.Errorf("model %s: %w", a.Model.Name(), err)
		}
		a.Metrics.tokens(resp.Usage)
		if len(resp.ToolCalls) == 0 {
			return a.finish(resp.Text), nil
		}
		req.Messages = append(req.Messages, Message{Role: RoleAssistant, Text: resp.Text, ToolCalls: resp.ToolCalls})
		for _, call := range resp.ToolCalls {
			if calls >= maxCalls {
				return a.manualTriage(fmt.Sprintf("the model asked for more than %d tool calls", maxCalls)), nil
			}
			calls++
			result, err := a.callTool(ctx, info.CaseID, call)
			if err != nil {
				return Recommendation{}, err
			}
			req.Messages = append(req.Messages, Message{Role: RoleTool, ToolResult: &result})
		}
	}
}

// callTool runs one tool, audits it through the backoffice and returns the
// result for the model. The audit write comes before the model sees the result,
// so a result the model acted on is always on record; if it cannot be recorded
// the run fails and is retried.
func (a *Agent) callTool(ctx context.Context, caseID string, call ToolCall) (ToolResult, error) {
	ctx, span := otel.Tracer("github.com/TheJacobRoberts/casefile/internal/triage").Start(ctx, "triage tool "+call.Name,
		traceAttrs(attribute.String("tool.name", call.Name)))
	defer span.End()

	out, err := runTool(ctx, a.API, caseID, call)
	isError := false
	switch {
	case errors.Is(err, errToolInput):
		isError = true
		out, _ = json.Marshal(map[string]string{"error": err.Error()})
	case err != nil:
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return ToolResult{}, fmt.Errorf("tool %s: %w", call.Name, err)
	}
	a.Metrics.toolCalled(call.Name, isError)
	input := call.Input
	if !json.Valid(input) {
		input, _ = json.Marshal(string(call.Input)) // keep a malformed input on record as text
	}
	if len(bytes.TrimSpace(input)) == 0 {
		input = json.RawMessage("{}")
	}
	if err := a.API.RecordToolCall(ctx, caseID, ToolCallRecord{
		Tool: call.Name, Input: input, Output: out, IsError: isError, Model: a.Model.Name(), PromptVersion: PromptVersion,
	}); err != nil {
		return ToolResult{}, fmt.Errorf("audit tool %s: %w", call.Name, err)
	}
	return ToolResult{ToolCallID: call.ID, Name: call.Name, Content: string(out), IsError: isError}, nil
}

// finalAnswer is the JSON the model's last message must hold.
type finalAnswer struct {
	Verdict     string   `json:"verdict"`
	Confidence  float64  `json:"confidence"`
	Reasoning   string   `json:"reasoning"`
	EvidenceIDs []string `json:"evidence_ids"`
}

// finish turns the model's final text into a recommendation. Text that is not a
// valid answer becomes a needs_manual_triage recommendation, so a case is never
// left without a verdict. (Ticket #22 adds the schema check with one retry and
// the evidence check in front of this fallback.)
func (a *Agent) finish(text string) Recommendation {
	var ans finalAnswer
	dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(text)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ans); err != nil {
		return a.manualTriage("the model's answer was not valid JSON: " + err.Error())
	}
	switch ans.Verdict {
	case VerdictFraud, VerdictLegitimate, VerdictNeedsManualTriage:
	default:
		return a.manualTriage("the model's answer had an unknown verdict")
	}
	if !(ans.Confidence >= 0 && ans.Confidence <= 1) || strings.TrimSpace(ans.Reasoning) == "" {
		return a.manualTriage("the model's answer had no reasoning or a confidence outside 0 to 1")
	}
	if ans.EvidenceIDs == nil {
		ans.EvidenceIDs = []string{}
	}
	return Recommendation{
		Verdict: ans.Verdict, Confidence: ans.Confidence, Reasoning: ans.Reasoning, EvidenceIDs: ans.EvidenceIDs,
		Model: a.Model.Name(), PromptVersion: PromptVersion,
	}
}

func (a *Agent) manualTriage(why string) Recommendation {
	return Recommendation{
		Verdict: VerdictNeedsManualTriage, Confidence: 0, EvidenceIDs: []string{},
		Reasoning: "The triage agent could not produce advice for this case (" + why + "). Please triage it manually.",
		Model:     a.Model.Name(), PromptVersion: PromptVersion,
	}
}
