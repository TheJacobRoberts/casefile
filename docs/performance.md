# Performance: ingest load test and the first bottleneck

Measured on one laptop on 2026-12-14. These are development-stack numbers, not production numbers (see Caveats). Reproduce with `make up` then `make load` (script: `load/ingest.js`).

## Numbers for the README

- On one laptop (Apple M5, 10 cores, Docker VM with 10 CPUs and 7.7 GiB), the Compose stack took **800 payments/s through ingest and kept up end to end** for 3 minutes on a warmed-up stack: HTTP p50 about 9 ms, p99 between 82 and 244 ms across the batched runs (157.6 ms in a reviewer's independent 3-minute run), no errors, scorer lag under 200 records. 1,000/s passed once (p99 110 ms) and failed once (p99 267 ms); 1,200/s and up collapses.
- The first bottleneck found was the scorer and the backoffice projector committing a Kafka offset after every record. At 1,000/s their consumer lag grew to about 7,000 records and did not recover. Batching commits (commit-after-success kept) kept that lag under 100. It did not make ingest p99 reliably better: the batched 1,000/s runs gave 110 ms and 267 ms.
- Not production numbers: DynamoDB Local, a single-node dev-mode Redpanda, everything (including k6) on one machine.

## Hardware and environment

| | |
|---|---|
| Machine | Apple M5, 10 cores, 24 GiB RAM, macOS 26.4 |
| Docker | Docker Desktop, engine 29.8.0, VM allotted 10 CPUs and 7.75 GiB |
| Stack | the whole Compose stack (Redpanda, Postgres, Redis, DynamoDB Local, Jaeger, Prometheus, Grafana, ingest, scorer, backoffice, outbox-relay, triage-agent) and k6, all on that one machine |
| k6 | `grafana/k6:1.5.0` in a container on the Compose network, hitting `http://ingest:8080` (so no host port forwarding in the path); it used about 50% of one core at 1,000 req/s |
| Versions | Redpanda v24.3.18 (`--mode=dev-container --smp=1`), DynamoDB Local 3.3.2 (`-inMemory`), Postgres 17, Redis 7 |

## Load profile and mix

Script `load/ingest.js`, executor `ramping-arrival-rate`. Each step ramps to its rate for 5 to 20 s and holds; per-step latency covers the hold only. Every request is `POST /v1/payments` with a unique `Idempotency-Key`, so each one does the full path: DynamoDB reserve, Kafka publish with ack from all in-sync replicas, DynamoDB complete.

- 98% "normal" requests: one of 5,000 accounts picked uniformly, 10.00 to 500.00 in USD, EUR or GBP, always from that account's one device. These fire no rule.
- 2% "suspect" requests: one of 100 accounts, 0.50 to 5.00, rotating over 5 devices per account. They fire `card_testing` and `device_sharing` almost immediately.
- `velocity_burst` never fired (5,000 accounts at 1,000/s is 12 payments per account per minute, far below the 40 floor).
- In the 3-minute 1,000/s run, `scorer_rule_hits_total` was about 7,600 for about 215,000 events (about 3.5%). So the heavy path (account upsert, case write, timeline, audit, outbox row) ran for a few percent of events, not for most. A production mix with more rule hits would load Postgres harder than this.
- SLO used for pass/fail: p99 under 250 ms and error rate under 0.1% per step (`SLO_P99_MS`, `MAX_ERR_RATE`), plus consumer lag that stays bounded. The script's thresholds cover the first two; lag was read from Prometheus (`kafka_consumer_group_lag`).

## Results

### Step ramp, before the fix (per-record commits)

60 s holds, fresh stack. Same script, rates 400 to 1,250. (Run on the original code; the lag column is the scorer's.)

| target/s | achieved/s | p50 ms | p95 ms | p99 ms | errors | SLO | scorer lag |
|---|---|---|---|---|---|---|---|
| 400 | 400 | 7.9 | 13.7 | 18.6 | 0 | pass | about 0 |
| 600 | 600 | 8.7 | 17.5 | 170.7 | 0 | pass | about 0 |
| 800 | 800 | 8.9 | 16.2 | 64.8 | 0 | pass | under 150 |
| 1,000 | 999 | 9.9 | 21.6 | 138.3 | 0 | pass | grew to 3,700 and then 36,000 |
| 1,250 | 1,111 | 562 | 4,335 | 5,297 | 2.7% | FAIL | still growing |

At 1,000/s ingest still passed its own SLO while the scorer was falling behind (it processed at most about 910/s), so ingest acceptance overstates what the system sustains.

### Step ramp, after the fix (`COMMIT_BATCH=100`, the default)

60 s holds, fresh stack, 30 s warm-up at 400/s first.

| target/s | achieved/s | p50 ms | p95 ms | p99 ms | errors | SLO | scorer lag |
|---|---|---|---|---|---|---|---|
| 400 | 400 | 8.3 | 13.7 | 15.7 | 0 | pass | 0 |
| 600 | 600 | 8.5 | 14.4 | 26.8 | 0 | pass | 0 |
| 800 | 800 | 8.8 | 15.6 | 81.6 | 0 | pass | under 20 |
| 1,000 | 999 | 9.7 | 28.3 | 266.9 | 0 | FAIL (p99 only) | under 200 |
| 1,200 | 1,007 | 28 | 5,433 | 8,215 | 4.2% | FAIL | grew |
| 1,400 | 1,345 | 771 | 5,829 | 7,508 | 0 | FAIL | grew |

Above about 1,000/s ingest falls off a cliff (queueing: k6 reached 3,000 active VUs and dropped about 15,000 iterations), so the later rows mix recovery and overload and are shown only to mark where it breaks.

### Sustained, 3 minutes per run (180 s hold, 20 s ramp, warmed stack, fresh stack per run)

| run | commit | rate | p50 ms | p95 ms | p99 ms | errors | max lag (scorer / backoffice) | verdict |
|---|---|---|---|---|---|---|---|---|
| A800 | per record | 800/s | 8.7 | 17.4 | 93 | 0 | 184 / 325, back to 0 | pass |
| B800 | batched 100 | 800/s | 8.6 | 19.3 | 244 | 0 | 19 / 44, back to 0 | pass (p99 close to the limit) |
| A1000 | per record | 1,000/s | 9.8 | 135 | 598 | 0 | 4,462 / 7,052, backoffice still 1,720 at the end | FAIL |
| B1000 | batched 100 | 1,000/s | 9.2 | 18.2 | 110 | 0 | 56 / 78, back to 0 | pass |

Each cell is a single run, all on a warmed-up stack (a 30 s run at 400/s first). The ingest p99 moves a lot between runs at the same rate, so treat p99 near 250 ms as noise-level. At 800/s it was 93 ms (per-record commits), 244 ms and 82 ms (batched; the 82 ms is from the step ramp) and 157.6 ms in a reviewer's own 3-minute run. The 93 versus 244 ms difference is variance, not an effect of the commit mode: the commit change touches the consumers, not the ingest path, and p50 and p95 were the same in both runs (8.6 to 8.7 ms and 17 to 19 ms). The p99 is set by a handful of slow requests (max 240 ms against 849 ms), such as a GC pause, a Redpanda flush or a DynamoDB Local pause, and with about 144,000 requests per run one second of such stalls moves it.

### Sustained numbers

- **Ingest acceptance:** 1,000/s was held for 3 minutes once and failed the p99 limit in the 60 s step run. I would not claim it. **800/s is the rate that passed every time.**
- **End to end (ingest, scorer, backoffice projection, outbox, triage):** **about 800/s sustained** with the fix; 1,000/s held in one 3-minute run. Without the fix the pipeline sustained less than 1,000/s because the consumers' lag grew without bound there.
- Outbox backlog never exceeded 1 row (cases open at a few per second at most with this mix), and the triage group on `cases.events` stayed at lag 0. Nothing was dead-lettered.

## The first bottleneck

**End to end: the consumers' synchronous per-record offset commit (and strictly serial handling).**

Evidence:

1. Before the fix, `kafka_consumer_group_lag{topic="payments.events"}` for the `scorer` and `backoffice-account-context` groups grew at 1,000/s (3,700 to 36,000 in the step run; 4,462 and 7,052 in the A1000 run) while ingest stayed healthy. `rate(scorer_events_processed_total[30s])` topped out at about 910/s and the backoffice's `casework_payment_events_processed_total` at about 860/s.
2. Neither consumer was CPU-bound: about 45% of one core each at that rate (`docker stats`). They were waiting.
3. Jaeger, `payments.events process` spans (the handler): mean 0.5 to 0.6 ms (scorer: Redis velocity about 0.19 ms, Postgres claim and case write about 0.35 ms). Wall time per record at saturation was about 1.1 ms, so about half of each record was outside the handler span (the fetch loop, the commit, scheduling). I did not measure the commit's share directly; item 4 below suggests it is about 0.1 ms.
4. A/B drain test (scorer stopped, about 92,000 events queued, scorer alone started, same machine): per-record commits drained at about 1,580/s, batched at about 1,900/s (one run each, lag sampled every 3 s, so roughly 10% resolution). So the commit is a real cost, but the gain from removing it alone is about 20% (roughly 0.1 ms per record). At 1,000/s the two consumers also compete with each other and with ingest for Redpanda and Postgres on the same VM, which is why the A1000 pipeline fell behind while the isolated test suggested room (about 880/s each when both drained a backlog at once).

Earlier review hypotheses, checked:

- "Scorer commits each record synchronously and handles one at a time": confirmed as above (partly: the effect is moderate in isolation and decisive under contention).
- "Outbox relay publishes one row at a time, about 78 rows/s": not stressed. This mix opens few cases, so the backlog stayed at 0 to 1 rows. The limit was not measured here and is unchanged.
- "Every payment fires rules": not true in this profile (about 3.5% did). The case-write path was not the limit at that rate.
- "processed_events and Redis `firstseen` kept 24 h, about 86M keys/day at 1k/s": sized from the live stack after about 213,000 events: Redis held 218,669 keys in 32.8 MB (about 150 bytes per key, all key types), and `processed_events` was 46 MB (about 216 bytes per row with its index). Linear extrapolation to 86M events/day gives about 13 GB of Redis and about 18 GB of Postgres for the dedupe tables alone. Fine for a demo, not something to run at 1k/s for a day on this laptop's 7.75 GiB VM. Not tested at that scale; no fix made.
- "Each ingest request does a DynamoDB put, a Kafka ack wait, then an update": confirmed. At 400/s the ingest span is about 10 ms, of which the Kafka publish with all-ISR ack is about 6.8 ms; the two DynamoDB calls and the rest are about 3 ms. The Kafka ack dominates the latency floor.

### Fix

`kafka.WithBatchedCommits(n)` (`internal/platform/kafka/consumer.go`). The scorer and the backoffice use it with `COMMIT_BATCH` (default 100; 1 behaves like the old per-record commit). It commits the newest processed offset per partition after n records, after 1 s, at the end of every fetch, and straight after a dead-lettered record. Invariants kept:

- an offset is committed only after its handler (and every earlier record on that partition) succeeded; a failing record is still retried in place and nothing behind it is committed;
- the lease check and the revoke mutex wrap the batch commit as before, so a revoked partition is never committed;
- a dead letter is committed right after its publish is acknowledged, so the DLQ behaviour is unchanged.

What changes: after a crash up to n already-processed records are redelivered. A graceful stop flushes the batch before the leases end, and the revoke callback commits the revoked partitions' processed records while their lease is still valid. A graceful stop can redeliver at most the one record in flight, because its handler's context is cancelled and it may report an error (a reviewer saw pgx return `commit: context canceled` for a transaction that had committed) after its work committed. A rebalance can redeliver at most one in-flight record per revoked partition. Only a crash redelivers up to n. Handlers must stay idempotent. Each pending record is kept with the lease it was processed under and is only committed under that lease, so a partition revoked, re-assigned and revoked again cannot commit a stale offset. The batch entry stays in the pending set after the revoke commit, so the poll loop's own flush has to find the lease revoked and skip it. Both handlers are idempotent by `event_id` (`processed_events`, the projector's `ON CONFLICT DO NOTHING`), so those are the duplicate path they already handle. Tests in `internal/platform/kafka/batchcommit_test.go`: the committed offset never runs ahead of the handler, including across a failing record, with far fewer commits than records; a dead-lettered record is committed while the next is still in flight; fewer records than n over several partitions are all committed within 5 s of going idle; a graceful stop commits the processed records while the next is in flight; and a consumer blocked in a handler that ignores its context while its partition is revoked cannot rewind the new owner after it is released. I checked that each of these fails when its mechanism is removed (no dead-letter flush, no end-of-fetch flush, no revoked check).

`COMMIT_BATCH` below 1 or not a number silently becomes the default, 100 (`config.Int` ignores non-positive values); use 1 for per-record commits. Both services log the effective value at startup (`commit_batch`). The existing per-record tests are unchanged and still pass (the default `Consume` without the option commits per record; the triage agent uses it).

Before and after: see the sustained table (A vs B) and the two step ramps. At 1,000/s the lag went from 7,000 (and not recovering) to under 100.

## The next limit: ingest itself, left alone

With the fix the scorer and backoffice are no longer first. The pipeline now breaks in ingest at about 1,000 to 1,200/s with the consumers running. Evidence and what I did not do:

- With the scorer and backoffice **stopped**, ingest held 1,200/s for 45 s (p50 9.1, p95 33.5, p99 157 ms, no errors) but failed at 1,500/s (error rate 6.5%, p99 7.7 s). So the consumers take about 200 to 300/s of ingest headroom from the same VM, and ingest alone breaks around 1,300 to 1,500/s.
- Collapse mode: ingest CPU rises from about 65% at 1,000/s to 400% or more and its memory climbs, with DynamoDB Local at 80% rising to 140% of a core. Redpanda sat at only 5 to 12% (stats include its single reactor core), so it was not saturated. A standalone Go loop of reserve plus complete against DynamoDB Local (stack idle) reached about 2,700 pairs per second at 8 concurrent workers, so DynamoDB Local alone has headroom over 1,300/s; the cliff is a queueing spiral across ingest, DynamoDB Local and the shared CPU, not one clean saturated resource. I did not isolate it further (no pprof on ingest; the standalone loop was a throw-away program and is not in the repo).
- What a fix would be: cap in-flight requests in ingest and shed load with 503 instead of queueing, then profile ingest under load. Real DynamoDB and a multi-broker Kafka would change the picture, so tuning against these local components would not carry over. Left as a follow-up.

## Caveats

- One laptop, one run per cell, and wall-clock noise: p99 near the SLO varies by 2x to 3x between identical runs.
- k6, the Docker VM and the monitoring stack (Prometheus, Grafana, Jaeger with tracing on every request) share the same 10 CPUs and 7.75 GiB.
- DynamoDB Local (in-memory, SQLite-backed, JVM) has very different latency and throughput from real DynamoDB. Redpanda runs single-node in dev mode (`--smp=1`), one broker so "all ISR" acks mean one replica, no durable-disk guarantees to speak of. Postgres, Redis and everything else are single instances with default settings, and Docker Desktop on macOS adds its own I/O overhead.
- Traffic is synthetic and the account mix is mine; rule-hit rate (about 3.5%) strongly affects scorer cost.
- The 3-minute holds are short. They do not test the 24 h dedupe retention, table growth, pruning, or Kafka retention.
- The load test is a measurement, not a CI gate, and is not part of `make verify`.

## Running it

```
make up
make load                                     # default step ramp 100 .. 1600, 60 s holds; stops at the first step that breaks a threshold (checked only after 30 s of a step)
make load RATES=800,1000 STEP=180             # chosen steps
make load RATE=800 DURATION=180               # one step
make load ABORT=false RATES=400,800,1200      # keep going past a failing step (ABORT defaults to false for a single rate)
make load-check                               # syntax check (k6 inspect), not part of verify
```

A step cut short by an abort shows its achieved rate over the time it actually held, marked `aborted after Ns`. The k6 container runs as your uid and gid so it can write `load/results` on Linux too. The summary table is printed and written to `load/results/summary.md` (full JSON in `summary.json`; the directory is gitignored). Env settings are listed at the top of `load/ingest.js`. Read lag and the rest in Prometheus (`localhost:9091`) or Grafana (`localhost:3000`) while it runs. To compare commit modes, `COMMIT_BATCH=1 make up` (per record) against the default.
