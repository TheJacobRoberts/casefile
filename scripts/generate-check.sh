#!/usr/bin/env bash
# Fails if the committed protobuf code in gen/ or sqlc code differs from what buf generates.
# Generates into a temporary directory, so it does not depend on git state.
set -euo pipefail

go tool -modfile=go.tool.mod buf lint
go tool -modfile=go.tool.mod buf format --diff --exit-code

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

go tool -modfile=go.tool.mod buf generate -o "$tmp"
if ! diff -r gen "$tmp/gen"; then
  echo "gen/ is stale: run 'make generate' and commit the result" >&2
  exit 1
fi

# sqlc diff fails if the generated query code differs from the schema and queries.
(cd internal/platform/db && go tool -modfile=../../../go.tool.mod sqlc diff) || {
  echo "sqlc code is stale: run 'make generate' and commit the result" >&2
  exit 1
}
