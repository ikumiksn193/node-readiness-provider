#!/usr/bin/env bash
# A/B reproduction of "application pods start before the node agent is Ready".
#
#   hack/demo/ab/ab-daemonset.sh before   # plain worker, no gate
#   hack/demo/ab/ab-daemonset.sh after    # startup taint + node-readiness-provider
#
# A monitoring/security agent DaemonSet needs ~20 s after its pod starts to
# become Ready. A 10-replica application is applied at the same moment. For
# every application pod we measure how long it ran before the agent on its node
# was Ready: the "unobserved" window. With the gate that window is zero because
# the pods are not scheduled until the agent is Ready.
#
# Everything runs locally in kind; no cloud resources are created.
set -euo pipefail

scenario=${1:?usage: ab-daemonset.sh before|after}
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../../.." && pwd)
kind=${KIND:-$(command -v kind || echo "$HOME/go/bin/kind")}
cluster=nrp-ab
export KUBECONFIG=${KUBECONFIG_AB:-/tmp/nrp-ab.kubeconfig}
out=/tmp/nrp-ab/ds-$scenario
mkdir -p "$out"
ctrl_pid=""

cleanup() {
  [[ -n "$ctrl_pid" ]] && kill "$ctrl_pid" 2>/dev/null || true
  "$kind" delete cluster --name "$cluster" >/dev/null 2>&1 || true
}
trap cleanup EXIT

log() { printf '%s %s\n' "$(date -u +%H:%M:%S)" "$*" | tee -a "$out/timeline.log"; }
: > "$out/timeline.log"

taint_key=readiness.node-readiness-provider.github.io/agent-not-ready
if [[ "$scenario" == "after" ]]; then
  cat > "$out/kind.yaml" <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
name: $cluster
nodes:
  - role: control-plane
  - role: worker
    kubeadmConfigPatches:
      - |
        kind: JoinConfiguration
        nodeRegistration:
          taints:
            - key: $taint_key
              effect: NoSchedule
EOF
else
  cp "$here/kind-before.yaml" "$out/kind.yaml"
fi

log "scenario=$scenario: creating kind cluster"
"$kind" delete cluster --name "$cluster" >/dev/null 2>&1 || true
"$kind" create cluster --config "$out/kind.yaml" --kubeconfig "$KUBECONFIG" --wait 120s >"$out/kind-create.log" 2>&1
kubectl wait --for=condition=Ready node/$cluster-worker --timeout=120s >/dev/null
log "worker Ready (kubelet): $(kubectl get node $cluster-worker -o jsonpath='{.status.conditions[?(@.type=="Ready")].lastTransitionTime}')"
log "worker taints: $(kubectl get node $cluster-worker -o jsonpath='{.spec.taints[*].key}')"

if [[ "$scenario" == "after" ]]; then
  (cd "$repo" && make install >"$out/make-install.log" 2>&1)
  cat <<EOF | kubectl apply -f - >/dev/null
apiVersion: readiness.node-readiness-provider.github.io/v1alpha1
kind: NodeReadinessCheck
metadata:
  name: node-agent-ready
spec:
  conditionType: readiness.node-readiness-provider.github.io/NodeAgentReady
  daemonSet: {namespace: monitoring, name: node-agent}
  nodeSelector:
    matchExpressions: [{key: node-role.kubernetes.io/control-plane, operator: DoesNotExist}]
  removeTaint: {key: $taint_key, effect: NoSchedule}
EOF
  (cd "$repo" && GOPROXY=direct GOFLAGS=-mod=mod go build -o "$out/controller" ./cmd)
  "$out/controller" --health-probe-bind-address=0 --metrics-bind-address=0 --webhook-port=-1 >"$out/controller.log" 2>&1 &
  ctrl_pid=$!
  sleep 3
  log "controller running (pid $ctrl_pid); check applied"
fi

