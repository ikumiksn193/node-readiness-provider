# node-readiness-provider

English | [日本語](README.ja.md)

Declarative **node readiness signals** for Kubernetes. A `NodeReadinessCheck`
says what must be true on a node (a CSI driver registered with the kubelet, a
DaemonSet pod Ready) and the controller writes the answer to
`node.status.conditions`. A taint manager such as the Kubernetes
[node-readiness-controller](https://github.com/kubernetes-sigs/node-readiness-controller)
(KEP-5233) then gates scheduling on that condition. On clusters without it,
`removeTaint` lets this controller remove a startup taint itself.

![Node Ready is not workload ready: the race before and after the gate](docs/images/concept-race.svg)

## Why

When a node joins, kubelet marks it `Ready` as soon as the container runtime and
network are up. It does not wait for the CSI drivers, monitoring agents or
security daemons your workloads need, so the scheduler fills the node during a
window where those are still starting.

This hits whenever a workload depends on something node-local that `Ready`
does not cover:

- **CSI volume mounts** — pods land before the driver (EBS, EFS, secrets-store,
  …) registers with the kubelet and fail with `FailedMount`. Autoscaler
  scale-outs (Karpenter, Cluster Autoscaler) hit this on every fresh node.
- **Security / monitoring agents** — application pods start and run before the
  agent DaemonSet is Ready, leaving a window with no audit or observability
  coverage.
- **Node-local networking** — DNS caches, service-mesh node agents or CNI
  add-ons that must answer before application traffic starts.
- **Device prerequisites** — GPU or other device-plugin DaemonSets that must
  advertise resources before the pods that consume them arrive.

Both halves of the race were reproduced on kind with the upstream Secrets
Store CSI driver and a 20-second-startup node agent, then re-run with this
controller holding a startup taint until the dependency was actually there
(`hack/demo/ab/`, real timestamps — the replays below play the recorded
`kubectl get -w` output):

![Replay: CSI race, before and after](docs/images/ab-csi-replay.svg)

![Replay: agent race, before and after](docs/images/ab-ds-replay.svg)

| | before (no gate) | after (startup taint + this controller) |
| --- | --- | --- |
| pods bound to the new node | the same second the workload was applied | the same second the dependency became ready |
| `FailedMount` "driver … not found in the list of registered CSI drivers" | 40–50 events on 10/10 pods | 0 |
| application pods running before the node agent was Ready | 10/10, 227 pod-seconds unobserved | 0/10, 0 |

Static timelines of the same runs: [CSI](docs/images/ab-csi-timeline.svg) ·
[node agent](docs/images/ab-ds-timeline.svg).

The usual answer is a *startup taint* (`--register-with-taints`, Karpenter
`startupTaints`) that somebody removes later. Today that "somebody" is either a
per-driver goroutine inside each CSI driver (EBS, EFS, FSx ... each with its own
copy and its own bugs) or a controller each platform team writes itself.
node-readiness-controller consumes conditions but ships no source for these two
signals; this project is that source.

## How the pieces fit

![How NodeReadinessCheck, this controller, Node conditions, node-readiness-controller and the scheduler fit together](docs/images/concept-architecture.svg)

Mermaid sources for both figures: [`docs/diagrams.md`](docs/diagrams.md).

## API

```yaml
apiVersion: readiness.node-readiness-provider.github.io/v1alpha1
kind: NodeReadinessCheck
metadata:
  name: secrets-store-csi-registered
spec:
  conditionType: readiness.node-readiness-provider.github.io/SecretsStoreCSIReady
  csiDriver:
    name: secrets-store.csi.k8s.io        # must appear in CSINode.spec.drivers
  nodeSelector:                           # optional, defaults to all nodes
    matchExpressions:
      - key: node-role.kubernetes.io/control-plane
        operator: DoesNotExist
  removeTaint:                            # optional standalone mode
    key: readiness.node-readiness-provider.github.io/secrets-store-not-ready
    effect: NoSchedule
```

Exactly one of `csiDriver` or `daemonSet` is required.

| Check | Satisfied when | Reasons written to the Node condition |
| --- | --- | --- |
| `csiDriver.name` | the driver is listed in `CSINode.spec.drivers` for the node | `CSIDriverRegistered`, `CSIDriverNotRegistered` |
| `daemonSet.{namespace,name}` | a non-terminating pod owned by the DaemonSet is `Ready` on the node | `DaemonSetPodReady`, `DaemonSetPodNotReady`, `DaemonSetPodNotFound`, `DaemonSetNotFound`, `DaemonSetNotTargetingNode` |

Nodes the DaemonSet does not target (its `nodeSelector` / required node affinity
does not match) are reported `True` with reason `DaemonSetNotTargetingNode` by
default, so a GPU-only agent does not block CPU nodes. That default is fail-open
for a mistyped DaemonSet `nodeSelector`; set
`daemonSet.onNodeNotTargeted: Unsatisfied` where every node selected by the
check must run the agent. Tolerations are deliberately not considered: a
DaemonSet that does not tolerate your startup taint is a misconfiguration the
condition should surface.

`conditionType` must be `prefix/Name` with a DNS-subdomain prefix you own;
`*.kubernetes.io` and `*.k8s.io` prefixes are rejected by CRD validation.
A condition type has exactly one logical owner. If multiple
`NodeReadinessCheck` objects declare the same type, both checks report
`Accepted=False` and nodes fail closed with reason `ConditionTypeConflict`.

When a node stops matching a check's `nodeSelector`, the controller removes
that check's condition from the node instead of leaving a stale result. The
controller is level-triggered: after a restart, the initial informer listing
re-enqueues existing nodes and rebuilds their conditions from current
`CSINode`, DaemonSet and Pod state.

### Pairing with node-readiness-controller

```yaml
apiVersion: readiness.node.x-k8s.io/v1alpha1
kind: NodeReadinessRule
metadata:
  name: secrets-store-csi
spec:
  conditions:
    - type: readiness.node-readiness-provider.github.io/SecretsStoreCSIReady
      requiredStatus: "True"
  taint:
    key: readiness.k8s.io/secrets-store-csi
    effect: NoSchedule
  enforcementMode: bootstrap-only
  nodeSelector:
    matchLabels: {}
```

Leave `removeTaint` unset in the `NodeReadinessCheck`; NRC owns the taint.

### Standalone mode

With `removeTaint` set, the controller removes that taint from the node once the
check is satisfied. The patch is a JSON patch with a `test` operation on the
current taint list, so a concurrent change (for example Karpenter re-adding a
startup taint during initialization) fails the patch and the reconcile retries
with fresh state. The controller never adds the taint back.

## How it works

- One reconciler keyed by **Node**. It evaluates every `NodeReadinessCheck`
  whose `nodeSelector` matches, reads `CSINode/<node>` and the DaemonSet pods on
  the node, and writes all resulting conditions in a single strategic-merge
  patch to `nodes/status`.
- A condition is rewritten only when its status, reason or message changed.
  An unchanged condition is never rewritten by default: node-readiness-controller
  does not read `lastHeartbeatTime`, and a 5m heartbeat on 5,000 nodes costs
  ~17 `nodes/status` writes per second. Set `--heartbeat-period` for a consumer
  that detects stale providers. Independently, `--resync-period` (default 10m)
  re-evaluates every node from the informer cache and writes only on change.
- Watches on `CSINode`, DaemonSet-owned `Pods` (readiness/phase changes only),
  `DaemonSets` and `NodeReadinessChecks` fan events back to the affected nodes
  only (by each check's `nodeSelector`). Node status heartbeats from kubelet
  are filtered out.
- The Pod informer lists and watches only pods carrying the
  `pod-template-generation` label that the DaemonSet controller sets, and keeps
  just identity, owner, `spec.nodeName`, phase and conditions. Controller
  memory therefore scales with DaemonSet pods, not with all pods. A DaemonSet
  pod that lacks the label is invisible and its check stays `False`
  (fail-closed).
- A second reconciler maintains `NodeReadinessCheck.status`
  (`matchingNodes`, `satisfiedNodes`, `unsatisfiedNodes`, `Accepted` condition).
- `--node-workers` (default 4) bounds concurrent Node reconciles and therefore
  concurrent `nodes/status` writes. API 409/429 responses are retried by the
  workqueue with backoff (covered by an injected-failure test).

### Metrics

Served on `--metrics-bind-address` alongside the controller-runtime metrics,
prefixed `node_readiness_provider_`:

| Metric | Labels | Meaning |
| --- | --- | --- |
| `node_condition_writes_total` | `condition_type`, `cause` | conditions written (`created`, `transition`, `detail`, `heartbeat`, `removed`) |
| `node_condition_skips_total` | `condition_type` | evaluations that matched the Node and were not written |
| `node_status_patches_total` | `result` | `success`, `conflict`, `too_many_requests`, `error` |
| `taint_removals_total` | `result` | standalone-mode taint removals: `success`, `stale`, `error` |
| `check_nodes` | `check`, `condition_type`, `state` | selected nodes `satisfied` / `unsatisfied` per check |
| `check_accepted` | `check`, `condition_type` | 1 when the check is Accepted |

A healthy steady state shows `node_condition_skips_total` rising and
`node_condition_writes_total` flat.

```
$ kubectl get nrcheck
NAME                            CONDITION                                                NODES   SATISFIED   AGE
secrets-store-csi-registered    readiness.node-readiness-provider.github.io/SecretsStoreCSIReady    12      12          3h
```

## Status

Early (v1alpha1). Tested with envtest against Kubernetes 1.37, on kind,
and with 5,000 virtual Nodes on KWOK. The benchmark, test plan, and results are
documented in [`docs/scale-testing.md`](docs/scale-testing.md).
Not yet: Helm chart, custom metrics, injected API throttling, and upgrade tests.

## Getting Started

### Install

Apply the released bundle (CRD, RBAC, Deployment; image from
`ghcr.io/node-readiness-provider/node-readiness-provider`):

```sh
kubectl apply -f https://raw.githubusercontent.com/node-readiness-provider/node-readiness-provider/main/dist/install.yaml
```

Then create a `NodeReadinessCheck` — the samples cover both check kinds:

```sh
kubectl apply -k config/samples/
```

RBAC note: by default the bundle grants node (spec) `patch` for the
standalone `removeTaint` feature. If node-readiness-controller (or nothing)
manages your taints, comment out `taint_removal_role*.yaml` in
`config/rbac/kustomization.yaml` and the controller keeps no write access to
node spec at all — only `nodes/status`.

### Install from source

```sh
make docker-build docker-push IMG=<your-registry>/node-readiness-provider:tag
make install                                                  # CRDs
make deploy IMG=<your-registry>/node-readiness-provider:tag   # manager
```

### Uninstall

```sh
kubectl delete -k config/samples/   # delete CRs first so finalizers clean up conditions
kubectl delete -f https://raw.githubusercontent.com/node-readiness-provider/node-readiness-provider/main/dist/install.yaml
```

(or `make undeploy` / `make uninstall` for a from-source install).

## Releasing (maintainers)

Pushing a `v*` tag runs the release workflow: it builds and pushes the
multi-arch image to `ghcr.io/node-readiness-provider/node-readiness-provider:<tag>` and
attaches the matching `dist/install.yaml` to the GitHub release.
`dist/install.yaml` on `main` is regenerated with
`make build-installer IMG=ghcr.io/node-readiness-provider/node-readiness-provider:<tag>`.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). `make help` lists all build targets.

## License

Copyright 2026 ikumiksn193.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.

