-- name: LockAccount :one
-- Locks the account row, so a status check and the change that follows cannot
-- interleave with another action on the same account. FOR NO KEY UPDATE, not
-- FOR UPDATE: opening a case takes FOR KEY SHARE on its account (foreign key),
-- and the scorer holds that while it then locks an existing case, the reverse of
-- an action's case-then-account order. FOR UPDATE conflicts with FOR KEY SHARE
-- and deadlocks; FOR NO KEY UPDATE does not, still conflicts with itself, and is
-- enough because only the non-key status column changes.
SELECT status FROM accounts WHERE tenant_id = $1 AND id = $2 FOR NO KEY UPDATE;

-- name: SetAccountStatus :exec
UPDATE accounts SET status = sqlc.arg(status) WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id);

-- name: InsertAction :one
INSERT INTO actions (tenant_id, case_id, account_id, kind, requested_by)
VALUES (sqlc.arg(tenant_id), sqlc.arg(case_id), sqlc.arg(account_id), sqlc.arg(kind), sqlc.arg(requested_by))
RETURNING *;

-- name: GetAction :one
SELECT * FROM actions WHERE tenant_id = $1 AND id = $2;

-- name: GetActionForUpdate :one
SELECT * FROM actions WHERE tenant_id = $1 AND id = $2 FOR NO KEY UPDATE;

-- name: HasPendingAction :one
SELECT EXISTS (
    SELECT 1 FROM actions
    WHERE tenant_id = $1 AND account_id = $2 AND kind = $3 AND state = 'requested'
) AS pending;

-- name: DecideAction :one
-- Moves a requested action to approved or rejected.
UPDATE actions
SET state = sqlc.arg(state), decided_by = sqlc.arg(decided_by), decision_reason = sqlc.arg(decision_reason), decided_at = now()
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id) AND state = 'requested'
RETURNING *;

-- name: ExecuteAction :one
-- Moves an approved action to executed.
UPDATE actions
SET state = 'executed', executed_at = clock_timestamp()
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id) AND state = 'approved'
RETURNING *;

-- name: ListActionsForCase :many
SELECT * FROM actions WHERE tenant_id = $1 AND case_id = $2 ORDER BY requested_at, id;

-- name: ListActions :many
SELECT * FROM actions
WHERE tenant_id = sqlc.arg(tenant_id)
  AND (sqlc.narg(state)::text IS NULL OR state = sqlc.narg(state))
ORDER BY requested_at, id
LIMIT sqlc.arg(max_rows);
