# Before / after: the CSI registration race, reproduced and closed

`ab-test.sh` reproduces the race this controller exists for, on a local kind
cluster, and then shows the gate closing it. No cloud resources are involved.

```sh
hack/demo/ab/ab-test.sh before   # plain worker
hack/demo/ab/ab-test.sh after    # startup taint + NodeReadinessCheck + controller
```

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

Artifacts (events, pods, node JSON, controller log, timeline) are written to
`/tmp/nrp-ab-<scenario>/`. The script deletes the kind cluster on exit.
