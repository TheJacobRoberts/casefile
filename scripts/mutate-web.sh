#!/usr/bin/env bash
# Mutation-test the web UI with Stryker, the way `make mutate` does for Go: by default only the
# lines changed against DIFF (HEAD: the uncommitted change), in non-test files under web/src.
# Survivors are mutants no test caught: each is a test to write, or dead code.
#   scripts/mutate-web.sh                       changed lines against HEAD (and untracked files)
#   DIFF=main scripts/mutate-web.sh             changed lines against another revision
#   FILES="src/format.ts src/Queue.tsx" ...     whole files instead (paths relative to web/)
# Stryker copies the project into web/.stryker-tmp (gitignored) and runs the Vitest suite per
# mutant, so it needs no Docker and no stack. It is slow on a large change: narrow it with FILES.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

if [[ -n ${FILES:-} ]]; then
  mutate=$(printf '%s\n' $FILES | paste -sd, -)
else
  diff_base=${DIFF:-HEAD}
  specs=()
  # Changed line ranges of tracked files: "+start,count" in each hunk header of a zero-context diff.
  while IFS=$'\t' read -r file range; do
    specs+=("${file#web/}:$range")
  done < <(git diff -U0 "$diff_base" -- 'web/src/*.ts' 'web/src/*.tsx' |
    awk '
      /^\+\+\+ b\// { file = substr($0, 7); next }
      /^@@/ {
        split($3, r, ","); start = substr(r[1], 2) + 0; n = (r[2] == "" ? 1 : r[2] + 0)
        if (n > 0 && file !~ /\.test\.tsx?$/ && file !~ /\.d\.ts$/) printf "%s\t%d-%d\n", file, start, start + n - 1
      }')
  # Untracked files are all new lines.
  while IFS= read -r file; do
    [[ $file =~ \.test\.tsx?$|\.d\.ts$ ]] || specs+=("${file#web/}")
  done < <(git ls-files --others --exclude-standard -- 'web/src/*.ts' 'web/src/*.tsx')
  if ((${#specs[@]} == 0)); then
    echo "mutate-web: no changed non-test files under web/src against $diff_base; nothing to mutate" >&2
    exit 0
  fi
  mutate=$(printf '%s\n' "${specs[@]}" | paste -sd, -)
fi

echo "mutate-web: mutating $mutate" >&2
cd web
exec npx stryker run --mutate "$mutate"
