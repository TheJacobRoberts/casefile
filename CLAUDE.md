# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Status

Phase 1 in progress. The walking skeleton is in: an HTTP ingest service (`cmd/ingest`, `internal/ingest`) that validates payment events and publishes them, protobuf-encoded and keyed by account ID, to `payments.events`. It also has the scorer (`cmd/scorer`, `internal/scoring`: consumes `payments.events`, keeps Redis velocity counters, opens card-testing cases in Postgres) and the backoffice (`cmd/backoffice`, `internal/casework`: read-only `GET /v1/cases` and `GET /v1/cases/{id}`, no auth or RBAC yet; `GET /v1/cases` lists open cases by default, and an empty `?status=` lists every status). Audit and triage are not built yet. The build plan lives in `PLAN.local.md`, which is gitignored (`*.local.md`): read it for scope, phases and rationale, but never commit it or copy its personal or career details into tracked files.

## Commands

Everything goes through the `Makefile`. Dev tools (buf, golangci-lint, protoc-gen-go, sqlc, goose) are pinned as `tool` dependencies in a separate `go.tool.mod` and run with `go tool -modfile=go.tool.mod <tool>`, so no global installs are needed and the main module's dependency graph (and the Docker build) stays free of tool dependencies. Add new tools with `go get -modfile=go.tool.mod -tool <pkg>`; `go mod tidy -modfile=go.tool.mod` doesn't work in this layout, so manage tool pins only with `go get`. Keep buf on a release whose protobuf requirement is stable, so `gen/` headers show a stable protoc-gen-go. Only Go and Docker are required.

- `make verify`: the single check that matters (generate-check + lint + test). Run it before finishing any ticket; CI runs the same target.
- `make up` / `make down`: start or stop the Compose stack (Redpanda, Postgres, Redis, DynamoDB Local on `localhost:8000`, ingest on `localhost:8080` (HTTP) and `localhost:9090` (gRPC), backoffice on `localhost:8081`, scorer; Kafka on `localhost:9092`).
- `make generate`: regenerate protobuf code into `gen/` from `api/proto/` with buf, and Postgres query code into `internal/platform/db/sqlc/` with sqlc (from `internal/platform/db/migrations` and `queries`). Generated code is committed; edit the `.proto`, migrations or queries, never the output.
- `make generate-check`: buf lint and format check, and fail if `gen/` or the sqlc output is stale (`sqlc diff`).
- `make lint`: golangci-lint (config in `.golangci.yml`).
- `make test`: all Go tests with `-race`, including testcontainers integration tests (needs Docker). `go test -short ./...` skips the integration tests.

A 503 from ingest is ambiguous: the event may still be published, so deduplication needs a stable event identity. Ingest bounds each Kafka publish with `PUBLISH_TIMEOUT` (default 5s) and returns 503 when it fails.

The scorer also reads `IDEMPOTENCY_TTL` (see below). Card-testing thresholds are env config on the scorer, `CARDTEST_MIN_COUNT` (5), `CARDTEST_MAX_AMOUNT_MINOR` (500) and `CARDTEST_WINDOW` (10m), read in `scoring.CardTestingFromEnv`; they are meant to move into the single rules definition later. Send 5 payments of at most 5.00 for one account via ingest and `curl localhost:8081/v1/cases` shows the case.

**Ingest API contract.** `POST /v1/payments` requires an `Idempotency-Key` header (1 to 255 characters), scoped to the tenant. Missing or invalid: 400. Bad JSON: 400; validation errors: 422 (never recorded). First use: 202 `{event_id, account_id, status}`. Same key and same normalised payload (account ID trimmed, `occurred_at` as UTC) after the first request completed: the same 202 body, with header `Idempotency-Replayed: true`, nothing published. Same key, different payload: 409, before any publish, whether the key's record is pending or complete. Publish failure or key-store outage: 503; retry with the same key and the same payload. Env: `DYNAMODB_ENDPOINT` (default `http://localhost:8000`, with dummy credentials; compose sets `http://dynamodb:8000`), `AWS_REGION` (`us-east-1`), `IDEMPOTENCY_TABLE` (`idempotency`), `IDEMPOTENCY_TTL` (`24h`). Ingest creates the table and enables TTL at startup if missing.

**Idempotency flow (reserve, then complete).** The flow lives in the transport-neutral `ingest.Service.Submit(ctx, key, PaymentRequest) (Result{EventID, AccountID, Replayed}, error)`, with typed errors `ErrInvalidKey`, `ErrConflict`, `ErrUnavailable` and `*ValidationError`; the HTTP handler and the gRPC server (`ingest.GRPCServer`) only map them to status codes and both call the one shared `Submit` unchanged. `NewHandler` and `NewGRPCServer` take the same `*Service`, so its metrics are registered once. Records live in DynamoDB (table `idempotency`, hash key `pk` = `tenant#key`; attributes `request_hash`, `event_id`, `account_id`, `status`, `expires_at`) and hold protocol-neutral result fields, not HTTP status or body. `expires_at` is the table TTL attribute (epoch seconds); DynamoDB deletes lazily, so reads also treat an expired item as absent. States:

- **pending**: written by a conditional put *before* publishing. A different payload hash gets 409 immediately. The same hash proceeds to publish under the same `event_id`; this is the retry after a 503 and is never blocked or answered "in progress". Pending is never replayed, because the earlier publish's outcome is unknown.
- **complete**: set after a successful publish. Only complete records are replayed.

The ticket's "the key is recorded only after the publish succeeds" is read as "the *response* is recorded (the record marked complete) only after success". Reserving first is what stops a late-landing "failed" publish and a later different payload from both reaching Kafka under one `event_id`, and it makes concurrent first requests with different payloads resolve to one 202 and one 409 with exactly one event published. If marking complete fails after a successful publish, ingest still returns 202, counts it in `ingest_idempotency_record_failures_total`, and the key stays pending (a same-payload retry republishes the same `event_id`).

**Deterministic event ID.** `event_id` is a UUIDv5 of (tenant, idempotency key), not random. A 503 is ambiguous (the first publish may land late), so a retry must publish the same `event_id` as the late copy; the dedupe in ticket #6 matches on it. Do not reintroduce random event IDs. Same-payload concurrent requests can both publish; they carry the same `event_id`.

**gRPC ingest.** `northwind.payments.v1.PaymentIngestService/SubmitPayment` (`api/proto/northwind/payments/v1/ingest.proto`, generated into `gen/` with protoc-gen-go and protoc-gen-go-grpc, both pinned in `go.tool.mod`), served by the ingest binary on `GRPC_ADDR` (default `:9090`, `9090` in Compose) next to HTTP. The idempotency key is the request **metadata** entry `idempotency-key` (the counterpart of the `Idempotency-Key` header; exactly one entry, 1 to 255 characters), not a message field, so the message stays the payment and the key is handled the same way on both transports. The request builds the same `PaymentRequest` as the HTTP JSON body (`occurred_at` is a `Timestamp`), so keys are shared: a key first used over HTTP replays over gRPC and the reverse, replays carry `replayed: true`. Error codes: `InvalidArgument` for a missing or malformed key and for validation errors (the message lists `field: problem` and a `google.rpc.BadRequest` detail has one field violation per field), `AlreadyExists` when the key was used with a different payload (chosen over `FailedPrecondition` because the condition is "this key already exists", and it is the counterpart of HTTP 409), `Unavailable` for a publish or key-store failure (retry with the same key and payload), `Internal` otherwise. gRPC requests are counted on `/metrics` (the HTTP port) as `grpc_server_requests_total{method,code}` and `grpc_server_request_duration_seconds{method}` by `internal/platform/grpcserver`, which also enables server reflection. Try it: `go run github.com/fullstorydev/grpcurl/cmd/grpcurl@latest -plaintext -H 'idempotency-key: demo-2' -d '{"account_id":"acc-1","amount_minor":2500,"currency":"USD"}' localhost:9090 northwind.payments.v1.PaymentIngestService/SubmitPayment` (reflection supplies the schema; `grpcurl -plaintext localhost:9090 list` shows the services).

Try ingest: `curl -XPOST localhost:8080/v1/payments -H 'Idempotency-Key: demo-1' -d '{"account_id":"acc-1","amount_minor":2500,"currency":"USD"}'`. Metrics are at `/metrics`.

Not yet there: `make demo`.

## What this is

An event-driven fraud case-management backoffice in Go for a fictional fintech, Northwind Pay. Synthetic data only. One company; every table still carries `tenant_id`.

Planned stack: Go (one module), gRPC via buf plus HTTP/JSON, Kafka (Redpanda locally), Postgres (pgx, sqlc, goose), Redis, DynamoDB (Local in dev), Claude via the Anthropic API behind a `Model` interface, React + TypeScript (Vite) in `web/`, Prometheus/Grafana/OpenTelemetry, Docker Compose then kind, optional Terraform for AWS. Tests: `go test`, testcontainers, Vitest, k6. CI: GitHub Actions with golangci-lint.

## Architecture

Five bounded contexts, each a package under `internal/` with its own binary under `cmd/`: **ingest**, **scoring**, **casework**, **audit**, **triage**. Shared infrastructure (config, logging, metrics, tracing, Kafka, DB) goes in `internal/platform/`. Contexts talk only through Kafka events or gRPC; never import another context's internals.

