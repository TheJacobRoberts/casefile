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
