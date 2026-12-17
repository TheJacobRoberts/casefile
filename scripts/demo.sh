#!/usr/bin/env bash
# make demo: bring the Compose stack up, play the card-testing story through the
# public APIs, seed the other scenarios and background traffic, and print what
# to look at. Safe to re-run: every run uses fresh accounts and idempotency
# keys, so it adds a new card-testing case (and freezes its account) each time
# and changes nothing that came before.
#
# Usage: scripts/demo.sh [compose|kind|aws]   (default compose; make kind-demo
# uses kind). The only differences are the start target, the host ports (kind's
# are the Compose ports plus 10000, see deploy/k8s/overlays/kind/cluster.yaml)
# and the hint commands printed at the end. `aws` starts nothing: the stack is
# on the EC2 instance (docs/aws-demo.md) and this script talks to it through the
# SSM port forwards that `scripts/aws.sh forward` keeps open (Compose ports plus
# 20000). Run `scripts/aws.sh wait` and `scripts/aws.sh forward` first.
set -euo pipefail
cd "$(dirname "$0")/.."

TARGET=${1:-compose}
case "$TARGET" in
  compose)
    UP=up; DOWN=down; WEBDEV=
    INGEST=http://localhost:8080; BACKOFFICE=http://localhost:8081
    RELAY_PORT=8083; TRIAGE_PORT=8084
    GRAFANA=http://localhost:3000; PROMETHEUS=http://localhost:9091; JAEGER=http://localhost:16686
    TOPIC_CMD='docker compose exec redpanda rpk topic consume actions.events -o -1 -n 1'
    ;;
  kind)
    UP=kind-up; DOWN=kind-down; WEBDEV='CASEFILE_API=http://localhost:18081 '
    INGEST=http://localhost:18080; BACKOFFICE=http://localhost:18081
    RELAY_PORT=18083; TRIAGE_PORT=18084
    GRAFANA=http://localhost:13000; PROMETHEUS=http://localhost:19091; JAEGER=http://localhost:26686
    TOPIC_CMD='kubectl --context kind-casefile -n casefile exec redpanda-0 -- rpk topic consume actions.events -o -1 -n 1'
    ;;
  aws)
    UP=; DOWN=tf-destroy; WEBDEV='CASEFILE_API=http://localhost:28081 '
    INGEST=http://localhost:28080; BACKOFFICE=http://localhost:28081
    RELAY_PORT=28083; TRIAGE_PORT=28084
    GRAFANA=http://localhost:23000; PROMETHEUS=http://localhost:29091; JAEGER=http://localhost:36686
    TOPIC_CMD="scripts/aws.sh run 'cd /opt/casefile && docker compose exec -T redpanda rpk topic consume actions.events -o -1 -n 1'"
    ;;
  *) echo "usage: $0 [compose|kind|aws]" >&2; exit 2 ;;
esac
# The seed tool reads these (flags override); it is the one other client here.
export INGEST_URL=$INGEST BACKOFFICE_URL=$BACKOFFICE
ANALYST='Authorization: Bearer dev-token-analyst-1'
LEAD='Authorization: Bearer dev-token-lead-1'

say() { printf '\n==> %s\n' "$*"; }
die() { printf 'demo: %s\n' "$*" >&2; exit 1; }

# kill_tree <pid>: kill a process and everything it started (make, then the
# script or docker build under it), children first.
kill_tree() {
  local child
  for child in $(pgrep -P "$1" 2>/dev/null || true); do kill_tree "$child"; done
  kill "$1" 2>/dev/null || true
}

# wait_for <description> <command...>: retry for up to 90 seconds.
wait_for() {
  local what=$1; shift
  for _ in $(seq 1 90); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  die "timed out waiting for $what"
}

if [ -n "$UP" ]; then
  say "Starting the stack (make $UP)"
  # Bounded: make $UP builds images, so allow 10 minutes, but a hung docker call
  # must not stall the demo forever. (No timeout(1) on macOS, so a watchdog.)
  make "$UP" &
  up_pid=$!
  for _ in $(seq 1 600); do
    kill -0 "$up_pid" 2>/dev/null || break
    sleep 1
  done
  if kill -0 "$up_pid" 2>/dev/null; then
    kill_tree "$up_pid"
    die "make $UP did not finish within 10 minutes"
  fi
  wait "$up_pid" || die "make $UP failed"
