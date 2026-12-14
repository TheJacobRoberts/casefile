package casework

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/TheJacobRoberts/casefile/internal/platform/audit"
	"github.com/TheJacobRoberts/casefile/internal/platform/authz"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/timeline"
)

// Verdicts a recommendation can carry. needs_manual_triage is what the agent
// writes when it could not produce advice.
const (
	VerdictFraud             = "fraud"
	VerdictLegitimate        = "legitimate"
	VerdictNeedsManualTriage = "needs_manual_triage"
)

// Limits on what the agent may store.
const (
	MaxReasoningLength   = 4000
	MaxEvidenceIDs       = 50
	MaxEvidenceIDLength  = 200
	maxLabelLength       = 100
	maxToolCallBodyBytes = 1 << 20
)

// AgentTools are the tools an agent may report calling: the four read-only ones.
// The backoffice refuses to audit any other name, so a write tool cannot hide
// behind the audit endpoint.
var AgentTools = []string{"get_case", "get_account_history", "get_device_graph", "get_similar_cases"}

// Errors returned by Recommendations.
var (
	ErrInvalidRecommendation = errors.New("invalid recommendation")
	ErrInvalidToolCall       = errors.New("invalid tool call record")
	ErrInvalidGuardrail      = errors.New("invalid guardrail event")
)

// GuardrailEvents are the guardrail outcomes the agent may report. The backoffice
// refuses any other name, so the audit action (agent.guardrail.<event>) comes
// from a closed set.
var GuardrailEvents = []string{"invalid_output", "unknown_evidence", "retry", "limit_exceeded", "manual_triage", "tool_refused"}

const maxGuardrailBodyBytes = 64 << 10

// Recommendation is the triage agent's advice on a case, as the API returns it.
// It is advice: it never changes the case or the account.
type Recommendation struct {
	ID            string    `json:"id"`
	CaseID        string    `json:"case_id"`
	Verdict       string    `json:"verdict"`
	Confidence    float64   `json:"confidence"`
	Reasoning     string    `json:"reasoning"`
	EvidenceIDs   []string  `json:"evidence_ids"`
	Model         string    `json:"model"`
	PromptVersion string    `json:"prompt_version"`
	CreatedBy     string    `json:"created_by"`
	CreatedAt     time.Time `json:"created_at"`
}

// RecommendationInput is what the agent submits. Who wrote it and when come from
// the credential and the database, not from the body.
type RecommendationInput struct {
	Verdict       string   `json:"verdict"`
	Confidence    float64  `json:"confidence"`
	Reasoning     string   `json:"reasoning"`
	EvidenceIDs   []string `json:"evidence_ids"`
	Model         string   `json:"model"`
	PromptVersion string   `json:"prompt_version"`
}

// ToolCallRecord is one agent tool call to be audited.
type ToolCallRecord struct {
	Tool          string          `json:"tool"`
	Input         json.RawMessage `json:"input"`
	Output        json.RawMessage `json:"output"`
	IsError       bool            `json:"is_error"`
	Model         string          `json:"model"`
	PromptVersion string          `json:"prompt_version"`
	// ToolCallID is the model's ID for the call (optional). The agent also sends
	// it as X-Tool-Call-Id, so this entry and the request audit entry can be joined.
	ToolCallID string `json:"tool_call_id,omitempty"`
}

// GuardrailRecord is one guardrail outcome the agent reports: what the guardrail
// did, with a detail object (which limit, which evidence IDs were unknown, and so on).
type GuardrailRecord struct {
	Event         string          `json:"event"`
	Detail        json.RawMessage `json:"detail"`
	Model         string          `json:"model"`
	PromptVersion string          `json:"prompt_version"`
}

