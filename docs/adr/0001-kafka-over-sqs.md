# 0001. Kafka instead of SQS for the event backbone

Status: Accepted, 2026-12-14.

## Context

Payments, cases and actions have to reach several independent readers. `payments.events` is read by the scorer and by the backoffice's account-context projector. `cases.events` is read by the triage agent, and `actions.events` is published for downstream consumers. Three needs follow:

- Events for one account (or one case) must be handled in order, or a velocity count and a case's state go wrong.
- A new consumer must be able to read the same events without the producer changing, and without taking events from the others.
- After a bug is fixed, events that were refused must be reprocessable. See the [incident review](../incidents/2026-12-14-poison-event-stalls-consumers.md).

## Decision

Use Kafka, with Redpanda as the local broker (`compose.yaml`). Topics have six partitions (`kafka.EnsureTopics`). Records are keyed so that ordering follows the entity: `payments.events` and `actions.events` by `account_id`, `cases.events` by `case_id`. Each service reads in its own consumer group through `kafka.Consume` (`internal/platform/kafka`), which commits an offset only after the handler succeeds and retries a failing record in place. Unparseable records go to `payments.events.dlq` or `cases.events.dlq` with infinite retention and are put back by hand with `cmd/dlq-replay`. The topics and their partitioning are the contract between contexts (`api/proto`, generated into `gen/`).

## Consequences

- Per-key ordering and independent groups come from the platform: the scorer and the backoffice read one topic at their own pace, and lag is a per-group number (`kafka_consumer_group_lag`, with the [lag runbook](../runbooks/consumer-lag.md)).
- The log is retained, so replay is an offset change or a republish, not a request to the producer. The DLQ and `cmd/dlq-replay` rest on this ([runbook](../runbooks/dead-letter-queue.md)).
- Delivery is at least once. Consumers must tolerate copies: the scorer claims each `event_id` once in `processed_events`, the projector inserts with `ON CONFLICT DO NOTHING`, and the triage consumer skips events it has already handled. This is real work in every consumer, and the idempotency edge cases in [ADR 0005](0005-dynamodb-for-idempotency-keys.md) come from it.
- Ordering holds only within a partition and a key. Nothing orders a case event against a payment event.
- A bad record needs explicit handling. Before ticket #20 one malformed event stalled every partition of both payment consumers, because records are handled one at a time. The DLQ fixed that. A failing DLQ publish still stalls the consumer.
- Rebalances need care. `kafka.Consume` gives each partition a lease context so a record is not committed after the partition moved; this is code SQS would not have needed.
- It costs more to run than a managed queue: a broker, partitions to size and lag to watch. The k8s manifests and the dashboards carry that cost. See [performance](../performance.md) for what one local broker sustained.

## Alternatives considered

- **SQS standard queue.** No ordering, so a per-account sequence is lost. It also delivers each message to one consumer, so a second reader means SNS fan-out and a queue per reader.
- **SQS FIFO with message group IDs.** Gives per-key order and a built-in dead-letter queue, and is the closest fit. Rejected because it still has no retained log to re-read (a consumed message is gone), a second reader still needs fan-out, and each FIFO queue has its own throughput limits. Fan-out would have meant rebuilding what consumer groups already give.
- **Postgres as the queue** (`SELECT ... FOR UPDATE SKIP LOCKED`). Fine for one reader, and the outbox ([ADR 0002](0002-transactional-outbox.md)) uses Postgres for that step. For payment volume it would load the database that holds cases and the audit log.
- **Run SQS or Kinesis on AWS.** The project runs locally by default (DynamoDB Local, Redpanda), and Kafka's API is the same locally and in a cluster.
