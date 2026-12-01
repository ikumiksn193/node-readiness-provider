# Scale testing

The completed 5,000-Node run is recorded in
[`scale-test-results-2026-12-01.md`](scale-test-results-2026-12-01.md).

The target is to validate controller behavior with 5,000 Nodes without creating
5,000 cloud instances. Real EKS or other cloud worker nodes are not required.

## Test layers

### 1. In-memory event-mapping benchmark

`BenchmarkRequestsForCheck5000Nodes` stores 5,000 Node objects in the
controller-runtime fake client and measures mapping a `NodeReadinessCheck` to
reconcile requests.

```sh
go test ./internal/controller \
  -run '^$' \
  -bench '^BenchmarkRequestsForCheck5000Nodes$' \
  -benchmem
```

This benchmark checks algorithmic behavior and allocations. It does not model
API server, informer-cache, network, or workqueue latency, so it is not a
production performance result.

### 2. Local KWOK cluster

KWOK represents Nodes and Pods as API objects without running a kubelet or a
machine for each Node. A local control plane can therefore hold 5,000 virtual
Nodes without cloud compute charges.

The KWOK test will measure:

- initial convergence time for 5,000 existing Nodes;
- reconcile requests produced by a check whose selector matches all Nodes and
  one whose selector matches 10 percent;
- API writes when conditions change and when they remain unchanged;
- workqueue depth, reconcile duration, errors, retries, CPU, and memory;
- convergence after stopping and restarting the controller;
- behavior under API throttling and transient update conflicts.

### 3. Small real-cluster test

A small kind cluster remains useful for validating kubelet-owned behavior,
DaemonSet scheduling, CSI registration, taints, and the scheduler. KWOK does
not replace these checks because its Nodes do not run real kubelets.

## Cost

The in-memory benchmark, KWOK test, and kind test run locally and create no AWS
resources. A 5,000-instance EKS test would be expensive and is outside this
project's test plan. If cloud validation is ever needed, use a small cluster to
validate behavior and rely on KWOK for object-count scale.

## Current optimization

`CSINode` and DaemonSet Pod events already enqueue one affected Node. DaemonSet
and `NodeReadinessCheck` events now use each check's `nodeSelector` instead of
always enqueueing every Node. On check updates, the old and new selectors are
both evaluated so stale conditions are removed from Nodes that left the
selection.
