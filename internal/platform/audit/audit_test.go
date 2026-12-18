package audit_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/TheJacobRoberts/casefile/internal/platform/audit"
	"github.com/TheJacobRoberts/casefile/internal/platform/authz"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

// The application's database role can append to and read the audit log but
// cannot change or remove history, whatever the application code does.
func TestAppRoleCannotUpdateOrDeleteAuditLog(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	app, owner := testsupport.PostgresWithOwner(t)
	ctx := context.Background()

	// Sanity: the pool really is the application role, not the owner.
	var who string
	if err := app.QueryRow(ctx, "SELECT current_user").Scan(&who); err != nil || who != "casefile_app" {
		t.Fatalf("app pool user = %q, %v", who, err)
	}

	entry := audit.Entry{Actor: "analyst-1", ActorKind: authz.KindHuman, Action: "case.assigned", Target: "case:1", After: map[string]any{"assignee": "analyst-1"}}
	if err := audit.Write(ctx, app, entry); err != nil {
		t.Fatalf("app role cannot insert: %v", err)
	}
	var n int
	if err := app.QueryRow(ctx, "SELECT count(*) FROM audit_log").Scan(&n); err != nil || n != 1 {
		t.Fatalf("app role read %d rows, %v", n, err)
	}

	for _, stmt := range []string{
		"UPDATE audit_log SET actor = 'someone-else'",
		"UPDATE audit_log SET action = 'edited' WHERE actor = 'analyst-1'",
		"DELETE FROM audit_log",
		"DELETE FROM audit_log WHERE actor = 'analyst-1'",
		"TRUNCATE audit_log",
	} {
		_, err := app.Exec(ctx, stmt)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" { // insufficient_privilege
			t.Errorf("%s as app role: err = %v, want permission denied (42501)", stmt, err)
		}
	}

	// Nothing changed. (Read as the owner, which could have changed it.)
	var actor, action string
	if err := owner.QueryRow(ctx, "SELECT actor, action FROM audit_log").Scan(&actor, &action); err != nil {
		t.Fatal(err)
	}
	if actor != "analyst-1" || action != "case.assigned" {
		t.Errorf("audit row after attempted edits = %s %s", actor, action)
	}

	// The same holds inside a transaction, where casework writes its entries.
	tx, err := app.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "DELETE FROM audit_log"); err == nil {
		t.Error("delete inside a transaction succeeded")
	}
}

// Only token hashes are stored, and the app role cannot mint users or tokens.
func TestTokensAreStoredHashedAndAppRoleCannotWriteUsers(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	app, owner := testsupport.PostgresWithOwner(t)
	ctx := context.Background()
	rows, err := owner.Query(ctx, "SELECT token_hash FROM user_tokens")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			t.Fatal(err)
		}
		n++
		for _, u := range append(append([]devusers.User{}, devusers.All...), devusers.Services...) {
			if strings.Contains(h, u.Token) {
				t.Errorf("token %q stored in the clear", u.Token)
			}
		}
	}
	if want := len(devusers.All) + len(devusers.Services); n != want {
		t.Errorf("%d tokens stored, want %d", n, want)
	}
	for _, stmt := range []string{
		"INSERT INTO users (tenant_id, id, display_name, role) VALUES ('northwind-pay', 'x', 'X', 'admin')",
		"UPDATE users SET role = 'admin'",
		"DELETE FROM user_tokens",
	} {
		if _, err := app.Exec(ctx, stmt); err == nil {
			t.Errorf("app role ran %q", stmt)
		}
	}
}
