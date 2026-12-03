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

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// CSIDriverCheck declares that a CSI driver must be registered with the
// kubelet on the node, i.e. it must appear in CSINode.spec.drivers.
type CSIDriverCheck struct {
	// name is the CSI driver name as it appears in CSINode.spec.drivers[].name,
	// for example "ebs.csi.aws.com" or "secrets-store.csi.k8s.io".
	//
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`
}

// DaemonSetCheck declares that the pod of a DaemonSet must be Ready on the node.
type DaemonSetCheck struct {
	// namespace of the DaemonSet.
	//
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Namespace string `json:"namespace"`

	// name of the DaemonSet.
	//
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`

	// onNodeNotTargeted controls the result for nodes that the DaemonSet does
	// not target (its pod template's nodeSelector / required node affinity
	// does not match the node).
	//
	// "Satisfied" (default) reports True with reason DaemonSetNotTargetingNode:
	// a GPU-only agent must not block CPU nodes. This is fail-open for a
	// mistyped DaemonSet nodeSelector, so prefer scoping the check with its own
	// nodeSelector and set "Unsatisfied" where every selected node must run the
	// agent.
	//
	// "Unsatisfied" reports False with the same reason.
	//
	// +optional
	// +kubebuilder:default=Satisfied
	// +kubebuilder:validation:Enum=Satisfied;Unsatisfied
	OnNodeNotTargeted NotTargetedPolicy `json:"onNodeNotTargeted,omitempty"`
}

// NotTargetedPolicy is the result reported for nodes a DaemonSet does not target.
type NotTargetedPolicy string

const (
	// NotTargetedSatisfied reports True for nodes the DaemonSet does not target.
	NotTargetedSatisfied NotTargetedPolicy = "Satisfied"
	// NotTargetedUnsatisfied reports False for nodes the DaemonSet does not target.
	NotTargetedUnsatisfied NotTargetedPolicy = "Unsatisfied"
)

// TaintReference identifies a taint by key and effect.
type TaintReference struct {
	// key of the taint. A qualified name with an optional DNS-subdomain prefix,
	// for example "example.com/agent-not-ready".
	//
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=317
	// +kubebuilder:validation:Pattern=`^([a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$`
	Key string `json:"key"`

	// effect of the taint. One of NoSchedule, PreferNoSchedule, NoExecute.
	//
	// +required
	// +kubebuilder:validation:Enum=NoSchedule;PreferNoSchedule;NoExecute
	Effect corev1.TaintEffect `json:"effect"`
}

// NodeReadinessCheckSpec defines the desired state of NodeReadinessCheck.
//
// Exactly one check kind (csiDriver or daemonSet) must be set.
//
// +kubebuilder:validation:XValidation:rule="[has(self.csiDriver), has(self.daemonSet)].filter(x, x).size() == 1",message="exactly one of csiDriver or daemonSet must be set"
type NodeReadinessCheckSpec struct {
	// conditionType is the Node condition type this check writes to
	// node.status.conditions, for example
	// "readiness.example.com/SecretsStoreCSIReady".
	// It must be a qualified name with a DNS-subdomain prefix. Prefixes owned by
	// Kubernetes ("kubernetes.io", "k8s.io" and their subdomains) are rejected.
	//
	// +required
	// +kubebuilder:validation:MinLength=3
	// +kubebuilder:validation:MaxLength=317
	// +kubebuilder:validation:XValidation:rule="size(self.split('/')) == 2",message="conditionType must be in the form prefix/name"
	// +kubebuilder:validation:XValidation:rule="self.split('/')[0].size() <= 253 && self.split('/')[0].matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$')",message="conditionType prefix must be a DNS subdomain"
	// +kubebuilder:validation:XValidation:rule="self.split('/')[1].size() <= 63 && self.split('/')[1].matches('^[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$')",message="conditionType name must be a qualified name (alphanumeric, '-', '_', '.')"
	// +kubebuilder:validation:XValidation:rule="!(self.split('/')[0] == 'kubernetes.io' || self.split('/')[0].endsWith('.kubernetes.io') || self.split('/')[0] == 'k8s.io' || self.split('/')[0].endsWith('.k8s.io'))",message="conditionType prefix must not be a Kubernetes-owned domain"
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="conditionType is immutable"
	ConditionType string `json:"conditionType"`

	// csiDriver checks CSINode.spec.drivers for a registered CSI driver.
	//
	// +optional
	CSIDriver *CSIDriverCheck `json:"csiDriver,omitempty"`

	// daemonSet checks that the DaemonSet's pod on the node is Ready.
	//
	// +optional
	DaemonSet *DaemonSetCheck `json:"daemonSet,omitempty"`

	// nodeSelector limits the check to nodes matching the selector.
	// When omitted, every node is evaluated.
	//
	// +optional
	NodeSelector *metav1.LabelSelector `json:"nodeSelector,omitempty"`

	// removeTaint, when set, makes the controller remove this taint from a node
	// once the check is satisfied. Use it on clusters that do not run the
	// node-readiness-controller; otherwise leave it unset and reference
	// conditionType from a NodeReadinessRule instead.
	// The controller never adds the taint back.
	//
	// +optional
	RemoveTaint *TaintReference `json:"removeTaint,omitempty"`
}

