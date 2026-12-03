/*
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
*/

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/recorder"

	readinessv1alpha1 "github.com/node-readiness-provider/node-readiness-provider/api/v1alpha1"
	"github.com/node-readiness-provider/node-readiness-provider/internal/metrics"
	"github.com/node-readiness-provider/node-readiness-provider/internal/readiness"
)

// PodNodeNameIndex is the field index key for pods by spec.nodeName.
const PodNodeNameIndex = "spec.nodeName"

// DefaultResyncPeriod is how often every Node is re-evaluated from the
// informer cache when no event arrives. A resync only reads the cache and
// writes nothing unless the evaluated state differs from the Node.
const DefaultResyncPeriod = 10 * time.Minute

// NodeReconciler evaluates every NodeReadinessCheck against one Node and
// writes the resulting conditions to node.status.conditions.
type NodeReconciler struct {
	client.Client
	// APIReader reads straight from the API server, bypassing the cache. It is
	// consulted only before creating a condition that is absent from the Node,
	// to rule out a stale cache view of a check whose finalizer cleanup already
	// ran (recreating it then would orphan the condition forever). Nil falls
	// back to Client.
	APIReader client.Reader
	Recorder  recorder.EventRecorder
	// ResyncPeriod is the cache-only re-evaluation interval. Zero uses
	// DefaultResyncPeriod.
	ResyncPeriod time.Duration
	// HeartbeatPeriod, when positive, rewrites an unchanged condition once its
	// lastHeartbeatTime is older than this period. Zero disables heartbeats:
	// an unchanged condition is never rewritten. node-readiness-controller does
	// not read lastHeartbeatTime, so on large clusters heartbeats are only
	// write load; enable them for consumers that detect stale providers.
	HeartbeatPeriod time.Duration
	// MaxConcurrentReconciles bounds parallel Node reconciles. Zero means 1.
	// Each reconcile issues at most one nodes/status patch, so this is also
	// the upper bound on concurrent writes during first-start convergence.
	MaxConcurrentReconciles int
	// Now is injectable for tests.
	Now func() metav1.Time
}

// NOTE: patch on nodes (spec, for removeTaint) is intentionally NOT part of
// the generated role; it lives in config/rbac/taint_removal_role.yaml so that
// installations that never use removeTaint can drop the cluster-wide
// node-spec write permission by commenting two lines in the kustomization.
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=nodes/status,verbs=patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=storage.k8s.io,resources=csinodes,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=daemonsets,verbs=get;list;watch
// +kubebuilder:rbac:groups=readiness.node-readiness-provider.github.io,resources=nodereadinesschecks,verbs=get;list;watch

