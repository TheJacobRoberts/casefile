#!/usr/bin/env bash
# Refuse to touch the Compose stack when another checkout owns it.
#
# compose.yaml names the project `casefile` and binds fixed host ports, so every
# checkout of this repository (the main one and each git worktree) shares one
# stack. Without this guard, `make up` in a worktree silently rebuilds the
# running containers from the worktree's code, and `make down` there removes a
# stack someone else is using. Run one stack at a time: stop it in the checkout
# that owns it first. STACK_TAKEOVER=1 skips the check.
#
# Usage: scripts/stack-guard.sh <up|down>
set -euo pipefail

action=${1:?usage: $0 <up|down>}
[[ ${STACK_TAKEOVER:-} == 1 ]] && exit 0

here=$(cd "$(dirname "$0")/.." && pwd -P)
owners=$(docker ps -a --filter label=com.docker.compose.project=casefile \
  --format '{{.Label "com.docker.compose.project.working_dir"}}' | sort -u)

while IFS= read -r dir; do
  [[ -z $dir ]] && continue
  owner=$(cd "$dir" 2>/dev/null && pwd -P || echo "$dir")
  if [[ $owner != "$here" ]]; then
    {
      echo "The casefile Compose stack belongs to another checkout: $owner"
      echo "make $action here would $([[ $action == up ]] && echo 'rebuild it from this checkout' || echo 'remove it')."
      echo "Stop it there first:  make -C '$owner' down"
      echo "Or, if that checkout is gone or you mean it: STACK_TAKEOVER=1 make $action"
    } >&2
    exit 1
  fi
done <<<"$owners"
