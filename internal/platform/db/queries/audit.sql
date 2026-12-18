-- name: InsertAuditEntry :exec
INSERT INTO audit_log (tenant_id, actor, actor_kind, action, target, before, after, case_id, account_id)
VALUES (sqlc.arg(tenant_id), sqlc.arg(actor), sqlc.arg(actor_kind), sqlc.arg(action), sqlc.arg(target), sqlc.arg(before), sqlc.arg(after),
        sqlc.narg(case_id), sqlc.narg(account_id));

-- name: QueryAuditLog :many
-- Entries in (at, id) order. Every filter is optional; the cursor, when set, is
-- the (at, id) of the last row of the previous page and the page starts after it.
SELECT id, actor, actor_kind, action, target, before, after, at, case_id, account_id
FROM audit_log
WHERE tenant_id = sqlc.arg(tenant_id)
  AND (sqlc.narg(case_id)::uuid IS NULL OR case_id = sqlc.narg(case_id))
  AND (sqlc.narg(account_id)::text IS NULL OR account_id = sqlc.narg(account_id))
  AND (sqlc.narg(actor)::text IS NULL OR actor = sqlc.narg(actor))
  AND (sqlc.narg(from_at)::timestamptz IS NULL OR at >= sqlc.narg(from_at))
  AND (sqlc.narg(to_at)::timestamptz IS NULL OR at < sqlc.narg(to_at))
  AND (sqlc.narg(after_id)::bigint IS NULL OR (at, id) > (sqlc.narg(after_at)::timestamptz, sqlc.narg(after_id)::bigint))
ORDER BY at, id
LIMIT sqlc.arg(max_rows);
