-- +goose Up
-- Identity: users (humans now; agent and system service identities later) and
-- their bearer tokens. Only token hashes are stored. Tokens are a development
-- scheme; there is no SSO.
CREATE TABLE users (
    tenant_id    text        NOT NULL,
    id           text        NOT NULL,
    display_name text        NOT NULL,
    kind         text        NOT NULL DEFAULT 'human' CHECK (kind IN ('human', 'agent', 'system')),
    role         text        NOT NULL CHECK (role IN ('analyst', 'lead', 'admin', 'service')),
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    -- Humans hold a user role; service identities hold none.
    CHECK ((kind = 'human') = (role IN ('analyst', 'lead', 'admin')))
);

CREATE TABLE user_tokens (
    token_hash text        PRIMARY KEY, -- hex SHA-256 of the bearer token
    tenant_id  text        NOT NULL,
    user_id    text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, user_id) REFERENCES users (tenant_id, id)
);

-- The audit log is append-only: the application role below is granted INSERT
-- and SELECT on it and nothing else.
CREATE TABLE audit_log (
    tenant_id  text        NOT NULL,
    id         bigint      GENERATED ALWAYS AS IDENTITY,
    actor      text        NOT NULL,
    actor_kind text        NOT NULL CHECK (actor_kind IN ('human', 'agent', 'system')),
    action     text        NOT NULL,
    target     text        NOT NULL,
    before     jsonb,
    after      jsonb,
    at         timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id)
);

CREATE INDEX audit_log_target ON audit_log (tenant_id, target, id);
CREATE INDEX audit_log_actor ON audit_log (tenant_id, actor, id);
CREATE INDEX audit_log_at ON audit_log (tenant_id, at);

-- The runtime role. Migrations run as the owner role (the one that owns these
-- tables); services connect as casefile_app. The role is created without a
-- password: the migrate command sets it from APP_DB_PASSWORD (see db.SetAppPassword).
-- Roles are cluster-wide, so the Down below revokes but does not drop it.
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'casefile_app') THEN
        CREATE ROLE casefile_app LOGIN;
    END IF;
END
$$;
-- +goose StatementEnd

-- Grants are explicit per table, and deliberately no default privileges: a new
-- table gets nothing until its migration says what the services may do.
GRANT USAGE ON SCHEMA public TO casefile_app;
GRANT SELECT, INSERT ON accounts TO casefile_app;
GRANT SELECT, INSERT, UPDATE ON cases TO casefile_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON processed_events TO casefile_app;
GRANT SELECT ON users TO casefile_app;
GRANT SELECT ON user_tokens TO casefile_app;
GRANT SELECT, INSERT ON audit_log TO casefile_app;

-- +goose Down
REVOKE ALL ON accounts, cases, processed_events, users, user_tokens, audit_log FROM casefile_app;
REVOKE USAGE ON SCHEMA public FROM casefile_app;
DROP TABLE audit_log;
DROP TABLE user_tokens;
DROP TABLE users;
