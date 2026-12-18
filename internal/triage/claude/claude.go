// Package claude is the Claude adapter for the triage agent: a triage.Model that
// calls Anthropic's Messages API. It lives in a subpackage so the SDK is imported
// by this package and cmd/triage-agent only, never by the rest of triage.
//
// Choices, each also in docs/design/triage.md:
//
//   - Model: claude-opus-5-5 by default (CLAUDE_MODEL), as a plain string.
//   - Thinking: left unset (adaptive; Opus 5.5 cannot turn it off). Effort is set
//     explicitly, default "medium" (CLAUDE_EFFORT): triage is a multistep
//     tool-use task with a small, structured answer, which is the case the
//     docs name for medium; high or above costs more thinking for a verdict the
//     guardrails check anyway.
//   - tool_choice: auto, parallel tool use left on. The agent loop runs and
//     audits every call of a turn, counts each against the tool-call limit, and
//     this adapter returns all their results in one user message, so parallel
//     calls save round trips (and re-sent history) at no cost to the guardrails.
//   - Preserved thinking: the raw content blocks of every assistant turn travel
//     as the opaque triage.Response.ProviderData and come back unchanged on
//     triage.Message.ProviderData, so thinking blocks are replayed verbatim.
//   - Prompt caching: one breakpoint on the system prompt (which also covers the
//     tool definitions, rendered before it) and one automatic breakpoint that
//     follows the growing conversation.
//   - Server-side refusal fallback: beta server-side-fallback-2026-07-01 with
//     fallbacks "default", on (CLAUDE_FALLBACKS=off turns it off). The model that
//     answered is reported as Response.Model and stored on the recommendation.
//   - Errors: classified into triage.ModelError, see classify.
//   - No retry loop of its own: the SDK retries 429 and 5xx twice.
package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"

	"github.com/TheJacobRoberts/casefile/internal/triage"
)

// Defaults.
const (
	// DefaultModel is passed as a plain string, never with a date suffix.
	DefaultModel = "claude-opus-5-5"
	// DefaultEffort is output_config.effort.
	DefaultEffort = "medium"
	// MaxOutputTokens is the ceiling on max_tokens. The model allows 128K, but a
	// non-streaming request that may run that long risks HTTP timeouts, and
	// thinking tokens count toward it, so 16000 leaves room for both.
	MaxOutputTokens = 16000
)

// Options configure New. APIKey is required; everything else has a default.
type Options struct {
	// APIKey is the Anthropic API key. It is handed to the SDK and never logged,
	// formatted into an error or kept anywhere else.
	APIKey string
	Model  string
	// Effort is low, medium, high, xhigh or max.
	Effort string
	// DisableFallbacks turns off the server-side refusal fallback.
	DisableFallbacks bool
	// MaxRetries is the SDK's retry count for 429 and 5xx; nil keeps its default
	// (2). There is no retry loop in this package.
	MaxRetries *int
	// BaseURL and HTTPClient are for tests (a fake server); empty means the real API.
	BaseURL    string
	HTTPClient *http.Client
	Log        *slog.Logger
}

// String and GoString redact the key, so printing the options (%v, %+v, %#v) in
// a log line or an error can never leak it.
func (o Options) String() string {
	return fmt.Sprintf("claude.Options{APIKey: <redacted>, Model: %q, Effort: %q, DisableFallbacks: %t, BaseURL: %q}", o.Model, o.Effort, o.DisableFallbacks, o.BaseURL)
}

// GoString implements fmt.GoStringer; see String.
func (o Options) GoString() string { return o.String() }

// Model implements triage.Model over the Anthropic API.
type Model struct {
	client    anthropic.Client
	model     string
	effort    anthropic.BetaOutputConfigEffort
	fallbacks bool
	log       *slog.Logger
}

var validEfforts = map[string]anthropic.BetaOutputConfigEffort{
	"low": anthropic.BetaOutputConfigEffortLow, "medium": anthropic.BetaOutputConfigEffortMedium,
	"high": anthropic.BetaOutputConfigEffortHigh, "xhigh": anthropic.BetaOutputConfigEffortXhigh,
	"max": anthropic.BetaOutputConfigEffortMax,
}

// New builds the adapter. An empty API key is an error that names only the
// ANTHROPIC_API_KEY variable.
func New(o Options) (*Model, error) {
	if strings.TrimSpace(o.APIKey) == "" {
		return nil, errors.New("ANTHROPIC_API_KEY is not set (required when TRIAGE_MODEL=claude)")
	}
	if o.Model == "" {
		o.Model = DefaultModel
	}
	if o.Effort == "" {
		o.Effort = DefaultEffort
	}
	effort, ok := validEfforts[o.Effort]
	if !ok {
		return nil, fmt.Errorf("unknown CLAUDE_EFFORT %q (low, medium, high, xhigh or max)", o.Effort)
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	opts := []option.RequestOption{option.WithAPIKey(o.APIKey)}
	if o.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(o.BaseURL))
	}
	if o.MaxRetries != nil {
		opts = append(opts, option.WithMaxRetries(*o.MaxRetries))
	}
	if o.HTTPClient != nil {
		opts = append(opts, option.WithHTTPClient(o.HTTPClient))
	}
	return &Model{client: anthropic.NewClient(opts...), model: o.Model, effort: effort, fallbacks: !o.DisableFallbacks, log: o.Log}, nil
}

