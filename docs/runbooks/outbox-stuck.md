# Runbook: stuck outbox row

Alert: `OutboxRowStuck` (critical): the oldest unpublished row in the `outbox` table is more than 60 seconds old, for 1 minute. Normally it is under a second, because `cmd/outbox-relay` publishes every 500ms. `TargetDown` for `outbox-relay` explains the same symptom when the relay process is gone (see [consumer-lag.md](consumer-lag.md#the-lag-numbers-are-missing-or-stale)).

## Symptoms

- `cases.events` and `actions.events` stop receiving records. In the UI nothing breaks (cases and actions are committed in Postgres), but downstream consumers (triage, when it exists) see nothing new.
- `outbox_unpublished_rows` grows and `outbox_oldest_unpublished_age_seconds` keeps rising. Both are on the Grafana overview.

## Confirm

1. The numbers:

   ```
   curl -s localhost:9091/api/v1/query --data-urlencode 'query=outbox_oldest_unpublished_age_seconds'
   curl -s localhost:9091/api/v1/query --data-urlencode 'query=outbox_unpublished_rows'
   curl -s localhost:9091/api/v1/query --data-urlencode 'query=increase(outbox_relay_publish_failures_total[5m])'
   ```

   Failures rising means the relay is up and failing on a row; failures flat with the age rising means the relay is not running or not the active one.

2. The relay:

   ```
   docker compose ps outbox-relay
   docker compose logs outbox-relay | grep -E 'publish failed|relay (active|waiting)' | tail
   ```

   `outbox row publish failed` names the `row_id`, `topic` and `error` and has a `trace_id`. `outbox relay waiting for the relay lock` means this instance is a standby and another holds the Postgres advisory lock (it should be the active one; check for a leftover container).

3. The unpublished rows, oldest first (the relay stops at the first failure, so the first row is the blocker and everything after it waits):

   ```
   docker compose exec postgres psql -U casefile -c "select id, topic, key, created_at, length(payload) as bytes from outbox where published_at is null order by id limit 5"
   ```

## Likely causes

- Kafka is unreachable or slow (`docker compose ps redpanda`): every row fails; the relay recovers by itself when the broker returns.
- A row that can never be published: an invalid topic name, or a payload over the broker's maximum message size. The error in the log repeats for the same `row_id`. Ordering is strict, so this row blocks all rows behind it.
- The relay crashed, or the Postgres connection is down (`outbox backlog query failed` in the log).

## Mitigate

**Risk, before you touch anything.** The only way to unblock a row that can never be published is to mark it published without publishing it, and that event is then never delivered. Losing a `cases.events` row means the case-created event is never announced, so downstream consumers (triage) never learn the case exists; the case itself is intact in Postgres. Losing an `actions.events` row means an executed freeze or unfreeze is never announced downstream, although the account's status in Postgres has already changed. So try the safe fixes first, and capture the row before you skip it.

1. **Fix the cause and let the row publish (first choice).**
   - Broker or relay down: `docker compose start redpanda outbox-relay`. Rows publish in id order, at least once; duplicates are possible, and consumers match on `case_id` or `action_id`.
   - Topic missing or misnamed: create it (`docker compose exec redpanda rpk topic create <topic>`). The next retry (every 500ms) publishes the row.
   - Check `outbox_oldest_unpublished_age_seconds` returns to 0. Stop here if it does.

2. **Only if the row still cannot be published: capture it losslessly.** The payload is protobuf bytes, so keep it base64-encoded (the `replace` removes the line wraps psql's `encode` adds). This file is what lets you re-publish the event later; do not skip the row without it:

   ```
   docker compose exec -T postgres psql -U casefile -At -F '|' -c "select id, tenant_id, topic, key, replace(encode(payload,'base64'), E'\n', ''), headers, created_at from outbox where id = <row id>" > outbox-row-<row id>.txt
   cat outbox-row-<row id>.txt
   ```

   The columns are `id|tenant_id|topic|key|payload (base64)|headers (json, empty if null)|created_at`. Keep the file with the incident notes.

3. **Mark it published, so the rows behind it flow.** The relay's role (`casefile_app`) can set `published_at` (it has `UPDATE (published_at)` on `outbox`) but cannot delete or rewrite rows, so no owner role is needed:

   ```
   docker compose exec -T postgres psql postgres://casefile_app:casefile_app@localhost/casefile -c "update outbox set published_at = now() where id = <row id> returning id, topic, key"
   ```

   (`-U casefile`, the owner, works too.) Check `outbox_oldest_unpublished_age_seconds` drops to 0.

4. **Re-publish the captured event once the cause is fixed.** The app role may insert outbox rows, and the relay publishes the new row as usual. Use the values from the file (put `NULL` for empty headers). `<payload b64>` is the fifth column:

   ```
   docker compose exec -T postgres psql postgres://casefile_app:casefile_app@localhost/casefile -c "insert into outbox (tenant_id, topic, key, payload, headers) values ('<tenant>', '<topic>', '<key>', decode('<payload b64>', 'base64'), '<headers json>') returning id"
   ```

   The new row gets a new id, so it is published after rows written since, not in its original position: for the same case or account it can arrive out of order, and it may duplicate an event that was in fact delivered. Consumers must tolerate that. Trace headers are copied from the old row, so the event joins the original trace.

## Follow-up

- Record which row was skipped, why, and whether it was re-published, in `docs/incidents/`.
- If the cause was a bad payload or topic, find the writer that produced it and add validation there.
- Strict ordering makes one bad row block all others. A per-row retry limit with a quarantine state is a possible later change; it trades away the ordering guarantee.
