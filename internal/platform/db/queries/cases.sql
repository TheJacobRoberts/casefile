-- name: UpsertAccount :exec
INSERT INTO accounts (tenant_id, id)
VALUES ($1, $2)
ON CONFLICT (tenant_id, id) DO NOTHING;

-- name: OpenCase :one
-- Opens a case, or absorbs the hit into the unclosed case for the same account
-- and rule, keeping the highest score. opened is true when this call inserted
-- the row: xmax is 0 on a freshly inserted tuple and non-zero on one the
-- conflict path updated.
INSERT INTO cases (tenant_id, account_id, rule, score)
VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id, account_id, rule) WHERE status IN ('open', 'in_review')
DO UPDATE SET score = GREATEST(cases.score, EXCLUDED.score), updated_at = now()
RETURNING *, (xmax = 0) AS opened;

-- name: GetCase :one
SELECT * FROM cases WHERE tenant_id = $1 AND id = $2;

-- name: ListCases :many
SELECT * FROM cases
WHERE tenant_id = sqlc.arg(tenant_id)
  AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status))
  AND (sqlc.narg(rule)::text IS NULL OR rule = sqlc.narg(rule))
  AND (sqlc.narg(assignee)::text IS NULL OR assignee = sqlc.narg(assignee))
  AND (NOT sqlc.arg(unassigned)::boolean OR assignee IS NULL)
ORDER BY score DESC, created_at ASC, id ASC
LIMIT sqlc.arg(max_rows);

-- name: RecordProcessedEvent :one
-- Claims the source event. Returns a row when this call claimed it, and no rows
-- when it is a duplicate. A stored claim whose ingested_at is a full retention
-- (the idempotency key's lifetime) older than the new copy's is a reused key,
-- not a duplicate, and is claimed afresh. Comparing ingested_at, not wall-clock
-- time, keeps consumer lag from shortening or stretching the window.
INSERT INTO processed_events (tenant_id, event_id, ingested_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(event_id), sqlc.arg(ingested_at))
ON CONFLICT (tenant_id, event_id) DO UPDATE
SET ingested_at = EXCLUDED.ingested_at, processed_at = now()
WHERE EXCLUDED.ingested_at - processed_events.ingested_at >= sqlc.arg(retention)::interval
RETURNING event_id;

-- name: PruneProcessedEvents :execrows
DELETE FROM processed_events WHERE processed_at < now() - sqlc.arg(retention)::interval;

-- name: CloseCase :one
-- Closes a case with a resolution. The casework close action calls this after
-- validating the transition; tests use it to simulate a close directly.
UPDATE cases
SET status = 'closed', resolution = sqlc.arg(resolution), updated_at = now()
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id)
RETURNING *;

-- name: GetCaseForUpdate :one
-- Locks the case row so a check on its assignee and the change that follows
-- cannot interleave with another assignment.
SELECT * FROM cases WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: GetCaseForKeyShare :one
-- Pins the case row (it cannot be deleted or have its key changed) without
-- blocking the scorer, whose updates take FOR NO KEY UPDATE-level locks (it still
-- waits for a FOR UPDATE holder). For writers that only insert an audit row about the case.
SELECT * FROM cases WHERE tenant_id = $1 AND id = $2 FOR KEY SHARE;

-- name: AssignCase :one
UPDATE cases
SET assignee = sqlc.arg(assignee), updated_at = now()
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id)
RETURNING *;


-- name: ReopenCase :one
-- Moves a closed case back to open and clears its resolution. The partial unique
-- index can refuse it when a newer case for the same account and rule is open.
UPDATE cases
SET status = 'open', resolution = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg(tenant_id) AND id = sqlc.arg(id)
RETURNING *;

-- name: CountUnclosedCasesByRule :many
-- Open cases per rule across tenants, for the open-cases gauge.
SELECT rule, count(*) AS unclosed FROM cases WHERE status IN ('open', 'in_review') GROUP BY rule;
