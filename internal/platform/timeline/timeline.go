// Package timeline is the write API for a case's timeline (the case_events
// table). Like audit, it takes the caller's open transaction so the entry
// commits with the change it records, and contexts share no internals.
package timeline

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
)

// Event types.
const (
	TypeCreated    = "created"
	TypeRuleHit    = "rule_hit"
	TypeAssigned   = "assigned"
	TypeReassigned = "reassigned"
	TypeCommented  = "commented"
	TypeClosed     = "closed"
	TypeReopened   = "reopened"

	TypeActionRequested = "action_requested"
	TypeActionApproved  = "action_approved"
	TypeActionRejected  = "action_rejected"
	TypeActionExecuted  = "action_executed"

	// TypeRecommendation is the triage agent's advice, never a decision.
	TypeRecommendation = "recommendation"
)

// SystemActor is the actor recorded for entries the scorer writes.
const SystemActor = "scorer"

// Add appends an entry to the case's timeline using db, which should be the
// transaction that changes the case, after the case row has been locked or
// written (that lock is what keeps a case's entries in commit order).
func Add(ctx context.Context, db sqlc.DBTX, tenantID string, caseID uuid.UUID, typ, actor string, payload map[string]any) error {
	if payload == nil {
		payload = map[string]any{}
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal timeline payload: %w", err)
	}
	if err := sqlc.New(db).InsertCaseEvent(ctx, sqlc.InsertCaseEventParams{
		TenantID: tenantID, CaseID: caseID, Type: typ, Actor: actor, Payload: b,
	}); err != nil {
		return fmt.Errorf("write timeline entry %s: %w", typ, err)
	}
	return nil
}