// NodeReadinessCheckStatus defines the observed state of NodeReadinessCheck.
type NodeReadinessCheckStatus struct {
	// observedGeneration is the generation of the spec most recently evaluated.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// matchingNodes is the number of nodes selected by nodeSelector.
	//
	// +optional
	MatchingNodes int32 `json:"matchingNodes"`

	// satisfiedNodes is the number of selected nodes whose condition is True.
	//
	// +optional
	SatisfiedNodes int32 `json:"satisfiedNodes"`

	// unsatisfiedNodes lists the selected nodes whose condition is not True,
	// capped at 20 entries.
	//
	// +optional
	// +listType=atomic
	UnsatisfiedNodes []string `json:"unsatisfiedNodes,omitempty"`

	// conditions represent the current state of the NodeReadinessCheck resource.
	//
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Condition types used in NodeReadinessCheckStatus.Conditions.
const (
	// ConditionTypeAccepted is True when the referenced DaemonSet exists (or the
	// check is a CSI driver check) and the check is being evaluated.
	ConditionTypeAccepted = "Accepted"
)

// Reasons written to the Node condition managed by a NodeReadinessCheck.
const (
	ReasonCSIDriverRegistered       = "CSIDriverRegistered"
	ReasonCSIDriverNotRegistered    = "CSIDriverNotRegistered"
	ReasonDaemonSetPodReady         = "DaemonSetPodReady"
	ReasonDaemonSetPodNotReady      = "DaemonSetPodNotReady"
	ReasonDaemonSetPodNotFound      = "DaemonSetPodNotFound"
	ReasonDaemonSetNotFound         = "DaemonSetNotFound"
	ReasonDaemonSetNotTargetingNode = "DaemonSetNotTargetingNode"
	ReasonConditionTypeConflict     = "ConditionTypeConflict"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=nrcheck
// +kubebuilder:printcolumn:name="Condition",type=string,JSONPath=`.spec.conditionType`
// +kubebuilder:printcolumn:name="Nodes",type=integer,JSONPath=`.status.matchingNodes`
// +kubebuilder:printcolumn:name="Satisfied",type=integer,JSONPath=`.status.satisfiedNodes`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// NodeReadinessCheck declares one node-readiness signal and writes it as a Node
// condition, so that a taint manager such as the Kubernetes
// node-readiness-controller can gate scheduling on it.
type NodeReadinessCheck struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of NodeReadinessCheck
	// +required
	Spec NodeReadinessCheckSpec `json:"spec"`

	// status defines the observed state of NodeReadinessCheck
	// +optional
	Status NodeReadinessCheckStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// NodeReadinessCheckList contains a list of NodeReadinessCheck
type NodeReadinessCheckList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []NodeReadinessCheck `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &NodeReadinessCheck{}, &NodeReadinessCheckList{})
		return nil
	})
}
