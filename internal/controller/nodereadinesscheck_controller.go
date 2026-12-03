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
	"slices"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sync/errgroup"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	readinessv1alpha1 "github.com/node-readiness-provider/node-readiness-provider/api/v1alpha1"
	"github.com/node-readiness-provider/node-readiness-provider/internal/metrics"
)

// maxUnsatisfiedNodesListed caps status.unsatisfiedNodes.
const maxUnsatisfiedNodesListed = 20

// Finalizer guards deletion so the managed Node condition is removed from
// every node before the NodeReadinessCheck disappears.
const Finalizer = "readiness.node-readiness-provider.github.io/cleanup-node-conditions"

// finalizeConcurrency bounds parallel nodes/status patches during finalizer
// cleanup. API Priority and Fairness takes care of server-side throttling.
const finalizeConcurrency = 32

// statusResyncPeriod is how often the per-check summary is recomputed when no
// spec change happens. Node condition changes are not watched here on purpose:
// on large clusters they arrive several times a minute per node.
const statusResyncPeriod = 30 * time.Second

// NodeReadinessCheckReconciler maintains NodeReadinessCheck.status: a summary
// of how many selected nodes currently satisfy the check, and an Accepted
// condition that surfaces configuration problems (e.g. missing DaemonSet).
type NodeReadinessCheckReconciler struct {
	client.Client
}

// +kubebuilder:rbac:groups=readiness.node-readiness-provider.github.io,resources=nodereadinesschecks,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=readiness.node-readiness-provider.github.io,resources=nodereadinesschecks/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=readiness.node-readiness-provider.github.io,resources=nodereadinesschecks/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=nodes/status,verbs=patch
// +kubebuilder:rbac:groups=apps,resources=daemonsets,verbs=get;list;watch

