#!/usr/bin/env bash
# make k8s-validate: render the kind overlay (and the base on its own) with
# kustomize and check every object against the Kubernetes JSON schemas with
# kubeconform. No cluster and no kubectl needed (kustomize and kubeconform are
# pinned Go tools), but the schemas are. Schemas are downloaded on first use into
# .cache/kubeconform (gitignored; CI caches that directory) and reused after
# that, so later runs work offline.
set -euo pipefail
cd "$(dirname "$0")/.."

# The Kubernetes version of the schemas: kind v0.33's default node image (v1.37.0).
# Change it with the kind pin. CI's cache key hashes this file.
K8S_VERSION=${K8S_VERSION:-1.37.0}
CACHE=.cache/kubeconform
mkdir -p "$CACHE"

for dir in deploy/k8s/base deploy/k8s/overlays/kind; do
  echo "validating $dir"
  go tool -modfile=go.tool.mod kustomize build --load-restrictor LoadRestrictionsNone "$dir" |
    go tool -modfile=go.tool.mod kubeconform -strict -summary \
      -kubernetes-version "$K8S_VERSION" -cache "$CACHE" -
done
