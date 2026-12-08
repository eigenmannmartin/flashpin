#!/usr/bin/env bash
# Build the operator image, import it into k3s and install the Helm chart.
#   usage: hack/deploy-operator.sh fake|quobyte
set -euo pipefail
MODE="${1:?usage: $0 fake|quobyte}"
NS=flashpin-system
IMG="flashpin-operator:e2e"
cd "$(dirname "$0")/.."

docker build -t "$IMG" .
docker save "$IMG" | sudo k3s ctr images import -

kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f -
if [[ "$MODE" == fake ]]; then
  kubectl -n "$NS" apply -f test/e2e/fakequobyte.yaml
  kubectl -n "$NS" rollout status deploy/fakequobyte --timeout=120s
fi
helm upgrade --install flashpin charts/quobyte-flashpin-operator -n "$NS" \
  -f test/e2e/values-common.yaml -f "test/e2e/values-$MODE.yaml" \
  --wait --timeout 3m
kubectl -n "$NS" get pods -o wide