// Reconcile evaluates all checks for the node named in req.
func (r *NodeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	node := &corev1.Node{}
	if err := r.Get(ctx, req.NamespacedName, node); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	checks := &readinessv1alpha1.NodeReadinessCheckList{}
	if err := r.List(ctx, checks); err != nil {
		return ctrl.Result{}, fmt.Errorf("listing NodeReadinessChecks: %w", err)
	}

	var (
		csiNode              *storagev1.CSINode
		csiLoaded            bool
		podsOnNode           []corev1.Pod
		podsLoaded           bool
		desired              []corev1.NodeCondition
		taintsToDrop         []readinessv1alpha1.TaintReference
		managedTypes         = make(map[corev1.NodeConditionType]struct{}, len(checks.Items))
		conditionTypeCounts  = make(map[string]int, len(checks.Items))
		emittedConflictTypes = make(map[string]struct{})
	)

	for i := range checks.Items {
		if !checks.Items[i].DeletionTimestamp.IsZero() {
			continue
		}
		conditionTypeCounts[checks.Items[i].Spec.ConditionType]++
		managedTypes[corev1.NodeConditionType(checks.Items[i].Spec.ConditionType)] = struct{}{}
	}

	for i := range checks.Items {
		check := &checks.Items[i]
		if !check.DeletionTimestamp.IsZero() {
			continue
		}
		selected, err := nodeMatchesSelector(node, check.Spec.NodeSelector)
		if err != nil {
			log.Error(err, "invalid nodeSelector", "check", check.Name)
			continue
		}
		if !selected {
			continue
		}
		if conditionTypeCounts[check.Spec.ConditionType] > 1 {
			if _, emitted := emittedConflictTypes[check.Spec.ConditionType]; emitted {
				continue
			}
			emittedConflictTypes[check.Spec.ConditionType] = struct{}{}
			desired = append(desired, corev1.NodeCondition{
				Type:    corev1.NodeConditionType(check.Spec.ConditionType),
				Status:  corev1.ConditionFalse,
				Reason:  readinessv1alpha1.ReasonConditionTypeConflict,
				Message: fmt.Sprintf("condition type %q is declared by %d NodeReadinessChecks", check.Spec.ConditionType, conditionTypeCounts[check.Spec.ConditionType]),
			})
			continue
		}

		var res readiness.Result
		switch {
		case check.Spec.CSIDriver != nil:
			if !csiLoaded {
				csiNode, err = r.getCSINode(ctx, node.Name)
				if err != nil {
					return ctrl.Result{}, err
				}
				csiLoaded = true
			}
			res = readiness.EvaluateCSIDriver(csiNode, check.Spec.CSIDriver.Name)
		case check.Spec.DaemonSet != nil:
			if !podsLoaded {
				podsOnNode, err = r.listPodsOnNode(ctx, node.Name)
				if err != nil {
					return ctrl.Result{}, err
				}
				podsLoaded = true
			}
			ds, err := r.getDaemonSet(ctx, check.Spec.DaemonSet.Namespace, check.Spec.DaemonSet.Name)
			if err != nil {
				return ctrl.Result{}, err
			}
			res = readiness.EvaluateDaemonSet(ds, node, podsOnNode, check.Spec.DaemonSet.OnNodeNotTargeted)
		default:
			// Rejected by CRD validation; skip defensively.
			continue
		}

		condType := corev1.NodeConditionType(check.Spec.ConditionType)
		if findNodeCondition(node.Status.Conditions, condType) == nil {
			// The condition is about to be created. The check in our cache may
			// be stale: if its finalizer cleanup already removed the condition
			// from the nodes, recreating it here would orphan it forever (a
			// deleted check never reappears in managedTypes). Confirm against
			// the API server before the first write; creations are rare, so
			// the extra read does not matter at scale.
			live := &readinessv1alpha1.NodeReadinessCheck{}
			err := r.liveReader().Get(ctx, types.NamespacedName{Name: check.Name}, live)
			switch {
			case apierrors.IsNotFound(err) || (err == nil && !live.DeletionTimestamp.IsZero()):
				log.V(1).Info("skipping condition creation for check being deleted", "check", check.Name, "type", condType)
				delete(managedTypes, condType)
				continue
			case err != nil:
				return ctrl.Result{}, fmt.Errorf("confirming NodeReadinessCheck %s before condition creation: %w", check.Name, err)
			}
		}

		desired = append(desired, corev1.NodeCondition{
			Type:    condType,
			Status:  res.Status,
			Reason:  res.Reason,
			Message: res.Message,
		})
		if check.Spec.RemoveTaint != nil && res.Satisfied() {
			taintsToDrop = append(taintsToDrop, *check.Spec.RemoveTaint)
		}
	}

	if err := r.patchConditions(ctx, node, desired, managedTypes); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.removeTaints(ctx, node, taintsToDrop); err != nil {
		return ctrl.Result{}, err
	}

	// Requeue so the node is periodically re-evaluated from the cache even
	// when no event arrives, and heartbeats (if enabled) are refreshed.
	return ctrl.Result{RequeueAfter: r.requeueAfter()}, nil
}

// liveReader returns the uncached reader, falling back to the regular client.
func (r *NodeReconciler) liveReader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