// Config describes the settings in force, defaults resolved, for a startup log
// line. It has no key.
func (m *Model) Config() string {
	return fmt.Sprintf("model=%s effort=%s fallbacks=%t max_output_tokens=%d", m.model, m.effort, m.fallbacks, MaxOutputTokens)
}

// Name implements triage.Model: the model the adapter asks for. The model that
// answered, which differs after a fallback, is Response.Model.
func (m *Model) Name() string { return m.model }

// Generate implements triage.Model.
func (m *Model) Generate(ctx context.Context, req triage.Request) (triage.Response, error) {
	params, err := m.buildParams(req)
	if err != nil {
		return triage.Response{}, &triage.ModelError{Kind: triage.ModelErrRejected, Message: "building the request: " + err.Error(), Err: err}
	}
	msg, err := m.client.Beta.Messages.New(ctx, params)
	if err != nil {
		return triage.Response{}, classify(err)
	}
	return mapResponse(msg)
}

// buildParams turns a triage.Request into the API request.
func (m *Model) buildParams(req triage.Request) (anthropic.BetaMessageNewParams, error) {
	tools, err := toolParams(req.Tools)
	if err != nil {
		return anthropic.BetaMessageNewParams{}, err
	}
	msgs, err := messageParams(req.Messages)
	if err != nil {
		return anthropic.BetaMessageNewParams{}, err
	}
	maxTokens := req.MaxOutputTokens
	if maxTokens <= 0 || maxTokens > MaxOutputTokens {
		maxTokens = MaxOutputTokens
	}
	p := anthropic.BetaMessageNewParams{
		Model:     m.model,
		MaxTokens: int64(maxTokens),
		// The constant system prompt, with the cache breakpoint. Tools render
		// before the system prompt, so one breakpoint here caches both.
		System: []anthropic.BetaTextBlockParam{{Text: req.System, CacheControl: anthropic.NewBetaCacheControlEphemeralParam()}},
		// The automatic breakpoint follows the end of the conversation as it grows.
		CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
		Messages:     msgs,
		Tools:        tools,
		// auto, never any or tool (a 400 on this model). Parallel tool use stays on.
		ToolChoice:   anthropic.BetaToolChoiceUnionParam{OfAuto: &anthropic.BetaToolChoiceAutoParam{}},
		OutputConfig: anthropic.BetaOutputConfigParam{Effort: m.effort},
		// Thinking is deliberately unset: always on for this model.
	}
	if m.fallbacks {
		p.Betas = []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01}
		p.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
	}
	return p, nil
}

func toolParams(defs []triage.ToolDef) ([]anthropic.BetaToolUnionParam, error) {
	out := make([]anthropic.BetaToolUnionParam, 0, len(defs))
	for _, d := range defs {
		var schema struct {
			Properties json.RawMessage `json:"properties"`
			Required   []string        `json:"required"`
			Additional *bool           `json:"additionalProperties"`
		}
		if err := json.Unmarshal(d.InputSchema, &schema); err != nil {
			return nil, fmt.Errorf("tool %s: input schema: %w", d.Name, err)
		}
		var props any
		if len(schema.Properties) > 0 {
			if err := json.Unmarshal(schema.Properties, &props); err != nil {
				return nil, fmt.Errorf("tool %s: input schema properties: %w", d.Name, err)
			}
		}
		is := anthropic.BetaToolInputSchemaParam{Properties: props, Required: schema.Required}
		if schema.Additional != nil {
			is.ExtraFields = map[string]any{"additionalProperties": *schema.Additional}
		}
		out = append(out, anthropic.BetaToolUnionParam{OfTool: &anthropic.BetaToolParam{
			Name: d.Name, Description: anthropic.String(d.Description), InputSchema: is,
		}})
	}
	return out, nil
}

