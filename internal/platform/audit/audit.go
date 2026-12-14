// Package audit is the write API for the append-only audit log.
//
// The audit log is its own bounded context, but writing to it has to happen in
// the same transaction as the change it records, so the writer lives here in
// platform: a context passes its open transaction (or pool, for a record with no
// accompanying change) to Write and imports nothing from another context. The
// query side (by case, account, actor and time range) is internal/audit. The database role the services run as can INSERT and SELECT
// on audit_log but not UPDATE or DELETE, so history cannot be edited from here
// or anywhere else in the application.
package audit

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/TheJacobRoberts/casefile/internal/platform/authz"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
)

// Action names written by casework, and by the scorer (case.opened,
// case.hit_absorbed).
const (
	ActionCaseOpened       = "case.opened"
	ActionCaseHitAbsorbed  = "case.hit_absorbed"
	ActionPermissionDenied = "permission.denied"
	ActionCaseAssigned     = "case.assigned"
	ActionCaseReassigned   = "case.reassigned"
	ActionCaseCommented    = "case.commented"
	ActionCaseClosed       = "case.closed"
	ActionCaseReopened     = "case.reopened"
	ActionRequested        = "action.requested"
	ActionApproved         = "action.approved"
	ActionRejected         = "action.rejected"
	ActionExecuted         = "action.executed"

	// ActionRecommendationWritten is the triage agent storing its advice;
	// ActionAgentToolCalled is one of its tool calls (input, output, model name
	// and prompt version in After).
	ActionRecommendationWritten = "recommendation.written"
	ActionAgentToolCalled       = "agent.tool_called"

	// ActionAgentRequest is one HTTP request made with an agent credential,
	// written by the backoffice itself (method, path, status, response size and
	// hash, and the correlation headers the agent sent). ActionAgentGuardrailPrefix
	// plus an event name (retry, invalid_output, unknown_evidence, limit_exceeded,
	// manual_triage, tool_refused) is a guardrail outcome the agent reports.
	ActionAgentRequest         = "agent.request"
	ActionAgentGuardrailPrefix = "agent.guardrail."
)

// Entry is one audit record. Before and After are marshalled to JSON; nil means
// no value (SQL NULL). The time is set by the database.
type Entry struct {
	Actor     string
	ActorKind authz.ActorKind
	Action    string
	// Target is what the action was about, such as "case:<uuid>".
	Target string
	Before any
	After  any
	// CaseID and AccountID, when set, are what the audit query API filters on. A
	// writer sets them whenever the entry is about a case or an account (including
	// the denial of such a request); uuid.Nil and "" mean none.
	CaseID    uuid.UUID
	AccountID string
}

// ForCase returns e marked as being about a case and the case's account.
func (e Entry) ForCase(caseID uuid.UUID, accountID string) Entry {
	e.CaseID, e.AccountID = caseID, accountID
	return e
}

// CaseTarget returns the Target string for a case ID.
func CaseTarget(id string) string { return "case:" + id }

// ActionTarget returns the Target string for an action ID.
func ActionTarget(id string) string { return "action:" + id }

// Denial builds the entry for a refused request: who tried which operation on
// what, and why it was refused. attempted describes the request (for example the
// assignee asked for) and is stored in After.
func Denial(actor authz.Actor, op authz.Operation, target, reason string, attempted map[string]any) Entry {
	after := map[string]any{"operation": string(op), "reason": reason}
	for k, v := range attempted {
		// "operation" and "reason" are the denial's own. A caller's value under
		// either name (a decision's reason) is kept as attempted_<name>, not
		// allowed to overwrite them.
		if _, taken := after[k]; taken {
			k = "attempted_" + k
		}
		after[k] = v
	}
	return Entry{Actor: actor.ID, ActorKind: actor.Kind, Action: ActionPermissionDenied, Target: target, After: after}
}

// Write appends e to the audit log using db, which should be the caller's
// transaction when the entry records a change made in it.
func Write(ctx context.Context, db sqlc.DBTX, e Entry) error {
	before, err := marshal(e.Before)
	if err != nil {
		return err
	}
	after, err := marshal(e.After)
	if err != nil {
		return err
	}
	p := sqlc.InsertAuditEntryParams{
		TenantID: tenant.NorthwindPay, Actor: e.Actor, ActorKind: string(e.ActorKind),
		Action: e.Action, Target: e.Target, Before: before, After: after,
	}
	if e.CaseID != uuid.Nil {
		p.CaseID = uuid.NullUUID{UUID: e.CaseID, Valid: true}
	}
	if e.AccountID != "" {
		p.AccountID = &e.AccountID
	}
	err = sqlc.New(db).InsertAuditEntry(ctx, p)
	if err != nil {
		return fmt.Errorf("write audit entry %s: %w", e.Action, err)
	}
	return nil
}

func marshal(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal audit value: %w", err)
	}
	return b, nil
}
