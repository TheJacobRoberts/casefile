package triage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
)

// StubModelName is what the stub reports as its name.
const StubModelName = "stub-triage-1"

// StubModel is a deterministic model for the compose stack, tests and CI. It
// follows a fixed plan: it calls the four tools in order, then answers from what
// they returned, so the same case always gets the same recommendation. It
// reasons only over the tool results in the conversation, and cites only IDs
// found there.
type StubModel struct{}

// Name implements Model.
func (StubModel) Name() string { return StubModelName }

var stubPlan = []string{ToolGetCase, ToolGetAccountHistory, ToolGetDeviceGraph, ToolGetSimilarCases}

// Generate implements Model.
func (StubModel) Generate(_ context.Context, req Request) (Response, error) {
	var info CaseInfo
	if len(req.Messages) == 0 || json.Unmarshal([]byte(req.Messages[0].Text), &info) != nil || info.CaseID == "" {
		return Response{}, errors.New("stub model: first message must be the case info JSON")
	}
	results := map[string]string{}
	for _, m := range req.Messages {
		if m.ToolResult != nil && !m.ToolResult.IsError {
			results[m.ToolResult.Name] = m.ToolResult.Content
		}
	}
	usage := Usage{InputTokens: 100 * len(req.Messages), OutputTokens: 20}
	for i, tool := range stubPlan {
		if _, done := results[tool]; !done {
			input, _ := json.Marshal(map[string]string{"case_id": info.CaseID})
			return Response{
				ToolCalls: []ToolCall{{ID: fmt.Sprintf("stub-call-%d", i+1), Name: tool, Input: input}},
				Usage:     usage,
			}, nil
		}
	}
	text, err := stubAnswer(info, results)
	if err != nil {
		return Response{}, err
	}
	return Response{Text: text, Usage: usage}, nil
}

// stubAnswer decides from the tool results. The rule it reasons about is the one
// get_case returned, not the one the event named.
func stubAnswer(info CaseInfo, results map[string]string) (string, error) {
	var c struct {
		Case caseView `json:"case"`
	}
	var hist struct {
		Payments []struct {
			EventID     string `json:"event_id"`
			AmountMinor int64  `json:"amount_minor"`
		} `json:"payments"`
	}
	var graph struct {
		Devices []struct {
			DeviceID string `json:"device_id"`
		} `json:"devices"`
		Linked []struct {
			AccountID string `json:"account_id"`
		} `json:"linked_accounts"`
	}
	var similar struct {
		Cases []similarCase `json:"similar_cases"`
	}
	for tool, dst := range map[string]any{ToolGetCase: &c, ToolGetAccountHistory: &hist, ToolGetDeviceGraph: &graph, ToolGetSimilarCases: &similar} {
		if err := json.Unmarshal([]byte(results[tool]), dst); err != nil {
			return "", fmt.Errorf("stub model: decode %s result: %w", tool, err)
		}
	}

	evidence := []string{c.Case.ID}
	for _, p := range hist.Payments[:min(3, len(hist.Payments))] {
		evidence = append(evidence, p.EventID)
	}
	frauds, legit := 0, 0
	var legitIDs []string
	for _, s := range similar.Cases {
		switch {
		case s.Resolution != nil && *s.Resolution == "fraud":
			frauds++
		case s.Resolution != nil && *s.Resolution == "legitimate":
			legit++
			legitIDs = append(legitIDs, s.ID)
		}
	}

	ans := Answer{Verdict: VerdictFraud}
	conf := float64(c.Case.Score) / 100
	switch c.Case.Rule {
	case "card_testing":
		ans.Reasoning = fmt.Sprintf("Rule card_testing fired (score %d): the account made a run of small payments, which is how stolen cards are tested. %d recent payments are on record.", c.Case.Score, len(hist.Payments))
	case "device_sharing":
		for _, d := range graph.Devices[:min(2, len(graph.Devices))] {
			evidence = append(evidence, d.DeviceID)
		}
		for _, l := range graph.Linked[:min(2, len(graph.Linked))] {
			evidence = append(evidence, l.AccountID)
		}
		ans.Reasoning = fmt.Sprintf("Rule device_sharing fired (score %d): the account paid from %d devices, and %d other accounts share devices with it.", c.Case.Score, len(graph.Devices), len(graph.Linked))
		if len(graph.Linked) == 0 {
			conf -= 0.1
		}
	case "velocity_burst":
		conf -= 0.1 // a burst alone is weaker evidence: promotions and payroll look alike
		ans.Reasoning = fmt.Sprintf("Rule velocity_burst fired (score %d): the account's payment rate jumped well above its normal rate. A burst alone can be legitimate, so confidence is lower.", c.Case.Score)
	default:
		ans.Verdict = VerdictNeedsManualTriage
		conf = 0
		ans.Reasoning = fmt.Sprintf("The rule %q is not one this agent knows how to judge.", c.Case.Rule)
	}
	if ans.Verdict == VerdictFraud && legit > frauds {
		ans.Verdict = VerdictLegitimate
		conf = 0.6
		evidence = append(evidence, legitIDs[:min(3, len(legitIDs))]...)
		ans.Reasoning += fmt.Sprintf(" However, %d similar cases were closed as legitimate against %d as fraud, so this one is likely a false positive.", legit, frauds)
	}
	ans.Confidence = min(max(conf, 0.5), 0.95)
	if ans.Verdict == VerdictNeedsManualTriage {
		ans.Confidence = 0
	}
	ans.EvidenceIDs = slices.Compact(evidence)
	b, err := json.Marshal(ans)
	return string(b), err
}

