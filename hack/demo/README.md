# kind demo: secrets-store CSI registration gate

Reproduces the race where workload pods are scheduled to a fresh node before
`secrets-store.csi.k8s.io` has registered with the kubelet, and shows the
controller closing it with a startup taint.

```sh
# 1. Cluster with one worker that registers with a startup taint
kind create cluster --name nrp-demo --config hack/demo/kind-config.yaml

# 2. CRD, checks, controller
make install
kubectl apply -f config/samples/readiness_v1alpha1_nodereadinesscheck.yaml
make run &   # or: go run ./cmd

# 3. A workload pinned to the worker stays Pending: the taint holds it
kubectl apply -f hack/demo/workload.yaml
kubectl get pods -o wide
kubectl get node nrp-demo-worker -o json | jq '.status.conditions[] | select(.type|startswith("readiness."))'
#   SecretsStoreCSIReady=False  CSIDriverNotRegistered

# 4. Install the upstream Secrets Store CSI driver (v1.5.4 manifests)
V=v1.5.4; B=https://raw.githubusercontent.com/kubernetes-sigs/secrets-store-csi-driver/$V/deploy
for f in secrets-store.csi.x-k8s.io_secretproviderclasses.yaml \
         secrets-store.csi.x-k8s.io_secretproviderclasspodstatuses.yaml \
         csidriver.yaml rbac-secretproviderclass.yaml rbac-secretprovidersyncing.yaml \
         rbac-secretproviderrotation.yaml rbac-secretprovidertokenrequest.yaml \
         secrets-store-csi-driver.yaml; do kubectl apply -f $B/$f; done

# 5. ~20 s later the driver appears in CSINode.spec.drivers, the condition
#    flips to True, the taint is removed and the workload is scheduled.
kubectl get csinode nrp-demo-worker -o jsonpath='{.spec.drivers[*].name}'
kubectl get events --field-selector involvedObject.name=nrp-demo-worker | grep -E 'Readiness|Taint'
kubectl get pods -o wide

# 6. DaemonSet check: an agent that needs 20 s to become Ready
kubectl apply -f hack/demo/agent-ds.yaml
kubectl get nrcheck -w
```

Cleanup: `kind delete cluster --name nrp-demo`.
