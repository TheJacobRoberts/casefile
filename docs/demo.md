# Demo walkthrough

About ten minutes, on the local Compose stack. Everything here is synthetic data and DEVELOPMENT ONLY credentials.

Needs Docker, Go and (for the UI) Node. Start with:

```
make demo
```

It runs `make up`, waits until the services answer, then plays the card-testing story through the public APIs: five small payments through ingest, the scorer opens a case, the outbox relay publishes it, the triage agent (stub model, no API key) attaches a recommendation, an analyst requests a freeze and a lead approves it. It then replays the shared-device ring and velocity burst scenarios and 20 seconds of background traffic, and prints the case ID it used. Run it again any time: each run uses fresh accounts and idempotency keys, so it adds a new case and changes nothing that exists. `make down` removes everything.

**On kind.** `make kind-demo` runs the same story against the local kind cluster (see CLAUDE.md, "Kubernetes on kind"). Its host ports are the Compose ports plus 10000: use `localhost:18081` where this page says `localhost:8081` (backoffice), `18080` for ingest, `19091` for Prometheus, `13000` for Grafana and `26686` for Jaeger, `CASEFILE_API=http://localhost:18081 make web-dev` for the UI, and `kubectl --context kind-casefile -n casefile exec redpanda-0 -- rpk ...` where it says `docker compose exec redpanda rpk ...`. Stop with `make kind-down`.

Dev tokens (public): `dev-token-analyst-1`, `dev-token-analyst-2`, `dev-token-lead-1`, `dev-token-admin-1`. Below, `$CASE` is the card-testing case ID `make demo` printed (or any ID from the queue).

```
A='Authorization: Bearer dev-token-analyst-1'
L='Authorization: Bearer dev-token-lead-1'
CASE=<case id>
```

## 1. The queue

```
curl -H "$A" localhost:8081/v1/cases
```

Open cases, highest score first: one `card_testing`, one `device_sharing`, one `velocity_burst` per demo run. In the UI (`make web-dev`, then http://localhost:5173, sign in as `analyst-1`) it is the front page; filter by rule or assignee.

## 2. A case with its recommendation

```
curl -H "$A" localhost:8081/v1/cases/$CASE
curl -H "$A" localhost:8081/v1/cases/$CASE/recommendation
curl -H "$A" localhost:8081/v1/cases/$CASE/account
curl -H "$A" localhost:8081/v1/cases/$CASE/events
```

The recommendation is advice from the stub model (verdict `fraud`, reasoning, cited evidence IDs); the agent cannot act. The UI case page shows the same, with the account's recent payments and devices. Open the shared-device-ring case to see linked accounts.

## 3. Request and approve a freeze

`make demo` already froze the card-testing account. Do it by hand on another case, for example the `device_sharing` one (take its ID from the queue as `$CASE2`):

```
curl -XPOST -H "$A" localhost:8081/v1/cases/$CASE2/actions -d '{"kind":"freeze"}'
curl -H "$L" 'localhost:8081/v1/actions?state=requested'
curl -XPOST -H "$L" localhost:8081/v1/actions/<action id>/approve -d '{"reason":"ring confirmed"}'
curl -H "$A" localhost:8081/v1/cases/$CASE2/account      # "status":"frozen"
docker compose exec redpanda rpk topic consume actions.events -o -1 -n 1
```

Four-eyes: approving as `analyst-1` is refused (403), and a lead cannot approve their own request. In the UI: as analyst-1 use "Request freeze" on the case page, then sign out, sign in as `lead-1` and use Approvals.

## 4. The audit log

```
curl -H "$L" "localhost:8081/v1/audit/log?case_id=$CASE"
```

Every step with its actor: `scorer` (system, `case.opened`), `triage-agent` (agent, `recommendation.written`), `analyst-1` (`action.requested`) and `lead-1` (`action.approved`, `action.executed`). The analyst token gets 403 on this route, and the lead then sees that denial under `actor=analyst-1`.

## 5. The trace

Open http://localhost:16686, pick service `ingest` and Find Traces. One trace follows a payment from ingest through `payments.events` to the scorer's case write. The outbox relay and the triage agent continue the case-created trace. From a scorer log line: `docker compose logs scorer | grep 'case hit recorded'` gives a `trace_id`, and `http://localhost:16686/trace/<trace_id>` opens it.

## 6. The dashboard

Open http://localhost:3000 (no login): "Casefile overview" shows ingest rate and latency, consumer lag, open cases by rule, dead letters and triage outcomes. Prometheus is at http://localhost:9091. Run `make seed-background` to see the rate panels move.

## 7. The poison drill and the dead-letter queue

This publishes one malformed record to `payments.events`, bypassing ingest.

```
go run ./cmd/seed -malformed-event
docker compose exec -T redpanda rpk topic consume payments.events.dlq -o :end -f 'dlq offset=%o key=%k\n%h{  %k=%v\n}  value(hex)=%v{hex}\n'
go run ./cmd/dlq-replay            # dry run: lists the records and publishes nothing
```

The scorer and the backoffice projector each dead-letter it (two records, one per group), commit past it and keep going: send `make seed-card-testing` afterwards and a new case still opens. The "Dead letters" row on the dashboard and the `DeadLetteredRecords` alert at http://localhost:9091/alerts show it. Replaying a record that is still malformed only dead-letters it again, so stop at the dry run. See `docs/runbooks/dead-letter-queue.md` and `docs/incidents/2026-12-14-poison-event-stalls-consumers.md`.

## 8. Optional: a misbehaving model

The guardrails check the agent's output. Restart the agent with a model that returns invalid output:

```
TRIAGE_MODEL=stub-invalid docker compose up -d triage-agent
make seed-card-testing
curl -H "$A" localhost:8081/v1/cases/<new case id>/recommendation
```

The answer fails the schema twice, so the case gets a `needs_manual_triage` recommendation and the audit log holds guardrail entries (`actor=triage-agent`). Other modes: `stub-unknown-evidence`, `stub-loop`, `stub-hang`. Put the normal model back with `docker compose up -d triage-agent` (it defaults to `stub`).
