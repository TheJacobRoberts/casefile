#!/usr/bin/env bash
# Write PNGs of the analyst UI, the Grafana dashboard and the README's Mermaid
# diagram to screenshots/ (gitignored), so a change to any of them can be
# looked at with an image viewer or an agent's Read tool. Docker only: the
# browser is the pinned Playwright image, the diagram the pinned mermaid-cli.
#
# Needs `make web-build` (the Makefile target does it) and a running, seeded
# Compose stack (`make demo`). Usage: [GRAFANA_FROM=now-5m] scripts/screenshots.sh
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
out="$root/screenshots"
network=${COMPOSE_NETWORK:-casefile_default}
playwright_version=1.66.0 # keep equal to playwright-core in web/package.json
playwright_image="mcr.microsoft.com/playwright:v${playwright_version}-noble"
mermaid_image="minlag/mermaid-cli:11.4.2"

installed=$(node -p "require('$root/web/node_modules/playwright-core/package.json').version" 2>/dev/null || echo none)
if [[ $installed != "$playwright_version" ]]; then
  echo "web/node_modules has playwright-core $installed, the image is $playwright_version: run make web-install, or update both pins together" >&2
  exit 1
fi
if ! docker network inspect "$network" >/dev/null 2>&1; then
  echo "Compose network $network not found: run make up (and seed it, e.g. make demo) first" >&2
  exit 1
fi

mkdir -p "$out"
rm -f "$out"/*.png

docker run --rm --init --ipc=host --network "$network" \
  --user "$(id -u):$(id -g)" -e HOME=/tmp -e GRAFANA_FROM="${GRAFANA_FROM:-now-30m}" \
  -v "$root/web:/web:ro" -v "$out:/out" \
  "$playwright_image" node /web/scripts/screenshots.mjs

# The README's first mermaid block.
awk '/^```mermaid$/{on=1; next} on && /^```$/{exit} on' "$root/README.md" >"$out/readme-diagram.mmd"
if [[ -s $out/readme-diagram.mmd ]]; then
  docker run --rm --user "$(id -u):$(id -g)" -v "$out:/data" "$mermaid_image" \
    -i /data/readme-diagram.mmd -o /data/readme-diagram.png -w 1600 -b white >/dev/null
  echo "wrote $out/readme-diagram.png"
fi
rm -f "$out/readme-diagram.mmd"
