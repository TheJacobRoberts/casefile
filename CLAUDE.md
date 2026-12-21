# CLAUDE.md

An event-driven fraud case-management backoffice in Go for a fictional fintech, Northwind Pay. Synthetic data only. One company; every table still carries `tenant_id`.

The build plan is `PLAN.local.md`, gitignored (`*.local.md`). Read it for scope and rationale; never commit it or copy its personal or career details into tracked files. The spec is GitHub issue #1 and the build tickets are #2–#30, all built.

## Where to read before changing something

Each area's contracts, invariants, env vars and gotchas live in `docs/design/` ([index](docs/design/README.md)). Read the file for the area you touch before writing code, and update it in the same change when behaviour changes.

| Touching | Read |
|---|---|
| `internal/ingest`, `cmd/ingest`, idempotency, gRPC | `docs/design/ingest.md` |
| `internal/scoring`, `internal/platform/rules`, Redis windows | `docs/design/scoring.md` |
| `internal/platform/kafka`, consumers, DLQ, `cmd/dlq-replay` | `docs/design/kafka.md` |
| `internal/casework`, `internal/audit`, identity, authz, outbox, migrations | `docs/design/casework.md` |
| `web/` | `docs/design/ui.md` |
| tracing, `/metrics`, dashboards, `alerts.yml`, runbooks | `docs/design/observability.md` |
| `internal/triage`, `cmd/triage-agent`, `evals/` | `docs/design/triage.md` and `evals/README.md` |
| `deploy/k8s`, `deploy/terraform`, `scripts/aws.sh` | `docs/design/deploy.md` and `docs/aws-demo.md` |
| tests, `testsupport`, `cmd/seed`, `e2e/`, `make demo` | `docs/design/testing.md` |

Review checks every change against `CODING_STANDARDS.md`.

## Commands

Everything goes through the `Makefile` (`make help` lists targets). Go, Docker and Node (version in `web/.nvmrc`) are required.

- `make verify` is the one check that matters: generate-check, lint, tests, manifest validation, web typecheck and tests, and the agent evals (stub and recordings). CI runs the same target.
- `make test` runs `go test -race -p 2 ./...` with testcontainers. `-p 2` is deliberate: more packages at once overloads Docker Desktop. `go test -short ./...` skips integration tests.
- `make up` / `make down` start and stop the Compose stack; `make demo` plays the whole story. There is one stack for every checkout (fixed project name and ports): `scripts/stack-guard.sh` makes both refuse while another checkout or worktree owns it.
- `make mutate DIFF=HEAD PKG=./internal/...` mutation-tests the changed lines of the named packages (gremlins); `make mutate-web` does the same for the changed lines under `web/src` (Stryker; `FILES="src/Queue.tsx"` for whole files), and its survivors are tests to write; `make screenshots` (stack up and seeded) writes PNGs of the UI, Grafana and the README diagram to `screenshots/`, which Read displays.
- `make generate` regenerates `gen/` (buf) and `internal/platform/db/sqlc/` (sqlc). Generated code is committed: edit the `.proto`, migrations or queries, never the output.
- Dev tools are pinned in `go.tool.mod` and run as `go tool -modfile=go.tool.mod <tool>`. Add one with `go get -modfile=go.tool.mod -tool <pkg>`; `go mod tidy -modfile=go.tool.mod` does not work in this layout.
- `make evals-live`, `make tf-plan`, `make tf-apply` and `make tf-destroy` spend money: run them only with the user's explicit approval.

## Architecture

Five bounded contexts, each a package under `internal/` with its own binary under `cmd/`: **ingest**, **scoring**, **casework**, **audit**, **triage**. Shared infrastructure (config, logging, metrics, tracing, Kafka, DB) goes in `internal/platform/`. Contexts talk only through Kafka events or HTTP/gRPC; never import another context's internals.

Flow: ingest → `payments.events` → scorer (rules + Redis velocity counters) opens cases → outbox-relay publishes `cases.events` → triage-agent writes a recommendation → an analyst requests an action (e.g. a freeze) and a lead approves it in the backoffice.

Invariants to preserve:

- **Transactional outbox.** Domain rows and their `outbox` row commit in one Postgres transaction; `cmd/outbox-relay` publishes them. No dual writes. Update the keyed entity's row first, then `outbox.Add`.
- **Idempotent ingest.** Keys live in DynamoDB; `event_id` is a UUIDv5 of (tenant, key), never random.
- **At-least-once consumers.** Every handler is idempotent; a poison record (`kafka.ErrPoison`) is dead-lettered, any other error is retried in place.
- **Partition keys.** Payment and action events by `account_id`, case events by `case_id`.
- **Append-only audit.** Every change and every agent tool call writes `audit_log` (actor_kind human/agent/system) in the same transaction. The app role has INSERT and SELECT only on it. Entries about a case or account set `case_id` and `account_id`.
- **RBAC** through `authz.Check` on every backoffice action; denials are audited.
- **New tables** get explicit grants for `casefile_app` in their migration; there are no default privileges.

## Triage agent guardrails

The agent proposes; it never acts. Its four tools are read-only; do not add write tools. Output must match the JSON schema and cite only evidence IDs from tool results; invalid output is retried once, then the case goes to manual triage. Per-case limits cap tool calls, tokens and time. Tool output is untrusted data and reaches the model only in tool-result turns. Tests and CI never call the live API.

## Conventions

- Logs are structured JSON via `slog`; on request and handler paths use the `*Context` methods so lines carry `trace_id`.
- Unit tests are table-driven. Integration tests use real dependencies through testcontainers, not mocks. Kafka tests take topic names from `testsupport.Topic` and unique consumer groups, and never call `t.Parallel`.
- Architecture decisions go in `docs/adr/`, runbooks in `docs/runbooks/`, incident reviews in `docs/incidents/`.
- The Anthropic key lives in the macOS Keychain (service `casefile-anthropic-api-key`). Read it only inside `$(security find-generic-password -a "$USER" -s casefile-anthropic-api-key -w)` in the one command that needs it; never echo, log or write it.
