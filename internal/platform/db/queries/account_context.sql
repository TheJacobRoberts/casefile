-- name: LockAccountPayments :exec
-- Serialises writers for one account until the transaction ends, so the insert
-- and the trim that follows see each other's rows and the cap holds.
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg(lock_key)::text, 0));

-- name: InsertAccountPayment :execrows
-- Stores one payment. Returns 0 rows for an event already stored (a redelivery).
INSERT INTO account_payments (tenant_id, event_id, account_id, amount_minor, currency, device_id, occurred_at, ingested_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(event_id), sqlc.arg(account_id), sqlc.arg(amount_minor), sqlc.arg(currency),
        sqlc.narg(device_id), sqlc.arg(occurred_at), sqlc.arg(ingested_at))
ON CONFLICT (tenant_id, event_id) DO NOTHING;

-- name: TrimAccountPayments :exec
-- Keeps only the newest keep_rows payments of the account.
DELETE FROM account_payments p
USING (
    SELECT k.event_id FROM account_payments k
    WHERE k.tenant_id = sqlc.arg(tenant_id) AND k.account_id = sqlc.arg(account_id)
    ORDER BY k.ingested_at DESC, k.event_id DESC
    OFFSET sqlc.arg(keep_rows)
) stale
WHERE p.tenant_id = sqlc.arg(tenant_id) AND p.event_id = stale.event_id;

-- name: UpsertAccountDevice :exec
INSERT INTO account_devices (tenant_id, device_id, account_id, first_seen, last_seen)
VALUES (sqlc.arg(tenant_id), sqlc.arg(device_id), sqlc.arg(account_id), sqlc.arg(seen_at), sqlc.arg(seen_at))
ON CONFLICT (tenant_id, device_id, account_id) DO UPDATE
SET first_seen = LEAST(account_devices.first_seen, EXCLUDED.first_seen),
    last_seen  = GREATEST(account_devices.last_seen, EXCLUDED.last_seen);

-- name: ListAccountPayments :many
SELECT * FROM account_payments
WHERE tenant_id = sqlc.arg(tenant_id) AND account_id = sqlc.arg(account_id)
ORDER BY ingested_at DESC, event_id DESC
LIMIT sqlc.arg(max_rows);

-- name: GetAccountStatus :one
SELECT status FROM accounts WHERE tenant_id = $1 AND id = $2;

-- name: ListLinkedAccounts :many
-- Other accounts that have used any device of the given account, with the
-- devices they share.
SELECT o.account_id,
       array_agg(o.device_id ORDER BY o.device_id)::text[] AS shared_devices
FROM account_devices mine
JOIN account_devices o
  ON o.tenant_id = mine.tenant_id AND o.device_id = mine.device_id AND o.account_id <> mine.account_id
WHERE mine.tenant_id = sqlc.arg(tenant_id) AND mine.account_id = sqlc.arg(account_id)
GROUP BY o.account_id
ORDER BY o.account_id
LIMIT sqlc.arg(max_rows);

-- name: ListAccountDevices :many
SELECT * FROM account_devices
WHERE tenant_id = $1 AND account_id = $2
ORDER BY device_id;
