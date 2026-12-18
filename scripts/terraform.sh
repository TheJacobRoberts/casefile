#!/usr/bin/env bash
# Run a pinned Terraform (or tflint) in Docker against deploy/terraform, so
# nothing is installed globally. Usage:
#   scripts/terraform.sh <terraform args...>      e.g. validate, plan, apply
#   scripts/terraform.sh --tflint <tflint args>   e.g. --recursive
# Needs only Docker. It reaches AWS only for plan, apply, destroy and refresh,
# and only with the AWS_* variables that are already set in your shell (for
# example from `eval "$(aws configure export-credentials --format env)"`). Those
# are passed through by name and never written anywhere.
set -euo pipefail
cd "$(dirname "$0")/.."

TERRAFORM_IMAGE=hashicorp/terraform:1.17.3
TFLINT_IMAGE=ghcr.io/terraform-linters/tflint:v0.66.0

mkdir -p .cache/terraform-plugins .cache/tflint deploy/terraform/build
# Only commands that can prompt (apply, destroy) get stdin, so a piped
# `echo yes | make tf-apply` reaches the approval prompt instead of being drained
# by an earlier step such as init. Everything else reads /dev/null. -t only when
# stdin and stdout are both terminals: a TTY merges stderr into stdout, which
# would put error text into `$(terraform output ...)` and break `2>/dev/null`.
tty=()
prompts=false
case "${1:-}" in
  apply | destroy)
    prompts=true
    tty=(-i)
    [ -t 0 ] && [ -t 1 ] && tty=(-it)
    ;;
esac
common=(--rm ${tty[@]+"${tty[@]}"} --user "$(id -u):$(id -g)" -e HOME=/tmp -e TF_IN_AUTOMATION=1
  -v "$PWD/deploy/terraform:/work" -w /work)

# run <docker run args...>: stdin is /dev/null unless the command can prompt.
run() {
  if $prompts; then exec docker run "$@"; else exec docker run "$@" </dev/null; fi
}

if [ "${1:-}" = --tflint ]; then
  shift
  run "${common[@]}" -e TFLINT_PLUGIN_DIR=/plugins -e GITHUB_TOKEN \
    -v "$PWD/.cache/tflint:/plugins" "$TFLINT_IMAGE" "$@"
fi

run "${common[@]}" -e TF_PLUGIN_CACHE_DIR=/plugins \
  -v "$PWD/.cache/terraform-plugins:/plugins" \
  -e AWS_ACCESS_KEY_ID -e AWS_SECRET_ACCESS_KEY -e AWS_SESSION_TOKEN \
  -e AWS_REGION -e AWS_DEFAULT_REGION \
  "$TERRAFORM_IMAGE" "$@"
