setup_suite() {
  # Baseline: Quobyte is configured (devices, user, rules) before anything runs.
  kubectl -n quobyte rollout status ds/quobyte-setup --timeout=5m

  export E2E_NAMESPACE=flashpin-e2e
  kubectl apply -f "$BATS_TEST_DIRNAME/testdata.yaml"
}

teardown_suite() {
  kubectl delete -f "$BATS_TEST_DIRNAME/testdata.yaml" --ignore-not-found
}
