# Architecture decision records

One page each. They describe the system as built. A new record takes the next number and uses the same headings: Status and date, Context, Decision, Consequences, Alternatives considered.

| ADR | Decision | Status |
| --- | --- | --- |
| [0001](0001-kafka-over-sqs.md) | Use Kafka (Redpanda locally) for the event backbone, not SQS: keyed ordering, independent consumer groups and replay from a retained log. | Accepted |
| [0002](0002-transactional-outbox.md) | Write domain rows and an outbox row in one Postgres transaction; one relay publishes them, at least once, instead of dual writes. | Accepted |
| [0003](0003-bounded-contexts.md) | Five contexts (ingest, scoring, casework, audit, triage) that share no code but `internal/platform` and talk through Kafka events and HTTP/gRPC. | Accepted |
| [0004](0004-agent-cannot-act.md) | The triage agent proposes and never acts: read-only tools, a credential the backoffice refuses on every action, and checked output. | Accepted |
| [0005](0005-dynamodb-for-idempotency-keys.md) | Keep idempotency keys in DynamoDB with reserve-then-complete records, a TTL, and an event ID derived from (tenant, key). | Accepted |
| [0006](0006-aws-demo-on-one-ec2-instance.md) | The optional AWS demo runs the Compose stack on one EC2 instance reached only through SSM port forwarding, built from a git tarball, destroyed the same day. | Accepted |

Related: [runbooks](../runbooks/), [incident review](../incidents/2026-12-14-poison-event-stalls-consumers.md), [performance numbers](../performance.md), [agent untrusted-input rules](../triage-agent-untrusted-input.md).