func (r *NodeReconciler) resync() time.Duration {
	if r.ResyncPeriod > 0 {
		return r.ResyncPeriod
	}
	return DefaultResyncPeriod
}

// requeueAfter returns the shorter of the resync period and, when enabled,
// the heartbeat period.
func (r *NodeReconciler) requeueAfter() time.Duration {
	d := r.resync()
	if r.HeartbeatPeriod > 0 && r.HeartbeatPeriod < d {
		d = r.HeartbeatPeriod
	}
	return d
}

// heartbeatDue reports whether an unchanged condition must be rewritten to
// refresh lastHeartbeatTime. Always false when heartbeats are disabled.
func (r *NodeReconciler) heartbeatDue(cur *corev1.NodeCondition, now metav1.Time) bool {
	if r.HeartbeatPeriod <= 0 {
		return false
	}
	return now.Sub(cur.LastHeartbeatTime.Time) >= r.HeartbeatPeriod
}

func (r *NodeReconciler) now() metav1.Time {
	if r.Now != nil {
		return r.Now()
	}
	return metav1.Now()
}

func (r *NodeReconciler) getCSINode(ctx context.Context, name string) (*storagev1.CSINode, error) {
	csiNode := &storagev1.CSINode{}
	if err := r.Get(ctx, types.NamespacedName{Name: name}, csiNode); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("getting CSINode %s: %w", name, err)
	}
	return csiNode, nil
}

func (r *NodeReconciler) getDaemonSet(ctx context.Context, namespace, name string) (*appsv1.DaemonSet, error) {
	ds := &appsv1.DaemonSet{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, ds); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("getting DaemonSet %s/%s: %w", namespace, name, err)
	}
	return ds, nil
}

func (r *NodeReconciler) listPodsOnNode(ctx context.Context, nodeName string) ([]corev1.Pod, error) {
	pods := &corev1.PodList{}
	if err := r.List(ctx, pods, client.MatchingFields{PodNodeNameIndex: nodeName}); err != nil {
		return nil, fmt.Errorf("listing pods on node %s: %w", nodeName, err)
	}
	return pods.Items, nil
}

