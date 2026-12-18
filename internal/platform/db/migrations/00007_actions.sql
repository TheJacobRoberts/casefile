-- +goose Up
-- Freeze and unfreeze actions with four-eyes approval.
--
-- State machine: requested -> approved -> executed, or requested -> rejected.
-- Approving and executing happen in one transaction, so "approved" is never
-- visible to another transaction, but the state exists so each step is a
-- distinct, audited transition. Only 'requested' actions are pending.
CREATE TABLE actions (
    id              uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       text        NOT NULL,
    case_id         uuid        NOT NULL REFERENCES cases (id),
    account_id      text        NOT NULL,
    kind            text        NOT NULL CHECK (kind IN ('freeze', 'unfreeze')),
    state           text        NOT NULL DEFAULT 'requested' CHECK (state IN ('requested', 'approved', 'rejected', 'executed')),
    requested_by    text        NOT NULL,
    decided_by      text,
    decision_reason text,
    requested_at    timestamptz NOT NULL DEFAULT now(),
    decided_at      timestamptz,
    executed_at     timestamptz,
    FOREIGN KEY (tenant_id, account_id) REFERENCES accounts (tenant_id, id),
    CHECK ((state = 'requested') = (decided_by IS NULL)),
    CHECK ((state = 'requested') = (decided_at IS NULL)),
    CHECK ((state = 'executed') = (executed_at IS NOT NULL))
);

-- At most one pending request of a kind per account, whatever the case: a
-- backstop for two concurrent requests that both passed the application check.
CREATE UNIQUE INDEX actions_one_pending_per_account_kind
    ON actions (tenant_id, account_id, kind)
    WHERE state = 'requested';

CREATE INDEX actions_by_case ON actions (case_id, requested_at, id);
CREATE INDEX actions_by_state ON actions (tenant_id, state, requested_at, id);

-- The timeline shows each step of an action.
ALTER TABLE case_events DROP CONSTRAINT case_events_type_check;
ALTER TABLE case_events ADD CONSTRAINT case_events_type_check CHECK (type IN
    ('created', 'rule_hit', 'assigned', 'reassigned', 'commented', 'closed', 'reopened',
     'action_requested', 'action_approved', 'action_rejected', 'action_executed'));

-- The app role may create actions and move them through the state machine; it
-- cannot rewrite who asked or what was asked. Executing a freeze changes
-- accounts.status and nothing else on accounts.
GRANT SELECT, INSERT ON actions TO casefile_app;
GRANT UPDATE (state, decided_by, decision_reason, decided_at, executed_at) ON actions TO casefile_app;
GRANT UPDATE (status) ON accounts TO casefile_app;

-- +goose Down
REVOKE UPDATE (status) ON accounts FROM casefile_app;
REVOKE ALL ON actions FROM casefile_app;
DELETE FROM case_events WHERE type LIKE 'action\_%';
ALTER TABLE case_events DROP CONSTRAINT case_events_type_check;
ALTER TABLE case_events ADD CONSTRAINT case_events_type_check CHECK (type IN
    ('created', 'rule_hit', 'assigned', 'reassigned', 'commented', 'closed', 'reopened'));
DROP TABLE actions;
