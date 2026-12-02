# 5,000-Node scale test results

Date: 2026-12-01

## Scope

The test ran locally with KWOK v0.8.0 and Kubernetes v1.36.1 on a 16 GiB
Apple Silicon environment. All control-plane and metrics listeners were bound
to loopback. No AWS or other cloud resources were created.

The cluster contained 5,000 virtual Nodes and **no Pods**. Ten percent of the
Nodes matched the `NodeReadinessCheck.nodeSelector`. The check watched a
synthetic CSI driver and wrote `scale.test.example/CSIReady` to matching Node
conditions.

**Caveats that apply to every number in this run:**

- The controller ran with `--heartbeat-period=1h`, so the periodic
  heartbeat rewrite that the design at the time enabled by default (5m) was
  not exercised. That default would have produced roughly 17 `nodes/status`
  writes per second at 5,000 Nodes; see the second run below for the measured
  figure and the design change that followed.
- With zero Pods, the Pod informer was empty. Controller memory below is
  therefore a lower bound; the second run measures a cluster with Pods.
- Convergence times were measured by polling `kubectl get nodes -o json`
  every second, which itself loads the API server; treat them as upper bounds.

## Results

### Incremental load

| Final Nodes | Nodes added in step | Matching Nodes | Create and condition convergence |
| ---: | ---: | ---: | ---: |
| 500 | 500 | 50 | 8 s |
| 1,000 | 500 | 100 | 6 s |
| 2,500 | 1,500 | 250 | 21 s |
| 5,000 | 2,500 | 500 | 34 s |

The elapsed time includes Node creation and convergence of all matching custom
conditions. `NodeReadinessCheck.status` is recomputed every 30 seconds, so its
summary can lag the per-Node conditions; the observed additional wait was 0 to
12 seconds.

### Controller restart

While the controller was stopped, 500 `CSINode` objects were created with the
required driver registered. After restart:

- all 500 matching conditions changed from `False` to `True` in 9 seconds;
- the status summary reached `satisfiedNodes: 500` after another 9 seconds;
- no manual requeue or object modification was required.

This confirms that informer initial listing and level-triggered reconciliation
rebuild state after a restart.

### Selector-scoped updates

Changing only the CSI driver name reconciled the 500 selected Nodes:

| Change | Convergence |
| --- | ---: |
| registered driver to missing driver | 10 s |
| missing driver back to registered driver | 8 s |

The other 4,500 Nodes received no managed condition.

Changing the selector exercised both the old and new selections:

| Selector migration | Required mutations | Convergence |
| --- | ---: | ---: |
| 500 selected Nodes to 4,500 other Nodes | remove 500, write 4,500 | 64 s |
| 4,500 other Nodes back to 500 selected Nodes | remove 4,500, write 500 | 76 s |

No stale managed conditions remained after either migration.

### Stable-state writes

The `NodeReadinessCheck.status` PATCH counter was measured across a 35-second
stable window, which includes one 30-second summary resync:

```text
before=9 after=9 delta=0
```

The status reconciler therefore skipped an unchanged write. Node status PATCH
metrics could not isolate this controller from KWOK's own Node heartbeat writes;
controller-specific condition-write metrics remain future work.

### Memory and storage

At 5,000 Nodes after restart:

- controller Go heap allocation: approximately 34 MiB;
- controller Go runtime reserved memory: approximately 101 MiB;
- etcd heap allocation: approximately 28 MiB;
- etcd database size: approximately 54 MiB;
- system-wide free-memory percentage remained around 28 to 31 percent.

During the worst-case 4,500-condition selector migration, controller heap
allocation peaked at approximately 55 MiB and Go runtime reserved memory stayed
near 101 MiB. The etcd database grew to approximately 105 MiB after the large
condition rewrite history. Local KWOK binaries and cluster data used about
691 MiB of disk before cleanup.

Go heap measurements vary with garbage collection and should be interpreted as
order-of-magnitude results, not a fixed per-Node cost.

## Outcome

The test passed the initial scale criteria:

- 5,000 existing Nodes converged without controller errors;
- selector-scoped updates did not write conditions to unrelated Nodes;
- selector changes cleaned old conditions;
- restart recovery converged automatically;
- unchanged summary status produced no PATCH;
- memory remained within the local 16 GiB environment.

The controller log contained no error, panic, conflict, or failed-operation
entries during the final 5,000-Node run.

## Limitations and next tests

KWOK does not run real kubelets, CSI plugins, or DaemonSet containers. The
existing kind test remains responsible for those semantics. This run did not
cover:

- Pods (covered by the second run below);
- API throttling and injected 409/429 failures;
- controller replicas with leader election;
- controller-specific Prometheus metrics and SLO alerts;
- Kubernetes upgrade compatibility.

---

# Second run: 5,000 Nodes with 30,000 Pods

Date: 2026-12-01 (same day, after review of the first run)

## Changes under test

- Heartbeat rewrites are now **disabled by default** (`--heartbeat-period=0`).
  node-readiness-controller does not read `lastHeartbeatTime`, so on large
  clusters the rewrite was only write load. A cache-only `--resync-period`
  (default 10m) still re-evaluates every Node and writes only on change.
- The Pod informer now lists and watches only pods carrying the
  `pod-template-generation` label the DaemonSet controller sets, and a cache
  transform keeps only identity, controller owner, deletion state,
  `spec.nodeName`, phase and conditions.

## Setup

Same loopback-only KWOK cluster. `kube-controller-manager` and
`kube-scheduler` were disabled so that garbage collection, the DaemonSet
controller and the scheduler could not add or remove pods during the run; pods
were created with `spec.nodeName` set and KWOK marked them Running/Ready.

- 5,000 Nodes, 10 percent labelled `scale-group=selected`
- 2 DaemonSets in `monitoring` with one pod per Node each: 10,000
  DaemonSet-owned pods carrying `pod-template-generation`
- 20,000 unowned workload pods in `workload` (4 per Node) with multi-entry
  `env` blocks to give them realistic size
- Checks: `CSIReady` (csiDriver, selected Nodes only) and `AgentReady`
  (daemonSet `monitoring/agent-0`, all Nodes)

## Results

### Memory: full Pod cache vs. filtered Pod cache

Both binaries ran against the same cluster with all conditions already present,
`--heartbeat-period=1h` on the old build, measured 20 s after convergence.

| Build | Pod informer contents | `go_memstats_heap_inuse_bytes` | `go_memstats_sys_bytes` |
| --- | --- | ---: | ---: |
| previous (`7d9f3ab`) | all 30,000 full Pods | 304 MiB | 387 MiB |
| this change | 10,000 stripped DaemonSet Pods | 120 MiB | 197 MiB |

The first run's 34 MiB heap figure was a zero-Pod lower bound. With a realistic
Pod population the Pod informer dominates controller memory, and the filter
plus transform cut it by roughly 2.5x. Memory still scales with the number of
DaemonSet pods, i.e. with Nodes × DaemonSets, not with total Pods.

### Steady-state writes

`apiserver_request_total{resource="nodes",subresource="status",verb="PATCH"}`
over 60 s windows:

| Condition | Delta |
| --- | ---: |
| this build running, heartbeats disabled | 0 |
| controller stopped (KWOK baseline) | 0 |
| previous build, `--heartbeat-period=2m` | 2,425 (~40/s) |

The heartbeat figure extrapolates to ~17 writes/s at the previous 5m default
and matches the estimate that motivated the change. KWOK itself issued no
`nodes/status` PATCHes, so the first row is attributable to this controller.

### Convergence from empty

With no conditions present, this build evaluated all 5,000 Nodes (5,000
`AgentReady` writes, 500 `CSIReady` writes, one reconcile per Node, zero
errors) in 115 s with the default single worker: roughly 43 Nodes/s, each
reconcile reading 6 pods through the `spec.nodeName` index and issuing one
status patch. `MaxConcurrentReconciles` is still 1 and is the obvious knob if
first-start convergence matters more than API load.

### DaemonSet pod churn

Deleting the `agent-0` pod on each of the 500 selected Nodes flipped
`AgentReady` to `False` on exactly those 500 Nodes. The reconcile counter rose
by exactly 1,000 (one update event for `deletionTimestamp`, one delete event
per pod): no fan-out to the other 4,500 Nodes. The wall-clock 104 s is
dominated by `kubectl delete` of 500 pods and KWOK's simulated termination,
not by the controller.

### Resources

etcd database reached 242 MiB with 35,000 objects plus write history. System
free-memory percentage stayed at 32 to 40 percent throughout. The temporary
cluster, both binaries and the git worktree used for the old build were
removed afterwards; no listeners remained.

## Remaining gaps

- API throttling / injected 409 and 429 responses
- leader election and multi-replica behaviour
- controller-owned Prometheus metrics (condition writes, skips, per-check
  satisfied/unsatisfied gauges)
- `MaxConcurrentReconciles` tuning and its effect on API load
- the `DaemonSetNotTargetingNode` → `True` behaviour is fail-open for a
  mistyped DaemonSet `nodeSelector`; decide whether it should be opt-in