// patchConditions writes the desired conditions to node.status with a single
// strategic-merge patch. A condition is written only when its status, reason
// or message changed, or when its last heartbeat is older than the heartbeat
// period. Managed conditions that are no longer desired, for example after a
// node stops matching a check's selector, are removed in the same patch.
func (r *NodeReconciler) patchConditions(
	ctx context.Context,
	node *corev1.Node,
	desired []corev1.NodeCondition,
	managedTypes map[corev1.NodeConditionType]struct{},
) error {
	log := logf.FromContext(ctx)
	now := r.now()
	toWrite := make([]corev1.NodeCondition, 0, len(desired))
	desiredTypes := make(map[corev1.NodeConditionType]struct{}, len(desired))

	for _, d := range desired {
		desiredTypes[d.Type] = struct{}{}
		cur := findNodeCondition(node.Status.Conditions, d.Type)
		d.LastHeartbeatTime = now
		var cause string
		switch {
		case cur == nil:
			d.LastTransitionTime = now
			cause = metrics.CauseCreated
		case cur.Status != d.Status:
			d.LastTransitionTime = now
			cause = metrics.CauseTransition
			log.Info("node condition transition", "node", node.Name, "type", d.Type, "from", cur.Status, "to", d.Status, "reason", d.Reason)
			if r.Recorder != nil {
				r.Recorder.Eventf(node, nil, corev1.EventTypeNormal, "ReadinessConditionChanged", "Evaluate", "%s=%s (%s): %s", d.Type, d.Status, d.Reason, d.Message)
			}
		case cur.Reason != d.Reason || cur.Message != d.Message:
			d.LastTransitionTime = cur.LastTransitionTime
			cause = metrics.CauseDetail
		case r.heartbeatDue(cur, now):
			d.LastTransitionTime = cur.LastTransitionTime
			cause = metrics.CauseHeartbeat
		default:
			metrics.ConditionSkips.WithLabelValues(string(d.Type)).Inc()
			continue // unchanged; heartbeats disabled or still fresh
		}
		metrics.ConditionWrites.WithLabelValues(string(d.Type), cause).Inc()
		toWrite = append(toWrite, d)
	}

	toDelete := make([]corev1.NodeConditionType, 0)
	for conditionType := range managedTypes {
		if _, stillDesired := desiredTypes[conditionType]; stillDesired {
			continue
		}
		if findNodeCondition(node.Status.Conditions, conditionType) != nil {
			toDelete = append(toDelete, conditionType)
			metrics.ConditionWrites.WithLabelValues(string(conditionType), metrics.CauseRemoved).Inc()
		}
	}
	if len(toWrite) == 0 && len(toDelete) == 0 {
		return nil
	}

	conditionPatches := make([]any, 0, len(toWrite)+len(toDelete))
	for i := range toWrite {
		conditionPatches = append(conditionPatches, toWrite[i])
	}
	for _, conditionType := range toDelete {
		conditionPatches = append(conditionPatches, map[string]any{
			"type":   conditionType,
			"$patch": "delete",
		})
	}

	patch := map[string]any{
		"status": map[string]any{
			"conditions": conditionPatches,
		},
	}
	data, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	if err := r.Status().Patch(ctx, node, client.RawPatch(types.StrategicMergePatchType, data)); err != nil {
		metrics.NodeStatusPatches.WithLabelValues(patchResult(err)).Inc()
		return fmt.Errorf("patching conditions on node %s: %w", node.Name, err)
	}
	metrics.NodeStatusPatches.WithLabelValues(metrics.ResultSuccess).Inc()
	return nil
}

// patchResult classifies a patch error for metrics. Conflicts (409) and
// throttling (429) are expected on busy clusters and are retried by the
// workqueue with backoff; anything else is an error.
func patchResult(err error) string {
	switch {
	case apierrors.IsConflict(err), apierrors.IsInvalid(err):
		// JSON patch "test" failures surface as 422 Invalid; both mean "stale read".
		return metrics.ResultConflict
	case apierrors.IsTooManyRequests(err):
		return metrics.ResultTooManyRequests
	default:
		return metrics.ResultError
	}
}

// removeTaints removes the given taints from node.spec.taints with a JSON
// patch that first tests the current taint list, so a concurrent change by
// another controller (e.g. Karpenter re-adding a startup taint) makes the
// patch fail and the reconcile retry with fresh state.
func (r *NodeReconciler) removeTaints(ctx context.Context, node *corev1.Node, refs []readinessv1alpha1.TaintReference) error {
	if len(refs) == 0 {
		return nil
	}
	var kept []corev1.Taint
	removed := 0
	for _, t := range node.Spec.Taints {
		drop := false
		for _, ref := range refs {
			if t.Key == ref.Key && t.Effect == ref.Effect {
				drop = true
				break
			}
		}
		if drop {
			removed++
			continue
		}
		kept = append(kept, t)
	}
	if removed == 0 {
		return nil
	}
	if kept == nil {
		kept = []corev1.Taint{}
	}
	ops := []map[string]any{
		{"op": "test", "path": "/spec/taints", "value": node.Spec.Taints},
		{"op": "replace", "path": "/spec/taints", "value": kept},
	}
	data, err := json.Marshal(ops)
	if err != nil {
		return err
	}
	if err := r.Patch(ctx, node, client.RawPatch(types.JSONPatchType, data)); err != nil {
		result := metrics.ResultError
		if patchResult(err) == metrics.ResultConflict {
			result = metrics.ResultStale
		}
		metrics.TaintRemovals.WithLabelValues(result).Inc()
		return fmt.Errorf("removing taints from node %s: %w", node.Name, err)
	}
	metrics.TaintRemovals.WithLabelValues(metrics.ResultSuccess).Inc()
	logf.FromContext(ctx).Info("removed startup taint(s)", "node", node.Name, "count", removed)
	if r.Recorder != nil {
		r.Recorder.Eventf(node, nil, corev1.EventTypeNormal, "StartupTaintRemoved", "RemoveTaint", "removed %d readiness taint(s) after checks were satisfied", removed)
	}
	return nil
}

