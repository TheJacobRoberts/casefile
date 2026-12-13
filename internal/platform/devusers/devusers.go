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
	Role        authz.Role
	Token       string
}

// The fixture users, loaded by the migrate command when SEED_DEV_USERS=true
// (Compose does this) and by the test containers.
var (
	Analyst1 = User{ID: "analyst-1", DisplayName: "Test Analyst One", Role: authz.RoleAnalyst, Token: "dev-token-analyst-1"}
	Analyst2 = User{ID: "analyst-2", DisplayName: "Test Analyst Two", Role: authz.RoleAnalyst, Token: "dev-token-analyst-2"}
	Lead     = User{ID: "lead-1", DisplayName: "Test Lead One", Role: authz.RoleLead, Token: "dev-token-lead-1"}
	Admin    = User{ID: "admin-1", DisplayName: "Test Admin One", Role: authz.RoleAdmin, Token: "dev-token-admin-1"}

	// All is every fixture user.
	All = []User{Analyst1, Analyst2, Lead, Admin}
)
