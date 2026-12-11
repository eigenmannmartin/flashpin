setup_suite() {
  # Baseline: Quobyte is configured (devices, user, rules) before anything runs.
  kubectl -n quobyte rollout status ds/quobyte-setup --timeout=5m

  export E2E_NAMESPACE=flashpin-e2e
  # Before the wait: flashpin-flaky and flashpin-timeout only become ready once
  # their Quobyte Services from testdata.yaml exist.
  kubectl apply -f "$BATS_TEST_DIRNAME/testdata.yaml"
  kubectl -n "${FLASHPIN_NAMESPACE:-flashpin-system}" wait --for=condition=Available --timeout=3m \
    deployment/flashpin deployment/flashpin-accesskey deployment/flashpin-flaky deployment/flashpin-timeout \
    deployment/flashpin-unsatisfiable deployment/flashpin-flash-full
}

teardown_suite() {
  kubectl delete -f "$BATS_TEST_DIRNAME/testdata.yaml" --ignore-not-found
}
