-- +goose Up
-- Source events the scorer has decided on (rule fired or not). Claimed in the
-- same transaction as any case write, so a redelivered event is skipped before
-- the rule is decided again and cannot touch, open or reopen a case. Rows only
-- matter for the idempotency key's lifetime: after that a client may reuse a
-- key, which yields the same event_id for a new payment. A new copy whose
-- ingested_at is a full retention later than the stored one is treated as such
-- a reuse, and the row is overwritten (see RecordProcessedEvent); rows are also
-- pruned by processed_at (see PruneProcessedEvents). This approximates the key's
-- lifetime and has two known edges: a same-payload retry made late in the TTL
-- has a later ingested_at than the reservation, so a reuse just after expiry can
-- be treated as a duplicate for up to that delay; and pruning by processed_at
-- can outrun consumer lag and drop a claim before its retry is processed. The
-- exact fix is to carry the key's reservation time (or a key generation) in the
-- event; that is a known follow-up.
CREATE TABLE processed_events (
    tenant_id    text        NOT NULL,
    event_id     text        NOT NULL,
    ingested_at  timestamptz NOT NULL,
    processed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, event_id)
);

CREATE INDEX processed_events_processed_at ON processed_events (processed_at);

-- +goose Down
DROP TABLE processed_events;
