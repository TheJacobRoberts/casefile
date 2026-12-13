-- name: UpsertAccount :exec
INSERT INTO accounts (tenant_id, id)
VALUES ($1, $2)
ON CONFLICT (tenant_id, id) DO NOTHING;

-- name: OpenCase :one
-- Opens a case, or absorbs the hit into the unclosed case for the same account
-- and rule, keeping the highest score.
INSERT INTO cases (tenant_id, account_id, rule, score)
VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id, account_id, rule) WHERE status IN ('open', 'in_review')
DO UPDATE SET score = GREATEST(cases.score, EXCLUDED.score), updated_at = now()
RETURNING *;

-- name: GetCase :one
SELECT * FROM cases WHERE tenant_id = $1 AND id = $2;

-- name: ListCases :many
SELECT * FROM cases
WHERE tenant_id = sqlc.arg(tenant_id)
  AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status))
  AND (sqlc.narg(rule)::text IS NULL OR rule = sqlc.narg(rule))
ORDER BY score DESC, created_at ASC, id ASC
LIMIT sqlc.arg(max_rows);
