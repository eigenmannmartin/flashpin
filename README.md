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
        - name: data
          mountPath: /data
        - name: models
          mountPath: /models
        - name: scratch
          mountPath: /scratch
  volumes:
    - name: data
      persistentVolumeClaim:
        claimName: dataset
    - name: models
      persistentVolumeClaim:
        claimName: models
    - name: scratch
      persistentVolumeClaim:
        claimName: scratch
```

The pod stays pending until `dataset` and `models` are on flash, then it starts;
`scratch` is left as it is. Once no pod has used them for an hour (`unpinAfter`), the label
is removed and normal tiering applies again. While a pod uses a volume, a lost label is put
back and the volume moved to flash again.

Volumes holding more than `limits.maxVolumeSize` aren't. With `limits.flashDeviceTag` set
to the tag of your flash devices, a volume is only moved if `limits.flashReserve` stays
free on them. Volumes over a limit aren't moved; the pod gets an `OverLimit` event and
starts without waiting for them.

The prefix of the annotation and gate and the label are configurable. `claimsAnnotation`
replaces `<prefix>/claims`, e.g. with the annotation of an operator flashpin replaces.

## Labels

| Where | Name | Managed by | Meaning |
|---|---|---|---|
| Pod | annotation `<prefix>/claims` (`claimsAnnotation`) | user | PVCs to move to flash |
| Pod | scheduling gate `<prefix>/prewarm` | operator | holds the pod until its volumes are on flash |
| Pod | annotation `<prefix>/task` | operator | Quobyte tasks the pod waits for |
| Quobyte volume | label `tier=flash` (`flashLabel`) | operator | pins the volume to flash through your policy rule |
| Quobyte volume | label `flashpin=<prefix>` | operator | marks volumes this operator pinned |
| Quobyte volume | label `flashpin-unused-since=<unix time>` | operator | since when no pod has used the volume |

Quobyte needs a policy rule that places labelled volumes on flash, e.g.:

```
policy_rule {
  name: "flashpin"
  enabled: true
  scope { volume { label_pattern { name_regex: "^tier$" value_regex: "^flash$" } } }
  policies { file_tag_based_placement { required_tag: "ssd" soften_tag_requirements: false } }
}
```

## Install

flashpin talks to the Quobyte API as its own user. It reads volume labels and tasks, sets
and deletes volume labels and creates `ENFORCE_PLACEMENT` tasks (`getLabels`,
`setLabels`, `deleteLabels`, `getTaskList`, `createTask`, `resolveTenantName`,
`resolveVolumeName`, `getPolicyRules`, and `getVolumeList` and `getDeviceList` for the
limits). Create the user and, if you prefer, an access key:

```bash
qmgmt user config add flashpin "" SUPER_USER <password>
qmgmt accesskey create MANAGEMENT_ACCESS_KEY flashpin
```

Put either `user` and `password`, or `accessKeyId` and `accessKeySecret` into the
secret. The operator stays unready until the access rights are configured correctly.

flashpin needs [cert-manager](https://cert-manager.io) for its webhook certificate.

```bash
kubectl create secret generic quobyte \
  --from-literal=user=flashpin --from-literal=password=...
helm install flashpin oci://ghcr.io/eigenmannmartin/charts/flashpin \
  --set quobyte.api=http://quobyte-api.quobyte:7860 \
  --set quobyte.existingSecret=quobyte
```

Settings are documented in [`values.yaml`](charts/flashpin/values.yaml). Images are
published to `ghcr.io/eigenmannmartin/flashpin`.

## Development

```bash
make dev        # build and deploy to the dev cluster, redeploy on change
make test       # go vet and unit tests
make generate   # RBAC
make lint       # helm lint and kube-score, per chart environment
make e2e        # deploy and run the end-to-end tests against the current cluster
```

The devcontainer's cluster runs Quobyte (web console on port 8080) and VictoriaMetrics with
Grafana on port 3000, where the flashpin dashboard shows the deployed operator.

Commits follow [Conventional Commits](https://www.conventionalcommits.org) with a scope
from [`.commitlintrc.yaml`](.commitlintrc.yaml).