# The agent (tolerates everything, 20 s to Ready) and the application (10
# replicas pinned to the worker) are applied together: the agent DaemonSet and
# the pending application race for the new node.
log "applying node-agent DaemonSet and 10-replica application"
kubectl apply -f "$here/../agent-ds.yaml" >/dev/null
cat <<EOF | kubectl apply -f - >/dev/null
apiVersion: apps/v1
kind: Deployment
metadata: {name: app}
spec:
  replicas: 10
  selector: {matchLabels: {app: app}}
  template:
    metadata: {labels: {app: app}}
    spec:
      nodeSelector: {kubernetes.io/hostname: $cluster-worker}
      containers:
        - {name: app, image: registry.k8s.io/pause:3.10}
EOF
t_apply=$(date -u +%s)
log "applied at $(date -u -r "$t_apply" +%H:%M:%S)"

for _ in $(seq 1 120); do
  ready=$(kubectl get pods -n monitoring -l app=node-agent -o json | jq -r '[.items[] | select(.spec.nodeName=="'$cluster'-worker") | .status.conditions[]? | select(.type=="Ready" and .status=="True")] | length')
  [[ "$ready" == "1" ]] && break
  sleep 1
done
agent_ready=$(kubectl get pods -n monitoring -l app=node-agent -o json | jq -r '.items[] | select(.spec.nodeName=="'$cluster'-worker") | .status.conditions[] | select(.type=="Ready") | .lastTransitionTime')
log "agent Ready on worker at $agent_ready"

for _ in $(seq 1 120); do
  running=$(kubectl get pods -l app=app -o json | jq '[.items[] | select(.status.phase=="Running")] | length')
  [[ "$running" == "10" ]] && break
  sleep 1
done
sleep 5
kubectl get pods -l app=app -o json >"$out/pods.json"
kubectl get pods -n monitoring -l app=node-agent -o json >"$out/agent.json"
kubectl get events -A -o json >"$out/events.json"
kubectl get node $cluster-worker -o json >"$out/node.json"

# Per application pod: container startedAt vs agent Ready time.
jq -r --arg ar "$agent_ready" '
  ($ar | fromdateiso8601) as $a
  | .items[] | (.status.containerStatuses[0].state.running.startedAt // empty) as $s
  | "\(.metadata.name) started=\($s) unobserved_seconds=\( ([$a - ($s|fromdateiso8601), 0] | max) )"' "$out/pods.json" | tee -a "$out/timeline.log"
unobserved_total=$(jq -r --arg ar "$agent_ready" '($ar|fromdateiso8601) as $a | [.items[] | ((.status.containerStatuses[0].state.running.startedAt // $ar)|fromdateiso8601) as $s | ([$a-$s,0]|max)] | add' "$out/pods.json")
unobserved_pods=$(jq -r --arg ar "$agent_ready" '($ar|fromdateiso8601) as $a | [.items[] | ((.status.containerStatuses[0].state.running.startedAt // $ar)|fromdateiso8601) as $s | select($a-$s > 0)] | length' "$out/pods.json")
first_sched=$(jq -r '[.items[] | select(.reason=="Scheduled" and (.involvedObject.name|startswith("app-")))] | map(.firstTimestamp // .eventTime) | min // "none"' "$out/events.json")

log "---- result ($scenario) ----"
log "application first Scheduled: $first_sched"
log "agent Ready on worker:       $agent_ready"
log "application pods that ran before the agent was Ready: $unobserved_pods/10, total unobserved pod-seconds: $unobserved_total"
if [[ "$scenario" == "after" ]]; then
  log "node condition: $(jq -r '.status.conditions[] | select(.type|startswith("readiness.")) | "\(.type)=\(.status) \(.reason) transition=\(.lastTransitionTime)"' "$out/node.json")"
  log "taint removal: $(jq -r '[.items[] | select(.reason=="StartupTaintRemoved")] | map(.firstTimestamp // .eventTime) | first // "none"' "$out/events.json")"
fi
log "artifacts: $out"
