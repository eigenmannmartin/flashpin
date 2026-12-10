bats_require_minimum_version 1.5.0

FLASHPIN_NAMESPACE=${FLASHPIN_NAMESPACE:-flashpin-system}
FLASHPIN_PREFIX=${FLASHPIN_PREFIX:-eigenmannmartin.github.io}
FLASHPIN_LABEL=${FLASHPIN_LABEL:-tier=flash}

qmgmt() {
  kubectl -n quobyte exec ds/quobyte-setup -- qmgmt "$@"
}

pod() {
  local name=$1 claims=${2:-} annotation volumes=() IFS=,
  shift 2 || shift
  [ -z "$claims" ] || annotation="$FLASHPIN_PREFIX/claims: \"$claims\""
  for pvc; do volumes+=("{name: $pvc, persistentVolumeClaim: {claimName: $pvc}}"); done
  kubectl -n "${NS:-$E2E_NAMESPACE}" apply -o jsonpath='{.spec.schedulingGates[*].name}' -f - <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: $name
  annotations: {$annotation}
spec:
  containers: [{name: pause, image: registry.k8s.io/pause:3.10}]
  volumes: [${volumes[*]}]
YAML
}
