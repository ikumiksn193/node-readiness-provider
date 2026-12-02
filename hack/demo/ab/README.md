# Before / after: the two races, reproduced and closed

Two scripts reproduce the races this controller exists for, on a local kind
cluster, and then show the gate closing them. No cloud resources are involved.

```sh
hack/demo/ab/ab-test.sh before        # CSI race: plain worker
hack/demo/ab/ab-test.sh after         # CSI race: startup taint + check + controller
hack/demo/ab/ab-daemonset.sh before   # agent race: plain worker
hack/demo/ab/ab-daemonset.sh after    # agent race: startup taint + check + controller
python3 hack/demo/ab/render.py /tmp/nrp-ab docs/images   # regenerate the SVGs
```

![CSI race](../../../docs/images/ab-csi-timeline.svg)
![Agent race](../../../docs/images/ab-ds-timeline.svg)

Animated side-by-side replays built from the same event timestamps:
[`ab-csi-replay.svg`](../../../docs/images/ab-csi-replay.svg),
[`ab-ds-replay.svg`](../../../docs/images/ab-ds-replay.svg).

## Scenario 1: CSI driver registration (`ab-test.sh`)

Each run: create a kind cluster with one worker, then apply the upstream
Secrets Store CSI driver (v1.5.4) and a 10-replica workload that mounts a
`secrets-store.csi.k8s.io` volume **at the same moment**. That is what a node
joining a busy cluster looks like: the driver DaemonSet and the already-pending
workload race for the new node.

## Result (2026-12-02, kind v1.37 node image, Secrets Store CSI v1.5.4)

| | before (no gate) | after (gate) |
| --- | --- | --- |
| worker taints at join | none | `secrets-store-not-ready:NoSchedule` |
| workload applied | 01:40:48 | 01:43:35 |
| first workload pod **Scheduled** | **01:40:48** (same second as apply) | **01:43:40** |
| driver registered in `CSINode` | 01:41:00 (+12 s) | 01:43:40 (+5 s) |
| condition `SecretsStoreCSIReady=True` | n/a | 01:43:40 |
| `StartupTaintRemoved` event | n/a | 01:43:40.02 |
| `FailedMount` "… not found in the list of registered CSI drivers" | **50 events on 10/10 pods** | **0** |
| `FailedMount` "provider not found" | 20 | 70 |

Reading it:

- **before**: every pod was bound 12 s before the driver existed on the node.
  The kubelet retried the mount against a driver that was not registered,
  emitting 50 `FailedMount` events across all 10 pods. In the support cases
  that motivated this project the same window at hundreds of nodes produced
  thousands of these events.
- **after**: the taint held the pods `Pending`; the controller observed the
  driver appear in `CSINode.spec.drivers`, flipped the condition to `True` and
  removed the taint in the same second; the scheduler then bound all 10 pods.
  Zero registration-race events.
- The "provider not found" counts are the same failure in both scenarios
  (no AWS/Vault provider is installed in kind, so mounts can never succeed);
  they differ only because the pods in `after` had more retry time within the
  45 s observation window. The gate is about *when* pods land, not about
  making a misconfigured volume work.

## Scenario 2: node agent readiness (`ab-daemonset.sh`)

A `node-agent` DaemonSet (tolerates everything, needs 20 s after start to pass
its readiness probe, standing in for a monitoring or runtime-security agent) and
a 10-replica application are applied together. For each application pod we
measure how long it ran before the agent on its node was Ready.

| | before (no gate) | after (gate) |
| --- | --- | --- |
| application first Scheduled | 02:05:59 (same second as apply) | 02:07:48 |
| agent Ready on worker | 02:06:22 (+23 s) | 02:07:48 |
| condition `NodeAgentReady=True` / `StartupTaintRemoved` | n/a | 02:07:48 |
| application pods running before the agent was Ready | **10/10** | **0/10** |
| total unobserved pod-seconds | **227** | **0** |

In `before` every application pod ran 22–23 s on a node whose agent was not
yet observing it. In `after` the taint held the pods until the agent's pod was
Ready; the controller flipped the condition, removed the taint, and the
scheduler bound the pods in the same second the agent became Ready.

## Artifacts

Events, pods, node JSON, controller log and timeline are written to
`/tmp/nrp-ab/<csi|ds>-<before|after>/`. Both scripts delete the kind cluster
on exit. `render.py` reads those directories and writes the SVGs (standard
library only).
