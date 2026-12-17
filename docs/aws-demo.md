# Running the demo on AWS (optional)

Local is the default and costs nothing: `make demo`. This page is for showing the same system on a real cloud for a few hours and then deleting all of it (ticket #28). Nothing here runs unless you run it. Every step that touches AWS is a command to run in your own terminal with your own sign-in. No credentials are put in this repository or pasted into a chat.

The design is cheap and short-lived: one EC2 instance runs the existing Compose stack and is reached only through SSM Session Manager port forwarding. There is no load balancer, NAT gateway, MSK, RDS or EKS. See [ADR 0006](adr/0006-aws-demo-on-one-ec2-instance.md) for why, and [deploy/terraform/README.md](../deploy/terraform/README.md) for what the Terraform creates.

## What it costs

Rates are eu-north-1 (Stockholm) on-demand, read from AWS's public price list files (publication date 2026-12-14): [EC2](https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AmazonEC2/current/eu-north-1/index.json) for the instance and the gp3 volume, and [VPC](https://pricing.us-east-1.amazonaws.com/offers/v1.0/aws/AmazonVPC/current/eu-north-1/index.json) for the public IPv4 address (see also [VPC pricing](https://aws.amazon.com/vpc/pricing/)). Prices change: check them before applying.

| Item | Rate | 2 hours | Left running a month |
| --- | --- | --- | --- |
| `m7i-flex.large` (2 vCPU, 8 GiB), the default | $0.10175 per hour | $0.204 | about $74 |
| Public IPv4 address | $0.005 per hour | $0.010 | about $3.65 |
| 30 GiB gp3 root volume | $0.0836 per GiB-month | about $0.007 | $2.51 |
| S3 (one tarball of a few MB), SSM sessions, data in | no meaningful charge (verify) | about $0 | about $0 |
| Total | | about $0.22 | about $80 |

A 2-hour demo is therefore about 22 cents. Allow a dollar for the build time and small charges that are not itemised. A forgotten stack costs about $2.65 a day, so there are two guards: the instance terminates itself after `auto_terminate_hours` (default 6, and it survives a reboot or a stop and start, see below), and a budget emails the address you set.

**Alternative instance type.** `t3.large` (also 2 vCPU, 8 GiB) is $0.0864 per hour in the same price list: about $0.19 for 2 hours and about $69 a month. Set `instance_type = "t3.large"` in `terraform.tfvars`. T3 instances launch in Unlimited credit mode by default (verify in the EC2 documentation), which bills surplus CPU credits when CPU stays high, as it does during the image build. The Terraform therefore sets the credit specification to `standard` for any T type, so they throttle instead of billing. `t3.medium` (4 GiB, $0.0432 per hour) would be tight and `c7i-flex.large` has only 4 GiB, so neither is recommended.

**The free plan.** The free account plan [ends after six months or when its credits run out, and does not include access to some services and features](https://docs.aws.amazon.com/awsaccountbilling/latest/aboutv2/free-tier-plans.html). The page does not say which EC2 instance types the plan allows, so that is unverified. A free-plan account may restrict instance types, which is why the default is a "flex" type rather than `t3.large`. Verify before applying:

- That the chosen instance type is allowed on your plan and available in eu-north-1. A price in the list above suggests it is offered in the region; it does not prove it is available in your zone or plan.
- Whether AWS Budgets and IAM role creation are allowed.
- Whether credits cover the instance. If they do, the cost is lower, but the budget here counts usage before credits so its alerts can still fire.

**Memory.** The stack is Redpanda (capped to 1 GiB by `deploy/aws/compose.aws.yaml`), Postgres, Redis, DynamoDB Local (a JVM), Jaeger, Prometheus, Grafana and six Go services. The expected use is roughly 3 to 4 GiB, which leaves headroom on 8 GiB. That is an estimate, not a measurement: once the stack is running, `scripts/aws.sh stats` shows the real numbers.

## Once: tools and sign-in

```sh
brew install awscli session-manager-plugin
aws --version && session-manager-plugin --version
```

Sign in in your own terminal with `aws login`. It keeps credentials in the CLI's own cache, not in a file you write:

```sh
aws login
export AWS_REGION=eu-north-1
aws sts get-caller-identity      # confirms which account you are about to spend in
```

If your account uses IAM Identity Center instead, the alternative is `aws configure sso --profile casefile-demo` once, then `aws sso login --profile casefile-demo` and `export AWS_PROFILE=casefile-demo` (for the `aws` CLI commands below; the Terraform container takes keys, see next).

Terraform runs in Docker (no global install) and cannot see the CLI's sign-in cache, so it is given credentials through environment variables:

```sh
eval "$(aws configure export-credentials --format env)"
```

The credentials from `aws login` are short-lived. **Run that line again immediately before every `make tf-plan`, `make tf-apply` and `make tf-destroy`**, in the same terminal, so none of them runs with expired credentials. (`scripts/aws.sh` uses the CLI's own sign-in, not these variables.) Use a user or role that can create the resources listed in the Terraform README, not the account's root user, for everyday work.

## Before you apply

```sh
cp deploy/terraform/terraform.tfvars.example deploy/terraform/terraform.tfvars
$EDITOR deploy/terraform/terraform.tfvars   # set budget_email; the file is gitignored
make tf-validate                            # offline checks: fmt, validate, tflint
git status                                  # commit what should be deployed
make aws-bundle                             # tarball of git HEAD; uncommitted changes are NOT in it
```

The instance builds its images from that tarball, so whatever is committed is what runs. Nothing secret is in it (it holds tracked files only). Then read what will be created:

```sh
eval "$(aws configure export-credentials --format env)"
make tf-plan
```

The plan has about 17 resources: a VPC and its network, a security group with no inbound rule, an IAM role and profile, a private S3 bucket and object, the instance and the budget. Nothing is open to `0.0.0.0/0` inbound.

## The demo

1. Apply, and answer `yes` when asked (the prompt works in a terminal and with `echo yes |`):

   ```sh
   eval "$(aws configure export-credentials --format env)"
   make tf-apply
   ```

   The instance is created in about a minute. Billing starts now. The auto-terminate deadline is `auto_terminate_hours` after the first boot.

2. Wait for cloud-init to install Docker, build the images and start the stack. This checks through SSM, so it also proves the instance is reachable:

   ```sh
   scripts/aws.sh wait
   ```

   It stops and prints the log tail as soon as the bootstrap script reports a failure. On any other timeout, read `scripts/aws.sh log`.

3. In a second terminal (signed in, with the same `AWS_REGION`), forward the ports and leave it running:

   ```sh
   scripts/aws.sh forward
   ```

   The ports are the Compose ones plus 20000: ingest `28080`, backoffice `28081`, Grafana `23000`, Prometheus `29091`, Jaeger `36686`. Only your machine can use them.

4. In a third terminal, play the story. It needs Go locally (the seed tool runs on your machine and sends through the forwards):

   ```sh
   scripts/demo.sh aws
   ```

   It plays card testing, the recommendation, the freeze request and approval, then the other scenarios, and prints the URLs. The UI against AWS is `CASEFILE_API=http://localhost:28081 make web-dev`, then `http://localhost:5173`. The triage agent runs the stub model there: the Anthropic key is never sent to AWS. The rest of the walkthrough is [docs/demo.md](demo.md), with the ports above instead of the Compose ones.

5. Destroy it, the same day. Re-export credentials first:

   ```sh
   eval "$(aws configure export-credentials --format env)"
   make tf-destroy
   ```

   Stop the `forward` terminal (Ctrl-C).

## Auto-terminate

The first boot writes a deadline (epoch seconds) to `/var/lib/casefile/deadline` and enables a systemd unit, `casefile-autoterminate.service`, that runs on every boot and schedules `shutdown` for the time remaining, or shuts down at once if the deadline has passed. A scheduled shutdown alone would not survive a reboot or a stop and start, and user data runs only on the first boot, which is why the unit exists. Because the instance's shutdown behaviour is `terminate`, the shutdown deletes the instance and its root volume. If the deadline file is missing, empty or not a number, the unit logs an error and fails closed: it shuts down `auto_terminate_hours` after that boot instead of doing nothing. `auto_terminate_hours = 0` disables all of this. It is a safety net: still run `make tf-destroy`, which removes the rest.

## Teardown check

`terraform destroy` removes everything it created. Prove it:

```sh
# 1. Terraform thinks nothing is left (prints nothing)
scripts/terraform.sh state list

# 2. Nothing in the account is tagged project=casefile
aws resourcegroupstaggingapi get-resources --tag-filters Key=project,Values=casefile \
  --region "$AWS_REGION" --query 'ResourceTagMappingList[].ResourceARN'

# 3. The billable things, asked for directly (each should print [])
aws ec2 describe-instances --region "$AWS_REGION" \
  --filters Name=tag:project,Values=casefile Name=instance-state-name,Values=pending,running,stopping,stopped \
  --query 'Reservations[].Instances[].InstanceId'
aws ec2 describe-volumes --region "$AWS_REGION" --filters Name=tag:project,Values=casefile --query 'Volumes[].VolumeId'
aws ec2 describe-addresses --region "$AWS_REGION" --query 'Addresses[].PublicIp'
aws ec2 describe-vpcs --region "$AWS_REGION" --filters Name=tag:project,Values=casefile --query 'Vpcs[].VpcId'
aws s3api list-buckets --query "Buckets[?starts_with(Name, 'casefile-demo-src-')].Name"
aws iam list-roles --query "Roles[?starts_with(RoleName, 'casefile-demo')].RoleName"
aws iam list-instance-profiles --query "InstanceProfiles[?starts_with(InstanceProfileName, 'casefile-demo')].InstanceProfileName"
aws budgets describe-budgets --account-id "$(aws sts get-caller-identity --query Account --output text)" \
  --query "Budgets[?Name=='casefile-demo-monthly'].Name"
```

Notes on reading it:

- The tagging API can list a terminated instance or a deleted resource for a short while after it is gone. Run check 2 again after a few minutes before worrying. It also cannot see resources that were never tagged; the direct checks in 3 are the backstop.
- Keep `deploy/terraform/terraform.tfstate` until the check passes. Without it, Terraform cannot find what to delete, and the resources would have to be removed by hand (use the tag query to find them).
- **The budget is destroyed with everything else**, so the teardown check can be completely empty and the next demo starts clean. A budget with notifications is not billed in itself (verify in AWS Budgets pricing and the free plan terms). To keep a standing alert on the account, create one in the console; do not take it out of this state.
- Cost data lags. The next day, open Billing and Cost Management (Cost Explorer) and confirm the spend matches the table above.

## If something goes wrong

- `scripts/aws.sh log` shows the bootstrap log; `scripts/aws.sh run 'cd /opt/casefile && docker compose ps'` shows the services; `scripts/aws.sh stats` shows memory.
- A shell on the instance: `aws ssm start-session --target "$(scripts/terraform.sh output -raw instance_id)"`.
- To change the code that runs, commit, `make aws-bundle`, `make tf-apply` (a new bundle replaces the instance).
- If the instance already terminated itself (the auto-terminate timer), still run `make tf-destroy` to remove the rest.
- Grafana and Jaeger are anonymous and the dev tokens are public, which is why none of this is reachable except through your own SSM session.
