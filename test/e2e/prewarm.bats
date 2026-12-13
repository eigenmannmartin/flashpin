load helpers

# event POD REASON: waits for the event and prints its message.
event() {
  local i
  for i in {1..180}; do
    kubectl -n "$E2E_NAMESPACE" get events --field-selector "involvedObject.name=$1,reason=$2" \
      -o jsonpath='{.items[*].message}' | grep . && return
    sleep 1
  done
  echo "no $2 event for pod $1" >&2
  return 1
}

ready() {
  kubectl -n "$E2E_NAMESPACE" wait "pod/$1" --for=condition=Ready --timeout=3m
}

# volume CLAIM: prints the Quobyte volume behind the claim.
volume() {
  local pv
  pv=$(kubectl -n "$E2E_NAMESPACE" get pvc "$1" -o jsonpath='{.spec.volumeName}')
  kubectl get pv "$pv" -o jsonpath='{.spec.csi.volumeHandle}' | cut -d'|' -f2
}

labelled() {
  [[ $(qmgmt label get VOLUME "$(volume "$1")") == *"${FLASHPIN_LABEL%%=*} = ${FLASHPIN_LABEL#*=}"* ]]
}

# prewarmed NAME [CLAIM]: the pod starts once the claim is on flash.
prewarmed() {
  local claim=${2:-data}
  [ "$(pod "$1" "$claim" "$claim")" = "$FLASHPIN_PREFIX/prewarm" ]
  ready "$1"
  event "$1" Prewarmed
  [ -n "$(task "$1")" ]
  labelled "$claim"
}

# task NAME: prints the placement tasks the pod waits for.
task() {
  kubectl -n "$E2E_NAMESPACE" get pod "$1" -o jsonpath="{.metadata.annotations.${FLASHPIN_PREFIX//./\\.}/task}"
}

# unready NAME ERROR: the operator logs ERROR, stays unready and gates no pods.
unready() {
  local deployment=flashpin-$1 i=0
  until kubectl -n "$FLASHPIN_NAMESPACE" logs -l "app.kubernetes.io/instance=$deployment" --tail=-1 |
    grep "Quobyte not ready" | grep -q -- "$2"; do
    ((++i < 60)) || return 1
    sleep 1
  done
  [ -z "$(kubectl -n "$FLASHPIN_NAMESPACE" get deployment "$deployment" -o jsonpath='{.status.readyReplicas}')" ]
  [ -z "$(pod "$1" data data)" ]
}

@test "a pod starts once its volumes are on flash" {
  prewarmed prewarm
}

@test "an operator with a Quobyte access key prewarms too" {
  FLASHPIN_PREFIX=accesskey.flashpin.test prewarmed accesskey
}

@test "with a wrong password the operator stays unready and gates no pods" {
  FLASHPIN_PREFIX=bad-password.flashpin.test unready bad-password "401"
}

@test "with a wrong access key the operator stays unready and gates no pods" {
  FLASHPIN_PREFIX=bad-accesskey.flashpin.test unready bad-accesskey "401"
}

@test "without a connection to Quobyte the operator stays unready and gates no pods" {
  FLASHPIN_PREFIX=unreachable.flashpin.test unready unreachable "context deadline exceeded"
}

@test "a pod waits while Quobyte is down, the labels go even if it is down when the pod ends" {
  export FLASHPIN_PREFIX=flaky.flashpin.test
  api() { kubectl -n quobyte patch service flashpin-e2e-api -p "{\"spec\":{\"selector\":{\"app\":\"$1\"}}}"; }
  local i=0

  api down
  [ "$(pod flaky flaky flaky)" = "$FLASHPIN_PREFIX/prewarm" ]
  event flaky QuobyteError
  api quobyte-api
  event flaky Prewarmed
  ready flaky
  labelled flaky

  api down
  kubectl -n "$E2E_NAMESPACE" delete pod flaky
  sleep 20 # longer than unpinAfter
  labelled flaky
  api quobyte-api
  while [[ $(qmgmt label get VOLUME "$(volume flaky)") == *" = "* ]]; do
    ((++i < 120)) || return 1
    sleep 1
  done
}

