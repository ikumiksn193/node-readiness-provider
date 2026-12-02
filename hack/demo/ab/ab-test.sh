#!/usr/bin/env bash
# A/B reproduction of the "node Ready before CSI driver registered" race.
#
#   hack/demo/ab/ab-test.sh before   # plain worker, no gate
#   hack/demo/ab/ab-test.sh after    # startup taint + node-readiness-provider
#
# Both scenarios: create a kind cluster, then apply the upstream Secrets Store
# CSI driver and a 10-replica workload that mounts a secrets-store volume at
# the same moment (this is what a node joining an already-busy cluster looks
# like: the driver DaemonSet and the pending workload race for the new node).
# Report: when the driver registered, when the first workload pod was bound,
# and how many FailedMount events say the driver was not registered yet.
#
# Everything runs locally in kind; no cloud resources are created.
set -euo pipefail

scenario=${1:?usage: ab-test.sh before|after}
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../../.." && pwd)
kind=${KIND:-$(command -v kind || echo "$HOME/go/bin/kind")}
cluster=nrp-ab
export KUBECONFIG=${KUBECONFIG_AB:-/tmp/nrp-ab.kubeconfig}
out=/tmp/nrp-ab/csi-$scenario
mkdir -p "$out"
ctrl_pid=""

cleanup() {
  [[ -n "$ctrl_pid" ]] && kill "$ctrl_pid" 2>/dev/null || true
  "$kind" delete cluster --name "$cluster" >/dev/null 2>&1 || true
}
trap cleanup EXIT

log() { printf '%s %s\n' "$(date -u +%H:%M:%S)" "$*" | tee -a "$out/timeline.log"; }
: > "$out/timeline.log"

log "scenario=$scenario: creating kind cluster"
"$kind" delete cluster --name "$cluster" >/dev/null 2>&1 || true
"$kind" create cluster --config "$here/kind-$scenario.yaml" --kubeconfig "$KUBECONFIG" --wait 120s >"$out/kind-create.log" 2>&1
kubectl wait --for=condition=Ready node/$cluster-worker --timeout=120s >/dev/null
log "worker Ready (kubelet): $(kubectl get node $cluster-worker -o jsonpath='{.status.conditions[?(@.type=="Ready")].lastTransitionTime}')"
log "worker taints: $(kubectl get node $cluster-worker -o jsonpath='{.spec.taints[*].key}')"

if [[ "$scenario" == "after" ]]; then
  (cd "$repo" && make install >"$out/make-install.log" 2>&1)
  kubectl apply -f "$here/check.yaml" >/dev/null
  (cd "$repo" && GOPROXY=direct GOFLAGS=-mod=mod go build -o "$out/controller" ./cmd)
  "$out/controller" --health-probe-bind-address=0 --metrics-bind-address=0 --webhook-port=-1 >"$out/controller.log" 2>&1 &
  ctrl_pid=$!
  sleep 3
  log "controller running (pid $ctrl_pid); check applied"
fi

# Install the upstream Secrets Store CSI driver (CRDs first so the
# SecretProviderClass in the workload is accepted), then the workload in the
# same breath. This is the race.
V=v1.5.4; B=https://raw.githubusercontent.com/kubernetes-sigs/secrets-store-csi-driver/$V/deploy
log "applying secrets-store CSI driver $V and workload"
for f in secrets-store.csi.x-k8s.io_secretproviderclasses.yaml \
         secrets-store.csi.x-k8s.io_secretproviderclasspodstatuses.yaml \
         csidriver.yaml rbac-secretproviderclass.yaml rbac-secretprovidersyncing.yaml \
         rbac-secretproviderrotation.yaml rbac-secretprovidertokenrequest.yaml \
         secrets-store-csi-driver.yaml; do
  kubectl apply -f "$B/$f" >/dev/null
done
kubectl apply -f "$here/workload-csi.yaml" >/dev/null
t_apply=$(date -u +%s)
log "applied at $(date -u -r "$t_apply" +%H:%M:%S)"

# Wait for the driver to register with the kubelet on the worker.
for _ in $(seq 1 120); do
  kubectl get csinode $cluster-worker -o jsonpath='{.spec.drivers[*].name}' 2>/dev/null | grep -q secrets-store && break
  sleep 1
done
t_reg=$(date -u +%s)
log "driver registered in CSINode at $(date -u -r "$t_reg" +%H:%M:%S) (+$((t_reg - t_apply))s)"

# Let the dust settle so the kubelet retry loop has time to emit events.
sleep 45

kubectl get events -A -o json >"$out/events.json"
kubectl get pods -l app=app -o json >"$out/pods.json"
kubectl get node $cluster-worker -o json >"$out/node.json"

first_sched=$(jq -r '[.items[] | select(.reason=="Scheduled" and (.involvedObject.name|startswith("app-")))] | map(.firstTimestamp // .eventTime) | min // "none"' "$out/events.json")
race_events=$(jq '[.items[] | select(.reason=="FailedMount" and (.message|test("not found in the list of registered CSI drivers")))] | map(.count // 1) | add // 0' "$out/events.json")
race_pods=$(jq '[.items[] | select(.reason=="FailedMount" and (.message|test("not found in the list of registered CSI drivers"))) | .involvedObject.name] | unique | length' "$out/events.json")
provider_events=$(jq '[.items[] | select(.reason=="FailedMount" and (.message|test("provider not found")))] | map(.count // 1) | add // 0' "$out/events.json")
scheduled=$(jq '[.items[] | select(.spec.nodeName!=null)] | length' "$out/pods.json")

log "---- result ($scenario) ----"
log "workload pods bound to worker: $scheduled/10; first Scheduled event: $first_sched"
log "driver registered: $(date -u -r "$t_reg" +%H:%M:%S)"
log "FailedMount 'not found in the list of registered CSI drivers': $race_events events on $race_pods pods"
log "FailedMount 'provider not found' (expected in both scenarios, no provider installed): $provider_events"
if [[ "$scenario" == "after" ]]; then
  log "node condition: $(jq -r '.status.conditions[] | select(.type|startswith("readiness.")) | "\(.type)=\(.status) \(.reason) transition=\(.lastTransitionTime)"' "$out/node.json")"
  log "taint removal: $(jq -r '[.items[] | select(.reason=="StartupTaintRemoved")] | map(.firstTimestamp // .eventTime) | first // "none"' "$out/events.json")"
fi
log "artifacts: $out"
