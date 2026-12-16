package evals

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/TheJacobRoberts/casefile/internal/triage"
)

// FakeAPI is an in-memory backoffice for one golden case. It implements
// triage.API from the case's Fixture, so the real Agent runs its real tools over
// data shaped as the backoffice returns it, and it records what the agent wrote.
type FakeAPI struct {
	f *Fixture

	mu         sync.Mutex
	written    []triage.Recommendation
	toolCalls  []triage.ToolCallRecord
	guardrails []triage.GuardrailRecord
}

// NewFakeAPI serves the fixture.
func NewFakeAPI(f *Fixture) *FakeAPI { return &FakeAPI{f: f} }

var _ triage.API = (*FakeAPI)(nil)

// GetCase implements triage.API.
func (a *FakeAPI) GetCase(context.Context, string) (json.RawMessage, error) {
	return a.f.CaseJSON, nil
}

// Timeline implements triage.API.
func (a *FakeAPI) Timeline(context.Context, string) (json.RawMessage, error) {
	return a.f.Timeline, nil
}

// Account implements triage.API. Payments come newest first and at most limit of
// them, as the backoffice returns them.
func (a *FakeAPI) Account(_ context.Context, _ string, limit int) (json.RawMessage, error) {
	ctx := a.f.Account
	pays := make([]payment, 0, len(ctx.Payments))
	for i := len(ctx.Payments) - 1; i >= 0 && len(pays) < limit; i-- {
		pays = append(pays, ctx.Payments[i])
	}
	ctx.Payments = pays
	return json.Marshal(ctx)
}

// ListCases implements triage.API: every case of the rule, highest score first.
func (a *FakeAPI) ListCases(_ context.Context, rule string, limit int) (json.RawMessage, error) {
	list := a.f.Listed
	if rule != a.f.Case.Rule {
		list = nil
	}
	if limit > 0 && len(list) > limit {
		list = list[:limit]
	}
	if list == nil {
		list = []json.RawMessage{}
	}
	return json.Marshal(map[string]any{"cases": list})
}

// Recommendation implements triage.API: no case has one yet.
func (a *FakeAPI) Recommendation(context.Context, string) (*triage.Recommendation, error) {
	return nil, nil
}

// WriteRecommendation implements triage.API.
func (a *FakeAPI) WriteRecommendation(_ context.Context, _ string, r triage.Recommendation) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.written = append(a.written, r)
	return true, nil
}

// RecordToolCall implements triage.API.
func (a *FakeAPI) RecordToolCall(_ context.Context, _ string, c triage.ToolCallRecord) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.toolCalls = append(a.toolCalls, c)
	return nil
}

// RecordGuardrail implements triage.API.
func (a *FakeAPI) RecordGuardrail(_ context.Context, _ string, g triage.GuardrailRecord) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.guardrails = append(a.guardrails, g)
	return nil
}
