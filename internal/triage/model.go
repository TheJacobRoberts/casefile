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
)

// PromptVersion names the system prompt and the tool descriptions in force. It is
// stored with every recommendation and every audited tool call, so changing
// either means changing this.
const PromptVersion = "triage-v2"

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
type Message struct {
	Role       Role        `json:"role"`
	Text       string      `json:"text,omitempty"`
	ToolCalls  []ToolCall  `json:"tool_calls,omitempty"`
	ToolResult *ToolResult `json:"tool_result,omitempty"`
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
	MaxOutputTokens int
}

// Usage is what a call cost, in tokens.
type Usage struct {
	InputTokens  int
	OutputTokens int
}

// Response is one model turn: either ToolCalls to run (a tool-use turn) or Text
// (the final answer, a JSON recommendation), as the Claude API's stop reasons
// tool_use and end_turn map onto.
type Response struct {
	Text      string
	ToolCalls []ToolCall
	Usage     Usage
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
