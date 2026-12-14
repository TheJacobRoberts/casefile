#!/usr/bin/env bash
# make kind-up: create the kind cluster if missing, build the service images
# once, load them, apply the manifests and wait until everything is ready.
# Safe to re-run: an existing cluster is reused, images are rebuilt (cached) and
# pods restart only if an image actually changed.
set -euo pipefail
cd "$(dirname "$0")/.."

CLUSTER=casefile
NS=casefile
KIND=(go tool -modfile=go.tool.mod kind)
# Always name the context, so a different current kubectl context is never touched.
KUBECTL=(kubectl --context "kind-$CLUSTER")
OVERLAY=deploy/k8s/overlays/kind
APPS=(ingest scorer backoffice outbox-relay triage-agent)
IMAGES=("${APPS[@]}" migrate)

say() { printf '\n==> %s\n' "$*"; }

docker info >/dev/null 2>&1 || { echo "kind-up: Docker is not running" >&2; exit 1; }

if "${KIND[@]}" get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  say "Cluster $CLUSTER exists"
else
  say "Creating cluster $CLUSTER"
  "${KIND[@]}" create cluster --config "$OVERLAY/cluster.yaml" --wait 180s
fi

say "Building images (casefile/<service>:kind)"
for s in "${IMAGES[@]}"; do
  docker build --quiet --build-arg "SERVICE=$s" -t "casefile/$s:kind" . >/dev/null
done

say "Loading images into the cluster"
# kind skips images the node already has with the same ID (with Docker's
# containerd image store the IDs differ, so it reloads; harmless).
refs=()
for s in "${IMAGES[@]}"; do refs+=("casefile/$s:kind"); done
"${KIND[@]}" load docker-image --name "$CLUSTER" "${refs[@]}"

# The tag is fixed, so Kubernetes cannot see a rebuilt image. Stamp the app pods
# with a hash of the image layers (not the image ID, which changes on every cached rebuild with Docker's containerd image store): an unchanged build changes nothing, a new build
# rolls the pods.
stamp=$(for s in "${APPS[@]}"; do docker image inspect --format '{{json .RootFS.Layers}}' "casefile/$s:kind"; done | shasum | cut -c1-16)
# Kustomize wants a relative path to the overlay, so the stamp overlay is a
# sibling directory, removed on exit.
work=$(mktemp -d "$PWD/deploy/k8s/overlays/.stamp.XXXXXX")
trap 'rm -rf "$work"' EXIT
cat >"$work/kustomization.yaml" <<YAML
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - ../kind
patches:
  - target:
      kind: Deployment
      labelSelector: casefile.dev/tier=app
    patch: |-
      - op: add
        path: /spec/template/metadata/annotations
        value:
          casefile.dev/image-stamp: "$stamp"
YAML

say "Rendering manifests"
KUSTOMIZE=(go tool -modfile=go.tool.mod kustomize build --load-restrictor LoadRestrictionsNone)
"${KUSTOMIZE[@]}" "$work" >"$work/rendered.yaml"
# Guard against the stamp silently not applying (it selects by label): every app
# Deployment must carry it, or a rebuilt image would never roll the pods.
n=$(grep -c 'casefile.dev/image-stamp' "$work/rendered.yaml" || true)
[ "$n" -eq "${#APPS[@]}" ] || { echo "kind-up: image stamp on $n Deployments, want ${#APPS[@]}" >&2; exit 1; }

say "Applying infrastructure and the migrate Job"
# Phase 1: everything except the app Deployments. Job pod templates are
# immutable and migrations are idempotent, so the Job is recreated each run.
"${KUBECTL[@]}" delete job migrate -n "$NS" --ignore-not-found --wait >/dev/null
"${KUBECTL[@]}" apply -f "$work/rendered.yaml" -l 'casefile.dev/tier!=app'

say "Waiting for the migrate Job"
# Phase 2 starts only when this run's Job has completed, so the app pods never
# start against a schema that is about to change. Fail fast if the Job fails.
deadline=$((SECONDS + 300))
while :; do
  cond=$("${KUBECTL[@]}" get job migrate -n "$NS" -o jsonpath='{range .status.conditions[*]}{.type}={.status} {end}' 2>/dev/null || true)
  case "$cond" in
    *Complete=True*) break ;;
    *Failed=True*)
      "${KUBECTL[@]}" logs -n "$NS" job/migrate --tail=20 >&2 || true
      echo "kind-up: the migrate Job failed" >&2; exit 1 ;;
  esac
  [ "$SECONDS" -lt "$deadline" ] || { echo "kind-up: timed out waiting for the migrate Job" >&2; exit 1; }
  sleep 2
done

say "Applying the app Deployments"
"${KUBECTL[@]}" apply -f "$work/rendered.yaml" -l 'casefile.dev/tier=app'

say "Waiting for rollouts"
for w in statefulset/redpanda statefulset/postgres deploy/redis deploy/dynamodb deploy/jaeger \
  deploy/prometheus deploy/grafana "${APPS[@]/#/deploy/}"; do
  "${KUBECTL[@]}" rollout status -n "$NS" "$w" --timeout=300s
done

cat <<EOF2

==> The cluster is up (context kind-$CLUSTER, namespace $NS).
  ingest        http://localhost:18080 (HTTP)   localhost:19090 (gRPC)
  backoffice    http://localhost:18081
  outbox-relay  http://localhost:18083     triage-agent  http://localhost:18084
  Prometheus    http://localhost:19091     Grafana  http://localhost:13000
  Jaeger        http://localhost:26686
Run the demo with: make kind-demo      Remove everything with: make kind-down
EOF2
