#!/usr/bin/env bash
# Install a single-node k3s on the CI runner and write ~/.kube/config.
set -euo pipefail
K3S_VERSION="${K3S_VERSION:-v1.32.3+k3s1}"

curl -sfL https://get.k3s.io | INSTALL_K3S_VERSION="$K3S_VERSION" \
  INSTALL_K3S_EXEC="--disable traefik --write-kubeconfig-mode 644" sh -
mkdir -p ~/.kube
cp /etc/rancher/k3s/k3s.yaml ~/.kube/config
# The Node object can appear a few seconds after the installer returns.
timeout 120 bash -c 'until kubectl get nodes -o name 2>/dev/null | grep -q .; do sleep 2; done'
kubectl wait --for=condition=Ready node --all --timeout=180s
kubectl get nodes -o wide
