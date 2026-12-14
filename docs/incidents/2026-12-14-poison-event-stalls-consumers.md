# Incident review: a malformed event stalls both payment consumers

Status: resolved (fix shipped with ticket #20). Type: **drill** on the local Compose stack, not a production incident. Format: blameless; it describes how the system behaved, not who did what.

## Summary

One record on `payments.events` that was not a valid `PaymentEvent` stopped both consumers of the topic, the scorer and the backoffice account-context projector. Each retried the record once a second and never committed, so nothing behind it on any of the six partitions was scored or projected. The #19 alerts caught it, but only after about 1 to 3 minutes, and the only remedy was a manual offset skip. The fix moves such records to `payments.events.dlq`, commits past them and keeps going. A replay tool puts them back once the cause is fixed.

## Impact

Before the fix, in the drill (one bad record, then 5 payments/s of background traffic over 20 accounts):

- No payment was scored after the bad record: the scorer's `scored` counter stayed at 5 (the card-testing payments from before the bad record) for the whole run, so no case could open. In production that is fraud going undetected for every account, not just the one that sent the bad record.
- Case account context stopped updating (the backoffice consumer stalled at the same offset).
- Lag grew about 150 records per 30 seconds (the traffic rate) on both groups, reaching 1640 after 5m 45s, and would have kept growing without limit.
- The scorer retried the record about once a second (338 `poison` results in 5m 45s), each retry a log line and a span.

No data was lost: the offset was never committed and the record was never dropped.

After the fix, the same drill: lag stayed 0 on both groups at every sample, and payments behind the bad record were scored (`scored` rose from 5 to 444 as traffic ran).

## Timeline (UTC, 2026-12-14, from the drill runs)

Before the fix (build of commit 13243ab, run in a scratch worktree; times from a poll of Prometheus every 15s):

| Time | Event |
| --- | --- |
| 04:16:39 | Card-testing scenario seeded; case opens (5 payments scored). Baseline: lag 0 on both groups. |
| 04:17:02 | `go run ./cmd/seed -malformed-event` publishes one non-protobuf record (key `seed-malformed`, partition 5, offset 0). |
| 04:17:13 | `ScorerEventsFailing` pending (9 `poison` results already). Background traffic started at 04:17:13. |
| 04:17:43 | Lag 140 on both groups (first sample over 100). `ConsumerLagGrowing` and `ConsumerLagHigh` pending. |
| 04:18:13 | `ScorerEventsFailing` firing (about 70 s after the record). |
| 04:19:44 | `ConsumerLagGrowing` firing for both groups (about 2m 40s after the record; lag 740). |
| 04:22:46 | Last sample: lag 1640 per group, `scored` still 5, `poison` 338. `ConsumerLagHigh` was still pending (10m `for`). |
| 04:22:50 | Diagnosis from the scorer log: `processing failed, retrying`, partition 5, offset 0, `poison payment event: unparseable`, with a `trace_id`. Jaeger shows the one span with `messaging.kafka.offset 0`. `rpk group describe scorer` shows one member, total lag 1686, and no committed offset on five of the six partitions (the sixth is at 5): the whole instance is stalled, not just partition 5. |
| later | Drill ended with `make down` (the only recovery then, since the by-hand skip was not needed for a throwaway stack). |

After the fix (this change):

| Time | Event |
| --- | --- |
| 04:58:03 | Card-testing scenario seeded. |
| 04:58:27 | Malformed event published. Both consumers log `poison record moved to the dead-letter topic` (partition 5, offset 0, logged at 04:58:27.21) and commit past it. |
| 04:58:37 | Next poll: `DeadLetteredRecords` firing for `scorer` and `backoffice-account-context`; `kafka_consumer_dead_lettered_total` is 1 for each. Lag 0. Background traffic starts. |
| 04:58:52 | `scored` 69, lag 0, still firing. |
| 05:29:16 | Background run done: `scored` 444, lag 0 at every sample (the host was suspended for part of this run, so later samples are sparse). |
| 05:29:22 | Replay check: `go run ./cmd/dlq-replay -group scorer -execute` (the first version of the tool had `-dry-run` and published by default; review hardening made a dry run the default) re-publishes the record once; both groups dead-letter it again (`poison` 2, DLQ offsets 2 and 3), showing a still-malformed record is safely dead-lettered again. |

DLQ contents after the run: two records per bad record, one per group, each with the original key and value bytes (`ffff20736565643a...`) and the headers `dlq.source-topic=payments.events`, `dlq.source-partition=5`, `dlq.source-offset=0`, `dlq.consumer-group`, `dlq.error`, `dlq.timestamp`, `dlq.traceparent`. `kafka_topic_records{topic="payments.events.dlq"}` reported 2.

## Root cause

The shared consumer (`kafka.Consume`) had one failure policy for every handler error: retry in place, never commit. That is right for a database outage and wrong for a record that can never be processed. The handlers already knew the difference (`scoring.ErrPoison`, `casework.ErrPoison`), but nothing acted on it, so a permanently bad record behaved as an infinite transient failure. Records are handled one at a time per consumer, so one bad record blocked every partition of the instance.

Contributing factors:

- The invariant "unparseable events go to `payments.events.dlq`" was written down but not built. The backoffice consumer, added later, copied the same stall.
- `ScorerEventsFailing` counted poison retries, so it fired on the stall, but it said nothing about what to do and was the scorer's alone.
- Detection depended on lag crossing 100 records and a 2 minute `for`, so with light traffic the first alert took minutes.
- Nothing in ingest could have prevented it: ingest validates payments, and the bad record was written to Kafka directly (as any producer bypassing ingest could).

## What worked

- The #19 alerts fired for both groups, and lag was measured outside the stalled processes.
- Logs and traces located the record (partition and offset) directly: the log line carries the `trace_id`, and the span carries the partition and offset.
- Nothing was dropped; the record and all later records were intact.

## Fix

- `kafka.Consume` takes `WithDeadLetterTopic`. When a handler error satisfies `errors.Is(err, kafka.ErrPoison)`, the record is published to the dead-letter topic with its original key, value and headers and the `dlq.*` headers, the publish is acknowledged, and only then is the offset committed (still under the partition lease, so a revoked partition is never published or committed after the revoke; a publish already in flight can duplicate, so DLQ delivery is at least once). A failing DLQ publish is retried without committing. Any other error keeps retrying in place and is never dead-lettered.
- `scoring.ErrPoison` and `casework.ErrPoison` are `kafka.Poison` sentinels, so both consumers use it with no copied code. Both `cmd/scorer` and `cmd/backoffice` create `payments.events.dlq` at startup.
- One DLQ topic for both groups, distinguished by the `dlq.consumer-group` header, rather than one per group. A poison record is a property of the record, so one topic means one place to look, one size metric, one alert and one replay tool, and a new consumer group needs no new topic. The cost is two DLQ records for a record both groups refuse; the replay tool publishes the source record once.
- Metrics and alerts: `kafka_consumer_dead_lettered_total{group,topic}`, `kafka_topic_records{topic}` (DLQ size, from the lag monitor in outbox-relay), a `DeadLetteredRecords` alert with promtool tests, and a Dead letters row on the dashboard. `ScorerEventsFailing` now counts `error` results only.
- Replay: `cmd/dlq-replay` (`-group`, `-offset`, `-from-offset`, `-allow-topic`, `-execute`) lists by default and publishes only with `-execute`, refuses (publishing nothing) any record without `dlq.source-topic` or whose source topic is not on the allowlist (`payments.events`), and re-publishes to the source topic with the `dlq.*` headers stripped.
- DLQ retention: the topic is created with `retention.ms=-1`, so unreplayed dead letters are never deleted. A second alert, `DeadLetterBurst` (critical, more than 10 from one group in 5 minutes), covers a contract break that dead-letters every payment while lag stays at 0.
- Runbooks: `docs/runbooks/dead-letter-queue.md` is new; `consumer-lag.md` keeps the manual skip as the fallback for when the DLQ publish itself fails.

## Follow-ups

- **Silent data gap.** A dead-lettered payment is not scored until someone replays it. A single record is a warning; a burst is critical (`DeadLetterBurst`). Decide who owns the DLQ.
- **Both groups must be replayed, or neither:** replaying republishes to the shared topic, so both groups read it again; the dedupe on `event_id` makes that safe, but it is worth a test against a real fixable record (all drill records were genuinely malformed).
- **No Alertmanager**, so nothing is sent anywhere; the alert is visible only in Prometheus.
- **The DLQ is never drained.** Replay does not remove records and the topic has infinite retention, so `kafka_topic_records` never falls. A second replay-all republishes records that were dead-lettered again; use `-from-offset`. Consider a replayed marker.
- **DLQ publish failure** still stalls a consumer, as before; it has no dedicated alert (the lag alerts catch it). A counter of failed dead-letter publishes would shorten diagnosis.
- **Producer that bypassed ingest.** The seed tool's `-malformed-event` is the drill's source; in production, find any producer writing to `payments.events` other than ingest.
- Timing: first lag alert took about 2m 40s because of the 2 minute `for`; acceptable for a stall, but the dead-letter alert now fires on the first poll.