func findNodeCondition(conds []corev1.NodeCondition, t corev1.NodeConditionType) *corev1.NodeCondition {
	for i := range conds {
		if conds[i].Type == t {
			return &conds[i]
		}
	}
	return nil
}

func nodeMatchesSelector(node *corev1.Node, sel *metav1.LabelSelector) (bool, error) {
	if sel == nil {
		return true, nil
	}
	s, err := metav1.LabelSelectorAsSelector(sel)
	if err != nil {
		return false, err
	}
	return s.Matches(labels.Set(node.Labels)), nil
}

func (r *NodeReconciler) requestsForSelector(ctx context.Context, selector *metav1.LabelSelector) []reconcile.Request {
	nodes := &corev1.NodeList{}
	var listOpts []client.ListOption
	if selector != nil {
		sel, err := metav1.LabelSelectorAsSelector(selector)
		if err != nil {
			logf.FromContext(ctx).Error(err, "invalid nodeSelector while mapping event")
			return nil
		}
		listOpts = append(listOpts, client.MatchingLabelsSelector{Selector: sel})
	}
	if err := r.List(ctx, nodes, listOpts...); err != nil {
		logf.FromContext(ctx).Error(err, "listing nodes while mapping event")
		return nil
	}
	requests := make([]reconcile.Request, 0, len(nodes.Items))
	for i := range nodes.Items {
		requests = append(requests, reconcile.Request{
			NamespacedName: types.NamespacedName{Name: nodes.Items[i].Name},
		})
	}
	return requests
}

func (r *NodeReconciler) requestsForCheck(ctx context.Context, object client.Object) []reconcile.Request {
	check, ok := object.(*readinessv1alpha1.NodeReadinessCheck)
	if !ok {
		return nil
	}
	return r.requestsForSelector(ctx, check.Spec.NodeSelector)
}

func (r *NodeReconciler) requestsForDaemonSet(ctx context.Context, object client.Object) []reconcile.Request {
	ds, ok := object.(*appsv1.DaemonSet)
	if !ok {
		return nil
	}
	checks := &readinessv1alpha1.NodeReadinessCheckList{}
	if err := r.List(ctx, checks); err != nil {
		logf.FromContext(ctx).Error(err, "listing NodeReadinessChecks while mapping DaemonSet", "daemonSet", client.ObjectKeyFromObject(ds))
		return nil
	}
	unique := make(map[reconcile.Request]struct{})
	for i := range checks.Items {
		check := &checks.Items[i]
		if !check.DeletionTimestamp.IsZero() || check.Spec.DaemonSet == nil {
			continue
		}
		if check.Spec.DaemonSet.Namespace != ds.Namespace || check.Spec.DaemonSet.Name != ds.Name {
			continue
		}
		for _, request := range r.requestsForSelector(ctx, check.Spec.NodeSelector) {
			unique[request] = struct{}{}
		}
	}
	requests := make([]reconcile.Request, 0, len(unique))
	for request := range unique {
		requests = append(requests, request)
	}
	return requests
}

func enqueueUniqueRequests(
	queue workqueue.TypedRateLimitingInterface[reconcile.Request],
	requestGroups ...[]reconcile.Request,
) {
	unique := make(map[reconcile.Request]struct{})
	for _, requests := range requestGroups {
		for _, request := range requests {
			unique[request] = struct{}{}
		}
	}
	for request := range unique {
		queue.Add(request)
	}
}