// Misbehaviour modes of MisbehavingStub.
const (
	// ModeInvalid answers in prose, never JSON: a schema failure, twice.
	ModeInvalid = "invalid"
	// ModeUnknownEvidence answers validly but cites an ID no tool returned.
	ModeUnknownEvidence = "unknown-evidence"
	// ModeLoop calls get_case forever, until the tool-call cap.
	ModeLoop = "loop"
	// ModeHang blocks in Generate until its context ends: the case timeout.
	ModeHang = "hang"
)

// MisbehavingStub is the stub with one fault, for showing each guardrail live
// (TRIAGE_MODEL=stub-invalid, stub-unknown-evidence, stub-loop, stub-hang). It is
// deterministic and never calls a live API.
type MisbehavingStub struct{ Mode string }

// Name implements Model.
func (m MisbehavingStub) Name() string { return "stub-" + m.Mode }

// Generate implements Model.
func (m MisbehavingStub) Generate(ctx context.Context, req Request) (Response, error) {
	switch m.Mode {
	case ModeHang:
		<-ctx.Done()
		return Response{}, ctx.Err()
	case ModeLoop:
		var info CaseInfo
		if len(req.Messages) == 0 || json.Unmarshal([]byte(req.Messages[0].Text), &info) != nil {
			return Response{}, errors.New("stub model: first message must be the case info JSON")
		}
		input, _ := json.Marshal(map[string]string{"case_id": info.CaseID})
		return Response{ToolCalls: []ToolCall{{ID: fmt.Sprintf("loop-%d", len(req.Messages)), Name: ToolGetCase, Input: input}}, Usage: Usage{InputTokens: 100, OutputTokens: 10}}, nil
	}
	resp, err := StubModel{}.Generate(ctx, req)
	if err != nil || len(resp.ToolCalls) > 0 {
		return resp, err
	}
	switch m.Mode {
	case ModeInvalid:
		resp.Text = "This looks like fraud to me."
	case ModeUnknownEvidence:
		var ans Answer
		if err := json.Unmarshal([]byte(resp.Text), &ans); err != nil {
			return Response{}, err
		}
		ans.EvidenceIDs = append(ans.EvidenceIDs, "evidence-that-does-not-exist")
		b, _ := json.Marshal(ans)
		resp.Text = string(b)
	default:
		return Response{}, fmt.Errorf("stub model: unknown mode %q", m.Mode)
	}
	return resp, nil
}

// ScriptedModel plays back fixed responses, one per Generate call, and records
// the requests it got. Tests use it to drive the agent through exact turns:
// tool calls, bad output, endless loops.
type ScriptedModel struct {
	ModelName string
	mu        sync.Mutex
	responses []Response
	requests  []Request
}

// NewScriptedModel returns a model that answers with responses in order.
func NewScriptedModel(name string, responses ...Response) *ScriptedModel {
	return &ScriptedModel{ModelName: name, responses: responses}
}

// Name implements Model.
func (s *ScriptedModel) Name() string { return s.ModelName }

// Generate implements Model. It fails once the script is used up.
func (s *ScriptedModel) Generate(_ context.Context, req Request) (Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	req.Messages = slices.Clone(req.Messages) // the agent appends to its slice
	s.requests = append(s.requests, req)
	if len(s.requests) > len(s.responses) {
		return Response{}, errors.New("scripted model: script exhausted")
	}
	return s.responses[len(s.requests)-1], nil
}

// Requests returns the requests received so far.
func (s *ScriptedModel) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

var _ Model = StubModel{}
var _ Model = MisbehavingStub{}
var _ Model = (*ScriptedModel)(nil)
