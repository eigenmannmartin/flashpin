#!/usr/bin/env bash
# Install a minimal single-node Quobyte cluster into k3s for e2e tests.
#
# The quobyte-cluster chart bootstraps only the registry device (on a PVC).
# Metadata and data services use devices mounted on the host under
# /var/lib/quobyte (hostPath, bidirectional propagation), so we provide
# loop-backed filesystems there and register them with qmkdev.
set -euo pipefail
NS="${QUOBYTE_NAMESPACE:-quobyte}"
CHART="${QUOBYTE_CHART:-oci://quay.io/quobyte/charts/quobyte-cluster}"
CHART_VERSION="${QUOBYTE_CHART_VERSION:-1.0.3}"
USER_="${QUOBYTE_USER:-admin}"
PASS="${QUOBYTE_PASSWORD:-quobyte}"
DEV_ROOT=/var/lib/quobyte/devices
DEV_SIZE="${QUOBYTE_DEVICE_SIZE:-64G}"   # sparse; qmkdev warns below ~10G
HERE="$(cd "$(dirname "$0")" && pwd)"

log() { echo "::group::$*" >&2 2>/dev/null || echo "== $*" >&2; }
endlog() { echo "::endgroup::" >&2; }

diagnose() {
  echo "---- Quobyte install failed; diagnostics ----" >&2
  kubectl -n "$NS" get all -o wide || true
  kubectl -n "$NS" get events --sort-by=.lastTimestamp | tail -40 || true
  for p in $(kubectl -n "$NS" get pods -o name); do
    echo "---- logs $p" >&2
    kubectl -n "$NS" logs "$p" --all-containers --tail=80 || true
  done
  [[ -n "${API:-}" ]] && qb getDeviceList '{}' || true
}
trap diagnose ERR

# 1. Host devices: one filesystem each for metadata and data.
log "host devices"
sudo mkdir -p "$DEV_ROOT"
for dev in meta0 data0; do
  img="/var/lib/quobyte-$dev.img"
  if ! mountpoint -q "$DEV_ROOT/$dev"; then
    sudo truncate -s "$DEV_SIZE" "$img"
    sudo mkfs.ext4 -q -F "$img"
    sudo mkdir -p "$DEV_ROOT/$dev"
    sudo mount -o loop "$img" "$DEV_ROOT/$dev"
  fi
done
sudo sysctl -w net.core.rmem_max=67108864 net.core.wmem_max=1048576 >/dev/null
sudo swapoff -a   # Quobyte services refuse to run well with swap enabled
df -h "$DEV_ROOT"/*
endlog

# 2. Chart.
log "helm install $CHART@$CHART_VERSION"
helm show values "$CHART" --version "$CHART_VERSION" > /tmp/quobyte-chart-values.yaml
kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f -
helm upgrade --install quobyte "$CHART" --version "$CHART_VERSION" -n "$NS" \
  -f "$HERE/quobyte-values.yaml" --wait=false
endlog

# wait_pods <label-selector> <count>: wait until <count> pods exist, then Ready.
# (kubectl wait fails immediately when nothing matches the selector yet.)
wait_pods() {
  timeout 600 bash -c "until [ \$(kubectl -n $NS get pod -l '$1' -o name | wc -l) -ge $2 ]; do sleep 3; done"
  kubectl -n "$NS" wait --for=condition=Ready pod -l "$1" --timeout=600s
}

log "wait for Quobyte pods"
wait_pods app=quobyte-reg 1
wait_pods app=quobyte-meta 1
wait_pods app=quobyte-data 1
kubectl -n "$NS" rollout status deploy/quobyte-api --timeout=600s
kubectl -n "$NS" get pods -o wide
endlog

# 3. API access from the runner. On a k3s node the host can reach Service
# ClusterIPs directly; kubectl port-forward is avoided because it exits on the
# first refused connection (the API listens a few seconds after "Running").
API="http://$(kubectl -n "$NS" get svc quobyte-api -o jsonpath='{.spec.clusterIP}'):7860"
echo "Quobyte API: $API"
qb() {
  curl -sS -m 30 -u "$USER_:$PASS" -H 'Content-Type: application/json' \
    -d "{\"jsonrpc\":\"2.0\",\"id\":\"install\",\"method\":\"$1\",\"params\":$2}" "$API"
}
retry() { local n=$1; shift; for ((i = 0; i < n; i++)); do "$@" && return 0; sleep 5; done; return 1; }
retry 60 bash -c "curl -s -o /dev/null $API"

has_device() { # <content-type>
  qb getDeviceList '{}' | jq -e --arg t "$1" '[.. | objects | select(.content_type? == $t)] | length > 0' >/dev/null
}

# 4. Register metadata and data devices.
log "register devices"
mkdev() { # <pod-label> <type> <path>
  local pod
  pod=$(kubectl -n "$NS" get pod -l "app=$1" -o jsonpath='{.items[0].metadata.name}')
  if ! kubectl -n "$NS" exec "$pod" -- test -f "$3/QUOBYTE_DEV_SETUP"; then
    kubectl -n "$NS" exec "$pod" -- /usr/bin/qmkdev -t "$2" "$3" ||
      kubectl -n "$NS" exec "$pod" -- /usr/bin/qmkdev -d -t "$2" "$3"
  fi
}
mkdev quobyte-meta METADATA "$DEV_ROOT/meta0"
mkdev quobyte-data DATA "$DEV_ROOT/data0"
# Services pick up new devices on their own; restart them if they have not
# after a while (the devices live on the host, so they survive the restart).
if ! retry 18 has_device METADATA || ! retry 6 has_device DATA; then
  echo "devices not picked up yet; restarting metadata/data services" >&2
  kubectl -n "$NS" delete pod -l 'app in (quobyte-meta,quobyte-data)' --wait=true
  wait_pods 'app in (quobyte-meta,quobyte-data)' 2
  retry 60 has_device METADATA
  retry 60 has_device DATA
fi
qb getDeviceList '{}' | jq -c '[.. | objects | select(.content_type?) | .content_type]'
endlog

# 5. Smoke test: tenant + volume creation (proves metadata is usable). The
# cluster may reject config changes for a while after devices register, so
# the tenant is (re)created inside the retry loop.
log "smoke test"
ensure_tenant() {
  if qb resolveTenantName '{"tenant_name":"flashpin-e2e","tenant_id":""}' | jq -e '.result.tenant_id // empty' >/dev/null; then
    return 0
  fi
  qb setTenant '{"tenant":{"name":"flashpin-e2e"}}' >&2; echo >&2
  return 1
}
create_check() {
  ensure_tenant || return 1
  local out
  out=$(qb createVolume "{\"name\":\"install-check-$RANDOM\",\"tenant_domain\":\"flashpin-e2e\",\"root_user_id\":\"root\",\"root_group_id\":\"root\",\"configuration_name\":\"BASE\"}")
  echo "$out" >&2
  jq -e '.result.volume_uuid' <<<"$out" >/dev/null
}
retry 60 create_check
endlog
echo "Quobyte is ready (API svc/quobyte-api.$NS:7860)"
