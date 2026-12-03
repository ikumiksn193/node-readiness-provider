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

package readiness

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	readinessv1alpha1 "github.com/node-readiness-provider/node-readiness-provider/api/v1alpha1"
)

const ebsDriver = "ebs.csi.aws.com"

func TestEvaluateCSIDriver(t *testing.T) {
	csiNode := &storagev1.CSINode{
		Spec: storagev1.CSINodeSpec{Drivers: []storagev1.CSINodeDriver{
			{Name: ebsDriver},
		}},
	}
	tests := []struct {
		name       string
		csiNode    *storagev1.CSINode
		driver     string
		wantStatus corev1.ConditionStatus
		wantReason string
	}{
		{"registered", csiNode, ebsDriver, corev1.ConditionTrue, readinessv1alpha1.ReasonCSIDriverRegistered},
		{"other driver only", csiNode, "secrets-store.csi.k8s.io", corev1.ConditionFalse, readinessv1alpha1.ReasonCSIDriverNotRegistered},
		{"no CSINode yet", nil, ebsDriver, corev1.ConditionFalse, readinessv1alpha1.ReasonCSIDriverNotRegistered},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateCSIDriver(tc.csiNode, tc.driver)
			if got.Status != tc.wantStatus || got.Reason != tc.wantReason {
				t.Fatalf("got %+v, want status=%s reason=%s", got, tc.wantStatus, tc.wantReason)
			}
		})
	}
}

func newDS(uid types.UID, nodeSelector map[string]string) *appsv1.DaemonSet {
	return &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "agent", UID: uid},
		Spec: appsv1.DaemonSetSpec{Template: corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{NodeSelector: nodeSelector},
		}},
	}
}

func newDSPod(name string, ds *appsv1.DaemonSet, ready bool, deleting bool) corev1.Pod {
	p := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ds.Namespace, Name: name,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "DaemonSet", Name: ds.Name, UID: ds.UID, Controller: new(true),
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: status}}
	if deleting {
		now := metav1.Now()
		p.DeletionTimestamp = &now
	}
	return p
}

func TestEvaluateDaemonSet(t *testing.T) {
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"role": "worker"}}}
	ds := newDS("ds-uid", nil)
	gpuDS := newDS("gpu-uid", map[string]string{"accelerator": "gpu"})
	otherDS := newDS("other-uid", nil)

	tests := []struct {
		name       string
		ds         *appsv1.DaemonSet
		pods       []corev1.Pod
		wantStatus corev1.ConditionStatus
		wantReason string
	}{
		{"missing DaemonSet", nil, nil, corev1.ConditionFalse, readinessv1alpha1.ReasonDaemonSetNotFound},
		{"no pod scheduled", ds, nil, corev1.ConditionFalse, readinessv1alpha1.ReasonDaemonSetPodNotFound},
		{"pod of another DaemonSet only", ds, []corev1.Pod{newDSPod("x", otherDS, true, false)}, corev1.ConditionFalse, readinessv1alpha1.ReasonDaemonSetPodNotFound},
		{"pod not ready", ds, []corev1.Pod{newDSPod("a", ds, false, false)}, corev1.ConditionFalse, readinessv1alpha1.ReasonDaemonSetPodNotReady},
		{"pod ready", ds, []corev1.Pod{newDSPod("a", ds, true, false)}, corev1.ConditionTrue, readinessv1alpha1.ReasonDaemonSetPodReady},
		{"terminating ready pod is ignored", ds, []corev1.Pod{newDSPod("a", ds, true, true)}, corev1.ConditionFalse, readinessv1alpha1.ReasonDaemonSetPodNotFound},
		{"rollout: one ready one not", ds, []corev1.Pod{newDSPod("old", ds, false, false), newDSPod("new", ds, true, false)}, corev1.ConditionTrue, readinessv1alpha1.ReasonDaemonSetPodReady},
		{"DaemonSet does not target node", gpuDS, nil, corev1.ConditionTrue, readinessv1alpha1.ReasonDaemonSetNotTargetingNode},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateDaemonSet(tc.ds, node, tc.pods, "")
			if got.Status != tc.wantStatus || got.Reason != tc.wantReason {
				t.Fatalf("got %+v, want status=%s reason=%s", got, tc.wantStatus, tc.wantReason)
			}
		})
	}
}

func TestEvaluateDaemonSet_NotTargetedUnsatisfied(t *testing.T) {
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"role": "worker"}}}
	gpuDS := newDS("gpu-uid", map[string]string{"accelerator": "gpu"})
	got := EvaluateDaemonSet(gpuDS, node, nil, readinessv1alpha1.NotTargetedUnsatisfied)
	if got.Status != corev1.ConditionFalse || got.Reason != readinessv1alpha1.ReasonDaemonSetNotTargetingNode {
		t.Fatalf("got %+v, want False/DaemonSetNotTargetingNode", got)
	}
	if got := EvaluateDaemonSet(gpuDS, node, nil, readinessv1alpha1.NotTargetedSatisfied); got.Status != corev1.ConditionTrue {
		t.Fatalf("explicit Satisfied: got %+v", got)
	}
}

func TestDaemonSetTargetsNode_RequiredAffinity(t *testing.T) {
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"kubernetes.io/os": "linux"}}}
	ds := newDS("u", nil)
	ds.Spec.Template.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
			MatchExpressions: []corev1.NodeSelectorRequirement{{Key: "kubernetes.io/os", Operator: corev1.NodeSelectorOpIn, Values: []string{"windows"}}},
		}}},
	}}
	ok, err := DaemonSetTargetsNode(ds, node)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("windows-only DaemonSet should not target a linux node")
	}
}
