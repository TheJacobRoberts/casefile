# AWS demo stack (Terraform)

Optional, ticket #28. It runs the existing Compose stack on one EC2 instance for a few hours and is destroyed the same day. Local (`make demo`) stays the default. The runbook, with the commands to run and the cost estimate, is [docs/aws-demo.md](../../docs/aws-demo.md); the decision is [ADR 0006](../../docs/adr/0006-aws-demo-on-one-ec2-instance.md). **Nothing here is applied by the repository's checks.**

## What it creates

Everything is tagged `project=casefile` and `ephemeral=true` (provider `default_tags`).

| File | Resources |
| --- | --- |
| `network.tf` | A dedicated VPC, one public subnet, an internet gateway, a route table, and a security group with **no inbound rule** and outbound 80 and 443 only. No NAT gateway. |
| `iam.tf` | An instance role with `AmazonSSMManagedInstanceCore` and `s3:GetObject` on one object, and its instance profile. No ECR, no wildcard. |
| `bundle.tf` | A private S3 bucket (`force_destroy`, public access blocked) holding the source tarball. |
| `instance.tf` | One `m7i-flex.large` (variable; T types get standard credits) on the current Amazon Linux 2023 AMI, found through AWS's public SSM parameter, not a hard-coded ID. IMDSv2 required with hop limit 1, encrypted gp3 root volume, no public inbound, shutdown behaviour terminate. |
| `user-data.sh.tftpl` | cloud-init: installs Docker, Compose and buildx (pinned, sha256-checked), pulls the tarball from S3, builds the images on the instance, runs `docker compose up --wait` with `deploy/aws/compose.aws.yaml`, and sets the auto-terminate timer. |
| `budget.tf` | A monthly cost budget with email alerts at 50% and 100% of actual and 100% of forecast spend. |

How the code reaches the instance: `make aws-bundle` runs `git archive HEAD` into `build/casefile-src.tar.gz` (tracked files only, so nothing secret and nothing uncommitted), Terraform uploads it, and the instance downloads it with its role and builds there. This was chosen over ECR (a registry to create, push to, and clean up, with a role and auth step) and over a `git clone` (needs credentials if the repository is private). The cost is a build of about six images on a 2 vCPU host at every start.

## Variables

`budget_email` is required and has no default; put it in `terraform.tfvars` (gitignored; copy `terraform.tfvars.example`). Optional: `region` (`eu-north-1`), `budget_limit_usd` (5), `instance_type` (`m7i-flex.large`), `root_volume_gb` (30), `auto_terminate_hours` (6, 0 disables), `source_bundle`.

## Tooling

No global installs. `scripts/terraform.sh` runs the pinned `hashicorp/terraform` image (and the pinned tflint image) in Docker against this directory, with a provider cache in `.cache/terraform-plugins`.

- `make tf-fmt` formats. `make tf-validate` checks formatting, runs `init -backend=false` and `validate`, then tflint with the AWS ruleset. It makes no AWS API calls. The first run downloads the AWS provider from the Terraform registry and the tflint ruleset from GitHub, and later runs use the cache.
- `make tf-validate` is **not part of `make verify`**: its first run needs the network for hundreds of MB, and the tflint plugin download can hit GitHub's unauthenticated rate limit, which would make `verify` flaky. CI has its own `terraform` job (with the caches). `deploy/aws_test.go` (part of `make test`, no Terraform needed) pins the security properties: no ingress, IMDSv2, encryption, the budget and tags, no Anthropic key.
- `make tf-plan`, `make tf-apply`, `make tf-destroy` run against your account with credentials you export into your own shell (see the runbook). State is local, `terraform.tfstate` in this directory, and gitignored.
- `.terraform.lock.hcl` is committed and holds hashes for linux and macOS on both architectures. Change a provider version with `scripts/terraform.sh init -upgrade -backend=false`, then `scripts/terraform.sh providers lock -platform=linux_amd64 -platform=linux_arm64 -platform=darwin_arm64 -platform=darwin_amd64`.

## Limits

x86_64 only (the AMI parameter and the pinned binaries). Single instance, no TLS or ingress by design. DynamoDB stays DynamoDB Local in the Compose stack (see the ADR). Unchanged `compose.yaml` publishes every service port on the instance; the security group has no inbound rule, so nothing can reach them except through your own SSM session. Applied once (2026-12-17) and destroyed the same day; the offline checks (`make tf-validate`, `deploy/aws_test.go`) do not touch AWS, and SSM Run Command was refused on that account (see the first apply in the runbook).
