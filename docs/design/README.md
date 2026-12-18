# Design notes

How each part of the system works, as built: contracts, invariants, failure behaviour, environment variables, metrics and "try it" commands. One file per area. The decisions behind these choices are in [the ADRs](../adr/README.md); operating procedures are in [the runbooks](../runbooks/).

| Area | File | Covers |
|---|---|---|
| Ingest | [ingest.md](ingest.md) | HTTP and gRPC contract, idempotency keys (reserve, then complete), deterministic `event_id` |
| Scoring | [scoring.md](scoring.md) | Rules and thresholds, scorer delivery, duplicate-safe scoring, scorer audit entries |
| Kafka delivery | [kafka.md](kafka.md) | Partition leases and rebalance safety, batched commits and the load test, dead letters and replay, startup topics |
| Casework and audit | [casework.md](casework.md) | Shared schema, identity and permissions, transactional outbox, timeline, account context, four-eyes actions, audit log query API |
| Analyst UI | [ui.md](ui.md) | `web/` stack, views, permission mirror, tests |
| UI redesign | [ui-redesign.md](ui-redesign.md) | Plan for restyling `web/`: direction, screens, constraints, build order |
| Observability | [observability.md](observability.md) | Tracing, metrics catalogue, dashboards, alerts and runbooks |
| Triage agent | [triage.md](triage.md) | Agent loop and tools, guardrails, Claude adapter, cost metrics, evals |
| Deployment | [deploy.md](deploy.md) | kind cluster, optional AWS demo |
| Testing | [testing.md](testing.md) | Shared test containers, seed tool, end-to-end story test and `make demo` |

When a change alters behaviour described here, update the section in the same change.
