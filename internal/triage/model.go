// Package triage is the triage agent's context: it consumes case-created events,
// gathers evidence through four read-only tools and asks a model for advice,
// then stores the recommendation through the backoffice API under its own
// service identity. The agent proposes and never acts: its toolset has no write
// tools, and the backoffice refuses its credential on every action endpoint.
//
// The agent talks to a model only through the provider-neutral Model interface
// below. This package imports no other context: the backoffice is reached over
// its HTTP API and the case events arrive over Kafka.
package triage

import (
	"context"
	"encoding/json"
	"fmt"
)

// PromptVersion names the system prompt and the tool descriptions in force. It is
// stored with every recommendation and every audited tool call, so changing
// either means changing this.
const PromptVersion = "triage-v5"

// Role is who a Message is from.
type Role string

// Roles. The system prompt is not a message: it is Request.System.
const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool" // the result of a tool call the assistant made
)

// ToolCall is the model asking for one tool to be run.
type ToolCall struct {
	// ID pairs the call with its ToolResult.
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// ToolResult is the outcome of a ToolCall, sent back to the model.
type ToolResult struct {
	ToolCallID string `json:"tool_call_id"`
	Name       string `json:"name"`
	// Content is the tool's JSON output, or an error message when IsError.
	Content string `json:"content"`
	IsError bool   `json:"is_error"`
}

// Message is one turn of the conversation. A user message has Text; an
// assistant message has Text and/or ToolCalls; a tool message has ToolResult.
//
// Several consecutive tool messages are the results of one assistant turn that
// made several tool calls (parallel tool use); an adapter whose provider wants
// them in one message groups them.
type Message struct {
	Role       Role        `json:"role"`
	Text       string      `json:"text,omitempty"`
	ToolCalls  []ToolCall  `json:"tool_calls,omitempty"`
	ToolResult *ToolResult `json:"tool_result,omitempty"`
	// ProviderData is opaque to the agent: on an assistant message it is the
	// Response.ProviderData of the turn it records, copied back unchanged so an
	// adapter can replay what the provider needs verbatim (the Claude adapter's
	// thinking blocks). Only the adapter that produced it reads it. Tool output
	// never goes in it.
	ProviderData json.RawMessage `json:"provider_data,omitempty"`
}

// ToolDef describes a tool to the model.
type ToolDef struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// InputSchema is a JSON Schema for the tool's input object.
	InputSchema json.RawMessage `json:"input_schema"`
}

// Request is one call to the model: the whole conversation so far.
type Request struct {
	System   string
	Messages []Message
	Tools    []ToolDef
	// MaxOutputTokens is how many tokens remain in the case's token budget (input
	// and output are budgeted together), so an adapter can pass it as the
	// provider's output cap. Always positive.
	//
	// It can exceed what one request may ask for: an adapter must clamp it to its
	// own ceiling. The Claude adapter caps it at 16000, a sane ceiling for a
	// non-streaming request (the model's own maximum is 128K, and a long
	// non-streaming request risks HTTP timeouts). A reply that hits the cap is
	// reported as Response.Truncated.
	MaxOutputTokens int
}

// Usage is what a call cost, in tokens. InputTokens counts only input that was
// neither read from nor written to the provider's prompt cache, as Claude
// reports it; Total is everything the model read.
type Usage struct {
	InputTokens      int
	OutputTokens     int
	CacheReadTokens  int
	CacheWriteTokens int
}

// Total is all tokens of the call, cached or not. The case's token budget counts
// it, because the cache changes the price of a token, not the work.
func (u Usage) Total() int {
	return u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

// Refusal is the model declining to answer (Claude's stop_reason "refusal"). The
// agent ends the run as manual triage, audited.
type Refusal struct {
	Category    string
	Explanation string
}

// ModelErrorKind says what to do about a failed model call.
type ModelErrorKind string

// Model error kinds.
const (
	// ModelErrTransient: the provider was rate limiting, overloaded, down or
	// unreachable. The run fails and the record is retried in place.
	ModelErrTransient ModelErrorKind = "transient"
	// ModelErrConfig: the credential, billing or model setting is wrong (401,
	// 402, 403, 404). Not the case's fault: the run fails and the record is
	// retried in place, logged at error level, so no case is wrongly sent to
	// manual triage and the stalled lag alerts; fixing the setting and
	// restarting resumes it.
	ModelErrConfig ModelErrorKind = "config"
	// ModelErrRejected: the provider refused this request itself (400, 413: a
	// request that will never be accepted, such as a conversation over the
	// context window). Retrying cannot help and would stall the partition, so
	// the case becomes needs_manual_triage, audited.
	ModelErrRejected ModelErrorKind = "rejected"
)

// ModelError is a failed model call, classified. Its message never holds
// credentials or request contents.
type ModelError struct {
	Kind ModelErrorKind
	// Status is the HTTP status of the provider's answer, 0 for a connection failure.
	Status  int
	Message string
	Err     error
}

func (e *ModelError) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("model call failed (%s, status %d): %s", e.Kind, e.Status, e.Message)
	}
	return fmt.Sprintf("model call failed (%s): %s", e.Kind, e.Message)
}

func (e *ModelError) Unwrap() error { return e.Err }

// Response is one model turn: either ToolCalls to run (a tool-use turn) or Text
// (the final answer, a JSON recommendation), as the Claude API's stop reasons
// tool_use and end_turn map onto.
type Response struct {
	Text      string
	ToolCalls []ToolCall
	Usage     Usage
	// Model is the model that actually answered, when the provider says (a
	// server-side fallback can answer in place of the requested model). Empty
	// means Model.Name().
	Model string
	// ProviderData is opaque: the agent stores it on the assistant Message it
	// builds from this turn and hands it back unchanged on later requests.
	ProviderData json.RawMessage
	// Truncated means the reply hit the output cap before it finished. Text holds
	// what arrived and ToolCalls is empty: the agent treats it as invalid output.
	Truncated bool
	// Refusal is set when the model declined; Text and ToolCalls are then empty.
	Refusal *Refusal
}

// Model is the provider-neutral seam to a language model. The Claude adapter
// (and any other provider) implements it; tests and CI use the stub and the
// scripted model in this package and never call a live API.
type Model interface {
	// Name identifies the model in recommendations and the audit log.
	Name() string
	// Generate returns the model's next turn for the conversation in req.
	Generate(ctx context.Context, req Request) (Response, error)
}
