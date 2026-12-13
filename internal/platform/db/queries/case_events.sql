-- name: InsertCaseEvent :exec
INSERT INTO case_events (tenant_id, case_id, type, actor, payload)
VALUES (sqlc.arg(tenant_id), sqlc.arg(case_id), sqlc.arg(type), sqlc.arg(actor), sqlc.arg(payload));

-- name: ListCaseEvents :many
SELECT * FROM case_events
WHERE tenant_id = $1 AND case_id = $2
ORDER BY id;
