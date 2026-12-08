# quobyte-flashpin-operator

A minimal Go operator that pre-warms Quobyte volumes onto SSD for pods that are about
to run. It is a port of the flash-pin part of the Python `runai-operator`, and it uses
the same CRDs (`hpc.unisg.ch/v1alpha1`), status fields and `FLASH_*` environment
variables, so it can take over existing objects.

## How it works

```
Pod (gated: hpc.unisg.ch/prewarm) ──owns──▶ VolumeFlashPin ──labels vol-<id>──▶ FlashVolume ──▶ Quobyte
                ▲                              │ claimNames                         │ setLabels tier=ssd
                └──── gate removed when ───────┘                                    │ createTask ENFORCE_PLACEMENT
                      all mounts Resident                                           │ getTaskList / getLabels
```

- **`VolumeFlashPin`** (namespaced). Per-pod warm intent. It must be owner-referenced
  to a Pod, so it is garbage-collected along with the pod. For each claim it does the
  following:
  - resolves PVC → StorageClass (`csi.quobyte.com`) → PV `csi.volumeHandle` to get the
    Quobyte volume id
  - creates or bumps the `FlashVolume`'s `warmGraceUntil`
  - labels itself `hpc.unisg.ch/vol-<id>=true`
  - mirrors the volume's phase into `status.mounts`

  Once every warmable mount is `Resident` it removes the pod's `hpc.unisg.ch/prewarm`
  scheduling gate. It also removes the gate when a mount is `NotPinned`, `TooLarge` or
  `MigrationFailed`, or when `FLASH_GATE_DEADLINE_SECONDS` has passed, so a pod is
  never stranded.
- **`FlashVolume`** (cluster-scoped, managed by the operator). The placement state
  machine for one volume:
  - `Cold → Promoting → Resident`. A migration starts only on a warm request from a
    pin.
  - Residency is verified by reading the label back, and is re-verified periodically.
    A failed or lost migration is re-issued up to `FLASH_MAX_WARM_ATTEMPTS` times.
  - The volume is held while any pin references it (pins are counted by label), plus
    `warmGrace` after the last pin. Then the SSD label is removed.
  - A finalizer removes the label if the object is deleted while pinned.

Not ported, to keep this minimal: Run:AI PodGroup progress events, Prometheus flash
metrics, DataVolume name indirection, and HA. It runs as a single replica with
`Recreate`; the chart's `leaderElection.enabled` adds the lease RBAC if you ever want
more. Pins are
expected to be minted by a Kyverno policy from a pod annotation, as in the Python
operator's design notes. That policy is not part of this repo.

## Configuration

| Env var | Default | |
|---|---|---|
| `QUOBYTE_API_URL`, `QUOBYTE_ADMIN_USER`, `QUOBYTE_ADMIN_PASSWORD` | – | required (chart: `quobyte.*`) |
| `FLASH_PLACEMENT_LABEL_KEY` / `_VALUE` | `tier` / `ssd` | label your Quobyte SSD placement policy matches |
| `FLASH_WARM_GRACE_SECONDS` | `604800` | hold time after the last pin |
| `FLASH_MAX_VOLUME_BYTES` | `10Ti` | larger volumes are not warmed (`TooLarge`) |
| `FLASH_RESIDENT_REVERIFY_SECONDS` | `300` | label re-check interval while Resident |
| `FLASH_PREWARM_GATE_NAME` | `hpc.unisg.ch/prewarm` | scheduling gate to remove |
| `FLASH_GATE_DEADLINE_SECONDS` | `900` | force-release the gate after this |
| `FLASH_RECONCILE_INTERVAL_SECONDS` | `30` | migration poll interval |
| `FLASH_PIN_RECONCILE_INTERVAL_SECONDS` | `120` | pin backstop resync |
| `FLASH_MAX_WARM_ATTEMPTS` | `3` | before `MigrationFailed` |

## Install (Helm)

```bash
helm upgrade --install flashpin charts/quobyte-flashpin-operator \
  -n flashpin-system --create-namespace \
  --set quobyte.apiURL=http://<quobyte-api>:7860 \
  --set quobyte.existingSecret=<secret with keys user, password>
```

Every `FLASH_*` setting above is a key under `config:` in
[`values.yaml`](charts/quobyte-flashpin-operator/values.yaml). Instead of
`existingSecret` you can pass `quobyte.user` / `quobyte.password` and the chart will
create the Secret for you. CRDs ship in the chart's `crds/` directory, so Helm installs
them but never upgrades or deletes them; apply `charts/quobyte-flashpin-operator/crds/`
yourself on upgrades.

## Development

```bash
make test        # go vet + unit tests (fake client + in-repo fake Quobyte API)
make generate    # deepcopy, CRDs, RBAC via controller-gen (also synced into the chart)
make lint        # helm lint
```

### End-to-end tests

CI (`.github/workflows/ci.yml`) first installs everything, then verifies with a
[bats](https://github.com/bats-core/bats-core) suite (`test/e2e/flashpin.bats`) that
drives the cluster with `kubectl` and checks Quobyte over JSON-RPC:

1. `hack/install-k3s.sh` installs single-node k3s.
2. `hack/install-quobyte.sh` installs a real single-node Quobyte from the
   `quobyte-cluster` chart (free edition). It does this in four steps:
   - creates loop-backed metadata and data devices under `/var/lib/quobyte/devices`
   - registers them with `qmkdev`
   - waits for the devices to show up
   - smoke-tests `createVolume`
3. `hack/deploy-operator.sh quobyte|fake` builds the image, imports it into k3s and
   installs the Helm chart with `test/e2e/values-*.yaml`, which shortens timers to
   seconds.
4. `bats test/e2e` runs these checks:
   - CRDs are established, the operator is ready and the API answers
   - a pin without an owner is ignored
   - a typo'd claim releases the gate
   - the full cycle: Quobyte label set → `Resident` → gate removed (other gates kept)
     → pod deleted → pin GC'd → `Cold` with the label removed
   - the finalizer removes the label on delete

The same suite runs a second time against the in-repo fake Quobyte API, so you can
tell an operator regression apart from a Quobyte-installation problem. To run it
locally against any cluster:

```bash
hack/deploy-operator.sh fake
QUOBYTE_SVC=fakequobyte QUOBYTE_NAMESPACE=flashpin-system bats test/e2e
```
