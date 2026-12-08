# Shared helpers for the e2e bats suite.
#
# Environment:
#   QUOBYTE_URL       Quobyte JSON-RPC endpoint. If unset, the ClusterIP of
#                     svc/$QUOBYTE_SVC in $QUOBYTE_NAMESPACE is used.
#   QUOBYTE_SVC       quobyte-api (real) or fakequobyte (fake mode)
#   QUOBYTE_NAMESPACE quobyte (real) or flashpin-system (fake mode)
#   QUOBYTE_USER / QUOBYTE_PASSWORD   default admin / quobyte
#   QUOBYTE_TENANT    tenant used for test volumes (default flashpin-e2e)
#   E2E_NS            namespace for test workloads (default flashpin-e2e)
#   WARM_TIMEOUT      seconds to wait for a volume to become Resident

: "${QUOBYTE_SVC:=quobyte-api}"
: "${QUOBYTE_NAMESPACE:=quobyte}"
: "${QUOBYTE_USER:=admin}"
: "${QUOBYTE_PASSWORD:=quobyte}"
: "${QUOBYTE_TENANT:=flashpin-e2e}"
: "${E2E_NS:=flashpin-e2e}"
: "${WARM_TIMEOUT:=300}"
PREWARM_GATE="hpc.unisg.ch/prewarm"

# resolve_quobyte_url: use the Service ClusterIP, reachable from a k3s node.
# (No kubectl port-forward: it exits on the first refused connection.)
resolve_quobyte_url() {
  if [[ -n "${QUOBYTE_URL:-}" ]]; then return 0; fi
  local ip
  ip=$(kubectl -n "$QUOBYTE_NAMESPACE" get svc "$QUOBYTE_SVC" -o jsonpath='{.spec.clusterIP}')
  export QUOBYTE_URL="http://$ip:7860"
  wait_for 60 curl -s -o /dev/null "$QUOBYTE_URL"
}

# qb <method> <params-json>: raw JSON-RPC call, prints the response body.
qb() {
  curl -sS -u "$QUOBYTE_USER:$QUOBYTE_PASSWORD" -H 'Content-Type: application/json' \
    -d "{\"jsonrpc\":\"2.0\",\"id\":\"e2e\",\"method\":\"$1\",\"params\":$2}" "$QUOBYTE_URL"
}

# wait_for <timeout-seconds> <cmd...>: retry cmd every 2s until it succeeds.
wait_for() {
  local timeout=$1; shift
  local end=$((SECONDS + timeout))
  until "$@"; do
    if ((SECONDS >= end)); then
      echo "timed out after ${timeout}s waiting for: $*" >&2
      return 1
    fi
    sleep 2
  done
}

# create_volume <name>: creates a Quobyte volume, prints its uuid.
create_volume() {
  qb resolveTenantName "{\"tenant_name\":\"$QUOBYTE_TENANT\",\"tenant_id\":\"\"}" | jq -e '.result.tenant_id // empty' >/dev/null ||
    qb setTenant "{\"tenant\":{\"name\":\"$QUOBYTE_TENANT\"}}" >&2
  local out
  out=$(qb createVolume "{\"name\":\"$1\",\"tenant_domain\":\"$QUOBYTE_TENANT\",\"root_user_id\":\"root\",\"root_group_id\":\"root\",\"configuration_name\":\"BASE\"}")
  local id
  id=$(jq -r '.result.volume_uuid // empty' <<<"$out")
  [[ -n "$id" ]] || { echo "createVolume failed: $out" >&2; return 1; }
  echo "$id"
}

# has_label <volume-uuid> <key> <value>
has_label() {
  qb getLabels "{\"filter_entity_id\":\"$1\",\"filter_entity_type\":\"VOLUME\",\"label_name\":\"$2\",\"namespace\":\"SYSTEM\"}" |
    jq -e --arg k "$2" --arg v "$3" '[(.result.label // .result.labels // [])[] | select(.name==$k and .value==$v)] | length > 0' >/dev/null
}

# quobyte_claim <claim> <volume-uuid>: StorageClass + static PV + bound PVC.
# No CSI driver is needed: the operator only reads these objects.
quobyte_claim() {
  kubectl apply -f - <<EOF
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata:
  name: quobyte-e2e
provisioner: csi.quobyte.com
reclaimPolicy: Retain
volumeBindingMode: Immediate
---
apiVersion: v1
kind: PersistentVolume
metadata:
  name: $E2E_NS-$1-${2: -12}
spec:
  storageClassName: quobyte-e2e
  capacity: {storage: 1Gi}
  accessModes: [ReadWriteMany]
  persistentVolumeReclaimPolicy: Retain
  claimRef: {namespace: $E2E_NS, name: $1}
  csi:
    driver: csi.quobyte.com
    volumeHandle: "$QUOBYTE_TENANT|$2"
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: $1
  namespace: $E2E_NS
spec:
  storageClassName: quobyte-e2e
  volumeName: $E2E_NS-$1-${2: -12}
  accessModes: [ReadWriteMany]
  resources: {requests: {storage: 1Gi}}
EOF
}

# gated_pod <name>: a pod held by the prewarm gate (plus an unrelated gate
# that must survive). It does not mount the PVC, so it can run in CI without
# the Quobyte CSI driver.
gated_pod() {
  kubectl apply -f - <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: $E2E_NS
spec:
  schedulingGates:
    - name: e2e/keep-me
    - name: $PREWARM_GATE
  terminationGracePeriodSeconds: 0
  containers:
    - name: pause
      image: registry.k8s.io/pause:3.10
EOF
}

# pin_for_pod <pin-name> <pod-name> <claim...>: what the Kyverno policy would mint.
pin_for_pod() {
  local pin=$1 pod=$2; shift 2
  local uid claims
  uid=$(kubectl -n "$E2E_NS" get pod "$pod" -o jsonpath='{.metadata.uid}')
  claims=$(printf '"%s",' "$@"); claims="[${claims%,}]"
  kubectl apply -f - <<EOF
apiVersion: hpc.unisg.ch/v1alpha1
kind: VolumeFlashPin
metadata:
  name: $pin
  namespace: $E2E_NS
  ownerReferences:
    - {apiVersion: v1, kind: Pod, name: $pod, uid: $uid}
spec:
  claimNames: $claims
EOF
}

pod_gates() { kubectl -n "$E2E_NS" get pod "$1" -o jsonpath='{.spec.schedulingGates[*].name}'; }
fv_field() { kubectl get flashvolume "$1" -o jsonpath="{.status.$2}" 2>/dev/null; }
pin_field() { kubectl -n "$E2E_NS" get volumeflashpin "$1" -o jsonpath="{.status.$2}" 2>/dev/null; }

field_is() { [[ "$($1 "$2" "$3")" == "$4" ]]; }
gate_released() { [[ "$(pod_gates "$1")" != *"$PREWARM_GATE"* ]]; }
gone() { ! kubectl get "$@" >/dev/null 2>&1; }