// messageParams converts the conversation. Consecutive tool messages (the results
// of one parallel turn) become the tool_result blocks of one user message, which
// the API requires. Tool output is only ever put in tool_result blocks.
func messageParams(msgs []triage.Message) ([]anthropic.BetaMessageParam, error) {
	var out []anthropic.BetaMessageParam
	// pending are the blocks of the user message being assembled.
	var pending []anthropic.BetaContentBlockParamUnion
	flush := func() {
		if len(pending) > 0 {
			out = append(out, anthropic.NewBetaUserMessage(pending...))
			pending = nil
		}
	}
	for _, m := range msgs {
		switch m.Role {
		case triage.RoleUser:
			if m.Text != "" {
				pending = append(pending, anthropic.NewBetaTextBlock(m.Text))
			}
		case triage.RoleTool:
			if m.ToolResult == nil {
				return nil, errors.New("tool message without a result")
			}
			pending = append(pending, anthropic.NewBetaToolResultBlock(m.ToolResult.ToolCallID, m.ToolResult.Content, m.ToolResult.IsError))
		case triage.RoleAssistant:
			if len(m.ProviderData) > 0 {
				// Replayed verbatim, thinking blocks included.
				flush()
				out = append(out, param.Override[anthropic.BetaMessageParam](m.ProviderData))
				continue
			}
			var blocks []anthropic.BetaContentBlockParamUnion
			if m.Text != "" {
				blocks = append(blocks, anthropic.NewBetaTextBlock(m.Text))
			}
			for _, c := range m.ToolCalls {
				input := c.Input
				if len(input) == 0 || !json.Valid(input) {
					input = json.RawMessage("{}")
				}
				blocks = append(blocks, anthropic.BetaContentBlockParamUnion{OfToolUse: &anthropic.BetaToolUseBlockParam{ID: c.ID, Name: c.Name, Input: input}})
			}
			if len(blocks) > 0 { // an empty assistant turn (a cut-off answer) is dropped: the API rejects it
				flush()
				out = append(out, anthropic.BetaMessageParam{OfAssistant: &anthropic.BetaAssistantMessageParam{Content: blocks}})
			}
		default:
			return nil, fmt.Errorf("unknown role %q", m.Role)
		}
	}
	flush()
	return out, nil
}

// mapResponse reads the stop reason first, then the content.
func mapResponse(msg *anthropic.BetaMessage) (triage.Response, error) {
	resp := triage.Response{
		Model: msg.Model,
		Usage: triage.Usage{
			InputTokens: int(msg.Usage.InputTokens), OutputTokens: int(msg.Usage.OutputTokens),
			CacheReadTokens: int(msg.Usage.CacheReadInputTokens), CacheWriteTokens: int(msg.Usage.CacheCreationInputTokens),
		},
	}
	switch msg.StopReason {
	case anthropic.BetaStopReasonRefusal:
		resp.Refusal = &triage.Refusal{Category: string(msg.StopDetails.Category), Explanation: msg.StopDetails.Explanation}
		return resp, nil
	case anthropic.BetaStopReasonMaxTokens, anthropic.BetaStopReasonModelContextWindowExceeded:
		// Cut off: keep what text arrived, no tool calls (a truncated tool_use is
		// not a call), no provider data (a cut-off thinking block cannot be replayed).
		resp.Text = textOf(msg)
		resp.Truncated = true
		return resp, nil
	case anthropic.BetaStopReasonToolUse, anthropic.BetaStopReasonEndTurn, anthropic.BetaStopReasonStopSequence:
	default:
		return resp, &triage.ModelError{Kind: triage.ModelErrRejected, Message: fmt.Sprintf("unexpected stop_reason %q", msg.StopReason)}
	}

	raw := make([]json.RawMessage, 0, len(msg.Content))
	for _, b := range msg.Content {
		raw = append(raw, json.RawMessage(b.RawJSON()))
		if b.Type == "tool_use" {
			tu := b.AsToolUse()
			resp.ToolCalls = append(resp.ToolCalls, triage.ToolCall{ID: tu.ID, Name: tu.Name, Input: json.RawMessage(tu.JSON.Input.Raw())})
		}
	}
	resp.Text = textOf(msg)
	data, err := json.Marshal(struct {
		Role    string            `json:"role"`
		Content []json.RawMessage `json:"content"`
	}{"assistant", raw})
	if err != nil {
		return resp, err
	}
	resp.ProviderData = data
	return resp, nil
}

func textOf(msg *anthropic.BetaMessage) string {
	var sb strings.Builder
	for _, b := range msg.Content {
		if b.Type == "text" {
			sb.WriteString(b.AsText().Text)
		}
	}
	return sb.String()
}

// classify turns a failed call into a triage.ModelError. The message carries the
// status, the error type and the request ID, never the SDK error's own text, so
// nothing from the request (and so never the key) can reach a log or a metric.
func classify(err error) error {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		me := &triage.ModelError{Status: apiErr.StatusCode}
		me.Message = fmt.Sprintf("type %s, request %s", apiErr.Type(), apiErr.RequestID)
		switch s := apiErr.StatusCode; {
		case s == 429 || s >= 500 || s == 408 || s == 409:
			me.Kind = triage.ModelErrTransient
		case s == 401 || s == 402 || s == 403 || s == 404:
			me.Kind = triage.ModelErrConfig
		case s == 400 || s == 413:
			me.Kind = triage.ModelErrRejected
		default:
			me.Kind = triage.ModelErrTransient
		}
		return me
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err // the run's own deadline or shutdown, not a provider failure
	}
	// A connection failure: transient. Keep only the innermost cause's text.
	inner := err
	for u := errors.Unwrap(inner); u != nil; u = errors.Unwrap(inner) {
		inner = u
	}
	return &triage.ModelError{Kind: triage.ModelErrTransient, Message: "connection error: " + inner.Error()}
}

var _ triage.Model = (*Model)(nil)
