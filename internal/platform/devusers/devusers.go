// Package devusers holds the fixture users and their tokens for local
// development and tests. DEVELOPMENT ONLY: the tokens are public, so the
// fixture must never be loaded into a real environment. It has no dependencies
// beyond authz, so clients such as the seed tool can use a token without linking
// the database code.
package devusers

import "github.com/TheJacobRoberts/casefile/internal/platform/authz"

// User is a fixture user with a known token.
type User struct {
	ID          string
	DisplayName string
	// Kind is what the user is; the zero value means a human.
	Kind  authz.ActorKind
	Role  authz.Role
	Token string
}

// The fixture users, loaded by the migrate command when SEED_DEV_USERS=true
// (Compose does this) and by the test containers.
var (
	Analyst1 = User{ID: "analyst-1", DisplayName: "Test Analyst One", Role: authz.RoleAnalyst, Token: "dev-token-analyst-1"}
	Analyst2 = User{ID: "analyst-2", DisplayName: "Test Analyst Two", Role: authz.RoleAnalyst, Token: "dev-token-analyst-2"}
	Lead     = User{ID: "lead-1", DisplayName: "Test Lead One", Role: authz.RoleLead, Token: "dev-token-lead-1"}
	Admin    = User{ID: "admin-1", DisplayName: "Test Admin One", Role: authz.RoleAdmin, Token: "dev-token-admin-1"}

	// TriageAgent is the triage agent's service identity: an agent actor with the
	// service role, which may only view cases and write recommendations. Its token
	// is public like the rest, so it too must never be loaded into a real
	// environment. The triage service reads it from AGENT_TOKEN, defaulting to this.
	TriageAgent = User{ID: "triage-agent", DisplayName: "Triage Agent", Kind: authz.KindAgent, Role: authz.RoleService, Token: "dev-token-triage-agent"}

	// All is every fixture human user (the ones who can hold a case and sign in to
	// the UI).
	All = []User{Analyst1, Analyst2, Lead, Admin}

	// Services is every fixture service identity.
	Services = []User{TriageAgent}
)

// ActorKind returns u's kind, treating the zero value as human.
func (u User) ActorKind() authz.ActorKind {
	if u.Kind == "" {
		return authz.KindHuman
	}
	return u.Kind
}
