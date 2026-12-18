-- name: GetUserByTokenHash :one
SELECT u.*
FROM user_tokens t
JOIN users u ON u.tenant_id = t.tenant_id AND u.id = t.user_id
WHERE t.token_hash = sqlc.arg(token_hash) AND t.tenant_id = sqlc.arg(tenant_id);

-- name: GetUser :one
SELECT * FROM users WHERE tenant_id = $1 AND id = $2;

-- name: UpsertUser :exec
INSERT INTO users (tenant_id, id, display_name, kind, role)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (tenant_id, id) DO UPDATE
SET display_name = EXCLUDED.display_name, kind = EXCLUDED.kind, role = EXCLUDED.role;

-- name: UpsertUserToken :exec
INSERT INTO user_tokens (token_hash, tenant_id, user_id)
VALUES ($1, $2, $3)
ON CONFLICT (token_hash) DO NOTHING;
