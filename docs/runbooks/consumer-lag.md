# Runbook: consumer lag and stalled consumers

Alerts that link here: `ConsumerLagGrowing`, `ConsumerLagHigh`, `ScorerEventsFailing`, `ConsumerLagStale`, `ConsumerLagAbsent`, `TargetDown`. Rules and thresholds: `deploy/prometheus/alerts.yml`. See them with `curl -s localhost:9091/api/v1/alerts` or `http://localhost:9091/alerts` (Compose; no notifications are sent anywhere).

Two consumer groups read `payments.events`: `scorer` (opens cases) and `backoffice-account-context` (the account context shown on a case). The lag monitor lives in `outbox-relay`, not in the consumers, so lag is still reported when a consumer is dead.

## Symptoms

- `ConsumerLagGrowing` (critical): a group is more than 100 records behind and was still growing 3 minutes ago, for 2 minutes. New payments are not being scored, so fraud is not being detected.
- `ConsumerLagHigh` (warning): more than 100 records behind for 10 minutes, growing or not. A stalled consumer with no new traffic looks like this.
- `ScorerEventsFailing` (warning): more than 5 `error` results in 2 minutes (one transient error does not fire it): a dependency is failing and the record is retried every second, counted each time. A malformed event no longer fires this: it is dead-lettered once (`DeadLetteredRecords`, see `docs/runbooks/dead-letter-queue.md`).
- Analysts: no new cases for fresh card-testing traffic; the case account context (`GET /v1/cases/{id}/account`) does not show recent payments.

## Confirm

1. Which group, how far behind (per partition):

   ```
   curl -s localhost:9091/api/v1/query --data-urlencode 'query=max by (group, topic, partition) (kafka_consumer_group_lag)'
   ```

   Healthy is a few records. Do not sum without `max by (partition)` first: each relay instance reports the same lag.

2. What the broker thinks (run from the repo root; `redpanda` is the Compose service):

   ```
   docker compose exec redpanda rpk group describe scorer
   docker compose exec redpanda rpk group describe backoffice-account-context
   ```

   `MEMBERS 0` or `STATE Empty` means that consumer is down. `MEMBERS 1` with a `CURRENT-OFFSET` that does not move on one partition while `LOG-END-OFFSET` grows means it is stuck on a record.

3. Is the consumer running, and what does it log?

   ```
   docker compose ps scorer backoffice
   docker compose logs scorer | grep -E 'processing failed|dead-letter publish failed' | tail -3
   docker compose logs backoffice | grep -E 'processing failed|dead-letter publish failed' | tail -3
   ```

   A failing dependency logs `processing failed, retrying` once a second with the same `partition` and `offset`. A malformed record is not retried: it logs `poison record moved to the dead-letter topic` once. Repeated `dead-letter publish failed, retrying` means the DLQ publish itself is failing (see the fallback below). Each line has a `trace_id`: open `http://localhost:16686/trace/<trace_id>` in Jaeger to see the attempt.

4. Is the scorer erroring?

   ```
   curl -s localhost:9091/api/v1/query --data-urlencode 'query=increase(scorer_events_processed_total{result=~"poison|error"}[2m])'
   ```

   `poison` counts malformed events, each once, because they are dead-lettered. `error` is a dependency (Postgres, Redis) failing: check `docker compose ps postgres redis` and the scorer log's `error` field. Slow but healthy: lag grows without any failures logged; look at `scorer_event_duration_seconds` on the Grafana dashboard.

5. Read the stuck record (replace the partition and offset with the ones in the log). Do not copy the value from a terminal: it is raw protobuf (or garbage) and does not survive copying. Write it to a file as base64:

   ```
   docker compose exec -T redpanda rpk topic consume payments.events -p 5 -o 0 -n 1 -f '%p %o %k{base64} %v{base64} %h{%k{base64}:%v{base64},}\n' > poison-5-0.txt
   cat poison-5-0.txt
   ```

   The file has one line: `partition offset key value headers`, each base64 (headers are `key:value,` pairs, empty if none).

## Likely causes

| Evidence | Cause |
| --- | --- |
| `rpk group describe` shows no members | The consumer crashed or was stopped. `docker compose start scorer`, then read its logs for why it died. |
| `dead-letter publish failed, retrying` repeating for one partition and offset | A poison record whose dead-letter publish is failing. See the fallback below. |
| `DeadLetteredRecords` firing, lag near 0 | A malformed event was moved aside; see `docs/runbooks/dead-letter-queue.md`. Not a stall. |
| `result="error"` rising, Postgres or Redis errors in the log | Dependency outage. Fix the dependency; the consumer resumes by itself. |
| No errors, lag grows during a burst, then shrinks | Slow consumer or a load spike. It is catching up; watch the trend. |
| Group state `PreparingRebalance` or members flapping | Rebalance. Usually brief; if it persists, restart the consumer. |
| Only `backoffice-account-context` is behind | Its projector is failing on a DB error (it has no failure metric yet; use its log), or its dead-letter publish is failing. |

## Mitigate

