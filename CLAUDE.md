# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Status

Pre-code. The repo holds only `LICENSE` (MIT) and an empty `README.md`. The build plan lives in `PLAN.local.md`, which is gitignored (`*.local.md`): read it for scope, phases and rationale, but never commit it or copy its personal or career details into tracked files.

There are no build, lint or test commands yet. When they exist they go through the `Makefile` (planned: `make up`, `make demo`); update this section as they land.

## What this is

An event-driven fraud case-management backoffice in Go for a fictional fintech, Northwind Pay. Synthetic data only. One company; every table still carries `tenant_id`.

Planned stack: Go (one module), gRPC via buf plus HTTP/JSON, Kafka (Redpanda locally), Postgres (pgx, sqlc, goose), Redis, DynamoDB (Local in dev), Claude via the Anthropic API behind a `Model` interface, React + TypeScript (Vite) in `web/`, Prometheus/Grafana/OpenTelemetry, Docker Compose then kind, optional Terraform for AWS. Tests: `go test`, testcontainers, Vitest, k6. CI: GitHub Actions with golangci-lint.

## Architecture

Five bounded contexts, each a package under `internal/` with its own binary under `cmd/`: **ingest**, **scoring**, **casework**, **audit**, **triage**. Shared infrastructure (config, logging, metrics, tracing, Kafka, DB) goes in `internal/platform/`. Contexts talk only through Kafka events or gRPC; never import another context's internals.

Flow: ingest → `payments.events` → scorer (rules + Redis velocity counters) creates cases → outbox-relay publishes `cases.events` → triage-agent writes a recommendation → an analyst in the backoffice approves an action (e.g. freezing an account).

Invariants to preserve:

- **Transactional outbox.** Services write domain rows and an `outbox` row in one Postgres transaction; `cmd/outbox-relay` publishes them. No dual writes to DB and Kafka.
- **Idempotent ingest.** Duplicate requests are caught by the DynamoDB `idempotency` table.
- **Partition keys.** Payment and action events are keyed by `account_id`, case events by `case_id`, to keep ordering per entity.
- **Dead letters.** Unparseable events on `payments.events` go to `payments.events.dlq`, replayed by hand.
- **Append-only audit.** Every change and every agent tool call writes `audit_log` (with `actor_kind` human/agent/system). The app's DB role has INSERT only on that table.
- **RBAC** on every backoffice action.

## Triage agent guardrails

The agent proposes; it never acts.

- Its tools are read-only (`get_case`, `get_account_history`, `get_device_graph`, `get_similar_cases`). Do not add write tools; the backoffice rejects agent credentials on action endpoints.
- Output must match a JSON schema (verdict, confidence, reasoning, cited evidence IDs). Invalid output is retried once, then the case is marked "needs manual triage".
- Cited evidence IDs must exist in the tool results.
- Per-case limits: at most 8 tool calls, a token budget and a timeout.
- Golden cases and the eval runner live in `evals/`. CI runs them against a stub or recorded model, never the live API.

## Conventions

- Services expose `/metrics` and propagate trace context from the start. Logs are structured JSON via `slog` with trace IDs.
- Unit tests are table-driven. Integration tests use real dependencies through testcontainers, not mocks.
- Architecture decisions go in `docs/adr/`, runbooks in `docs/runbooks/`, incident reviews in `docs/incidents/`.