// Recommendations stores and reads the agent's advice. WriteRecommendation and RecordToolCall
// follow the Actions contract: lock the case (ErrNotFound if absent), run the
// permission check (write_recommendation) and audit a denial before any write.
type Recommendations interface {
	// WriteRecommendation stores the case's recommendation. At most one exists per case: if one
	// does, nothing is written and the existing one is returned with created false
	// (a redelivered case event).
	WriteRecommendation(ctx context.Context, actor authz.Actor, caseID uuid.UUID, in RecommendationInput) (rec Recommendation, created bool, err error)
	// GetRecommendation returns the case's recommendation, or nil if it has none.
	// ErrNotFound for an unknown case.
	GetRecommendation(ctx context.Context, caseID uuid.UUID) (*Recommendation, error)
	// RecordToolCall audits one tool call as an agent entry.
	RecordToolCall(ctx context.Context, actor authz.Actor, caseID uuid.UUID, c ToolCallRecord) error
	// RecordGuardrail audits one guardrail outcome as an agent entry.
	RecordGuardrail(ctx context.Context, actor authz.Actor, caseID uuid.UUID, g GuardrailRecord) error
}

func toRecommendation(r sqlc.Recommendation) Recommendation {
	ids := []string{}
	_ = json.Unmarshal(r.EvidenceIds, &ids)
	return Recommendation{
		ID: r.ID.String(), CaseID: r.CaseID.String(), Verdict: r.Verdict, Confidence: r.Confidence, Reasoning: r.Reasoning,
		EvidenceIDs: ids, Model: r.Model, PromptVersion: r.PromptVersion, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt.Time,
	}
}

func (in RecommendationInput) validate() error {
	if in.Verdict != VerdictFraud && in.Verdict != VerdictLegitimate && in.Verdict != VerdictNeedsManualTriage {
		return errors.New(`verdict must be "fraud", "legitimate" or "needs_manual_triage"`)
	}
	if !(in.Confidence >= 0 && in.Confidence <= 1) {
		return errors.New("confidence must be between 0 and 1")
	}
	if r := strings.TrimSpace(in.Reasoning); r == "" || utf8.RuneCountInString(r) > MaxReasoningLength {
		return errors.New("reasoning is required and at most 4000 characters")
	}
	if len(in.EvidenceIDs) > MaxEvidenceIDs {
		return errors.New("at most 50 evidence ids")
	}
	for _, id := range in.EvidenceIDs {
		if id == "" || utf8.RuneCountInString(id) > MaxEvidenceIDLength {
			return errors.New("evidence ids must be 1 to 200 characters")
		}
	}
	for _, s := range []string{in.Model, in.PromptVersion} {
		if s == "" || utf8.RuneCountInString(s) > maxLabelLength {
			return errors.New("model and prompt_version are required, at most 100 characters")
		}
	}
	return nil
}