**Consumer down or dependency failing.** Start the consumer or fix the dependency. Nothing else is needed: offsets are committed only after a record is handled, so it resumes where it stopped and the lag drains. Alerts resolve once lag is back under 100, or no longer growing (`ConsumerLagHigh` resolves when lag is under 100).

**Poison event, fallback (only when the dead-letter publish itself is failing).** A malformed record is normally moved to `payments.events.dlq` and skipped by the consumer, with no action needed. If Kafka rejects the dead-letter publish, the consumer keeps retrying the publish without committing, and every payment behind it, on any partition (records are handled one at a time), is not scored. Fix the broker or the `payments.events.dlq` topic first: the consumer then recovers by itself. Only if that cannot be done, skip the record by moving the group's committed offset past it, by hand.

**Risk, before you run anything.** The skipped record is never processed by that group. If it was a genuine payment mis-flagged as poison, that payment is not scored, so a case it would have opened may never open, and Redis velocity counters miss it. That is why capturing it (step 1) is required, not optional. Do not seek to `--to end`: that silently drops every unprocessed payment on the partition. The same record is stuck for `backoffice-account-context` at the same offset, so both groups need the skip.

1. **Capture the record first** (confirm step 5 above produced a non-empty `poison-<partition>-<offset>.txt`). To check the capture is exact, decode it and compare it with a raw read; `cmp` prints nothing when they match:

   ```
   docker compose exec -T redpanda rpk topic consume payments.events -p 5 -o 0 -n 1 -f '%v' > raw.bin
   awk '{print $4}' poison-5-0.txt | base64 -d > decoded.bin
   cmp raw.bin decoded.bin && echo capture matches
   ```

2. Stop the consumer so the group is empty (`rpk group seek` refuses an active group):

   ```
   docker compose stop scorer
   ```

3. Commit the offset **after** the poison one (a committed offset is the next record to read, so poison offset plus one). The example skips offset 0 on partition 5:

   ```
   docker compose exec -T redpanda sh -c 'echo "payments.events 5 1" > /tmp/skip && rpk group seek scorer --to-file /tmp/skip'
   ```

   The file takes `topic partition offset` lines. Only partitions listed in the file change.
4. Start the consumer again: `docker compose start scorer`. Check `rpk group describe scorer` shows lag draining.
5. Repeat steps 2 to 4 for `backoffice-account-context` (stop and start `backoffice`; the same `/tmp/skip` file works).
6. `ScorerEventsFailing` counts over 2 minutes, so it stays firing for about 2 minutes after the skip; the lag alerts resolve when lag drops under 100.

**Replaying a captured record (only after the cause is fixed).** If the record was a real payment that failed for a reason now fixed, produce it again to the same partition with the same key, decoding the base64 (it lands at the end of the partition under a new offset; headers are not restored, which only loses the trace link):

```
awk '{printf "%s %s\n", $3, $4}' poison-5-0.txt | docker compose exec -T redpanda rpk topic produce payments.events -p 5 -f '%k{base64} %v{base64}\n'
```

Replay is safe to repeat: the scorer dedupes on `event_id` (`processed_events`), and the backoffice projector inserts with `ON CONFLICT DO NOTHING`. A genuinely malformed record is dead-lettered again, so do not replay one; it is for records that were valid. For records already in the DLQ use `cmd/dlq-replay` (`docs/runbooks/dead-letter-queue.md`) instead. The capture and replay commands were checked byte-for-byte (the value, including non-UTF-8 bytes, round-trips).

## The lag numbers are missing or stale

`ConsumerLagStale`, `ConsumerLagAbsent` and `TargetDown` mean the lag alerts above cannot be trusted: a stalled consumer would not page.

- `TargetDown`: `curl -s localhost:9091/api/v1/query --data-urlencode 'query=up == 0'` names the job. If it is `outbox-relay`, that process (which runs the lag monitor) is down: `docker compose ps outbox-relay`, `docker compose logs outbox-relay | tail`, then `docker compose start outbox-relay`. For other jobs, start the service and read its logs.
- `ConsumerLagStale` (relay up, poll old): the monitor cannot reach Kafka. `curl -s localhost:9091/api/v1/query --data-urlencode 'query=increase(kafka_consumer_group_lag_poll_failures_total[5m])'` rises, and the relay logs the poll error. Check `docker compose ps redpanda`.
- `ConsumerLagAbsent`: no series for one group (the alert names it). The relay is down, has not completed a first poll since starting, or `LAG_GROUPS` and `LAG_TOPIC` are wrong for this environment.
- While the monitor is blind, check lag by hand with `rpk group describe`.

## Follow-up

- File an incident note with the event's partition, offset and value and when it was skipped (`docs/incidents/`).
- Find where the malformed event came from. Ingest validates payments, so a bad record means a producer bypassed it (the seed tool's `-malformed-event` does, deliberately).
- The dead-letter topic `payments.events.dlq` (ticket #20) replaces the by-hand skip for both consumers.
- Alert thresholds are demo values; tune them in `deploy/prometheus/alerts.yml` and keep the header comment there in sync.
