package audit_test

import (
	"testing"

	"github.com/TheJacobRoberts/casefile/internal/platform/audit"
	"github.com/TheJacobRoberts/casefile/internal/platform/authz"
)

// A caller's own "reason" (an approve's decision reason) must not replace the
// reason the request was refused for.
func TestDenialKeepsItsReasonWhenTheAttemptHasOne(t *testing.T) {
	actor := authz.Actor{ID: "lead-1", Kind: authz.KindHuman, Role: authz.RoleLead}
	e := audit.Denial(actor, authz.OpApprove, "case:1", "may not approve own request",
		map[string]any{"reason": "looks fine", "operation": "x", "action_id": "a1"})
	after := e.After.(map[string]any)
	want := map[string]any{
		"operation": "approve", "reason": "may not approve own request",
		"attempted_reason": "looks fine", "attempted_operation": "x", "action_id": "a1",
	}
	if len(after) != len(want) {
		t.Fatalf("after = %v, want %v", after, want)
	}
	for k, v := range want {
		if after[k] != v {
			t.Errorf("after[%q] = %v, want %v", k, after[k], v)
		}
	}
}
