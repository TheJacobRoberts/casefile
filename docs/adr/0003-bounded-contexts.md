# 0003. Five bounded contexts that share only the platform packages

Status: Accepted, 2026-12-14.

## Context

The system has five jobs with different rates of change and different failure behaviour: accepting payments (must stay up), scoring them (stateful, fast), running cases (human, transactional), keeping the audit log (append-only, read by auditors) and advising on cases (slow, an external model). If they share internals, a change to the case table or the agent's prompt reaches the ingest path.

## Decision

Each context is a package under `internal/` with its own binary under `cmd/`:

| Context | Package | Binary |
| --- | --- | --- |
| ingest | `internal/ingest` | `cmd/ingest` |
| scoring | `internal/scoring` | `cmd/scorer` |
| casework | `internal/casework` | `cmd/backoffice` |
| audit | `internal/audit` (query side) | mounted in `cmd/backoffice` |
| triage | `internal/triage` | `cmd/triage-agent` |

Rules:

- A context imports `internal/platform` (Kafka, Postgres, authz, config, metrics, tracing) and the generated event contract in `gen/`, never another context. Today none does: `internal/ingest`, `internal/scoring`, `internal/casework`, `internal/audit` and `internal/triage` import no other context package.
- Contexts talk through Kafka events (`payments.events`, `cases.events`, `actions.events`) or HTTP/gRPC. Triage calls the backoffice over HTTP, with its own credential, like any client. See [ADR 0004](0004-agent-cannot-act.md).
- A context that needs another's data builds its own read model from events. The backoffice consumes `payments.events` in its own group (`backoffice-account-context`) into `account_payments` and `account_devices`, rather than reading the scorer's tables or calling ingest.
- Cross-context behaviour is tested in `e2e/`, which drives the public handlers and consumers.
- The audit write API (`internal/platform/audit`) lives in the platform so any context writes its entry in its own transaction. The query side is the audit context.

## Consequences

- Casework can be redeployed, or its database load can rise, without touching ingest. A broker outage stalls the backoffice's account context but not its API.
- **The boundary is a convention, not a build rule.** There is no import-lint (the repo has no `depguard` setting), so the property above holds because of review and CLAUDE.md. A violation would pass `make verify`.
- **Not fully separate.** The contexts share one Postgres schema. `accounts` and `cases` are shared tables: scoring writes them, casework reads and updates them, and each wraps the sqlc queries in its own small interface (`scoring.CaseOpener`, `casework.Reader`). The scorer's `RecordEvent` and casework actions lock rows in both tables and needed an ordering rule to avoid a deadlock (`FOR NO KEY UPDATE`, in [the casework design notes](../design/casework.md)). A schema change is a change for both.
- Audit is a context by package and API, not by deployment: it has no binary or database of its own and shares the backoffice's port. Splitting it later is possible because it imports only the platform.
- `IDEMPOTENCY_TTL` is read by both ingest and the scorer and must match. That is coupling through configuration that no compiler checks.
- Duplicated read models cost storage and lag. The account context is eventually consistent and can show `unknown` for an account the scorer has not created yet.
- More binaries to run: Compose and the kind manifests run five Go services (ingest, scorer, backoffice, outbox-relay, triage-agent) plus their dependencies, and each needs its own metrics, health check and alerts.

## Alternatives considered

- **One service with packages.** Simpler to run and one deploy, but nothing stops the ingest path from calling casework code, and one panic or slow query affects every job.
- **Fully separate services and databases** (each context owns its tables). The cleaner boundary. Rejected as too much for a project this size: it would need an events or API hop for `accounts` and `cases`, which both scoring and casework use transactionally. The shared schema was kept and is stated as a compromise.
- **Enforce the rule with `depguard` or a test that checks imports.** Not done. It is cheap and would be the first thing to add.
