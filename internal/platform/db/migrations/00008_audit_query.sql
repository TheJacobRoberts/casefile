-- +goose Up
-- Audit log query support: filter columns, a stable ordering and indexes.
--
-- case_id and account_id are nullable: an entry carries them when it is about a
-- case or an account (case changes, comments, close and reopen, actions and the
-- denials of those). Writers fill them through audit.Entry. Rows written before
-- this migration have neither: the application role has no UPDATE on audit_log
-- and the log is not rewritten, so those rows are found by actor, time and
-- target but not by the case or account filters.
ALTER TABLE audit_log ADD COLUMN case_id uuid;
ALTER TABLE audit_log ADD COLUMN account_id text;

-- clock_timestamp() is the wall clock at the insert, where now() is the start of
-- the transaction and gave every row of one transaction the same time. Queries
-- still order by (at, id) so equal times are broken by id.
ALTER TABLE audit_log ALTER COLUMN at SET DEFAULT clock_timestamp();

-- Every filter combination is a keyset scan in (at, id) order; each index leads
-- with the equality columns and ends in the sort key.
DROP INDEX audit_log_actor;
DROP INDEX audit_log_at;
CREATE INDEX audit_log_by_time ON audit_log (tenant_id, at, id);
CREATE INDEX audit_log_by_actor ON audit_log (tenant_id, actor, at, id);
CREATE INDEX audit_log_by_case ON audit_log (tenant_id, case_id, at, id) WHERE case_id IS NOT NULL;
CREATE INDEX audit_log_by_account ON audit_log (tenant_id, account_id, at, id) WHERE account_id IS NOT NULL;

-- The app role still has INSERT and SELECT on audit_log only (granted in 00003);
-- new columns inherit the table-level grant, so nothing is added here.

-- +goose Down
DROP INDEX audit_log_by_account;
DROP INDEX audit_log_by_case;
DROP INDEX audit_log_by_actor;
DROP INDEX audit_log_by_time;
CREATE INDEX audit_log_at ON audit_log (tenant_id, at);
CREATE INDEX audit_log_actor ON audit_log (tenant_id, actor, id);
ALTER TABLE audit_log ALTER COLUMN at SET DEFAULT now();
ALTER TABLE audit_log DROP COLUMN account_id;
ALTER TABLE audit_log DROP COLUMN case_id;
