// Package authz is the permission check. Check is one pure function of the
// actor, the operation and the target that returns allow or deny; every
// backoffice endpoint calls it and every deny is audited by the caller.
package authz

// ActorKind says what is acting. Service identities (agent, system) are modelled
// now so later tickets only add credentials, not a new concept.
type ActorKind string

// Actor kinds, as recorded in the audit log.
const (
	KindHuman  ActorKind = "human"
	KindAgent  ActorKind = "agent"
	KindSystem ActorKind = "system"
)

// Role is a user's job function. Service identities hold RoleService.
type Role string

// Roles.
const (
	RoleAnalyst Role = "analyst"
	RoleLead    Role = "lead"
	RoleAdmin   Role = "admin"
	RoleService Role = "service"
)

// Actor is who is making a request.
type Actor struct {
	ID   string
	Kind ActorKind
	Role Role
}

// Operation is something an actor can try to do.
type Operation string

// Operations. The ones whose endpoints arrive in later tickets are defined now
// so those tickets only call Check.
const (
	OpViewCase            Operation = "view_case"
	OpAssign              Operation = "assign" // assign to oneself
	OpReassign            Operation = "reassign"
	OpComment             Operation = "comment"
	OpClose               Operation = "close"
	OpReopen              Operation = "reopen"
	OpRequestAction       Operation = "request_action"
	OpApprove             Operation = "approve"
	OpReject              Operation = "reject"
	OpReadAudit           Operation = "read_audit"
	OpManageUsers         Operation = "manage_users"
	OpWriteRecommendation Operation = "write_recommendation"
)

// Operations lists every operation, for tests and documentation.
var Operations = []Operation{
	OpViewCase, OpAssign, OpReassign, OpComment, OpClose, OpReopen, OpRequestAction,
	OpApprove, OpReject, OpReadAudit, OpManageUsers, OpWriteRecommendation,
}

// Target describes what the operation is aimed at. Fields are empty when they
// do not apply to the operation.
type Target struct {
	// CaseAssignee is the case's current assignee ("" when unassigned).
	CaseAssignee string
	// NewAssignee is who an assign or reassign would make the assignee.
	NewAssignee string
	// RequestedBy is who requested the action an approve or reject is about. It
	// must be filled in from the action row: Check fails closed, denying approve
	// and reject when it is empty, so a caller that forgets it cannot bypass
	// four-eyes.
	RequestedBy string
}

// Decision is the result of Check.
type Decision struct {
	Allowed bool
	// Reason says why a request was denied; empty when allowed.
	Reason string
}

var allow = Decision{Allowed: true}

func deny(reason string) Decision { return Decision{Reason: reason} }

// rank orders the human roles; an admin can do everything a lead can, and a lead
// everything an analyst can.
func rank(r Role) int {
	switch r {
	case RoleAnalyst:
		return 1
	case RoleLead:
		return 2
	case RoleAdmin:
		return 3
	default:
		return 0
	}
}

// minRole is the lowest human role allowed each operation.
var minRole = map[Operation]Role{
	OpViewCase:      RoleAnalyst,
	OpAssign:        RoleAnalyst,
	OpComment:       RoleAnalyst,
	OpClose:         RoleAnalyst,
	OpRequestAction: RoleAnalyst,
	OpReassign:      RoleLead,
	OpReopen:        RoleAnalyst,
	OpApprove:       RoleLead,
	OpReject:        RoleLead,
	OpReadAudit:     RoleLead,
	OpManageUsers:   RoleAdmin,
}

// serviceOps are what service identities may do. The agent reads case data and
// writes recommendations and nothing else, so it can never act or approve. System
// services may only read for now.
var serviceOps = map[ActorKind]map[Operation]bool{
	KindAgent:  {OpViewCase: true, OpWriteRecommendation: true},
	KindSystem: {OpViewCase: true},
}

// Check decides whether actor may perform op on target. It has no side effects.
func Check(actor Actor, op Operation, target Target) Decision {
	switch actor.Kind {
	case KindHuman:
	case KindAgent, KindSystem:
		if serviceOps[actor.Kind][op] {
			return allow
		}
		return deny(string(actor.Kind) + " identities may not " + string(op))
	default:
		return deny("unknown actor kind")
	}

	if op == OpWriteRecommendation {
		return deny("only the triage agent writes recommendations")
	}
	min, known := minRole[op]
	if !known {
		return deny("unknown operation")
	}
	if rank(actor.Role) == 0 {
		return deny("unknown role")
	}
	if rank(actor.Role) < rank(min) {
		return deny(string(actor.Role) + " role may not " + string(op))
	}

	switch op {
	case OpAssign:
		if target.NewAssignee != actor.ID {
			return deny("assign is for assigning a case to oneself; reassign needs the lead role")
		}
		if target.CaseAssignee != "" && target.CaseAssignee != actor.ID && rank(actor.Role) < rank(RoleLead) {
			return deny("case is already assigned to " + target.CaseAssignee)
		}
	case OpApprove, OpReject:
		if target.RequestedBy == "" {
			return deny("the action's requester is unknown")
		}
		if op == OpApprove && target.RequestedBy == actor.ID {
			return deny("a user may not approve an action they requested")
		}
	}
	return allow
}