// Reconcile recomputes the status summary for one NodeReadinessCheck.
func (r *NodeReadinessCheckReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	check := &readinessv1alpha1.NodeReadinessCheck{}
	if err := r.Get(ctx, req.NamespacedName, check); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !check.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, check)
	}
	if !controllerutil.ContainsFinalizer(check, Finalizer) {
		orig := check.DeepCopy()
		controllerutil.AddFinalizer(check, Finalizer)
		if err := r.Patch(ctx, check, client.MergeFrom(orig)); err != nil {
			return ctrl.Result{}, fmt.Errorf("adding finalizer to %s: %w", check.Name, err)
		}
	}

	accepted := metav1.Condition{
		Type:               readinessv1alpha1.ConditionTypeAccepted,
		Status:             metav1.ConditionTrue,
		Reason:             "Evaluating",
		Message:            "check is being evaluated on selected nodes",
		ObservedGeneration: check.Generation,
	}
	if ds := check.Spec.DaemonSet; ds != nil {
		err := r.Get(ctx, types.NamespacedName{Namespace: ds.Namespace, Name: ds.Name}, &appsv1.DaemonSet{})
		switch {
		case apierrors.IsNotFound(err):
			accepted.Status = metav1.ConditionFalse
			accepted.Reason = readinessv1alpha1.ReasonDaemonSetNotFound
			accepted.Message = fmt.Sprintf("DaemonSet %s/%s does not exist; all selected nodes report False", ds.Namespace, ds.Name)
		case err != nil:
			return ctrl.Result{}, fmt.Errorf("getting DaemonSet %s/%s: %w", ds.Namespace, ds.Name, err)
		}
	}

	allChecks := &readinessv1alpha1.NodeReadinessCheckList{}
	if err := r.List(ctx, allChecks); err != nil {
		return ctrl.Result{}, fmt.Errorf("listing NodeReadinessChecks for condition ownership: %w", err)
	}
	var conflictingChecks []string
	for i := range allChecks.Items {
		if allChecks.Items[i].DeletionTimestamp.IsZero() && allChecks.Items[i].Spec.ConditionType == check.Spec.ConditionType {
			conflictingChecks = append(conflictingChecks, allChecks.Items[i].Name)
		}
	}
	if len(conflictingChecks) > 1 {
		slices.Sort(conflictingChecks)
		accepted.Status = metav1.ConditionFalse
		accepted.Reason = readinessv1alpha1.ReasonConditionTypeConflict
		accepted.Message = fmt.Sprintf("condition type %q is declared by multiple NodeReadinessChecks: %v", check.Spec.ConditionType, conflictingChecks)
	}

	nodes := &corev1.NodeList{}
	var listOpts []client.ListOption
	if check.Spec.NodeSelector != nil {
		sel, err := metav1.LabelSelectorAsSelector(check.Spec.NodeSelector)
		if err != nil {
			accepted.Status = metav1.ConditionFalse
			accepted.Reason = "InvalidNodeSelector"
			accepted.Message = err.Error()
		} else {
			listOpts = append(listOpts, client.MatchingLabelsSelector{Selector: sel})
		}
	}
	if accepted.Reason != "InvalidNodeSelector" {
		if err := r.List(ctx, nodes, listOpts...); err != nil {
			return ctrl.Result{}, fmt.Errorf("listing nodes: %w", err)
		}
	}

	var satisfied int32
	var unsatisfied []string
	condType := corev1.NodeConditionType(check.Spec.ConditionType)
	for i := range nodes.Items {
		c := findNodeCondition(nodes.Items[i].Status.Conditions, condType)
		if c != nil && c.Status == corev1.ConditionTrue {
			satisfied++
			continue
		}
		unsatisfied = append(unsatisfied, nodes.Items[i].Name)
	}
	slices.Sort(unsatisfied)
	if len(unsatisfied) > maxUnsatisfiedNodesListed {
		unsatisfied = unsatisfied[:maxUnsatisfiedNodesListed]
	}

	newStatus := check.Status.DeepCopy()
	newStatus.ObservedGeneration = check.Generation
	newStatus.MatchingNodes = int32(len(nodes.Items)) //nolint:gosec // node count fits int32
	newStatus.SatisfiedNodes = satisfied
	newStatus.UnsatisfiedNodes = unsatisfied
	meta.SetStatusCondition(&newStatus.Conditions, accepted)

	metrics.CheckNodes.WithLabelValues(check.Name, check.Spec.ConditionType, "satisfied").Set(float64(satisfied))
	metrics.CheckNodes.WithLabelValues(check.Name, check.Spec.ConditionType, "unsatisfied").Set(float64(len(nodes.Items) - int(satisfied)))
	acceptedValue := 0.0
	if accepted.Status == metav1.ConditionTrue {
		acceptedValue = 1
	}
	metrics.CheckAccepted.WithLabelValues(check.Name, check.Spec.ConditionType).Set(acceptedValue)

	if !statusEqual(&check.Status, newStatus) {
		orig := check.DeepCopy()
		check.Status = *newStatus
		if err := r.Status().Patch(ctx, check, client.MergeFrom(orig)); err != nil {
			return ctrl.Result{}, fmt.Errorf("patching status of %s: %w", check.Name, err)
		}
		log.V(1).Info("status updated", "check", check.Name, "matching", newStatus.MatchingNodes, "satisfied", newStatus.SatisfiedNodes)
	}
	return ctrl.Result{RequeueAfter: statusResyncPeriod}, nil
}

