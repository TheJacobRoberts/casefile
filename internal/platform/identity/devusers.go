package identity

import (
	"context"
	"fmt"

	"github.com/TheJacobRoberts/casefile/internal/platform/authz"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
)

// LoadDevUsers upserts the devusers fixture and their tokens. DEVELOPMENT ONLY.
// It needs INSERT on users and user_tokens, which the application role does not
// have, so run it as the owner role.
func LoadDevUsers(ctx context.Context, db sqlc.DBTX) error {
	q := sqlc.New(db)
	for _, u := range devusers.All {
		err := q.UpsertUser(ctx, sqlc.UpsertUserParams{
			TenantID: tenant.NorthwindPay, ID: u.ID, DisplayName: u.DisplayName,
			Kind: string(authz.KindHuman), Role: string(u.Role),
		})
		if err != nil {
			return fmt.Errorf("load dev user %s: %w", u.ID, err)
		}
		err = q.UpsertUserToken(ctx, sqlc.UpsertUserTokenParams{
			TokenHash: HashToken(u.Token), TenantID: tenant.NorthwindPay, UserID: u.ID,
		})
		if err != nil {
			return fmt.Errorf("load dev token %s: %w", u.ID, err)
		}
	}
	return nil
}
