#!/usr/bin/env bash
# Run the bats suite against the dev cluster's Quobyte, with the operator running from source.
set -euo pipefail
cd "$(dirname "$0")/.."
CHART=charts/quobyte-flashpin-operator

hack/dev-up.sh
kubectl apply -f "$CHART/crds"
api="http://$(kubectl -n quobyte get svc quobyte-api -o jsonpath='{.spec.clusterIP}'):7860"
# Same settings as the in-cluster e2e: render the chart's ConfigMap into environment variables.
settings=$(helm template flashpin "$CHART" -f test/e2e/values-common.yaml --set quobyte.apiURL="$api" \
  --show-only templates/configmap.yaml | sed -n 's/^  \([A-Z_]*\): "\(.*\)"$/\1=\2/p')

go build -o bin/manager ./cmd
# shellcheck disable=SC2086
env $settings QUOBYTE_ADMIN_USER=admin QUOBYTE_ADMIN_PASSWORD=quobyte \
  bin/manager --metrics-bind-address=0 --health-probe-bind-address=:18081 >bin/manager.log 2>&1 &
operator=$!
trap 'kill $operator' EXIT

QUOBYTE_URL="$api" OPERATOR_OUT_OF_CLUSTER=1 WARM_TIMEOUT=600 bats --print-output-on-failure "$@" test/e2e ||
  { tail -50 bin/manager.log >&2; exit 1; }