// finalize removes the check's condition from every node that carries it,
// then drops the finalizer. Nodes are not filtered by nodeSelector on purpose:
// the selector may have changed since the condition was written.
func (r *NodeReadinessCheckReconciler) finalize(ctx context.Context, check *readinessv1alpha1.NodeReadinessCheck) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(check, Finalizer) {
		return ctrl.Result{}, nil
	}
	condType := corev1.NodeConditionType(check.Spec.ConditionType)

	// When another live check declares the same conditionType, deleting this
	// one resolves a duplicate-owner conflict and the survivor takes over the
	// condition. Removing it here would flicker it (delete + recreate with a
	// fresh lastTransitionTime), which downstream taint controllers act on.
	allChecks := &readinessv1alpha1.NodeReadinessCheckList{}
	if err := r.List(ctx, allChecks); err != nil {
		return ctrl.Result{}, fmt.Errorf("listing NodeReadinessChecks for cleanup ownership: %w", err)
	}
	for i := range allChecks.Items {
		other := &allChecks.Items[i]
		if other.UID != check.UID && other.DeletionTimestamp.IsZero() && other.Spec.ConditionType == check.Spec.ConditionType {
			logf.FromContext(ctx).Info("leaving node conditions in place: conditionType is taken over by another check",
				"check", check.Name, "conditionType", condType, "survivor", other.Name)
			return r.releaseFinalizer(ctx, check)
		}
	}

	nodes := &corev1.NodeList{}
	if err := r.List(ctx, nodes); err != nil {
		return ctrl.Result{}, fmt.Errorf("listing nodes for cleanup: %w", err)
	}
	// Strategic merge patch directive that deletes the list element with this merge key.
	data, err := json.Marshal(map[string]any{
		"status": map[string]any{
			"conditions": []map[string]any{{"type": condType, "$patch": "delete"}},
		},
	})
	if err != nil {
		return ctrl.Result{}, err
	}
	// Patch nodes concurrently: on large clusters a serial pass would block
	// this controller's single worker for minutes.
	var removed atomic.Int32
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(finalizeConcurrency)
	for i := range nodes.Items {
		node := &nodes.Items[i]
		if findNodeCondition(node.Status.Conditions, condType) == nil {
			continue
		}
		group.Go(func() error {
			if err := r.Status().Patch(groupCtx, node, client.RawPatch(types.StrategicMergePatchType, data)); err != nil {
				return fmt.Errorf("removing condition %s from node %s: %w", condType, node.Name, err)
			}
			removed.Add(1)
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return ctrl.Result{}, err
	}
	logf.FromContext(ctx).Info("removed condition from nodes before deletion", "check", check.Name, "conditionType", condType, "nodes", removed.Load())

	return r.releaseFinalizer(ctx, check)
}

// releaseFinalizer clears the check's metrics and drops the cleanup finalizer.
func (r *NodeReadinessCheckReconciler) releaseFinalizer(ctx context.Context, check *readinessv1alpha1.NodeReadinessCheck) (ctrl.Result, error) {
	metrics.CheckNodes.DeletePartialMatch(prometheus.Labels{"check": check.Name})
	metrics.CheckAccepted.DeletePartialMatch(prometheus.Labels{"check": check.Name})

	orig := check.DeepCopy()
	controllerutil.RemoveFinalizer(check, Finalizer)
	if err := r.Patch(ctx, check, client.MergeFrom(orig)); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(fmt.Errorf("removing finalizer from %s: %w", check.Name, err))
	}
	return ctrl.Result{}, nil
}

func statusEqual(a, b *readinessv1alpha1.NodeReadinessCheckStatus) bool {
	if a.ObservedGeneration != b.ObservedGeneration || a.MatchingNodes != b.MatchingNodes || a.SatisfiedNodes != b.SatisfiedNodes {
		return false
	}
	if len(a.UnsatisfiedNodes) != len(b.UnsatisfiedNodes) {
		return false
	}
	for i := range a.UnsatisfiedNodes {
		if a.UnsatisfiedNodes[i] != b.UnsatisfiedNodes[i] {
			return false
		}
	}
	ca := meta.FindStatusCondition(a.Conditions, readinessv1alpha1.ConditionTypeAccepted)
	cb := meta.FindStatusCondition(b.Conditions, readinessv1alpha1.ConditionTypeAccepted)
	if (ca == nil) != (cb == nil) {
		return false
	}
	if ca != nil && (ca.Status != cb.Status || ca.Reason != cb.Reason || ca.Message != cb.Message || ca.ObservedGeneration != cb.ObservedGeneration) {
		return false
	}
	return true
}

// SetupWithManager sets up the controller with the Manager.
func (r *NodeReadinessCheckReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&readinessv1alpha1.NodeReadinessCheck{}).
		Named("nodereadinesscheck").
		Complete(r)
}
