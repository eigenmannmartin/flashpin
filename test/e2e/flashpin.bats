#!/usr/bin/env bats
# e2e suite; needs the operator deployed and a Quobyte API (real or fake). Settings: see helpers.bash.

load helpers

setup_file() {
  kubectl wait --for=condition=Established --timeout=60s \
    crd/flashvolumes.hpc.unisg.ch crd/volumeflashpins.hpc.unisg.ch
  if [[ -z "${OPERATOR_OUT_OF_CLUSTER:-}" ]]; then
    kubectl -n flashpin-system rollout status deploy/flashpin-quobyte-flashpin-operator --timeout=120s
  fi
  resolve_quobyte_url
  kubectl create namespace "$E2E_NS" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
}

teardown_file() {
  # E2E_KEEP leaves the test objects in place for post-mortem diagnostics.
  if [[ -n "${E2E_KEEP:-}" ]]; then return 0; fi
  kubectl delete namespace "$E2E_NS" --wait=false --ignore-not-found >/dev/null 2>&1 || true
}

@test "a pin that is not owned by a pod is ignored" {
  kubectl apply -f - <<EOF
apiVersion: hpc.unisg.ch/v1alpha1
kind: VolumeFlashPin
metadata: {name: orphan, namespace: $E2E_NS}
spec: {claimNames: [whatever]}
EOF
  wait_for 60 field_is pin_field orphan '.conditions[?(@.type=="PinSynced")].reason' NoPodOwner
}

@test "a job with a mistyped claim starts right away" {
  gated_pod typo-pod
  pin_for_pod typo-pin typo-pod does-not-exist
  wait_for 60 gate_released typo-pod
  wait_for 30 field_is pin_field typo-pin 'mounts[0].phase' NotPinned
  [ "$(pod_gates typo-pod)" = "e2e/keep-me" ]
}

@test "a gated job starts once its volume is on SSD, and the volume cools after the job is gone" {
  vol=$(create_volume "e2e-warm-$RANDOM$RANDOM")
  echo "# volume $vol" >&3
  quobyte_claim data "$vol"
  gated_pod job-0
  pin_for_pod job-0-pin job-0 data

  # Pin registers demand: FlashVolume exists and the pin is labelled.
  wait_for 60 kubectl get flashvolume "$vol" -o name
  wait_for 30 bash -c "kubectl -n $E2E_NS get volumeflashpin job-0-pin --show-labels | grep -q 'hpc.unisg.ch/vol-$vol=true'"

  # Placement label applied in Quobyte, volume becomes Resident.
  wait_for 60 has_label "$vol" tier ssd
  wait_for "$WARM_TIMEOUT" field_is fv_field "$vol" phase Resident
  [ "$(fv_field "$vol" pinned)" = "true" ]
  [ "$(fv_field "$vol" pinCount)" = "1" ]

  # Pin mirrors residency and only the prewarm gate is removed.
  wait_for 60 field_is pin_field job-0-pin 'mounts[0].phase' Resident
  wait_for 60 gate_released job-0
  [ "$(pod_gates job-0)" = "e2e/keep-me" ]
  wait_for 30 field_is pin_field job-0-pin gateReleased true

  # Pod deleted -> pin garbage-collected -> after the warm grace the volume cools.
  kubectl -n "$E2E_NS" delete pod job-0 --wait=true
  wait_for 60 gone -n "$E2E_NS" volumeflashpin job-0-pin
  wait_for 120 field_is fv_field "$vol" phase Cold
  [ "$(fv_field "$vol" pinCount)" = "0" ]
  run has_label "$vol" tier ssd
  [ "$status" -ne 0 ]
}

@test "deleting a FlashVolume takes the volume off SSD" {
  vol=$(create_volume "e2e-del-$RANDOM$RANDOM")
  quobyte_claim deldata "$vol"
  gated_pod del-pod
  pin_for_pod del-pin del-pod deldata
  wait_for 60 has_label "$vol" tier ssd

  # Drop the demand first so the operator does not immediately recreate it.
  kubectl -n "$E2E_NS" delete pod del-pod --wait=true
  wait_for 60 gone -n "$E2E_NS" volumeflashpin del-pin
  [ "$(fv_field "$vol" pinned)" = "true" ] && has_label "$vol" tier ssd # still pinned: only the finalizer can remove the label
  kubectl delete flashvolume "$vol" --wait=true --timeout=60s
  run has_label "$vol" tier ssd
  [ "$status" -ne 0 ]
}
