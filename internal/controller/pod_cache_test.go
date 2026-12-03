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
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/node-readiness-provider/node-readiness-provider/internal/readiness"
)

func TestStripPodForReadinessKeepsEvaluationInputs(t *testing.T) {
	now := metav1.Now()
	ds := &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "agent", UID: "ds-uid"}}
	full := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "kube-system", Name: "agent-abc", UID: "pod-uid", ResourceVersion: "42",
			Labels:      map[string]string{DaemonSetPodTemplateGenerationLabel: "3"},
			Annotations: map[string]string{"big": "payload"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: appsAPIVersion, Kind: daemonSetKind, Name: ds.Name, UID: ds.UID, Controller: new(true),
			}},
			DeletionTimestamp: &now,
		},
		Spec: corev1.PodSpec{
			NodeName:   "n1",
			Containers: []corev1.Container{{Name: "c", Image: "agent:1", Env: []corev1.EnvVar{{Name: "X", Value: "y"}}}},
			Volumes:    []corev1.Volume{{Name: "v"}},
		},
		Status: corev1.PodStatus{
			Phase:             corev1.PodRunning,
			Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "c", Ready: true}},
			PodIP:             "10.0.0.1",
		},
	}

	out, err := StripPodForReadiness(full.DeepCopy())
	if err != nil {
		t.Fatal(err)
	}
	pod := out.(*corev1.Pod)

	if pod.Spec.NodeName != "n1" {
		t.Fatalf("nodeName lost: %+v", pod.Spec)
	}
	if !readiness.PodOwnedBy(pod, ds) {
		t.Fatal("owner reference lost")
	}
	if !readiness.IsPodReady(pod) {
		t.Fatal("Ready condition lost")
	}
	if pod.DeletionTimestamp == nil {
		t.Fatal("deletionTimestamp lost")
	}
	if pod.Status.Phase != corev1.PodRunning || pod.ResourceVersion != "42" || pod.UID != "pod-uid" {
		t.Fatalf("identity/phase lost: %+v", pod)
	}
	if len(pod.Spec.Containers) != 0 || len(pod.Spec.Volumes) != 0 || len(pod.Status.ContainerStatuses) != 0 ||
		pod.Status.PodIP != "" || len(pod.Annotations) != 0 {
		t.Fatalf("heavy fields not stripped: %+v", pod)
	}
}

func TestStripPodForReadinessPassesThroughOtherTypes(t *testing.T) {
	in := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n"}}
	out, err := StripPodForReadiness(in)
	if err != nil || out != in {
		t.Fatalf("expected passthrough, got %v %v", out, err)
	}
}
