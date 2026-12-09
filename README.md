# quobyte-flashpin-operator

Pre-warms Quobyte volumes onto SSD for pods that are about to run. A minimal Go port of
the flash-pin part of the Python `runai-operator`, with the same CRDs
(`hpc.unisg.ch/v1alpha1`) and `FLASH_*` settings.

## How it works

- **`VolumeFlashPin`** (namespaced, owned by a Pod): lists the pod's PVCs. For each
  Quobyte-backed claim the operator requests a warm-up, then removes the pod's
  `hpc.unisg.ch/prewarm` scheduling gate once all volumes are on SSD. The gate is also
  removed if a claim can't be warmed, the migration fails, or the deadline passes.
- **`FlashVolume`** (cluster-scoped, created by the operator): one per Quobyte volume.
  The operator sets the `tier=ssd` label, runs `ENFORCE_PLACEMENT`, and verifies the
  result. The volume stays on SSD while any pin references it plus a grace period,
  then the label is removed.

Pins are meant to be created by a Kyverno policy from a pod annotation; that policy is
not part of this repo.

## Install

```bash
helm upgrade --install flashpin charts/quobyte-flashpin-operator \
  -n flashpin-system --create-namespace \
  --set quobyte.apiURL=http://<quobyte-api>:7860 \
  --set quobyte.existingSecret=<secret with keys user, password>
```

Settings are documented in [`values.yaml`](charts/quobyte-flashpin-operator/values.yaml).
Helm does not upgrade CRDs: apply `charts/quobyte-flashpin-operator/crds/` yourself on
upgrades.

## Development

```bash
make test        # go vet + unit tests
make generate    # deepcopy, CRDs, RBAC (also synced into the chart)
make lint        # helm lint
```

CI runs the e2e suite (`test/e2e/flashpin.bats`) on k3s twice: against a real
single-node Quobyte (`hack/install-quobyte.sh`) and against the in-repo fake API. To
run the fake variant on your own k3s:

```bash
make e2e-fake
```

### Dev container

`.devcontainer` has Go, kubectl, helm and bats, and on start brings up k3s and a
single-node Quobyte in the background (a few minutes; `tail -f /tmp/dev-up.log`). It
runs privileged and wants about 8 GB of memory.

```bash
make dev-e2e     # waits for the cluster, runs the operator from source and the bats suite
```
