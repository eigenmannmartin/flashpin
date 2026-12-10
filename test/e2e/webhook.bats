load helpers

@test "a pod with Quobyte claims is gated" {
  run -0 --separate-stderr pod gated data data
  [ "$output" = "$FLASHPIN_PREFIX/prewarm" ]
}

@test "a pod without claims is not gated" {
  run -0 --separate-stderr pod plain
  [ -z "$output" ]
}

@test "claims the pod does not mount are warned about" {
  run -0 --separate-stderr pod partial "data, nope" data
  [[ $stderr == *"nope not used as PVC volume"* ]]
  [ "$output" = "$FLASHPIN_PREFIX/prewarm" ]
}

@test "a pod with only non-Quobyte claims is not gated" {
  run -0 --separate-stderr pod onlocal local local
  [[ $stderr == *"local not on Quobyte"* ]]
  [ -z "$output" ]
}

@test "a pod mounting none of its claims is not gated" {
  run -0 --separate-stderr pod unknown nope
  [[ $stderr == *"nope not used as PVC volume"* ]]
  [ -z "$output" ]
}

@test "pods in unmanaged namespaces are not gated" {
  export NS=flashpin-e2e-unmanaged
  run -0 --separate-stderr pod unmanaged data data
  [ -z "$output" ]
}
