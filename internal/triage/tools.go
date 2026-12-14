package triage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// The four tool names. This is the whole toolset: all four only read, and there
// is deliberately no way to register another.
const (
	ToolGetCase           = "get_case"
	ToolGetAccountHistory = "get_account_history"
	ToolGetDeviceGraph    = "get_device_graph"
	ToolGetSimilarCases   = "get_similar_cases"
)

// Tool-output sizes.
const (
	defaultHistoryLimit = 20
	maxHistoryLimit     = 50
	defaultSimilarLimit = 10
	maxSimilarLimit     = 25
	// similarScan is how many of the rule's cases are read to find the similar ones.
	similarScan = 200
)

// errToolInput is a problem with the model's tool input. It is returned to the
// model as an error result so it can correct itself, unlike a backoffice failure,
// which aborts the run.
var errToolInput = errors.New("invalid tool input")

// toolInput is the input every tool takes.
type toolInput struct {
	CaseID string `json:"case_id"`
	Limit  int    `json:"limit"`
}

// Tools returns the toolset's definitions, as sent to the model.
func Tools() []ToolDef {
	schema := func(withLimit bool) json.RawMessage {
		props := `"case_id":{"type":"string","description":"The ID of the case being triaged."}`
		if withLimit {
			props += `,"limit":{"type":"integer","minimum":1,"description":"Maximum number of items to return."}`
		}
		return json.RawMessage(`{"type":"object","properties":{` + props + `},"required":["case_id"],"additionalProperties":false}`)
	}
	return []ToolDef{
		{Name: ToolGetCase, InputSchema: schema(false),
			Description: "Read the case: its rule, score, status, assignee and timeline of events (rule hits, comments, actions). Read-only."},
		{Name: ToolGetAccountHistory, InputSchema: schema(true),
			Description: "Read the case account's status and its most recent payments, newest first, each with an event_id. Read-only."},
		{Name: ToolGetDeviceGraph, InputSchema: schema(false),
			Description: "Read the devices the case account has paid from and the other accounts that paid from the same devices. Read-only."},
		{Name: ToolGetSimilarCases, InputSchema: schema(true),
			Description: "Read other cases opened by the same rule, with their status and resolution (fraud or legitimate) when closed. Read-only."},
	}
}

// runTool runs one tool for the case being triaged and returns its JSON output.
// It returns an error wrapping errToolInput for a bad call (reported to the model
// as an error result) and any other error for a backoffice failure (the run is
// aborted and retried later).
func runTool(ctx context.Context, api API, caseID string, call ToolCall) (json.RawMessage, error) {
	var in toolInput
	if len(call.Input) > 0 {
		if err := json.Unmarshal(call.Input, &in); err != nil {
			return nil, fmt.Errorf("%w: %w", errToolInput, err)
		}
	}
	// The agent works one case: a tool never reads another, so what is audited
	// against the case is what the model saw for it.
	if in.CaseID != caseID {
		return nil, fmt.Errorf("%w: case_id must be %q", errToolInput, caseID)
	}
	switch call.Name {
	case ToolGetCase:
		return getCase(ctx, api, caseID)
	case ToolGetAccountHistory:
		return accountHistory(ctx, api, caseID, clamp(in.Limit, defaultHistoryLimit, maxHistoryLimit))
	case ToolGetDeviceGraph:
		return deviceGraph(ctx, api, caseID)
	case ToolGetSimilarCases:
		return similarCases(ctx, api, caseID, clamp(in.Limit, defaultSimilarLimit, maxSimilarLimit))
	default:
		return nil, fmt.Errorf("%w: unknown tool %q", errToolInput, call.Name)
	}
}

func clamp(n, def, hi int) int {
	switch {
	case n <= 0:
		return def
	case n > hi:
		return hi
	}
	return n
}

func getCase(ctx context.Context, api API, id string) (json.RawMessage, error) {
	c, err := api.GetCase(ctx, id)
	if err != nil {
		return nil, err
	}
	tl, err := api.Timeline(ctx, id)
	if err != nil {
		return nil, err
	}
	var events struct {
		Events json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(tl, &events); err != nil {
		return nil, fmt.Errorf("decode timeline: %w", err)
	}
	return json.Marshal(map[string]json.RawMessage{"case": c, "timeline": events.Events})
}

// accountView is the part of the account context a tool passes on.
type accountView struct {
	AccountID      string          `json:"account_id"`
	Status         string          `json:"status"`
	Payments       json.RawMessage `json:"payments"`
	Devices        json.RawMessage `json:"devices"`
	LinkedAccounts json.RawMessage `json:"linked_accounts"`
}

func accountHistory(ctx context.Context, api API, id string, limit int) (json.RawMessage, error) {
	b, err := api.Account(ctx, id, limit)
	if err != nil {
		return nil, err
	}
	var a accountView
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, fmt.Errorf("decode account: %w", err)
	}
	return json.Marshal(map[string]any{"account_id": a.AccountID, "status": a.Status, "payments": a.Payments})
}

func deviceGraph(ctx context.Context, api API, id string) (json.RawMessage, error) {
	// A device graph needs no payments; ask for one, the cheapest valid limit.
	b, err := api.Account(ctx, id, 1)
	if err != nil {
		return nil, err
	}
	var a accountView
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, fmt.Errorf("decode account: %w", err)
	}
	return json.Marshal(map[string]any{"account_id": a.AccountID, "devices": a.Devices, "linked_accounts": a.LinkedAccounts})
}

// caseView is the part of a case a tool reads.
type caseView struct {
	ID         string  `json:"id"`
	AccountID  string  `json:"account_id"`
	Rule       string  `json:"rule"`
	Score      int     `json:"score"`
	Status     string  `json:"status"`
	Resolution *string `json:"resolution"`
	CreatedAt  string  `json:"created_at"`
}

// similarCase is one entry of get_similar_cases.
type similarCase struct {
	caseView
	SameAccount bool `json:"same_account"`
}

func similarCases(ctx context.Context, api API, id string, limit int) (json.RawMessage, error) {
	b, err := api.GetCase(ctx, id)
	if err != nil {
		return nil, err
	}
	var self caseView
	if err := json.Unmarshal(b, &self); err != nil {
		return nil, fmt.Errorf("decode case: %w", err)
	}
	b, err = api.ListCases(ctx, self.Rule, similarScan)
	if err != nil {
		return nil, err
	}
	var list struct {
		Cases []caseView `json:"cases"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("decode cases: %w", err)
	}
	// Same-account cases first, then cases with an outcome; the list is already
	// highest score first.
	out := []similarCase{}
	add := func(wantSame bool) {
		for _, c := range list.Cases {
			if c.ID == id || len(out) >= limit {
				continue
			}
			same := c.AccountID == self.AccountID
			if same == wantSame && (same || c.Resolution != nil) {
				out = append(out, similarCase{caseView: c, SameAccount: same})
			}
		}
	}
	add(true)
	add(false)
	return json.Marshal(map[string]any{"rule": self.Rule, "similar_cases": out})
}
