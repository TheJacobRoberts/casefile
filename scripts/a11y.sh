#!/usr/bin/env bash
# Scan every screen of the analyst UI with axe-core in both themes (web/scripts/a11y.mjs).
# The browser is the pinned Playwright image, as in screenshots.sh, but nothing else is
# needed: the backoffice is mocked inside the script and the container has no network, so
# this neither needs the Compose stack nor touches it. Needs `make web-build` (the Makefile
# target does it). Usage: scripts/a11y.sh   (ONLY=<part of a screen name> scans one screen)
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
playwright_version=1.66.0 # keep equal to playwright-core in web/package.json
playwright_image="mcr.microsoft.com/playwright:v${playwright_version}-noble"

installed=$(node -p "require('$root/web/node_modules/playwright-core/package.json').version" 2>/dev/null || echo none)
if [[ $installed != "$playwright_version" ]]; then
  echo "web/node_modules has playwright-core $installed, the image is $playwright_version: run make web-install, or update both pins together" >&2
  exit 1
fi

docker run --rm --init --ipc=host --network none \
  --user "$(id -u):$(id -g)" -e HOME=/tmp -e ONLY="${ONLY:-}" \
  -v "$root/web:/web:ro" \
  "$playwright_image" node /web/scripts/a11y.mjs
