load helpers

setup_file() {
  export FLASHVOLUME=e2e-$E2E_RUN
}

teardown_file() {
  kubectl delete flashvolume "$FLASHVOLUME" --ignore-not-found --wait=false
}

@test "operator deployment is available" {
  kubectl -n "$FLASHPIN_NAMESPACE" wait deployment -l app.kubernetes.io/name=flashpin \
    --for=condition=Available --timeout=2m
}

@test "FlashVolume CRD is established" {
  kubectl wait crd/flashvolumes.eigenmannmartin.github.io --for=condition=Established --timeout=30s
}

@test "a FlashVolume can be created and deleted" {
  kubectl apply -f - <<YAML
apiVersion: eigenmannmartin.github.io/v1alpha1
kind: FlashVolume
metadata:
  name: $FLASHVOLUME
spec:
  quobyteVolumeId: $FLASHVOLUME
YAML
  run -0 kubectl get fv "$FLASHVOLUME" -o jsonpath='{.spec.quobyteVolumeId}'
  [ "$output" = "$FLASHVOLUME" ]
  kubectl delete fv "$FLASHVOLUME" --timeout=30s
}

@test "a FlashVolume without a volume id is rejected" {
  run ! kubectl apply --dry-run=server -f - <<YAML
apiVersion: eigenmannmartin.github.io/v1alpha1
kind: FlashVolume
metadata:
  name: $FLASHVOLUME-invalid
spec:
  quobyteVolumeId: ""
YAML
  [[ $output == *quobyteVolumeId* ]]
}
