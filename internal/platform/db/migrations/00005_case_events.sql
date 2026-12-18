-- +goose Up
-- The case timeline: an append-only history of what happened to a case
-- (created, rule hit, assigned, commented, closed, reopened).
--
-- Order is by id, an identity column. Every writer inserts its entry after
-- locking the case row in the same transaction (the scorer's upsert, casework's
-- SELECT ... FOR UPDATE), so concurrent writers for one case are serialised and
-- id order equals commit order for that case. Within one transaction ids rise in
-- insert order, which now() (the transaction's start time) could not give. "at"
-- is clock_timestamp(), the real insert time, for display.
CREATE TABLE case_events (
    id        bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id text        NOT NULL,
    case_id   uuid        NOT NULL REFERENCES cases (id),
    type      text        NOT NULL CHECK (type IN
        ('created', 'rule_hit', 'assigned', 'reassigned', 'commented', 'closed', 'reopened')),
    actor     text        NOT NULL,
    payload   jsonb       NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(payload) = 'object'),
    at        timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX case_events_case ON case_events (case_id, id);

-- The scorer and the backoffice only append and read; nothing edits history.
GRANT SELECT, INSERT ON case_events TO casefile_app;

-- +goose Down
REVOKE ALL ON case_events FROM casefile_app;
DROP TABLE case_events;
