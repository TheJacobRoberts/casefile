-- +goose Up
-- The triage agent's advice on a case: one recommendation per case. The agent
-- proposes and never acts; an analyst reads this and decides.
--
-- The unique (case_id) is the idempotency key: cases.events is delivered at
-- least once, so the agent may try to write a case's recommendation twice and
-- only the first lands.
CREATE TABLE recommendations (
    id             uuid             PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id      text             NOT NULL,
    case_id        uuid             NOT NULL UNIQUE REFERENCES cases (id),
    verdict        text             NOT NULL CHECK (verdict IN ('fraud', 'legitimate', 'needs_manual_triage')),
    confidence     double precision NOT NULL CHECK (confidence >= 0 AND confidence <= 1),
    reasoning      text             NOT NULL,
    evidence_ids   jsonb            NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(evidence_ids) = 'array'),
    model          text             NOT NULL,
    prompt_version text             NOT NULL,
    created_by     text             NOT NULL,
    created_at     timestamptz      NOT NULL DEFAULT now()
);

-- The timeline shows the recommendation.
ALTER TABLE case_events DROP CONSTRAINT case_events_type_check;
ALTER TABLE case_events ADD CONSTRAINT case_events_type_check CHECK (type IN
    ('created', 'rule_hit', 'assigned', 'reassigned', 'commented', 'closed', 'reopened',
     'action_requested', 'action_approved', 'action_rejected', 'action_executed',
     'recommendation'));

-- Append only: nothing edits advice once written.
GRANT SELECT, INSERT ON recommendations TO casefile_app;

-- +goose Down
REVOKE ALL ON recommendations FROM casefile_app;
DELETE FROM case_events WHERE type = 'recommendation';
ALTER TABLE case_events DROP CONSTRAINT case_events_type_check;
ALTER TABLE case_events ADD CONSTRAINT case_events_type_check CHECK (type IN
    ('created', 'rule_hit', 'assigned', 'reassigned', 'commented', 'closed', 'reopened',
     'action_requested', 'action_approved', 'action_rejected', 'action_executed'));
DROP TABLE recommendations;
