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

# proxy SERVICE PATH: GETs PATH from a service in the monitoring namespace.
proxy() {
  kubectl get --raw "/api/v1/namespaces/monitoring/services/$1/proxy$2"
}

@test "VictoriaMetrics scrapes the operator and Grafana has its dashboard" {
  local i=0
  until proxy vmsingle-monitoring-victoria-metrics-k8s-stack:8428 '/api/v1/query?query=count(flashpin_quobyte_requests_total)' |
    grep -q '"value":\['; do
    ((++i < 90)) || return 1
    sleep 1
  done
  [[ $(proxy monitoring-grafana:80 '/api/search?query=flashpin') == *'"type":"dash-db"'* ]]
}
