-- name: InsertRecommendation :one
-- First write wins: a second recommendation for the case inserts nothing and
-- returns no row (pgx.ErrNoRows).
INSERT INTO recommendations (tenant_id, case_id, verdict, confidence, reasoning, evidence_ids, model, prompt_version, created_by)
VALUES (sqlc.arg(tenant_id), sqlc.arg(case_id), sqlc.arg(verdict), sqlc.arg(confidence), sqlc.arg(reasoning), sqlc.arg(evidence_ids),
        sqlc.arg(model), sqlc.arg(prompt_version), sqlc.arg(created_by))
ON CONFLICT (case_id) DO NOTHING
RETURNING *;

-- name: GetRecommendationForCase :one
SELECT * FROM recommendations WHERE tenant_id = $1 AND case_id = $2;
