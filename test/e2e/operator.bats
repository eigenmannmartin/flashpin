load helpers

@test "operator deployment is available" {
  kubectl -n "$FLASHPIN_NAMESPACE" wait deployment/flashpin --for=condition=Available --timeout=2m
}
