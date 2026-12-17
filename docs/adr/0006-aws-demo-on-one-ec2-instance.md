# 0006. The AWS demo runs the Compose stack on one EC2 instance

Status: Accepted, 2026-12-16.

## Context

The project runs locally (Compose, and kind) and that stays the default. Ticket #28 adds an optional deploy to AWS to show the system running on a real cloud, with a budget alert, destroyed the same day. A new account on the free plan may restrict instance types and services, so cost, speed of creating and deleting, and a small blast radius matter more than production shape. The development bearer tokens are public, so the backoffice must never be reachable from the internet.

## Decision

Terraform (`deploy/terraform`) creates one EC2 instance that runs the existing Compose stack, with `deploy/aws/compose.aws.yaml` layered on top (a Redpanda memory cap and the triage agent pinned to the stub model with no API key).

- **Network.** A dedicated VPC and public subnet, no NAT gateway, and a security group with no inbound rule. The instance has a public address for outbound traffic only. People reach it through SSM Session Manager port forwarding (`scripts/aws.sh forward`), so there is no SSH key and no open port. An `allowed_cidr` ingress was the alternative offered; it is not built, because any ingress is a way to get it wrong and port forwarding is enough for one person.
- **Instance.** `m7i-flex.large` (8 GiB; `t3.large` is the cheaper alternative, with T-type credits set to standard) from a current Amazon Linux 2023 AMI found through AWS's public SSM parameter. IMDSv2 required with hop limit 1, encrypted gp3 root volume, a role limited to SSM core and read of one S3 object. Shutdown terminates the instance, and a deadline written at first boot (`auto_terminate_hours`, default 6) is enforced by a systemd unit that re-arms the shutdown on every boot, so a forgotten stack stops billing.
- **Code delivery.** `make aws-bundle` tars git HEAD, Terraform uploads it to a private bucket and the instance builds the images from it. No registry, no committed secret, no git credentials.
- **Idempotency store.** DynamoDB Local stays in Compose. Ingest and its tests are written against an endpoint with dummy credentials; real DynamoDB would need an IAM role path and a table lifecycle in Terraform, for no extra evidence in a demo.
- **Budget.** An `aws_budgets_budget` with email alerts at 50% and 100% of actual and 100% of forecast spend, counted before credits, destroyed with the rest.
- **Tooling.** Terraform and tflint run from pinned Docker images through `scripts/terraform.sh`. State is local and gitignored. The offline checks (`make tf-validate`) run in their own CI job, and `deploy/aws_test.go` pins the security properties in `make test`.

## Consequences

- Creating and deleting takes minutes (the first start also builds six images on the instance), and a 2-hour demo costs about 22 cents at the rates in [the runbook](../aws-demo.md). Left running it would cost about $2.65 a day.
- It shows the system in a cloud, not a production deployment: one host, no high availability, no TLS, no managed Kafka or database, and the whole stack stops with the instance. The Compose differences from kind and from a managed setup are as before.
- Every port the Compose file publishes is open on the instance's own network interface; only the missing ingress rule protects them. The test `TestAWSStackHasNoIngress` guards that.
- Budget data lags real usage, so it is a net, not a stop. The same-day destroy and the timer are the controls.
- x86 only. The repository's checks do not touch AWS (the Terraform is validated, linted and rendered offline); it was applied once, on 2026-12-17, and the bootstrap worked, but SSM Run Command was refused on that account, so tooling that must work there cannot depend on it (see the first apply in the runbook).

## Alternatives considered

- **MSK, RDS, ElastiCache and EKS (or ECS).** The usual production shape. Each costs far more per hour, takes tens of minutes to create and delete, and needs more IAM and networking to get right. The point of the demo is the application, not the managed services.
- **Push images to ECR.** Avoids building on the instance, but adds a registry to create and empty, push credentials and a pull role. Rejected as more moving parts for a one-off.
- **Clone from git on the instance.** Simple for a public repository, but needs credentials otherwise, and would deploy whatever the remote has rather than what was reviewed locally.
- **SSH with a key, or ingress from an allowed CIDR.** A key pair or an IP list to manage, and a port that is open while the demo runs.
- **A Kubernetes (kind or k3s) install on the instance.** Reuses the manifests from [ticket #26](../../deploy/k8s), but adds a cluster layer for no gain on one host.
