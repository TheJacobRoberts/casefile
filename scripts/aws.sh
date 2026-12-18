#!/usr/bin/env bash
# Helpers for the optional AWS demo (docs/aws-demo.md). They talk to the
# instance through SSM Session Manager only; the instance has no open port.
# They use YOUR aws CLI session (aws configure sso / aws login), never keys
# from this repository.
#
#   scripts/aws.sh wait      wait for the bootstrap to finish (reads the console output; no Run Command needed)
#   scripts/aws.sh forward   forward the demo ports to localhost (Ctrl-C stops)
#   scripts/aws.sh run CMD   run a shell command on the instance, print its output
#   scripts/aws.sh stats     docker stats and memory on the instance
#   scripts/aws.sh log       the bootstrap log (console output if Run Command is refused)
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

# console: the instance's serial console output (cloud-init writes the whole
# bootstrap log there, including the "bootstrap done" and "bootstrap FAILED"
# lines of user-data.sh.tftpl). On failure it prints the error and returns 1). It is your identity calling
# ec2:GetConsoleOutput, not the instance role, and it does not need SSM Run
# Command. The console lags the instance by a minute or two.
console() {
  local out
  out=$(aws ec2 get-console-output --instance-id "$INSTANCE_ID" --latest \
    --query Output --output text 2>&1) || { printf '%s\n' "$out"; return 1; }
  [ "$out" = None ] || printf '%s\n' "$out"
}

RUN_REFUSED="aws.sh: SSM Run Command is refused on this account; run and stats will not work; log falls back to the console; port forwarding still works"

# remote <command>: run on the instance, print stdout. Fails if the command does,
# and says why (the invocation's Status and StatusDetails) on stderr.
remote() {
  local id status="" details=""
  id=$(aws ssm send-command --instance-ids "$INSTANCE_ID" --document-name AWS-RunShellScript \
    --parameters "$(printf '{"commands":[%s]}' "$(printf '%s' "$1" | python3 -c 'import json,sys;print(json.dumps(sys.stdin.read()))')")" \
    --query Command.CommandId --output text) || { echo "aws.sh: send-command failed (above)" >&2; return 1; }
  for _ in $(seq 1 60); do
    status=$(aws ssm get-command-invocation --command-id "$id" --instance-id "$INSTANCE_ID" \
      --query Status --output text 2>/dev/null || echo Pending)
    case "$status" in Success|Failed|Cancelled|TimedOut) break ;; esac
    sleep 2
  done
  aws ssm get-command-invocation --command-id "$id" --instance-id "$INSTANCE_ID" \
    --query StandardOutputContent --output text
  if [ "$status" != Success ]; then
    details=$(aws ssm get-command-invocation --command-id "$id" --instance-id "$INSTANCE_ID" \
      --query StatusDetails --output text 2>/dev/null || true)
    echo "aws.sh: command $status (StatusDetails: ${details:-unknown})" >&2
    [ "$details" = AccessDenied ] && echo "$RUN_REFUSED" >&2
    return 1
  fi
}

case "${1:-}" in
  wait)
    echo "Waiting for the bootstrap to finish, read from the instance's console output (the first build takes about 10 to 15 minutes; the console lags by a minute or two)..."
    done_seen=false
    for _ in $(seq 1 120); do
      out=$(console) || {
        CONSOLE_ERR=$out
        case "$CONSOLE_ERR" in
          *UnauthorizedOperation*|*AccessDenied*|*ExpiredToken*|*InvalidClientTokenId*|*"security token"*|*InvalidInstanceID*|*"Unable to locate credentials"*)
            printf '%s\n' "$CONSOLE_ERR" | tail -n 3 >&2
            echo "aws.sh: cannot read the console output (error above); this will not clear by waiting. Sign in again or check the instance ID and region." >&2; exit 1 ;;
        esac
        out="(console read failed: $(printf '%s' "$CONSOLE_ERR" | tail -n 1))"
      }
      if printf '%s\n' "$out" | tr -d '\r' | grep -Eq '^(\[ *[0-9]+\.[0-9]+\] )?(cloud-init\[[0-9]+\]: )?bootstrap FAILED at line [0-9]+ \('; then
        printf '%s\n' "$out" | tail -n 40 >&2
        echo "aws.sh: the instance bootstrap failed (console tail above). Fix it, then destroy and apply again." >&2; exit 1
      fi
      if printf '%s\n' "$out" | tr -d '\r' | grep -Eq '^(\[ *[0-9]+\.[0-9]+\] )?(cloud-init\[[0-9]+\]: )?bootstrap done [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z'; then done_seen=true; break; fi
      printf '%s\n' "${out:-(no console output yet)}" | tail -n 1
      sleep 15
    done
    $done_seen || { echo "aws.sh: timed out waiting for 'bootstrap done'. Read the log: scripts/aws.sh log" >&2; exit 1; }
    echo "Bootstrap done (the stack was started with 'docker compose up --wait', so every service passed its health check)."
    for _ in $(seq 1 18); do
      ping=$(aws ssm describe-instance-information --filters "Key=InstanceIds,Values=$INSTANCE_ID" \
        --query 'InstanceInformationList[0].PingStatus' --output text 2>/dev/null || true)
      [ "$ping" = Online ] && break
      sleep 10
    done
    [ "$ping" = Online ] || { echo "aws.sh: the instance is not Online in SSM, so port forwarding will not work yet" >&2; exit 1; }
    echo "Online in SSM. You can run: scripts/aws.sh forward"
    if remote 'cd /opt/casefile && docker compose ps --format "table {{.Service}}\t{{.Status}}"'; then
      echo "Ready."
    else
      echo "aws.sh: could not confirm through Run Command (reason above); the console shows the bootstrap finished." >&2
    fi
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
    remote 'tail -n 80 /var/log/casefile-bootstrap.log' || {
      echo "aws.sh: falling back to the console output (last 80 lines):" >&2
      out=$(console) || { printf '%s\n' "$out" >&2; exit 1; }
      printf '%s\n' "$out" | tail -n 80
    }
    ;;
  *)
    sed -n '2,15p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2
    ;;
esac
