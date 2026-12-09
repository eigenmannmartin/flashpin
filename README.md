# flashpin

A Kubernetes operator that moves a pod's Quobyte volumes onto flash before the pod
starts.

## Use case

A workload mounts a PVC backed by a Quobyte volume that has not been read for a while.
Quobyte's tiering has moved its data from flash to HDD, so once the pod starts it reads
at HDD speed while holding its CPUs, GPUs and memory.

flashpin moves the data first: the pod is held back with a scheduling gate while the
volume is pinned to flash and migrated. Only once the data is on flash is the gate removed
and the pod scheduled.

## Example

A pod opts in with the `claims` annotation, listing the PVCs to warm:

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: train
  annotations:
    eigenmannmartin.github.io/claims: dataset,models
spec:
  containers:
    - name: train
      image: busybox
      volumeMounts:
        - { name: data, mountPath: /data }
        - { name: models, mountPath: /models }
        - { name: scratch, mountPath: /scratch }
  volumes:
    - name: data
      persistentVolumeClaim: { claimName: dataset }
    - name: models
      persistentVolumeClaim: { claimName: models }
    - name: scratch
      persistentVolumeClaim: { claimName: scratch }
```

The pod stays pending until `dataset` and `models` are on flash, then it starts;
`scratch` is left as it is. Once no pod uses them anymore, normal tiering applies again.

The prefix of the annotation and gate and the label are configurable.

## Install

flashpin needs [cert-manager](https://cert-manager.io) for its webhook certificate:

```bash
helm install cert-manager oci://quay.io/jetstack/charts/cert-manager \
  --namespace cert-manager --create-namespace --set crds.enabled=true
helm install flashpin oci://ghcr.io/eigenmannmartin/charts/flashpin \
  --namespace flashpin-system --create-namespace
```

To only handle pods in some namespaces, select them by label:

```bash
helm install flashpin oci://ghcr.io/eigenmannmartin/charts/flashpin \
  --namespace flashpin-system --create-namespace \
  --set webhook.namespaceSelector.matchLabels.flashpin=enabled
```

Settings are documented in [`values.yaml`](charts/flashpin/values.yaml). Images are
published to `ghcr.io/eigenmannmartin/flashpin`.

## Development

```bash
make dev        # build and deploy to the dev cluster, redeploy on change
make test       # go vet and unit tests
make generate   # deepcopy, CRDs and RBAC
make lint       # helm lint
make e2e        # deploy and run the end-to-end tests against the current cluster
```

Commits follow [Conventional Commits](https://www.conventionalcommits.org) with a scope
from [`.commitlintrc.yaml`](.commitlintrc.yaml).
