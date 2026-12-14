#!/usr/bin/env bash
# make demo: bring the Compose stack up, play the card-testing story through the
# public APIs, seed the other scenarios and background traffic, and print what
# to look at. Safe to re-run: every run uses fresh accounts and idempotency
# keys, so it adds a new card-testing case (and freezes its account) each time
# and changes nothing that came before.
set -euo pipefail
cd "$(dirname "$0")/.."

INGEST=http://localhost:8080
BACKOFFICE=http://localhost:8081
ANALYST='Authorization: Bearer dev-token-analyst-1'
LEAD='Authorization: Bearer dev-token-lead-1'

say() { printf '\n==> %s\n' "$*"; }
die() { printf 'demo: %s\n' "$*" >&2; exit 1; }

# wait_for <description> <command...>: retry for up to 90 seconds.
wait_for() {
  local what=$1; shift
  for _ in $(seq 1 90); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  die "timed out waiting for $what"
}

say "Starting the stack (make up)"
# Bounded: make up builds images, so allow 10 minutes, but a hung docker call
# must not stall the demo forever. (No timeout(1) on macOS, so a watchdog.)
make up &
up_pid=$!
for _ in $(seq 1 600); do
  kill -0 "$up_pid" 2>/dev/null || break
  sleep 1
done
if kill -0 "$up_pid" 2>/dev/null; then
  kill "$up_pid" 2>/dev/null || true
  die "make up did not finish within 10 minutes"
fi
wait "$up_pid" || die "make up failed"
for svc in "ingest:8080" "backoffice:8081" "outbox-relay:8083" "triage-agent:8084"; do
  wait_for "${svc%%:*} /healthz" curl -fsS --max-time 15 "http://localhost:${svc##*:}/healthz"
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
  UI            make web-dev          then open http://localhost:5173
                Sign in as lead-1 (leads see Approvals) or analyst-1.
  Grafana       http://localhost:3000    (no login; "Casefile overview" is the home page)
  Prometheus    http://localhost:9091
  Jaeger        http://localhost:16686   (service: ingest)

Dev tokens (DEVELOPMENT ONLY, public)
  analyst-1  dev-token-analyst-1      analyst-2  dev-token-analyst-2
  lead-1     dev-token-lead-1         admin-1    dev-token-admin-1
  triage-agent (the agent's own credential)  dev-token-triage-agent

Try
  curl -H '$ANALYST' $BACKOFFICE/v1/cases
  curl -H '$ANALYST' $BACKOFFICE/v1/cases/$case_id/account
  curl -H '$LEAD' '$BACKOFFICE/v1/audit/log?case_id=$case_id'
  docker compose exec redpanda rpk topic consume actions.events -o -1 -n 1

The scripted walkthrough, including the poison drill, is docs/demo.md.
Stop everything with: make down
EOF
