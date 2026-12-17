# 0002. Transactional outbox instead of dual writes

Status: Accepted, 2026-12-14.

## Context

A new case must exist in Postgres and also be announced on `cases.events`. An executed freeze must change `accounts.status` and be announced on `actions.events`. Writing to the database and then to Kafka (or the reverse) can fail between the two: a case with no event, so triage never sees it, or an event for a change that rolled back, so the system announces something that did not happen.

## Decision

The writer inserts an `outbox` row in the same transaction as the domain change, through `outbox.Add(ctx, tx, Message)` (`internal/platform/outbox`). `cmd/outbox-relay` (`outbox.Relay`) publishes the rows to Kafka, waits for the acknowledgement, then sets `published_at`. The payload is protobuf (`northwind.cases.v1.CaseEvent`, `northwind.actions.v1.ActionEvent`). Rows carry the trace context, so a consumer continues the trace.

Details that matter:

- **At least once.** A crash between the ack and the mark republishes that row. Consumers match on `case_id` or `action_id` and ignore copies.
- **One active relay.** The relay takes a Postgres session advisory lock (`pg_advisory_lock`) on a dedicated connection. A second instance waits as a standby and takes over when the first one's session ends.
- **Per-key order.** Ids are allocated at insert, not commit, so a lower id can commit later. The relay therefore selects `published_at IS NULL ORDER BY id`, not an id watermark, and a late row is still published (`TestLateCommitWithLowerIDIsNotLost`). Order for one case holds because writers update the case row first and call `outbox.Add` after, so the row lock orders writers for that key and id order equals commit order.
- **Least privilege.** The app role can insert rows and update `published_at` only, so it cannot rewrite or delete one.
- **What is published.** Only case creation and executed actions. Absorbed hits, closes, reopens and rejections write no row.

## Consequences

- A case never exists without its event, and no event exists for a rolled-back change. This is the point.
- Delivery is delayed by the poll interval (`POLL_INTERVAL`, 500ms) and relay health becomes part of the pipeline: if the relay stops, cases still open and nothing downstream hears about them. The alerts `OutboxRowStuck` and `TargetDown` cover it, with the [runbook](../runbooks/outbox-stuck.md).
- **Head-of-line blocking.** The relay stops a batch at its first failure, to keep order. A row that can never be published (a bad topic name, for instance) blocks every row behind it, across all keys. The cost of strict ordering is that one bad row stops the whole stream until someone fixes it or marks it published by hand, as the runbook describes.
- One relay is a throughput ceiling and a single point of failover delay. Scaling it would mean partitioning the table by key, which is not built. Published rows are never pruned; that would be an owner-run job.
- The rule for writers is easy to break: insert the outbox row before locking the keyed row and per-key order is lost. It is documented in [the casework design notes](../design/casework.md) and CLAUDE.md, and exercised by tests, not enforced by the type system.

## Alternatives considered

- **Dual write** (commit, then publish). Loses events on a crash between the two. Publish first and an event can describe a change that never committed.
- **Change data capture** (Debezium on the Postgres WAL). Removes the relay's polling and the table, but adds Kafka Connect and replication slots to run, and it is more infrastructure than this system needs.
- **Kafka transactions.** They cover Kafka-to-Kafka work; they cannot include a Postgres commit.
- **Publish from the scorer or backoffice request path and retry on failure.** Ties request latency and availability to the broker, and a process crash still loses the pending retry.
