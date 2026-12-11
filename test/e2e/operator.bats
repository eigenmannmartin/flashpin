load helpers

@test "operator deployment is available" {
  kubectl -n "$FLASHPIN_NAMESPACE" wait deployment/flashpin --for=condition=Available --timeout=2m
}

# leader: prints the pod holding the lease.
leader() {
  local holder
  holder=$(kubectl -n "$FLASHPIN_NAMESPACE" get lease "$FLASHPIN_PREFIX" -o jsonpath='{.spec.holderIdentity}')
  echo "${holder%%_*}"
}

@test "one replica leads, another takes over when it goes away" {
  local old i=0
  kubectl -n "$FLASHPIN_NAMESPACE" wait deployment/flashpin --for=jsonpath='{.status.readyReplicas}'=2 --timeout=2m
  old=$(leader)
  [[ $old == flashpin-* ]]

  kubectl -n "$FLASHPIN_NAMESPACE" delete pod "$old"
  until [[ $(leader) == flashpin-* && $(leader) != "$old" ]]; do
    ((++i < 60)) || return 1
    sleep 1
  done
}