**Shared Postgres schema.** The `accounts` and `cases` tables are shared infrastructure, not owned by one context. Migrations (goose, embedded, applied at startup under an advisory lock by both the scorer and the backoffice) and the sqlc-generated queries live in `internal/platform/db`. Scoring (the writer) and casework (the reader) each wrap `sqlc.Queries` behind their own small interface (`scoring.CaseOpener`, `casework.Reader`) and import only `internal/platform`, never each other. New tables follow the same pattern; add queries to `internal/platform/db/queries`.

**Scorer delivery.** `kafka.Consume` uses a consumer group with auto-commit off and commits an offset only after the handler succeeds; a failing record is retried in place. Nothing is dropped: an unparseable or invalid event makes `scoring.Processor.Handle` return an error wrapping `scoring.ErrPoison`, so it is retried and never committed. Because records are handled one at a time, a bad event stalls the whole scorer instance, not just its partition, and consumer lag grows. The dead-letter topic arrives in ticket #20. Velocity windows use the `ingested_at` timestamp ingest sets, not the client-supplied `occurred_at`. An open case on the same account and rule absorbs further hits (partial unique index), keeping the highest score.

**Duplicate-safe scoring (ticket #6).** Delivery is at least once and ingest can publish several records with one `event_id`, so scoring must tolerate copies. Velocity already counts an `event_id` once (sorted-set member). Decisions are deduped on the source event with a `processed_events` table `(tenant_id, event_id, ingested_at, processed_at)`. For every valid small payment, after the (idempotent) velocity update, `PostgresCases.RecordEvent` claims the event (`RecordProcessedEvent`) in one transaction that also holds the account upsert and case write when the rule fires. A duplicate claim skips the decision entirely (`applied=false`, logged "duplicate event skipped"): this matters because a redelivered below-threshold event would otherwise be re-scored against a count that has since grown, and could open a case or touch an open one. A crash before the transaction commits leaves no claim, so the redelivery decides it then. Because the claim is on the event and not on the case, a redelivery after the case closed opens nothing; a genuinely new event after a close opens a new case. **Retention is the idempotency key's lifetime**: `NewPostgresCases(pool, retention)` takes the scorer's `IDEMPOTENCY_TTL` (default `24h`, the same variable ingest reads; keep them equal), because after that a client may reuse a key and produce the same `event_id` for a new payment. Staleness is judged on the events' own `ingested_at`, not wall-clock: a copy whose `ingested_at` is at least the retention later than the stored claim's is a reused key and re-claims the row, so ordinary consumer lag neither suppresses a reused key nor lets a duplicate through. **Known edge cases** (the retention is only approximately the key's lifetime): (1) ingest accepts a same-payload retry of a pending key at any point within the TTL and each retry gets a fresh `ingested_at`, while the key's `expires_at` is set once at reservation and rounded down to whole seconds; if the first copy the scorer sees is a retry made D after reservation, a legitimate reuse of the key just after expiry can be treated as a duplicate for up to D (plus under a second of rounding). (2) Pruning uses `processed_at` while dedupe compares `ingested_at`, so correctness does depend on pruning not outrunning consumer lag: a retry published late in the TTL can have its claim pruned before it is processed if consumer lag exceeds the time left in the original claim's retention (minutes, for a retry near the end of the TTL), and the copy is then treated as new. The exact fix for both is to carry the key's reservation time (or a key generation) in the event and dedupe on that; this is a known follow-up. Pruning otherwise only bounds the table (hourly, `PruneProcessedEvents`). Non-small payments are not scored or claimed. `CloseCase` exists as an sqlc query so tests can simulate closing until casework actions arrive (#11).

**Rebalance safety in `kafka.Consume`.** Each assigned partition has a lease whose context is cancelled by `OnPartitionsRevoked`/`OnPartitionsLost` (and when the consumer stops). The handler receives the lease context, so a record stuck in the retry loop stops retrying when its partition is revoked and is abandoned without a commit; the new owner redelivers it. The commit runs under the same mutex as the revoke callback and re-checks the lease, so no commit can land after the revoke and rewind the new owner's offset. The handler can still run concurrently with the new owner for a moment, which is another reason scoring must be idempotent. This deliberately avoids `BlockRebalanceOnPoll`, which would hold up the whole group while one record retries.

Flow: ingest → `payments.events` → scorer (rules + Redis velocity counters) creates cases → outbox-relay publishes `cases.events` → triage-agent writes a recommendation → an analyst in the backoffice approves an action (e.g. freezing an account).

Invariants to preserve:

- **Transactional outbox.** Services write domain rows and an `outbox` row in one Postgres transaction; `cmd/outbox-relay` publishes them. No dual writes to DB and Kafka.
- **Idempotent ingest.** Duplicate requests are caught by the DynamoDB `idempotency` table, and `event_id` is derived from (tenant, key) so even an ambiguous retry is matchable.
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