func (r *NodeReconciler) checkEventHandler() handler.EventHandler {
	return handler.Funcs{
		CreateFunc: func(ctx context.Context, e event.CreateEvent, queue workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			enqueueUniqueRequests(queue, r.requestsForCheck(ctx, e.Object))
		},
		UpdateFunc: func(ctx context.Context, e event.UpdateEvent, queue workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			enqueueUniqueRequests(queue,
				r.requestsForCheck(ctx, e.ObjectOld),
				r.requestsForCheck(ctx, e.ObjectNew),
			)
		},
		DeleteFunc: func(ctx context.Context, e event.DeleteEvent, queue workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			enqueueUniqueRequests(queue, r.requestsForCheck(ctx, e.Object))
		},
		GenericFunc: func(ctx context.Context, e event.GenericEvent, queue workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			enqueueUniqueRequests(queue, r.requestsForCheck(ctx, e.Object))
		},
	}
}

// SetupWithManager wires the reconciler to Node events plus the secondary
// resources that change a node's readiness.
func (r *NodeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &corev1.Pod{}, PodNodeNameIndex,
		func(o client.Object) []string {
			p := o.(*corev1.Pod)
			if p.Spec.NodeName == "" {
				return nil
			}
			return []string{p.Spec.NodeName}
		}); err != nil {
		return err
	}
	workers := max(r.MaxConcurrentReconciles, 1)
	return ctrl.NewControllerManagedBy(mgr).
		Named("node").
		WithOptions(controller.Options{MaxConcurrentReconciles: workers}).
		For(&corev1.Node{}, builder.WithPredicates(nodeSpecOrLabelsChanged())).
		Watches(&storagev1.CSINode{}, handler.EnqueueRequestsFromMapFunc(
			func(_ context.Context, o client.Object) []reconcile.Request {
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: o.GetName()}}}
			})).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(
			func(_ context.Context, o client.Object) []reconcile.Request {
				p := o.(*corev1.Pod)
				if p.Spec.NodeName == "" || metav1.GetControllerOf(p) == nil || metav1.GetControllerOf(p).Kind != "DaemonSet" {
					return nil
				}
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: p.Spec.NodeName}}}
			}), builder.WithPredicates(podReadinessChanged())).
		Watches(&appsv1.DaemonSet{}, handler.EnqueueRequestsFromMapFunc(r.requestsForDaemonSet), builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&readinessv1alpha1.NodeReadinessCheck{}, r.checkEventHandler(), builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}

// nodeSpecOrLabelsChanged ignores the frequent node status heartbeats; our
// own condition writes and kubelet heartbeats would otherwise re-trigger
// every node several times a minute.
func nodeSpecOrLabelsChanged() predicate.Funcs {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldN, ok1 := e.ObjectOld.(*corev1.Node)
			newN, ok2 := e.ObjectNew.(*corev1.Node)
			if !ok1 || !ok2 {
				return true
			}
			return oldN.Generation != newN.Generation ||
				!labels.Equals(oldN.Labels, newN.Labels) ||
				!taintsEqual(oldN.Spec.Taints, newN.Spec.Taints)
		},
	}
}

// podReadinessChanged passes pod updates only when readiness, phase or
// deletion state changed.
func podReadinessChanged() predicate.Funcs {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldP, ok1 := e.ObjectOld.(*corev1.Pod)
			newP, ok2 := e.ObjectNew.(*corev1.Pod)
			if !ok1 || !ok2 {
				return true
			}
			return readiness.IsPodReady(oldP) != readiness.IsPodReady(newP) ||
				oldP.Status.Phase != newP.Status.Phase ||
				(oldP.DeletionTimestamp == nil) != (newP.DeletionTimestamp == nil) ||
				oldP.Spec.NodeName != newP.Spec.NodeName
		},
	}
}

func taintsEqual(a, b []corev1.Taint) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Key != b[i].Key || a[i].Effect != b[i].Effect || a[i].Value != b[i].Value {
			return false
		}
	}
	return true
}
