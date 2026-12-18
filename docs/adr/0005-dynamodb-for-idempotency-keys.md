# 0005. DynamoDB for idempotency keys

Status: Accepted, 2026-12-14.

## Context

A payment producer that times out must be able to retry safely. Ingest accepts a request with an `Idempotency-Key` header (or the `idempotency-key` gRPC metadata entry), scoped to the tenant. It must answer a retry with the original result, reject the same key with a different payload, and do both under concurrent requests. A publish failure (a 503) is ambiguous: the event may still reach Kafka later. Keys must expire so the store does not grow.

## Decision

Keep the keys in a DynamoDB table (`idempotency`; DynamoDB Local in development), behind the `idempotency.Store` interface (`internal/platform/idempotency`). Ingest creates the table and enables TTL at startup.

- **Reserve, then complete.** A conditional put reserves the key as `pending` before publishing. Same hash after that proceeds under the same `event_id` (the retry after a 503, never blocked); a different hash is a 409 before anything is published. After a successful publish the record is marked `complete` (conditional on the request hash). Only `complete` records are replayed, with `Idempotency-Replayed: true`, because the outcome of a pending key's earlier publish is unknown.
- **Deterministic event ID.** `event_id` is a UUIDv5 of (tenant, key) (`ingest.newEventID`). A late copy from a failed attempt and its retry carry the same ID, so consumers can deduplicate on it.
- **Expiry.** The record has `expires_at` (epoch seconds), the table's TTL attribute. DynamoDB deletes lazily, so reads also treat an expired item as absent. `IDEMPOTENCY_TTL` defaults to 24 hours.
- **One flow for both transports.** `ingest.Service.Submit` serves HTTP and gRPC, so a key used over one replays over the other.

## Consequences

- A conditional write gives the atomic check-and-set the problem needs, without locks, and TTL removes old keys with no cleanup job.
- The key store is a dependency of ingest. If it is down, ingest answers 503 and publishes nothing. The producer retries with the same key and payload.
- Reserving first means the key can stay pending (for example if marking complete fails after a successful publish). Ingest still returns 202 and counts `ingest_idempotency_record_failures_total`; a same-payload retry republishes the same `event_id`. So Kafka can carry several records for one key, and scoring must tolerate that. It does: `processed_events` claims each `event_id` once in the scorer.
- **Known edge cases.** The scorer's dedupe retention is `IDEMPOTENCY_TTL`, only approximately the key's lifetime. A retry made late in the TTL gets a fresh `ingested_at`, while `expires_at` is set once at reservation, so if the first copy the scorer sees is a retry made D after reservation, a legitimate reuse of the key just after expiry can be treated as a duplicate for up to D (plus under a second of rounding). D can be close to the whole TTL. Pruning the claims uses `processed_at` while dedupe compares `ingested_at`, so a copy that arrives after its claim was pruned (consumer lag longer than the time left) is treated as new. The exact fix is to carry the key's reservation time in the event. It is a known follow-up.
- A second datastore means a second thing to run, monitor and provide in the kind cluster. Cross-store consistency (DynamoDB, then Kafka) is handled by the protocol above and not by a transaction.
- Keys are held for the TTL only, so the guarantee is time-limited by design.

## Alternatives considered

- **Postgres table with a unique index.** The simplest option, and it would work. It would add load to the database that holds cases and the audit log, needs a cleanup job for expired keys, and ingest would have a dependency on a database it does not otherwise use. The ingest path was kept apart from the case database ([ADR 0003](0003-bounded-contexts.md)).
- **Redis `SET NX` with expiry.** Fast and has TTL, but the Redis here holds short-lived counters we can lose. Losing a key silently allows a duplicate payment.
- **Random event IDs plus consumer dedupe only.** A retry after an ambiguous 503 would carry a different ID than a late copy of the first attempt, so nothing could match them.
- **Record the key only after a successful publish.** Lets a late-landing "failed" publish and a later request with a different payload both reach Kafka under one key. Reserving first closes that.

The conditional put and the TTL are the reasons for DynamoDB. A Postgres table would also have been defensible. See [ADR 0002](0002-transactional-outbox.md) for how the other direction (database to Kafka) is made safe.
