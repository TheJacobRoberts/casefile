package authz

import "testing"

func TestCheckRolePermissions(t *testing.T) {
	const (
		analyst = RoleAnalyst
		lead    = RoleLead
		admin   = RoleAdmin
	)
	// want lists the roles allowed each operation, with a plain target.
	want := map[Operation][]Role{
		OpViewCase:            {analyst, lead, admin},
		OpAssign:              {analyst, lead, admin},
		OpReassign:            {lead, admin},
		OpComment:             {analyst, lead, admin},
		OpClose:               {analyst, lead, admin},
		OpReopen:              {analyst, lead, admin},
		OpRequestAction:       {analyst, lead, admin},
		OpApprove:             {lead, admin},
		OpReject:              {lead, admin},
		OpReadAudit:           {lead, admin},
		OpManageUsers:         {admin},
		OpWriteRecommendation: nil, // never a human
	}
	if len(want) != len(Operations) {
		t.Fatalf("table covers %d operations, Operations has %d", len(want), len(Operations))
	}
	for _, op := range Operations {
		allowed, ok := want[op]
		if !ok {
			t.Fatalf("operation %s missing from the table", op)
		}
		for _, role := range []Role{analyst, lead, admin} {
			a := Actor{ID: "u1", Kind: KindHuman, Role: role}
			target := Target{NewAssignee: "u1", RequestedBy: "someone-else"}
			got := Check(a, op, target)
			wantAllowed := false
			for _, r := range allowed {
				wantAllowed = wantAllowed || r == role
			}
			if got.Allowed != wantAllowed {
				t.Errorf("%s %s: allowed=%v (%s), want %v", role, op, got.Allowed, got.Reason, wantAllowed)
			}
			if !got.Allowed && got.Reason == "" {
				t.Errorf("%s %s: denied without a reason", role, op)
			}
		}
	}
}

func TestCheckServiceIdentities(t *testing.T) {
	allowedOps := map[ActorKind]map[Operation]bool{
		KindAgent:  {OpViewCase: true, OpWriteRecommendation: true},
		KindSystem: {OpViewCase: true},
	}
	for kind, ok := range allowedOps {
		for _, op := range Operations {
			got := Check(Actor{ID: "svc", Kind: kind, Role: RoleService}, op, Target{NewAssignee: "svc"})
			if got.Allowed != ok[op] {
				t.Errorf("%s %s: allowed=%v, want %v", kind, op, got.Allowed, ok[op])
			}
		}
	}
	// A service identity is refused even if it somehow carries a human role.
	for _, op := range []Operation{OpAssign, OpApprove, OpReject, OpRequestAction, OpClose, OpManageUsers} {
		if Check(Actor{ID: "svc", Kind: KindAgent, Role: RoleAdmin}, op, Target{NewAssignee: "svc"}).Allowed {
			t.Errorf("agent with admin role allowed %s", op)
		}
	}
}

func TestCheckTargets(t *testing.T) {
	tests := []struct {
		name   string
		actor  Actor
		op     Operation
		target Target
		want   bool
	}{
		{"analyst self-assigns unassigned case", Actor{"a1", KindHuman, RoleAnalyst}, OpAssign, Target{NewAssignee: "a1"}, true},
		{"analyst re-assigns own case to self", Actor{"a1", KindHuman, RoleAnalyst}, OpAssign, Target{CaseAssignee: "a1", NewAssignee: "a1"}, true},
		{"second analyst cannot take assigned case", Actor{"a2", KindHuman, RoleAnalyst}, OpAssign, Target{CaseAssignee: "a1", NewAssignee: "a2"}, false},
		{"analyst cannot assign to someone else via assign", Actor{"a1", KindHuman, RoleAnalyst}, OpAssign, Target{NewAssignee: "a2"}, false},
		{"lead takes an assigned case", Actor{"l1", KindHuman, RoleLead}, OpAssign, Target{CaseAssignee: "a1", NewAssignee: "l1"}, true},
		{"lead cannot assign to someone else via assign", Actor{"l1", KindHuman, RoleLead}, OpAssign, Target{NewAssignee: "a1"}, false},
		{"lead reassigns", Actor{"l1", KindHuman, RoleLead}, OpReassign, Target{CaseAssignee: "a1", NewAssignee: "a2"}, true},
		{"analyst cannot reassign", Actor{"a1", KindHuman, RoleAnalyst}, OpReassign, Target{CaseAssignee: "a1", NewAssignee: "a2"}, false},
		{"lead approves another's request", Actor{"l1", KindHuman, RoleLead}, OpApprove, Target{RequestedBy: "a1"}, true},
		{"lead cannot approve own request", Actor{"l1", KindHuman, RoleLead}, OpApprove, Target{RequestedBy: "l1"}, false},
		{"admin cannot approve own request", Actor{"x1", KindHuman, RoleAdmin}, OpApprove, Target{RequestedBy: "x1"}, false},
		{"lead may reject own request", Actor{"l1", KindHuman, RoleLead}, OpReject, Target{RequestedBy: "l1"}, true},
		{"lead cannot approve with no requester", Actor{"l1", KindHuman, RoleLead}, OpApprove, Target{}, false},
		{"admin cannot approve with no requester", Actor{"x1", KindHuman, RoleAdmin}, OpApprove, Target{}, false},
		{"lead cannot reject with no requester", Actor{"l1", KindHuman, RoleLead}, OpReject, Target{}, false},
		{"lead rejects another's request", Actor{"l1", KindHuman, RoleLead}, OpReject, Target{RequestedBy: "a1"}, true},
		{"unknown role", Actor{"u", KindHuman, "root"}, OpViewCase, Target{}, false},
		{"unknown kind", Actor{"u", "robot", RoleAdmin}, OpViewCase, Target{}, false},
		{"unknown operation", Actor{"u", KindHuman, RoleAdmin}, "delete_everything", Target{}, false},
	}
	for _, tt := range tests {
		if got := Check(tt.actor, tt.op, tt.target); got.Allowed != tt.want {
			t.Errorf("%s: allowed=%v (%s), want %v", tt.name, got.Allowed, got.Reason, tt.want)
		}
	}
}
