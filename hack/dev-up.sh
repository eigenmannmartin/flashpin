#!/usr/bin/env bash
# Dev container: start k3s (no systemd there) and install Quobyte. Safe to re-run; waits until both are ready.
set -euo pipefail
cd "$(dirname "$0")/.."
K3S_VERSION="${K3S_VERSION:-v1.32.3+k3s1}"
export KUBECONFIG="${KUBECONFIG:-/etc/rancher/k3s/k3s.yaml}"

exec 9>/tmp/dev-up.lock
flock 9   # the container start runs this in the background; a manual run waits for it

if ! command -v k3s >/dev/null; then
  case "$(uname -m)" in aarch64 | arm64) bin=k3s-arm64 ;; *) bin=k3s ;; esac
  curl -sfL -o /usr/local/bin/k3s "https://github.com/k3s-io/k3s/releases/download/${K3S_VERSION/+/%2B}/$bin"
  chmod +x /usr/local/bin/k3s
fi

hack/quobyte-devices.sh   # before k3s, so restarted Quobyte pods find their devices

if ! pgrep -f "k3s server" >/dev/null; then
  mount --make-rshared /
  # cgroup v2: the kubelet needs the controllers delegated, which requires an empty root cgroup.
  if [[ -f /sys/fs/cgroup/cgroup.controllers ]]; then
    mkdir -p /sys/fs/cgroup/init
    xargs -rn1 </sys/fs/cgroup/cgroup.procs >/sys/fs/cgroup/init/cgroup.procs 2>/dev/null || true
    sed -e 's/ / +/g' -e 's/^/+/' </sys/fs/cgroup/cgroup.controllers >/sys/fs/cgroup/cgroup.subtree_control
  fi
  setsid -f k3s server --disable traefik --write-kubeconfig-mode 644 >/tmp/k3s.log 2>&1 9>&-
fi
timeout 180 bash -c 'until kubectl get nodes -o name 2>/dev/null | grep -q .; do sleep 2; done'
kubectl wait --for=condition=Ready node --all --timeout=180s

hack/install-quobyte.sh