// WriteRecommendation implements Recommendations. The recommendation, its audit entry and its
// timeline entry commit together; a duplicate writes none of them.
func (r *PostgresStore) WriteRecommendation(ctx context.Context, actor authz.Actor, caseID uuid.UUID, in RecommendationInput) (Recommendation, bool, error) {
	var out Recommendation
	created := false
	err := r.act(ctx, actor, caseID, authz.OpWriteRecommendation, map[string]any{"action": "write_recommendation"}, func(tx pgx.Tx, row sqlc.Case) error {
		if err := in.validate(); err != nil {
			return errors.Join(ErrInvalidRecommendation, err)
		}
		in.Reasoning = strings.TrimSpace(in.Reasoning)
		if in.EvidenceIDs == nil {
			in.EvidenceIDs = []string{}
		}
		ids, err := json.Marshal(in.EvidenceIDs)
		if err != nil {
			return err
		}
		q := sqlc.New(tx)
		rec, err := q.InsertRecommendation(ctx, sqlc.InsertRecommendationParams{
			TenantID: tenant.NorthwindPay, CaseID: caseID, Verdict: in.Verdict, Confidence: in.Confidence, Reasoning: in.Reasoning,
			EvidenceIds: ids, Model: in.Model, PromptVersion: in.PromptVersion, CreatedBy: actor.ID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			existing, err := q.GetRecommendationForCase(ctx, sqlc.GetRecommendationForCaseParams{TenantID: tenant.NorthwindPay, CaseID: caseID})
			out = toRecommendation(existing)
			return err
		}
		if err != nil {
			return err
		}
		out, created = toRecommendation(rec), true
		if err := audit.Write(ctx, tx, audit.Entry{
			Actor: actor.ID, ActorKind: actor.Kind, Action: audit.ActionRecommendationWritten, Target: audit.CaseTarget(caseID.String()),
			After: map[string]any{
				"recommendation_id": out.ID, "verdict": out.Verdict, "confidence": out.Confidence, "evidence_ids": out.EvidenceIDs,
				"model": out.Model, "prompt_version": out.PromptVersion,
			},
		}.ForCase(caseID, row.AccountID)); err != nil {
			return err
		}
		return timeline.Add(ctx, tx, tenant.NorthwindPay, caseID, timeline.TypeRecommendation, actor.ID, map[string]any{
			"recommendation_id": out.ID, "verdict": out.Verdict, "confidence": out.Confidence, "reasoning": out.Reasoning,
			"evidence_ids": out.EvidenceIDs, "model": out.Model, "prompt_version": out.PromptVersion,
		})
	})
	return out, created, err
}

// GetRecommendation implements Recommendations.
func (r *PostgresStore) GetRecommendation(ctx context.Context, caseID uuid.UUID) (*Recommendation, error) {
	q := sqlc.New(r.pool)
	if _, err := q.GetCase(ctx, sqlc.GetCaseParams{TenantID: tenant.NorthwindPay, ID: caseID}); errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	rec, err := q.GetRecommendationForCase(ctx, sqlc.GetRecommendationForCaseParams{TenantID: tenant.NorthwindPay, CaseID: caseID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil //nolint:nilnil // no recommendation yet is a normal answer
	}
	if err != nil {
		return nil, err
	}
	out := toRecommendation(rec)
	return &out, nil
}

// RecordToolCall implements Recommendations. It writes an audit entry and
// nothing else: the case is not changed.
func (r *PostgresStore) RecordToolCall(ctx context.Context, actor authz.Actor, caseID uuid.UUID, c ToolCallRecord) error {
	// Only an audit row is written, so the case is pinned with FOR KEY SHARE and
	// not locked against the scorer and other writers.
	return r.actLocked(ctx, true, actor, caseID, authz.OpWriteRecommendation, map[string]any{"action": "record_tool_call", "tool": c.Tool}, nil, func(tx pgx.Tx, row sqlc.Case) error {
		if !slices.Contains(AgentTools, c.Tool) {
			return errors.Join(ErrInvalidToolCall, errors.New("tool must be one of "+strings.Join(AgentTools, ", ")))
		}
		if !json.Valid(c.Input) || !json.Valid(c.Output) {
			return errors.Join(ErrInvalidToolCall, errors.New("input and output must be JSON"))
		}
		if c.Model == "" || c.PromptVersion == "" {
			return errors.Join(ErrInvalidToolCall, errors.New("model and prompt_version are required"))
		}
		return audit.Write(ctx, tx, audit.Entry{
			Actor: actor.ID, ActorKind: actor.Kind, Action: audit.ActionAgentToolCalled, Target: audit.CaseTarget(caseID.String()),
			After: map[string]any{
				"tool": c.Tool, "input": c.Input, "output": c.Output, "is_error": c.IsError,
				"model": c.Model, "prompt_version": c.PromptVersion, "tool_call_id": nilIfEmpty(c.ToolCallID),
			},
		}.ForCase(caseID, row.AccountID))
	})
}

// RecordGuardrail implements Recommendations. Like RecordToolCall it writes only
// an audit entry, under the credential's own identity (actor kind agent).
func (r *PostgresStore) RecordGuardrail(ctx context.Context, actor authz.Actor, caseID uuid.UUID, g GuardrailRecord) error {
	return r.actLocked(ctx, true, actor, caseID, authz.OpWriteRecommendation, map[string]any{"action": "record_guardrail", "event": g.Event}, nil, func(tx pgx.Tx, row sqlc.Case) error {
		if !slices.Contains(GuardrailEvents, g.Event) {
			return errors.Join(ErrInvalidGuardrail, errors.New("event must be one of "+strings.Join(GuardrailEvents, ", ")))
		}
		var detail map[string]any
		if err := json.Unmarshal(g.Detail, &detail); err != nil || detail == nil {
			return errors.Join(ErrInvalidGuardrail, errors.New("detail must be a JSON object"))
		}
		if g.Model == "" || g.PromptVersion == "" {
			return errors.Join(ErrInvalidGuardrail, errors.New("model and prompt_version are required"))
		}
		return audit.Write(ctx, tx, audit.Entry{
			Actor: actor.ID, ActorKind: actor.Kind, Action: audit.ActionAgentGuardrailPrefix + g.Event, Target: audit.CaseTarget(caseID.String()),
			After: map[string]any{"detail": detail, "model": g.Model, "prompt_version": g.PromptVersion},
		}.ForCase(caseID, row.AccountID))
	})
}

// --- HTTP ---

func (a *api) writeRecommendationError(ctx context.Context, w http.ResponseWriter, what string, err error) {
	if errors.Is(err, ErrInvalidRecommendation) || errors.Is(err, ErrInvalidToolCall) || errors.Is(err, ErrInvalidGuardrail) {
		// The joined error's last part is the specific message.
		msg := err.Error()
		if i := strings.LastIndex(msg, "\n"); i >= 0 {
			msg = msg[i+1:]
		}
		writeError(w, http.StatusUnprocessableEntity, msg)
		return
	}
	a.writeActionError(ctx, w, what, err)
}

// getRecommendation serves GET /v1/cases/{id}/recommendation:
// {"recommendation": null} until the agent has written one.
func (a *api) getRecommendation(w http.ResponseWriter, r *http.Request, _ authz.Actor) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	rec, err := a.Recs.GetRecommendation(r.Context(), id)
	if err != nil {
		a.writeRecommendationError(r.Context(), w, "get recommendation", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"recommendation": rec})
}

// postRecommendation serves POST /v1/cases/{id}/recommendation: 201 and the
// recommendation, or 200 and the existing one when the case already has one.
// Only the triage agent may call it (write_recommendation).
func (a *api) postRecommendation(w http.ResponseWriter, r *http.Request, actor authz.Actor) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var in RecommendationInput
	if !decodeBody(w, r, &in, false) {
		writeError(w, http.StatusBadRequest, `body must be {"verdict", "confidence", "reasoning", "evidence_ids", "model", "prompt_version"}`)
		return
	}
	rec, created, err := a.Recs.WriteRecommendation(r.Context(), actor, id, in)
	if err != nil {
		a.writeRecommendationError(r.Context(), w, "write recommendation", err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, rec)
}

// postToolCall serves POST /v1/cases/{id}/tool-calls: the agent reports a tool
// call it made so it is audited with actor kind agent. 201 with no body content
// beyond {"recorded": true}.
func (a *api) postToolCall(w http.ResponseWriter, r *http.Request, actor authz.Actor) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var c ToolCallRecord
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxToolCallBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		writeError(w, http.StatusBadRequest, `body must be {"tool", "input", "output", "is_error", "model", "prompt_version"}`)
		return
	}
	if err := a.Recs.RecordToolCall(r.Context(), actor, id, c); err != nil {
		a.writeRecommendationError(r.Context(), w, "record tool call", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]bool{"recorded": true})
}

// postGuardrail serves POST /v1/cases/{id}/guardrail-events: the agent reports a
// guardrail outcome (an invalid answer, a retry, a limit hit, a forced manual
// triage) so it is audited. 201 and {"recorded": true}.
func (a *api) postGuardrail(w http.ResponseWriter, r *http.Request, actor authz.Actor) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var g GuardrailRecord
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxGuardrailBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		writeError(w, http.StatusBadRequest, `body must be {"event", "detail", "model", "prompt_version"}`)
		return
	}
	if err := a.Recs.RecordGuardrail(r.Context(), actor, id, g); err != nil {
		a.writeRecommendationError(r.Context(), w, "record guardrail", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]bool{"recorded": true})
}
