-- +goose Up
CREATE TABLE accounts (
    tenant_id  text        NOT NULL,
    id         text        NOT NULL,
    status     text        NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'frozen')),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id)
);

CREATE TABLE cases (
    id         uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  text        NOT NULL,
    account_id text        NOT NULL,
    rule       text        NOT NULL,
    score      integer     NOT NULL CHECK (score BETWEEN 0 AND 100),
    status     text        NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'in_review', 'closed')),
    resolution text        CHECK (resolution IN ('fraud', 'legitimate')),
    assignee   text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, account_id) REFERENCES accounts (tenant_id, id),
    CHECK ((status = 'closed') = (resolution IS NOT NULL))
);

-- An unclosed case on the same account and rule absorbs further hits.
CREATE UNIQUE INDEX cases_one_unclosed_per_account_rule
    ON cases (tenant_id, account_id, rule)
    WHERE status IN ('open', 'in_review');

CREATE INDEX cases_queue ON cases (tenant_id, status, score DESC, created_at);

-- +goose Down
DROP TABLE cases;
DROP TABLE accounts;
