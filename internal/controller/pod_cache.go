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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
)

// DaemonSetPodTemplateGenerationLabel is set by the DaemonSet controller on
// every pod it creates. Caching only pods carrying it keeps the informer
// bounded by the number of DaemonSet pods rather than all pods in the cluster.
// A DaemonSet pod that somehow lacks the label is invisible to this controller
// and the check stays False, which is the fail-closed direction.
const DaemonSetPodTemplateGenerationLabel = "pod-template-generation"

// PodCacheByObject returns the informer configuration for Pods: list/watch
// only DaemonSet-created pods and strip them with StripPodForReadiness.
func PodCacheByObject() cache.ByObject {
	req, err := labels.NewRequirement(DaemonSetPodTemplateGenerationLabel, selection.Exists, nil)
	utilruntime.Must(err)
	return cache.ByObject{
		Label:     labels.NewSelector().Add(*req),
		Transform: StripPodForReadiness,
	}
}

// StripPodForReadiness is a cache transform that keeps only the Pod fields the
// readiness evaluation reads: identity, controller owner, deletion state,
// spec.nodeName (the field index key), phase and conditions. Everything else
// (containers, volumes, env, container statuses, annotations) is dropped
// before the object enters the informer store.
func StripPodForReadiness(obj any) (any, error) {
	pod, ok := obj.(*corev1.Pod)
	if !ok {
		return obj, nil
	}
	stripped := &corev1.Pod{
		TypeMeta: pod.TypeMeta,
		ObjectMeta: metav1.ObjectMeta{
			Name:              pod.Name,
			Namespace:         pod.Namespace,
			UID:               pod.UID,
			ResourceVersion:   pod.ResourceVersion,
			Generation:        pod.Generation,
			Labels:            pod.Labels,
			OwnerReferences:   pod.OwnerReferences,
			DeletionTimestamp: pod.DeletionTimestamp,
			Finalizers:        pod.Finalizers,
		},
		Spec: corev1.PodSpec{
			NodeName: pod.Spec.NodeName,
		},
		Status: corev1.PodStatus{
			Phase:      pod.Status.Phase,
			Conditions: pod.Status.Conditions,
		},
	}
	return stripped, nil
}
