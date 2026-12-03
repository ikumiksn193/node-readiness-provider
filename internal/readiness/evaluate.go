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

// Package readiness holds the pure evaluation logic that turns cluster state
// (CSINode, DaemonSet, Pods) into a Node condition result. It has no
// dependency on controller-runtime so it can be unit-tested directly.
package readiness

import (
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"

	readinessv1alpha1 "github.com/node-readiness-provider/node-readiness-provider/api/v1alpha1"
)

// Result is the outcome of evaluating one check against one node.
type Result struct {
	Status  corev1.ConditionStatus
	Reason  string
	Message string
}

// Satisfied reports whether the result means the node meets the check.
func (r Result) Satisfied() bool { return r.Status == corev1.ConditionTrue }

// EvaluateCSIDriver returns True when driver is listed in csiNode.spec.drivers.
// csiNode may be nil when the kubelet has not created the object yet.
func EvaluateCSIDriver(csiNode *storagev1.CSINode, driver string) Result {
	if csiNode == nil {
		return Result{
			Status:  corev1.ConditionFalse,
			Reason:  readinessv1alpha1.ReasonCSIDriverNotRegistered,
			Message: fmt.Sprintf("CSINode object does not exist yet; driver %q is not registered", driver),
		}
	}
	for _, d := range csiNode.Spec.Drivers {
		if d.Name == driver {
			return Result{
				Status:  corev1.ConditionTrue,
				Reason:  readinessv1alpha1.ReasonCSIDriverRegistered,
				Message: fmt.Sprintf("CSI driver %q is registered with the kubelet", driver),
			}
		}
	}
	return Result{
		Status:  corev1.ConditionFalse,
		Reason:  readinessv1alpha1.ReasonCSIDriverNotRegistered,
		Message: fmt.Sprintf("CSI driver %q is not in CSINode.spec.drivers (%d drivers registered)", driver, len(csiNode.Spec.Drivers)),
	}
}

// EvaluateDaemonSet returns True when a pod owned by ds is Ready on node.
// pods must be the pods scheduled to node (any namespace); pods not owned by
// ds are ignored. ds may be nil when the DaemonSet does not exist.
// notTargeted decides the result for nodes the DaemonSet does not target; the
// empty value behaves as NotTargetedSatisfied.
func EvaluateDaemonSet(ds *appsv1.DaemonSet, node *corev1.Node, pods []corev1.Pod, notTargeted readinessv1alpha1.NotTargetedPolicy) Result {
	if ds == nil {
		return Result{
			Status:  corev1.ConditionFalse,
			Reason:  readinessv1alpha1.ReasonDaemonSetNotFound,
			Message: "referenced DaemonSet does not exist",
		}
	}
	ref := fmt.Sprintf("%s/%s", ds.Namespace, ds.Name)

	targets, err := DaemonSetTargetsNode(ds, node)
	if err != nil {
		return Result{
			Status:  corev1.ConditionFalse,
			Reason:  readinessv1alpha1.ReasonDaemonSetNotTargetingNode,
			Message: fmt.Sprintf("cannot evaluate node affinity of DaemonSet %s: %v", ref, err),
		}
	}
	if !targets {
		if notTargeted == readinessv1alpha1.NotTargetedUnsatisfied {
			return Result{
				Status:  corev1.ConditionFalse,
				Reason:  readinessv1alpha1.ReasonDaemonSetNotTargetingNode,
				Message: fmt.Sprintf("DaemonSet %s does not target this node and onNodeNotTargeted=Unsatisfied", ref),
			}
		}
		return Result{
			Status:  corev1.ConditionTrue,
			Reason:  readinessv1alpha1.ReasonDaemonSetNotTargetingNode,
			Message: fmt.Sprintf("DaemonSet %s does not target this node; nothing to wait for", ref),
		}
	}

	var found *corev1.Pod
	for i := range pods {
		p := &pods[i]
		if !PodOwnedBy(p, ds) {
			continue
		}
		if p.DeletionTimestamp != nil {
			continue
		}
		// Prefer a Ready pod when several exist (e.g. during a rollout).
		if IsPodReady(p) {
			return Result{
				Status:  corev1.ConditionTrue,
				Reason:  readinessv1alpha1.ReasonDaemonSetPodReady,
				Message: fmt.Sprintf("pod %s/%s of DaemonSet %s is Ready", p.Namespace, p.Name, ref),
			}
		}
		if found == nil {
			found = p
		}
	}
	if found == nil {
		return Result{
			Status:  corev1.ConditionFalse,
			Reason:  readinessv1alpha1.ReasonDaemonSetPodNotFound,
			Message: fmt.Sprintf("no pod of DaemonSet %s is scheduled to this node", ref),
		}
	}
	return Result{
		Status:  corev1.ConditionFalse,
		Reason:  readinessv1alpha1.ReasonDaemonSetPodNotReady,
		Message: fmt.Sprintf("pod %s/%s of DaemonSet %s is %s and not Ready", found.Namespace, found.Name, ref, found.Status.Phase),
	}
}

// DaemonSetTargetsNode reports whether the DaemonSet controller would create a
// pod for node, based on the pod template's nodeSelector and required node
// affinity. Taints and tolerations are intentionally not considered: a
// DaemonSet that does not tolerate the startup taint is a misconfiguration the
// condition should surface, not hide.
func DaemonSetTargetsNode(ds *appsv1.DaemonSet, node *corev1.Node) (bool, error) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Labels: ds.Spec.Template.Labels},
		Spec:       *ds.Spec.Template.Spec.DeepCopy(),
	}
	return nodeaffinity.GetRequiredNodeAffinity(pod).Match(node)
}

// PodOwnedBy reports whether pod has ds as its controller owner.
func PodOwnedBy(pod *corev1.Pod, ds *appsv1.DaemonSet) bool {
	if pod.Namespace != ds.Namespace {
		return false
	}
	ref := metav1.GetControllerOf(pod)
	if ref == nil || ref.Kind != "DaemonSet" {
		return false
	}
	if ds.UID != "" && ref.UID != "" {
		return ref.UID == ds.UID
	}
	return ref.Name == ds.Name
}

// IsPodReady reports whether the pod's Ready condition is True.
func IsPodReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}
