# Casefile

[![ci](https://github.com/TheJacobRoberts/casefile/actions/workflows/ci.yml/badge.svg)](https://github.com/TheJacobRoberts/casefile/actions/workflows/ci.yml)

Casefile is an event-driven fraud case-management backoffice for a fictional fintech, Northwind Pay. Payments come in over HTTP or gRPC, a scorer applies rules and opens cases, an AI triage agent attaches an advisory recommendation, and analysts work the cases in a React UI. Risky actions such as freezing an account need a second person's approval, and every change is written to an append-only audit log. All data is synthetic.

It is written in Go on Kafka (Redpanda locally), Postgres, Redis and DynamoDB, with Prometheus, Grafana and OpenTelemetry. [`docs/design/`](docs/design/README.md) describes each part of the system as built.

## Architecture

```mermaid
flowchart LR
  client["Payment client"]

  subgraph ingest_ctx["Ingest context"]
    ingest["ingest<br/>HTTP and gRPC"]
    dynamo[("DynamoDB<br/>idempotency keys")]
  end

  subgraph scoring_ctx["Scoring context"]
    scorer["scorer<br/>rules"]
    redis[("Redis<br/>velocity counters")]
  end

  pg[("Postgres, shared schema<br/>cases, accounts, actions,<br/>outbox, audit_log")]

  subgraph casework_ctx["Casework context"]
    relay["outbox relay"]
    backoffice["backoffice API"]
    ui["React UI"]
  end

  subgraph triage_ctx["Triage context"]
    agent["triage agent<br/>Claude or stub<br/>read-only tools"]
  end

  subgraph audit_ctx["Audit context"]
    auditq["audit query<br/>GET /v1/audit/log"]
  end

  pay{{"payments.events"}}
  cases{{"cases.events"}}
  acts{{"actions.events"}}
  dlq{{"DLQ topics"}}
  obs["Prometheus, Grafana, Jaeger"]

  client --> ingest
  ingest <--> dynamo
  ingest --> pay
  pay --> scorer
  scorer <--> redis
  scorer -- "cases, outbox, audit" --> pg
  pay --> backoffice
  pay -. "malformed" .-> dlq
  pg --> relay
  relay --> cases
  relay --> acts
  cases --> agent
  cases -. "malformed" .-> dlq
  agent -- "reads, writes advice" --> backoffice
  backoffice <-- "cases, actions, outbox, audit" --> pg
  ui <--> backoffice
  auditq -- "reads" --> pg
  ingest -. "metrics, traces" .-> obs
  scorer -. "metrics, traces" .-> obs
  backoffice -. "metrics, traces" .-> obs
```

The scorer and the backoffice write `audit_log` rows in the same transaction as the change they record; the app role can insert and read it but never update or delete it.

Contexts share no code except `internal/platform` and talk through Kafka events and HTTP/gRPC ([ADR 0003](docs/adr/0003-bounded-contexts.md)). The case and action changes that must be published (case created, action executed) go through a Postgres outbox, so there is no dual write ([ADR 0002](docs/adr/0002-transactional-outbox.md)). Approving a freeze executes it in the same transaction and queues an `actions.events` outbox row. Malformed events go to a dead-letter topic and the consumer carries on. The triage agent can only read and propose; the backoffice refuses its credential on every action endpoint ([ADR 0004](docs/adr/0004-agent-cannot-act.md)).

## Demo

<!-- TODO(owner): record the card-testing demo (about 2 minutes) and embed it here, as a GIF or a link to the video. Shot list below. -->

**Demo video: to be added.** It will show the card-testing scenario from the first payment to an audited freeze. Until then, `make demo` plays the same story and [docs/demo.md](docs/demo.md) walks through it.

Shot list for the recording:

1. Start from a fresh stack with `make down`, `make up`, then `make seed-card-testing`. Five small payments go in through ingest. (`make demo` freezes its own case, so on a stack it has run on, the page offers "Request unfreeze" instead.)
2. Run `make web-dev`, open http://localhost:5173 and sign in as `analyst-1`. The new case is the only `card_testing` case in the queue (every demo case scores 60 and the queue sorts by score, then age, so it is not at the top on a stack that has run before).
3. Open the case: the AI recommendation (verdict, reasoning, cited evidence), the account's recent payments (the table has a device column), linked accounts, and the timeline.
4. As `analyst-1`, use "Request freeze" and confirm it in the dialog ("Send freeze request").
5. Sign out, sign in as `lead-1`, open Approvals, approve with a reason.
6. The account shows `frozen`. Optionally show the record on `actions.events` with `docker compose exec redpanda rpk topic consume actions.events -o -1 -n 1`.
7. Query the audit log as the lead (`/v1/audit/log?case_id=...`): `scorer`, `triage-agent`, `analyst-1` and `lead-1` entries.
8. Optional: open the trace in Jaeger (`http://localhost:16686`, service `ingest`).

### Screenshots

The UI shots were taken with `make screenshots` against the Compose stack after `make demo`, with the stub model, in the light theme (left) and the dark theme (right). The data is synthetic; the times and account ids are those of that run.

**The queue.** Open cases sorted by score then age, with the status, rule and assignee filters. On a wide screen the queue stays on the left and the open case shows beside it.

| Light | Dark |
|---|---|
| ![Case queue, light theme: filters and four open cases with score, status and age](docs/images/queue-light.png) | ![Case queue, dark theme: filters and four open cases with score, status and age](docs/images/queue-dark.png) |

**A card-testing case.** The agent's advice and the evidence it cites, the timeline from the scorer's rule hit to the executed freeze, and the frozen account with its payments and action history.

| Light | Dark |
|---|---|
| ![Case page, light theme: advice only recommendation, timeline from rule hit to executed freeze, frozen account](docs/images/case-light.png) | ![Case page, dark theme: advice only recommendation, timeline from rule hit to executed freeze, frozen account](docs/images/case-dark.png) |

**Four-eyes approval.** A lead's list of pending freeze requests. Approving or rejecting needs a reason, and nobody can approve their own request. (Taken after `make seed-card-testing` and a freeze request from `analyst-1`, so one request is pending.)

| Light | Dark |
|---|---|
| ![Approvals page, light theme: one pending freeze request with a reason field, Approve and Reject](docs/images/approvals-light.png) | ![Approvals page, dark theme: one pending freeze request with a reason field, Approve and Reject](docs/images/approvals-dark.png) |

**The Grafana overview** (top three rows, an earlier run than the UI shots) after two minutes of synthetic traffic: all five services up, request rates and latency, consumer lag, scoring latency and the outbox.

![Grafana overview dashboard: health, requests and latency, pipeline](docs/images/grafana.png)

## Run it

You need Go, Docker, and Node (the version in `web/.nvmrc`) with npm for the UI and for `make verify`. No API key is needed: the triage agent uses a deterministic stub model by default.

```
make up && make demo
```

`make demo` waits for the services, plays the card-testing story (case, recommendation, freeze request, lead approval, frozen account) and the other two scenarios, then prints the URLs and the dev tokens. Stop with `make down`.

| What | Where |
| --- | --- |
| Analyst UI (`make web-dev`) | http://localhost:5173 |
| Backoffice API | http://localhost:8081 |
| Ingest | http://localhost:8080 (HTTP), localhost:9090 (gRPC) |
| Grafana, "Casefile overview" | http://localhost:3000 |
| Prometheus | http://localhost:9091 |
| Jaeger | http://localhost:16686 |

The sign-in tokens are public development tokens (`dev-token-analyst-1`, `dev-token-lead-1`, and so on). The step-by-step tour is [docs/demo.md](docs/demo.md). `make verify` is the single check: generation, lint, tests (including testcontainers), manifest validation, evals and the UI's typecheck and tests.

## Load test

Measured on one laptop on 2026-12-14: Apple M5, 10 cores, 24 GiB RAM, Docker Desktop with a VM of 10 CPUs and 7.75 GiB. The whole Compose stack and k6 ran on that one machine, with DynamoDB Local and a single-node dev-mode Redpanda.

- **800 payments/s** went through ingest and kept up end to end for 3 minutes on a warmed-up stack: HTTP p50 about 9 ms, p99 between 82 and 244 ms across the batched runs, no errors, scorer and backoffice lag under 50 records in the batched 3-minute run. It is the rate that passed every time. Only about 3.5% of the payments reached the case path (the mix fires few rules), so the outbox, relay and triage were not stressed.
- 1,000/s passed once (p99 110 ms) and failed once (p99 267 ms). 1,200/s and up collapses.
- **First bottleneck:** the scorer and the backoffice projector committed a Kafka offset after every record. At 1,000/s their lag grew to about 7,000 records and did not recover. Batching commits (still only after the handler succeeded) kept it under 100 in the 3-minute run (under 200 in the step ramp). It did not make ingest p99 reliably better.
- Each cell is a single run, and p99 near the limit varies 2x to 3x between identical runs. All of it was measured on a development stack.

Method, tables, evidence and caveats: [docs/performance.md](docs/performance.md).

## Key decisions

- [0001 Kafka over SQS](docs/adr/0001-kafka-over-sqs.md): keyed ordering, independent consumer groups and replay from a retained log.
- [0002 Transactional outbox](docs/adr/0002-transactional-outbox.md): domain row and outbox row in one transaction, one relay, at least once.
- [0003 Bounded contexts](docs/adr/0003-bounded-contexts.md): five contexts that share only `internal/platform`.
- [0004 The agent cannot act](docs/adr/0004-agent-cannot-act.md): read-only tools, a credential the backoffice refuses, checked output.
- [0005 DynamoDB for idempotency keys](docs/adr/0005-dynamodb-for-idempotency-keys.md): reserve-then-complete records and an event ID derived from (tenant, key).
- [0006 AWS demo on one EC2 instance](docs/adr/0006-aws-demo-on-one-ec2-instance.md): reached only through SSM port forwarding, destroyed the same day.

## Incident review

In a drill on the local stack, one malformed record on `payments.events` stopped both consumers, so nothing behind it was scored. Lag grew without bound (1,640 per group after about 6 minutes), and the only remedy was a manual offset skip. The fix moves such records to a dead-letter topic, commits past them and keeps going, with a replay tool and alerts. In the same drill afterwards, lag stayed at 0. See [the review](docs/incidents/2026-12-14-poison-event-stalls-consumers.md) and the [runbook](docs/runbooks/dead-letter-queue.md).

## At 10 times the scale

None of this is built. The measured ceiling is about 800 payments/s end to end on a laptop, so 10 times is 8,000/s. Tuning this deployment won't get there; it needs a different one.

- **Ingest.** It broke at about 1,000 to 1,200/s with the consumers running, from a queueing spiral across ingest, DynamoDB Local and shared CPU. It would need an in-flight cap that sheds load with 503, profiling under load, and several replicas behind a load balancer. Real DynamoDB and a multi-broker Kafka would also move the point where it breaks.
- **Partitions and consumers.** `payments.events` has 6 partitions, so at most 6 scorers or projectors do useful work. Scaling out means more partitions (which changes key-to-partition mapping, so plan it) and then more consumer replicas. Today every service runs one replica.
- **Outbox relay.** One relay is active at a time (an advisory lock) and publishes rows in order, so a row that cannot be published blocks the rows behind it. The load test did not stress it. At higher case volume it would need partitioned relays, for example by key range, and a stuck-row policy.
- **Dedupe state.** The 24-hour dedupe tables are sized by extrapolation, not tested. The performance doc measured 32.8 MB of Redis and 46 MB of Postgres after about 213,000 events and extrapolated that linearly to about 13 GB and 18 GB at 1,000/s (86 million events a day). Scaled linearly to 8,000/s (about 690 million events a day, 8 times as much) that is roughly 100 GB of Redis and 150 GB of Postgres for `firstseen` keys and `processed_events`. They would need sharded Redis, partitioned and pruned `processed_events`, and probably a shorter dedupe window.
- **Triage cost.** The one live eval run cost $0.0413 per case. That is about $41 per 1,000 cases, and 10 times the cases is 10 times the bill. It would need a cheaper model for easy cases, a rate cap and a cost alert. The figure comes from 15 cases in one run.
- **Audit log.** It is append-only and grows with every change and every agent request. It would need time partitioning, an archive and a read replica for queries. Indexes already lead with the tenant, and the query is paged by keyset.
- **Postgres.** One instance holds cases, outbox, audit and the dedupe tables. The heavy path (case write, timeline, audit, outbox) ran for only about 3.5% of events in the load test, so a mix with more rule hits would hit Postgres harder.

## Known limitations

- **Identity is development-only.** Bearer tokens are public and there is no SSO. System identities have no credentials.
- **Single tenant in practice.** Every table has `tenant_id`, but the backoffice API serves one tenant.
- **Context boundaries are by convention.** There is no import-lint, and `accounts` and `cases` are a shared schema that couples scoring and casework (both recorded in the ADRs).
- **Idempotency edge cases.** The scorer's dedupe retention only approximately equals the key's lifetime. A retry late in the TTL, or consumer lag longer than the time left, can treat a duplicate as new or a reused key as a duplicate. The exact fix (carry the key's reservation time in the event) is a known follow-up.
- **Jaeger was never looked at in a browser.** Traces were checked through its API only. The UI and the Grafana dashboard are checked from `make screenshots`.
- **No Alertmanager.** Alerts show in the Prometheus UI and are sent nowhere.
- **kind has no ingress or TLS.** It runs single replicas and does not deploy the web UI.
- **The AWS demo was applied once** (2026-12-17) and destroyed the same day. It ran end to end, but SSM Run Command was refused on that account (cause unconfirmed), so `scripts/aws.sh run` and `stats` did not work there; billing and memory use were not checked.
- **The agent is advisory only, and its evals are modest.** On 15 live cases accuracy was 73.3% (11 of 15), and it recognised only 2 of 5 clear false positives. Some of that comes from known flaws in the fixtures (see [evals/README.md](evals/README.md)). The recorded run is the only live eval run.
- **Ingest ceiling and load results** are from one laptop with single runs (see above).

## More ways to run it

### Triage agent against a real model (Claude)

By default the triage agent uses a deterministic stub model, with no API key and no network: that is what `make up`, `make demo`, `make kind-up`, `make verify` and CI all use. Tests and CI never call the Anthropic API.

To use Claude, give the triage agent an Anthropic API key and set `TRIAGE_MODEL=claude`. The key is read from the `ANTHROPIC_API_KEY` environment variable and goes to the triage-agent container only. It is never committed, never logged and never put in a metric.

Provide the key in one of two ways, and keep it out of the repository either way:

- From the macOS Keychain, so it never touches a file or your shell history (store it once with `security add-generic-password -a "$USER" -s casefile-anthropic-api-key -w`, which prompts for the value):

  ```
  ANTHROPIC_API_KEY="$(security find-generic-password -a "$USER" -s casefile-anthropic-api-key -w)" TRIAGE_MODEL=claude make up
  ```

- From a `.env` file next to `compose.yaml` (Compose reads it automatically). `.env` and `.env.*` are in `.gitignore` and `.dockerignore`:

  ```
  ANTHROPIC_API_KEY=...
  TRIAGE_MODEL=claude
  ```

If `TRIAGE_MODEL=claude` and the key is missing, the agent exits at startup and says which variable to set. Optional settings: `CLAUDE_MODEL` (default `claude-opus-5-5`), `CLAUDE_EFFORT` (default `medium`), `CLAUDE_FALLBACKS=off`. A real run costs a few cents per case: the model, token counts and estimated cost per case are on the triage agent's `/metrics` (`localhost:8084`) and in Grafana. Run `make down` afterwards so no container keeps the key. The kind deployment runs the stub only.

To measure the agent (verdict accuracy, schema-valid rate, invented evidence, tool calls and cost per case) over 25 golden cases, see [evals/README.md](evals/README.md): `make evals` runs them against the stub and recorded responses with no key, and is part of `make verify`.

### AWS (optional)

Local is the default. To show the system on a real cloud for a few hours, [docs/aws-demo.md](docs/aws-demo.md) runs the Compose stack on one EC2 instance with Terraform, reached only through SSM port forwarding, with a budget alert and a teardown check. It has been applied once and destroyed the same day (see the first apply in that page). Nothing in `make verify` touches AWS.

### Kubernetes on kind

`make kind-up` creates a local kind cluster and deploys the stack; `make kind-demo` plays the same story against it and `make kind-down` deletes it. Host ports are the Compose ports plus 10000 (backoffice on 18081, Grafana on 13000), so Compose and kind can run together. It needs Docker and kubectl. `make k8s-validate` (part of `make verify`) checks the manifests without a cluster. Details are in [docs/design/deploy.md](docs/design/deploy.md).

### Load test

With the stack up, `make load` runs the k6 ramp against ingest in Docker and prints per-step latency; see [docs/performance.md](docs/performance.md) for options. It is not part of `make verify`.

## Licence

MIT. See [LICENSE](LICENSE).
