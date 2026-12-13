-- name: InsertAuditEntry :exec
INSERT INTO audit_log (tenant_id, actor, actor_kind, action, target, before, after)
VALUES (sqlc.arg(tenant_id), sqlc.arg(actor), sqlc.arg(actor_kind), sqlc.arg(action), sqlc.arg(target), sqlc.arg(before), sqlc.arg(after));
