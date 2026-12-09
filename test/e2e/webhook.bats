load helpers

gates() {
  kubectl -n "${NS:-$E2E_NAMESPACE}" get pod "$1" -o jsonpath='{.spec.schedulingGates[*].name}'
}

# pod NAME [CLAIMS [PVC...]], in $NS or the e2e namespace
pod() {
  local name=$1 claims=${2:-} annotation volumes=() IFS=,
  shift 2 || shift
  [ -z "$claims" ] || annotation="$FLASHPIN_PREFIX/claims: \"$claims\""
  for pvc; do volumes+=("{name: $pvc, persistentVolumeClaim: {claimName: $pvc}}"); done
  kubectl -n "${NS:-$E2E_NAMESPACE}" apply -f - <<YAML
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

@test "a pod with claims is gated" {
  pod gated data data
  [ "$(gates gated)" = "$FLASHPIN_PREFIX/prewarm" ]
  kubectl -n "$E2E_NAMESPACE" wait pod/gated --timeout=30s \
    --for=jsonpath='{.status.conditions[?(@.type=="PodScheduled")].reason}'=SchedulingGated
}

@test "a pod without claims is not gated" {
  pod plain
  [ -z "$(gates plain)" ]
}

@test "claims the pod does not mount are warned about" {
  run pod partial "data, nope" data
  [ "$status" -eq 0 ]
  [[ $output == *"nope not used as PVC volume"* ]]
  [ "$(gates partial)" = "$FLASHPIN_PREFIX/prewarm" ]
}

@test "a pod with only non-Quobyte claims is not gated" {
  run pod onlocal local local
  [ "$status" -eq 0 ]
  [[ $output == *"local not on Quobyte"* ]]
  [ -z "$(gates onlocal)" ]
}

@test "a pod mounting none of its claims is not gated" {
  run pod unknown nope
  [ "$status" -eq 0 ]
  [[ $output == *"nope not used as PVC volume"* ]]
  [ -z "$(gates unknown)" ]
}

@test "pods in unmanaged namespaces are not gated" {
  export NS=flashpin-e2e-unmanaged
  pod unmanaged data data
  [ -z "$(gates unmanaged)" ]
}
