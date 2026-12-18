// Package identity resolves a bearer token to the actor making a request.
//
// This is a development scheme, not SSO: each user has one or more opaque
// tokens, only their SHA-256 hashes are stored, and a request carries
// "Authorization: Bearer <token>". Service identities (agent, system) are rows
// in the same table with another actor kind; their credentials arrive with the
// tickets that need them.
package identity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/TheJacobRoberts/casefile/internal/platform/authz"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
)

// ErrUnauthenticated means the token does not belong to any user.
var ErrUnauthenticated = errors.New("invalid or missing credentials")

// HashToken returns the hex SHA-256 of a bearer token, the form stored in the
// database. Tokens are long random strings, so an unsalted fast hash is enough.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Store looks users up in Postgres.
type Store struct{ db sqlc.DBTX }

// NewStore returns a Store over a pool or transaction.
func NewStore(db sqlc.DBTX) *Store { return &Store{db: db} }

// Authenticate returns the actor a token belongs to, or ErrUnauthenticated.
func (s *Store) Authenticate(ctx context.Context, token string) (authz.Actor, error) {
	if token == "" {
		return authz.Actor{}, ErrUnauthenticated
	}
	u, err := sqlc.New(s.db).GetUserByTokenHash(ctx, sqlc.GetUserByTokenHashParams{
		TokenHash: HashToken(token), TenantID: tenant.NorthwindPay,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return authz.Actor{}, ErrUnauthenticated
	}
	if err != nil {
		return authz.Actor{}, fmt.Errorf("look up token: %w", err)
	}
	return authz.Actor{ID: u.ID, Kind: authz.ActorKind(u.Kind), Role: authz.Role(u.Role)}, nil
}

// UserExists reports whether id is a human user who can hold a case.
func (s *Store) UserExists(ctx context.Context, id string) (bool, error) {
	u, err := sqlc.New(s.db).GetUser(ctx, sqlc.GetUserParams{TenantID: tenant.NorthwindPay, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return u.Kind == string(authz.KindHuman), nil
}

// DisplayName returns a user's display name, or ErrUnauthenticated if the user
// does not exist.
func (s *Store) DisplayName(ctx context.Context, id string) (string, error) {
	u, err := sqlc.New(s.db).GetUser(ctx, sqlc.GetUserParams{TenantID: tenant.NorthwindPay, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrUnauthenticated
	}
	if err != nil {
		return "", fmt.Errorf("look up user: %w", err)
	}
	return u.DisplayName, nil
}
