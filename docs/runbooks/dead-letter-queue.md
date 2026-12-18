# Runbook: dead-lettered records (`payments.events.dlq`)

Alerts that link here: `DeadLetteredRecords` (warning: any dead letter) and `DeadLetterBurst` (critical: more than 10 from one group in 5 minutes, see [a burst of dead letters](#a-burst-of-dead-letters)). Rule: `deploy/prometheus/alerts.yml`. See it with `curl -s localhost:9091/api/v1/alerts` or `http://localhost:9091/alerts`; the "Dead letters" row of the Grafana dashboard (`http://localhost:3000`) shows records dead-lettered by group and the topic's size.

## What happened

A consumer of `payments.events` (the `scorer` or the backoffice's `backoffice-account-context`) read a record its handler says can never be processed: it is not a valid `PaymentEvent` protobuf, or it lacks `event_id`, `tenant_id`, `account_id` or `ingested_at`. Retrying cannot fix that, so the consumer published the record to `payments.events.dlq`, committed past it, and carried on. Payments behind it were processed normally; consumer lag does not grow.

What it costs: **that record was not scored and not projected by that group.** If it was a real payment, the case it would have opened may be missing and the account context lacks it, until it is replayed. Ingest validates every payment, so a bad record means a producer bypassed ingest or a contract changed (the seed tool's `-malformed-event` bypasses it deliberately).

Facts to rely on:

- One DLQ topic for every group. Each group reads `payments.events` independently, so one bad record produces **one DLQ record per group** that refused it (usually two: `scorer` and `backoffice-account-context`). The `dlq.consumer-group` header tells them apart.
- Only permanently bad records are dead-lettered. A database or Redis outage is retried in place (that is `ScorerEventsFailing` and the lag alerts, not this one).
- Delivery to the DLQ is at least once: after a rebalance the same record can be dead-lettered twice.
- The DLQ record has the original key, value and headers byte for byte, plus these headers:

  | Header | Meaning |
  | --- | --- |
  | `dlq.source-topic`, `dlq.source-partition`, `dlq.source-offset` | where the record came from |
  | `dlq.consumer-group` | which group refused it |
  | `dlq.error` | the handler's reason (first 1024 bytes) |
  | `dlq.timestamp` | when it was dead-lettered (RFC 3339, UTC) |
  | `dlq.traceparent` | trace context of the dead-letter publish (the record's own `traceparent` is untouched) |

## Inspect

How many records, and from which group:

```
curl -s localhost:9091/api/v1/query --data-urlencode 'query=increase(kafka_consumer_dead_lettered_total[1h])'
curl -s localhost:9091/api/v1/query --data-urlencode 'query=kafka_topic_records'
```

`kafka_topic_records{topic="payments.events.dlq"}` is the number of records the DLQ holds. Replaying does **not** remove them (and the topic has infinite retention, see DLQ retention), so it never falls after a replay: read the counter increase, not the size, to see what is new.

Read the records (headers and the value as hex, since it is binary):

```
docker compose exec -T redpanda rpk topic consume payments.events.dlq -o :end -f 'dlq offset=%o key=%k\n%h{  %k=%v\n}  value(hex)=%v{hex}\n'
```

`-o :end` reads from the start up to the current end and exits (`-n N` would hang if fewer than N records exist). Or let the replay tool list them; it publishes nothing unless you pass `-execute`:

```
go run ./cmd/dlq-replay
```

The scorer and backoffice also logged it at WARN (`poison record moved to the dead-letter topic`, with `partition`, `offset` and a `trace_id`; open `http://localhost:16686/trace/<trace_id>` in Jaeger).

## Decide the cause

| `dlq.error` | Cause | Fix |
| --- | --- | --- |
| `unparseable: proto: cannot parse invalid wire-format data` | The value is not a `PaymentEvent` (a producer wrote something else to the topic, or a contract drifted). | Find the producer from the key and the `traceparent` header (if any). Nothing about the record can be fixed here: if it was a real payment, have it re-sent through ingest (a new idempotency key), which is cleaner than replaying garbage. |
| `missing event_id, tenant_id, account_id or ingested_at` | A producer omitted a required field. | Fix the producer. A replay only helps if the consumers' validation was wrong; the record itself is unchanged by replay. |
| Anything else | A bug in a handler marked a record poison. | Fix and deploy the handler, then replay. |

Replaying the same bytes only succeeds if the consumer changed. **A record that is still malformed is simply dead-lettered again** (a new DLQ record, a new alert), so replaying a genuinely malformed record is harmless and pointless.

## Replay

Only after the cause is fixed and deployed. `cmd/dlq-replay` reads the DLQ as it is now and publishes each selected record to its `dlq.source-topic` with the original key, value and headers, minus every `dlq.*` header. **It is a dry run unless you pass `-execute`**: run it first, read the list, then repeat the same command with `-execute`.

```
go run ./cmd/dlq-replay                               # dry run: list everything, publish nothing
go run ./cmd/dlq-replay -group scorer -execute        # only what the scorer refused
go run ./cmd/dlq-replay -offset 1 -execute            # only the DLQ record at offset 1 (-partition for another partition)
go run ./cmd/dlq-replay -from-offset 4 -execute       # only DLQ offset 4 and later
```

`-brokers` (env `KAFKA_BROKERS`, default `localhost:9092`) and `-topic` (default `payments.events.dlq`) are the other flags.

Safety rules, so a wrong flag cannot copy a topic into `payments.events`:

- A record with no `dlq.source-topic` header is **refused**, and so is one whose source topic is not on the allowlist (`payments.events`; `-allow-topic a,b` adds more). If any selected record is refused the whole run stops with `refusing to replay` and **nothing is published**, even with `-execute`; the dry-run output marks each refused record. `-topic some.other.topic` therefore fails instead of replaying it.
- When two selected DLQ records are the same source record (the same topic, partition and offset refused by two groups) it is published **once**; it goes to the end of the partition of its key under a new offset and **both** groups read it again, so replaying one group's record is enough. Choose `-group` when only one group's handler was wrong.

**Replaying twice: use `-from-offset`.** Replay does not remove records from the DLQ. A record that is still bad is dead-lettered again as a **new** DLQ record (the replayed copy has a new source offset, so it cannot be matched to the original). A second "replay everything" therefore republishes the original and the copy, and each of those is dead-lettered again, so the DLQ grows. After a replay, note the DLQ's end offset (`rpk topic describe payments.events.dlq -p` shows `HIGH-WATERMARK`, or `kafka_topic_records` as the count) and on later replays pass `-from-offset <that offset>` so only records dead-lettered since are selected. If a replayed record was fixed by your change nothing new appears and there is nothing to replay.

Replay is safe to repeat as far as the data goes. The scorer dedupes on `event_id` (`processed_events`) and the backoffice projector inserts with `ON CONFLICT DO NOTHING`, so a group that already handled a record ignores the copy. The replayed record is a new Kafka record, so lag briefly shows it.

Check: `kafka_consumer_dead_lettered_total` does not increase after the replay (if it does, the record is still bad), and for a real payment the case or account context now shows it.

## A burst of dead letters

`DeadLetterBurst` (critical) means one group dead-lettered more than 10 records in 5 minutes. One odd record is a data problem; a burst is an outage that looks healthy: every payment from some producer is being moved aside, so the scorer is not scoring and the projector is not projecting, while lag stays near 0 and no lag alert fires.

1. Read a few DLQ records (Inspect above) and compare the `dlq.error` values and keys. The same error for many keys, and a growing `kafka_topic_records`, is a contract break.
2. Find what changed on the producer side: a deploy of ingest or of anything writing to `payments.events`, a changed `PaymentEvent` schema (`api/proto/`), a handler change that made valid records fail validation. Roll that back or fix it.
3. Once new records flow normally (`kafka_consumer_dead_lettered_total` stops rising), replay the backlog with `cmd/dlq-replay` (dry run first). Because a burst can be thousands of records, replay in a single `-execute` after checking the dry run's count, and note the end offset for `-from-offset`.

## DLQ retention

`payments.events.dlq` is created (by the scorer, the backoffice and outbox-relay, whichever starts first) with `retention.ms=-1` and `retention.bytes=-1`: the broker never deletes dead letters. The broker's default retention would otherwise delete records nobody replayed, and a dead-lettered payment that was never scored would vanish without a trace. The cost is that the topic only grows; it holds a few records in normal operation and the volume is bounded by how long a burst lasts. Check the setting with:

```
docker compose exec redpanda rpk topic describe payments.events.dlq -c
```

A topic that already existed keeps its old settings (creation only sets them on a new topic). Fix one by hand:

```
docker compose exec redpanda rpk topic alter-config payments.events.dlq --set retention.ms=-1 --set retention.bytes=-1
```

Trimming the topic after everything is dealt with is a deliberate manual act, not automatic.

## The triage agent's DLQ (`cases.events.dlq`)

The triage agent (group `triage-agent`) dead-letters records of `cases.events` that can never be handled: not a valid `CaseEvent`, a `case_id` that is not a UUID, a `tenant_id` other than this deployment's, or a case the backoffice answers `case not found` for (checked on the first call of a run only). Everything above applies with these differences: the topic is `cases.events.dlq`, `dlq.consumer-group` is `triage-agent`, the alert's `group` and `topic` labels name it (`topic="cases.events"`), and a case that never got a recommendation is the effect (no scoring is lost). The topic has the same infinite retention and is created by the agent and by outbox-relay; `kafka_topic_records{topic="cases.events.dlq"}` is its size.

Replay needs the topic and an allowlist entry, because the replay tool only republishes to `payments.events` by default and refuses anything else:

```
go run ./cmd/dlq-replay -topic cases.events.dlq -allow-topic cases.events                # dry run
go run ./cmd/dlq-replay -topic cases.events.dlq -allow-topic cases.events -execute
```

Replaying a case event is safe: the agent stores at most one recommendation per case, so a case that already has one is skipped without calling the model.

## When the DLQ publish itself fails

If the broker rejects or times out the dead-letter publish, the consumer does **not** commit and keeps retrying the publish once a second (`dead-letter publish failed, retrying` in the log). That looks like the old stall: `ConsumerLagGrowing`, `ConsumerLagHigh`, no `kafka_consumer_dead_lettered_total` increase. Fix Kafka (`docker compose ps redpanda`) and it resolves on its own. If the DLQ topic cannot be fixed, use the manual capture-and-skip fallback in `docs/runbooks/consumer-lag.md` (section "Poison event, fallback").

## Follow-up

- Write an incident note in `docs/incidents/` for any real (not drill) dead letter.
- `docs/incidents/2026-12-14-poison-event-stalls-consumers.md` is the review of the drill that introduced the DLQ.
- Nothing trims the DLQ topic (see DLQ retention); delete or trim it only on purpose, after the records have been replayed or written off.
