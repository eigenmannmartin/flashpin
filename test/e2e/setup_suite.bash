setup_suite() {
  # Baseline: Quobyte is configured (devices, user, rules) before anything runs.
  kubectl -n quobyte rollout status ds/quobyte-setup --timeout=5m

  export E2E_RUN=${E2E_RUN:-$(printf '%04x%04x' $RANDOM $RANDOM)}
  export E2E_NAMESPACE=flashpin-e2e-$E2E_RUN
  kubectl create namespace "$E2E_NAMESPACE"
}

teardown_suite() {
  kubectl delete namespace "$E2E_NAMESPACE" --ignore-not-found --wait=false
}
