#!/usr/bin/env bash
# Build the operator image, import it into k3s and deploy an e2e overlay.
#   usage: hack/deploy-operator.sh fake|quobyte
set -euo pipefail
MODE="${1:?usage: $0 fake|quobyte}"
IMG="flashpin-operator:e2e"
cd "$(dirname "$0")/.."

docker build -t "$IMG" .
docker save "$IMG" | sudo k3s ctr images import -

kubectl apply -k "config/e2e/$MODE"
if [[ "$MODE" == fake ]]; then
  kubectl -n flashpin-system rollout status deploy/fakequobyte --timeout=120s
fi
kubectl -n flashpin-system rollout status deploy/flashpin-operator --timeout=180s
