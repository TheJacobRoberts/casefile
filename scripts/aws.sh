#!/usr/bin/env bash
# Helpers for the optional AWS demo (docs/aws-demo.md). They talk to the
# instance through SSM Session Manager only; the instance has no open port.
# They use YOUR aws CLI session (aws configure sso / aws login), never keys
# from this repository.
#
#   scripts/aws.sh wait      wait until cloud-init has the stack healthy
#   scripts/aws.sh forward   forward the demo ports to localhost (Ctrl-C stops)
#   scripts/aws.sh run CMD   run a shell command on the instance, print its output
#   scripts/aws.sh stats     docker stats and memory on the instance
#   scripts/aws.sh log       the bootstrap log on the instance
#
# The instance ID and region come from `terraform output` (the state file
# under deploy/terraform) unless INSTANCE_ID and AWS_REGION are set.
set -euo pipefail
cd "$(dirname "$0")/.."

# Local port = the Compose port + 20000, so this can run beside `make up`
# (host ports) and kind (+10000). Keep in step with scripts/demo.sh.
FORWARDS="8080:28080 8081:28081 8083:28083 8084:28084 3000:23000 9091:29091 16686:36686"

command -v aws >/dev/null || { echo "aws.sh: install the aws CLI (brew install awscli)" >&2; exit 1; }

tfout() { bash scripts/terraform.sh output -raw "$1" 2>/dev/null; }
INSTANCE_ID=${INSTANCE_ID:-$(tfout instance_id)} || true
AWS_REGION=${AWS_REGION:-$(tfout region)} || true
[ -n "${INSTANCE_ID:-}" ] && [ -n "${AWS_REGION:-}" ] || {
  echo "aws.sh: no instance found. Run the apply first, or set INSTANCE_ID and AWS_REGION." >&2; exit 1; }
export AWS_REGION AWS_DEFAULT_REGION=$AWS_REGION

# remote <command>: run on the instance, print stdout. Fails if the command does.
remote() {
  local id status
  id=$(aws ssm send-command --instance-ids "$INSTANCE_ID" --document-name AWS-RunShellScript \
    --parameters "$(printf '{"commands":[%s]}' "$(printf '%s' "$1" | python3 -c 'import json,sys;print(json.dumps(sys.stdin.read()))')")" \
    --query Command.CommandId --output text)
  for _ in $(seq 1 60); do
    status=$(aws ssm get-command-invocation --command-id "$id" --instance-id "$INSTANCE_ID" \
      --query Status --output text 2>/dev/null || echo Pending)
    case "$status" in Success|Failed|Cancelled|TimedOut) break ;; esac
    sleep 2
  done
  aws ssm get-command-invocation --command-id "$id" --instance-id "$INSTANCE_ID" \
    --query StandardOutputContent --output text
  [ "$status" = Success ]
}

case "${1:-}" in
  wait)
    echo "Waiting for the instance $INSTANCE_ID to register with SSM (a minute or two)..."
    for _ in $(seq 1 60); do
      ping=$(aws ssm describe-instance-information --filters "Key=InstanceIds,Values=$INSTANCE_ID" \
        --query 'InstanceInformationList[0].PingStatus' --output text 2>/dev/null || true)
      [ "$ping" = Online ] && break
      sleep 10
    done
    [ "$ping" = Online ] || { echo "aws.sh: the instance never came online in SSM" >&2; exit 1; }
    echo "Online. Waiting for the stack (the first build takes about 10 to 15 minutes)..."
    for _ in $(seq 1 120); do
      if out=$(remote 'if test -f /var/lib/casefile/failed; then echo BOOTSTRAP-FAILED; cat /var/lib/casefile/failed; tail -n 40 /var/log/casefile-bootstrap.log; elif test -f /var/lib/casefile/ready; then echo READY; else tail -n 2 /var/log/casefile-bootstrap.log; fi' 2>/dev/null); then
        case "$out" in
          READY*) echo "Ready."; remote 'cd /opt/casefile && docker compose ps --format "table {{.Service}}\t{{.Status}}"'; exit 0 ;;
          BOOTSTRAP-FAILED*) printf '%s\n' "$out" >&2; echo "aws.sh: the instance bootstrap failed (log above). Fix it, then destroy and apply again." >&2; exit 1 ;;
        esac
      fi
      printf '%s\n' "${out:-(no output yet)}" | tail -n 1
      sleep 15
    done
    echo "aws.sh: timed out. Read the log: scripts/aws.sh log" >&2; exit 1
    ;;
  forward)
    pids=()
    trap 'kill "${pids[@]}" 2>/dev/null || true' EXIT INT TERM
    for pair in $FORWARDS; do
      remote_port=${pair%%:*}; local_port=${pair##*:}
      aws ssm start-session --target "$INSTANCE_ID" --document-name AWS-StartPortForwardingSession \
        --parameters "{\"portNumber\":[\"$remote_port\"],\"localPortNumber\":[\"$local_port\"]}" \
        >/dev/null &
      pids+=($!)
    done
    cat <<EOT
Forwarding (leave this running; Ctrl-C stops it):
  ingest      http://localhost:28080     backoffice  http://localhost:28081
  outbox-relay :28083   triage-agent :28084
  Grafana     http://localhost:23000     Prometheus  http://localhost:29091
  Jaeger      http://localhost:36686
UI: CASEFILE_API=http://localhost:28081 make web-dev
Demo (another terminal): scripts/demo.sh aws
EOT
    wait
    ;;
  run)
    shift; remote "$*"
    ;;
  stats)
    remote 'free -m; docker stats --no-stream --format "table {{.Name}}\t{{.MemUsage}}\t{{.CPUPerc}}"'
    ;;
  log)
    remote 'tail -n 80 /var/log/casefile-bootstrap.log'
    ;;
  *)
    sed -n '2,15p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2
    ;;
esac
