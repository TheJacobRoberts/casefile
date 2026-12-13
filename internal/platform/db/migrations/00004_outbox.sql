-- +goose Up
-- Transactional outbox. A service inserts a row in the same transaction as the
-- domain change that caused it (see internal/platform/outbox), and the outbox
-- relay (cmd/outbox-relay) publishes unpublished rows to Kafka, in id order,
-- and stamps published_at. Nothing is written to Kafka from a domain
-- transaction, so a rolled-back change publishes nothing and a committed one
-- cannot lose its event.
--
-- id is an identity column, so it is allocated at insert time, not commit time:
-- a lower id can commit after a higher one. The relay therefore selects by
-- "published_at IS NULL", never by "id greater than the last one seen", so a late
-- committer is picked up on a later pass instead of lost. Order per key (a case)
-- holds because writers insert the row only after changing the keyed entity's own
-- row, whose lock serialises concurrent writers for that key.
CREATE TABLE outbox (
    id           bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id    text        NOT NULL,
    topic        text        NOT NULL,
    key          text        NOT NULL,
    payload      bytea       NOT NULL,
    headers      jsonb,      -- optional: an object of string header names to string values
    created_at   timestamptz NOT NULL DEFAULT now(),
    published_at timestamptz,
    CHECK (headers IS NULL OR jsonb_typeof(headers) = 'object')
);

-- The relay's work queue: only unpublished rows, in id order.
CREATE INDEX outbox_unpublished ON outbox (id) WHERE published_at IS NULL;

-- Writers INSERT. The relay SELECTs and may change only published_at, so it
-- cannot rewrite what a domain transaction wrote. Nothing may DELETE: pruning
-- published rows, when it is needed, is a separate owner-run job.
GRANT SELECT, INSERT ON outbox TO casefile_app;
GRANT UPDATE (published_at) ON outbox TO casefile_app;

-- +goose Down
REVOKE ALL ON outbox FROM casefile_app;
DROP TABLE outbox;
