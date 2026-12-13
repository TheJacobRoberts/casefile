-- name: InsertOutbox :one
INSERT INTO outbox (tenant_id, topic, key, payload, headers)
VALUES ($1, $2, $3, $4, $5)
RETURNING id;

-- name: ListUnpublishedOutbox :many
-- Oldest first. Selecting on published_at, not on an id watermark, is what keeps
-- a row that committed late (lower id, higher commit time) from being skipped.
SELECT * FROM outbox WHERE published_at IS NULL ORDER BY id LIMIT sqlc.arg(max_rows);

-- name: MarkOutboxPublished :exec
UPDATE outbox SET published_at = now() WHERE id = $1 AND published_at IS NULL;

-- name: OutboxBacklog :one
-- How many rows wait to be published and how long the oldest has waited.
SELECT count(*)::bigint AS unpublished,
       COALESCE(EXTRACT(EPOCH FROM now() - min(created_at)), 0)::float8 AS oldest_age_seconds
FROM outbox WHERE published_at IS NULL;