else
  say "Using the stack behind the SSM port forwards (scripts/aws.sh forward must be running)"
fi
for svc in "ingest:$INGEST" "backoffice:$BACKOFFICE" "outbox-relay:http://localhost:$RELAY_PORT" "triage-agent:http://localhost:$TRIAGE_PORT"; do
  wait_for "${svc%%:*} /healthz" curl -fsS --max-time 15 "${svc#*:}/healthz"
done

say "Card testing: 5 small payments from a fresh account, through ingest"
out=$(go run ./cmd/seed -scenario card-testing)
printf '%s\n' "$out"
case_id=$(printf '%s\n' "$out" | sed -n 's/^card-testing: case \([0-9a-f-]\{36\}\) is .*/\1/p' | tail -1)
[ -n "$case_id" ] || die "the card-testing case ID was not printed"

say "Waiting for the triage agent's recommendation on case $case_id"
rec() { curl -fsS --max-time 15 -H "$ANALYST" "$BACKOFFICE/v1/cases/$case_id/recommendation"; }
wait_for "the recommendation" sh -c "curl -fsS --max-time 15 -H '$ANALYST' $BACKOFFICE/v1/cases/$case_id/recommendation | grep -q '\"verdict\"'"
rec; echo

say "An analyst requests a freeze; a lead approves it"
action=$(curl -fsS --max-time 15 -XPOST -H "$ANALYST" "$BACKOFFICE/v1/cases/$case_id/actions" -d '{"kind":"freeze"}')
printf '%s\n' "$action"
action_id=$(printf '%s' "$action" | sed -n 's/.*"id":"\([0-9a-f-]\{36\}\)".*/\1/p' | head -1)
[ -n "$action_id" ] || die "no action ID in the response"
approved=$(curl -fsS --max-time 15 -XPOST -H "$LEAD" "$BACKOFFICE/v1/actions/$action_id/approve" -d '{"reason":"demo: card testing confirmed"}')
printf '%s\n' "$approved"
case "$approved" in *'"state":"executed"'*) ;; *) die "the approval did not execute the freeze" ;; esac
account=$(curl -fsS --max-time 15 -H "$ANALYST" "$BACKOFFICE/v1/cases/$case_id/account")
status=$(printf '%s' "$account" | sed -n 's/.*"status":"\([a-z]*\)".*/\1/p')
[ "$status" = frozen ] || die "account status is '$status', want frozen"
echo "account status: $status"

say "Other scenarios and background traffic"
go run ./cmd/seed -scenario shared-device-ring
go run ./cmd/seed -scenario velocity-burst
go run ./cmd/seed -duration 20s

cat <<EOF

==> Ready. The card-testing case $case_id is open in the queue with its recommendation, and its account is frozen.

Look at it
  UI            ${WEBDEV}make web-dev          then open http://localhost:5173
                Sign in as lead-1 (leads see Approvals) or analyst-1.
  Grafana       $GRAFANA    (no login; "Casefile overview" is the home page)
  Prometheus    $PROMETHEUS
  Jaeger        $JAEGER   (service: ingest)

Dev tokens (DEVELOPMENT ONLY, public)
  analyst-1  dev-token-analyst-1      analyst-2  dev-token-analyst-2
  lead-1     dev-token-lead-1         admin-1    dev-token-admin-1
  triage-agent (the agent's own credential)  dev-token-triage-agent

Try
  curl -H '$ANALYST' $BACKOFFICE/v1/cases
  curl -H '$ANALYST' $BACKOFFICE/v1/cases/$case_id/account
  curl -H '$LEAD' '$BACKOFFICE/v1/audit/log?case_id=$case_id'
  $TOPIC_CMD

The scripted walkthrough, including the poison drill, is docs/demo.md
(its commands use localhost:8081 etc.; on kind use the ports above, see its kind note).
Stop everything with: make $DOWN
EOF
