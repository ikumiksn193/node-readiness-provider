# 5,000-Node scale test results

Date: 2026-12-01

## Scope

The test ran locally with KWOK v0.8.0 and Kubernetes v1.36.1 on a 16 GiB
Apple Silicon environment. All control-plane and metrics listeners were bound
to loopback. No AWS or other cloud resources were created.

The cluster contained 5,000 virtual Nodes. Ten percent of the Nodes matched the
`NodeReadinessCheck.nodeSelector`. The check watched a synthetic CSI driver and
wrote `scale.test.example/CSIReady` to matching Node conditions.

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

- tens of thousands of Pods;
- DaemonSet rollout fan-out at 5,000 Nodes;
- API throttling and injected 409/429 failures;
- controller replicas with leader election;
- controller-specific Prometheus metrics and SLO alerts;
- Kubernetes upgrade compatibility.
