#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"

kind delete cluster --name flashpin
sudo rm -rf /var/lib/docker/quobyte

kind create cluster --config kind.yaml
helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager --version v1.21.3 \
  --namespace cert-manager --create-namespace --set crds.enabled=true --wait
helm upgrade --install quobyte oci://quay.io/quobyte/charts/quobyte-cluster --version 1.0.3 \
  --namespace quobyte --create-namespace --values quobyte/values.yaml --wait --timeout 15m
kubectl apply -k quobyte
kubectl -n quobyte rollout status ds/quobyte-setup --timeout=15m