@test "a pod starts after maxWait while Quobyte stays down" {
  export FLASHPIN_PREFIX=timeout.flashpin.test
  api() { kubectl -n quobyte patch service flashpin-e2e-timeout-api -p "{\"spec\":{\"selector\":{\"app\":\"$1\"}}}"; }

  [ "$(pod timeout timeout timeout)" = "$FLASHPIN_PREFIX/prewarm" ]
  api down
  event timeout QuobyteError
  [[ $(event timeout PrewarmTimeout) == *"after 30s"* ]]
  api quobyte-api
  ready timeout
}

@test "a pod starts anyway if its volumes cannot be moved, the next one tries again" {
  export FLASHPIN_PREFIX=unsatisfiable.flashpin.test
  kubectl -n "$E2E_NAMESPACE" wait pod/fill --for=jsonpath='{.status.phase}'=Succeeded --timeout=2m ||
    { kubectl -n "$E2E_NAMESPACE" describe pod fill | tail -15; return 1; }

  [ "$(pod unsatisfiable filled filled)" = "$FLASHPIN_PREFIX/prewarm" ]
  [[ $(event unsatisfiable PrewarmFailed) == *"unsatisfiable"* ]]
  ready unsatisfiable
  [[ $(qmgmt label get VOLUME "$(volume filled)") == *"tier = nowhere"* ]]

  [ "$(pod unsatisfiable-again filled filled)" = "$FLASHPIN_PREFIX/prewarm" ]
  event unsatisfiable-again PrewarmFailed
  [ "$(task unsatisfiable-again)" != "$(task unsatisfiable)" ]
}

@test "pods prewarming the same volume share one task" {
  pod shared-a shared shared
  pod shared-b shared shared
  ready shared-a
  ready shared-b
  [ -n "$(task shared-a)" ]
  [ "$(task shared-a)" = "$(task shared-b)" ]
}

@test "the labels are removed once no pod has used the volume for a while" {
  prewarmed unpin unpin
  local i=0
  [[ $(qmgmt label get VOLUME "$(volume unpin)") == *"flashpin = $FLASHPIN_PREFIX"* ]]
  kubectl -n "$E2E_NAMESPACE" delete pod unpin

  while [[ $(qmgmt label get VOLUME "$(volume unpin)") == *" = "* ]]; do
    ((++i < 120)) || return 1
    sleep 1
  done
}

@test "a volume over the size limit is not moved, its pod starts right away" {
  local i=0 pv
  kubectl -n "$E2E_NAMESPACE" wait pod/fill --for=jsonpath='{.status.phase}'=Succeeded --timeout=2m
  # Quobyte counts the written data a little later.
  pv=$(kubectl -n "$E2E_NAMESPACE" get pvc filled -o jsonpath='{.spec.volumeName}')
  until qmgmt volume list | grep "$pv" | grep -q " MB "; do
    ((++i < 120)) || return 1
    sleep 1
  done

  [ "$(pod oversized filled filled)" = "$FLASHPIN_PREFIX/prewarm" ]
  [[ $(event oversized OverLimit) == *"more than 10Mi"* ]]
  ready oversized
  run ! labelled filled
}

@test "a volume in use gets its flash label back" {
  prewarmed relabel relabel
  local i=0 vol
  vol=$(volume relabel)
  qmgmt label delete VOLUME "$vol" "${FLASHPIN_LABEL%%=*}"

  # The check runs every few seconds, so the label may be back before we look.
  until labelled relabel && kubectl -n "$FLASHPIN_NAMESPACE" logs -l app.kubernetes.io/instance=flashpin --tail=-1 |
    grep "restored flash label" | grep -q "$vol"; do
    ((++i < 60)) || return 1
    sleep 1
  done
}

@test "a volume that doesn't fit on flash is not moved, its pod starts right away" {
  export FLASHPIN_PREFIX=flash-full.flashpin.test
  [ "$(pod flash-full full full)" = "$FLASHPIN_PREFIX/prewarm" ]
  [[ $(event flash-full OverLimit) == *"on flash"*"free"* ]]
  ready flash-full
  run ! labelled full
}
