-- +goose Up
-- The backoffice's own read model of payments.events, kept so a case page can
-- show an account's recent payments and the devices it shares with other
-- accounts. Written only by the casework context's payments consumer; scoring
-- neither reads nor writes these tables.
--
-- account_payments is deduped on (tenant_id, event_id): a redelivered or
-- republished event changes nothing. History is bounded by a per-account cap
-- (the newest N rows by ingested_at, then event_id), enforced by the consumer in
-- the same transaction as the insert, under a per-account advisory lock
-- (pg_advisory_xact_lock) so concurrent writers cannot overshoot the cap. occurred_at falls back to ingested_at when the event has none.
CREATE TABLE account_payments (
    tenant_id    text        NOT NULL,
    event_id     text        NOT NULL,
    account_id   text        NOT NULL,
    amount_minor bigint      NOT NULL,
    currency     text        NOT NULL,
    device_id    text,
    occurred_at  timestamptz NOT NULL,
    ingested_at  timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, event_id)
);

CREATE INDEX account_payments_recent
    ON account_payments (tenant_id, account_id, ingested_at DESC, event_id DESC);

-- Which accounts have paid from which devices. first_seen and last_seen are
-- ingested_at values and only widen (LEAST / GREATEST), and the consumer touches
-- a link only for a payment it newly stored, so redelivery cannot move them.
-- Links are never pruned: they are small (one row per account and device) and the
-- device graph is the point.
CREATE TABLE account_devices (
    tenant_id  text        NOT NULL,
    device_id  text        NOT NULL,
    account_id text        NOT NULL,
    first_seen timestamptz NOT NULL,
    last_seen  timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, device_id, account_id)
);

CREATE INDEX account_devices_by_account ON account_devices (tenant_id, account_id);

GRANT SELECT, INSERT, DELETE ON account_payments TO casefile_app;
GRANT SELECT, INSERT, UPDATE ON account_devices TO casefile_app;

-- +goose Down
REVOKE ALL ON account_devices FROM casefile_app;
REVOKE ALL ON account_payments FROM casefile_app;
DROP TABLE account_devices;
DROP TABLE account_payments;
