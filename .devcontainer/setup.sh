#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"

kind delete cluster --name flashpin
for d in /var/lib/docker/quobyte/*/; do
  ! mountpoint -q "$d" || sudo umount "$d"
done
sudo rm -rf /var/lib/docker/quobyte
./devices.sh

kind create cluster --config kind.yaml
helm upgrade --install cilium oci://quay.io/cilium/charts/cilium --version 1.20.5 \
  --namespace kube-system --set ipam.mode=kubernetes --set operator.replicas=1 --wait
helm upgrade --install monitoring oci://ghcr.io/victoriametrics/helm-charts/victoria-metrics-k8s-stack \
  --version 0.100.2 --namespace monitoring --create-namespace --values monitoring/values.yaml --wait
helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager --version v1.21.3 \
  --namespace cert-manager --create-namespace --set crds.enabled=true --wait
helm upgrade --install quobyte oci://quay.io/quobyte/charts/quobyte-cluster --version 1.0.3 \
  --namespace quobyte --create-namespace --values quobyte/values.yaml --wait --timeout 15m
kubectl apply -k quobyte
kubectl -n quobyte rollout status ds/quobyte-setup --timeout=15m
helm upgrade --install quobyte-client oci://quay.io/quobyte/charts/quobyte-client --version 0.3.9 \
  --namespace quobyte --values quobyte/client-values.yaml --wait
helm upgrade --install quobyte-csi oci://quay.io/quobyte/charts/quobyte-csi --version 2.4.2 \
  --values quobyte/csi-values.yaml --wait
