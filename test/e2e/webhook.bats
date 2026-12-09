load helpers

gates() {
  kubectl -n "$E2E_NAMESPACE" get pod "$1" -o jsonpath='{.spec.schedulingGates[*].name}'
}

@test "a pod without claims is not gated" {
  kubectl -n "$E2E_NAMESPACE" apply -f - <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: plain
spec:
  containers:
    - name: pause
      image: registry.k8s.io/pause:3.10
YAML
  [ -z "$(gates plain)" ]
}
