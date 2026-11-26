/*
Copyright 2026 Ikumi Oku.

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
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	readinessv1alpha1 "github.com/ikumiksn193/node-readiness-provider/api/v1alpha1"
)

const (
	testCondCSI    = "readiness.example.com/EBSCSIReady"
	testCondDS     = "readiness.example.com/AgentReady"
	startTaint     = "readiness.example.com/not-ready"
	testNodeLabel  = "test-node"
	testGroupLabel = "grp"
	ebsDriver      = "ebs.csi.aws.com"
	agentApp       = "agent"
	appLabel       = "app"
)

var seq int

func uniq(prefix string) string {
	seq++
	return fmt.Sprintf("%s-%d", prefix, seq)
}

func reconcileNode(r *NodeReconciler, name string) {
	_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: name}})
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
}

func getNodeCondition(nodeName string, t string) *corev1.NodeCondition {
	n := &corev1.Node{}
	ExpectWithOffset(1, k8sClient.Get(ctx, types.NamespacedName{Name: nodeName}, n)).To(Succeed())
	return findNodeCondition(n.Status.Conditions, corev1.NodeConditionType(t))
}

func taintKeys(n *corev1.Node) []string {
	keys := make([]string, 0, len(n.Spec.Taints))
	for _, t := range n.Spec.Taints {
		keys = append(keys, t.Key)
	}
	return keys
}

func createNode(name string, taints ...corev1.Taint) {
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{testNodeLabel: name}}}
	n.Spec.Taints = taints
	ExpectWithOffset(1, k8sClient.Create(ctx, n)).To(Succeed())
}

var _ = Describe("NodeReconciler", func() {
	var r *NodeReconciler
	var now metav1.Time

	BeforeEach(func() {
		now = metav1.NewTime(time.Now().Truncate(time.Second))
		r = &NodeReconciler{Client: k8sClient, Now: func() metav1.Time { return now }}
	})

	AfterEach(func() {
		Expect(k8sClient.DeleteAllOf(ctx, &readinessv1alpha1.NodeReadinessCheck{})).To(Succeed())
	})

	Context("csiDriver check", func() {
		It("writes False until the driver appears in CSINode, then True, and removes the startup taint", func() {
			nodeName := uniq("csi-node")
			createNode(nodeName,
				corev1.Taint{Key: startTaint, Effect: corev1.TaintEffectNoSchedule},
				corev1.Taint{Key: "keep-me", Effect: corev1.TaintEffectNoSchedule})
			check := &readinessv1alpha1.NodeReadinessCheck{
				ObjectMeta: metav1.ObjectMeta{Name: uniq("csi-check")},
				Spec: readinessv1alpha1.NodeReadinessCheckSpec{
					ConditionType: testCondCSI,
					CSIDriver:     &readinessv1alpha1.CSIDriverCheck{Name: ebsDriver},
					NodeSelector:  &metav1.LabelSelector{MatchLabels: map[string]string{testNodeLabel: nodeName}},
					RemoveTaint:   &readinessv1alpha1.TaintReference{Key: startTaint, Effect: corev1.TaintEffectNoSchedule},
				},
			}
			Expect(k8sClient.Create(ctx, check)).To(Succeed())

			By("no CSINode yet")
			reconcileNode(r, nodeName)
			c := getNodeCondition(nodeName, testCondCSI)
			Expect(c).NotTo(BeNil())
			Expect(c.Status).To(Equal(corev1.ConditionFalse))
			Expect(c.Reason).To(Equal(readinessv1alpha1.ReasonCSIDriverNotRegistered))
			Expect(c.LastTransitionTime.Time).To(BeTemporally("==", now.Time))

			n := &corev1.Node{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nodeName}, n)).To(Succeed())
			Expect(taintKeys(n)).To(ContainElements(startTaint, "keep-me"), "taint must stay while unsatisfied")

			By("CSINode exists but lists another driver")
			csiNode := &storagev1.CSINode{ObjectMeta: metav1.ObjectMeta{Name: nodeName}}
			csiNode.Spec.Drivers = []storagev1.CSINodeDriver{{Name: "other.csi.example.com", NodeID: nodeName}}
			Expect(k8sClient.Create(ctx, csiNode)).To(Succeed())
			reconcileNode(r, nodeName)
			Expect(getNodeCondition(nodeName, testCondCSI).Status).To(Equal(corev1.ConditionFalse))

			By("driver registers")
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nodeName}, csiNode)).To(Succeed())
			csiNode.Spec.Drivers = append(csiNode.Spec.Drivers, storagev1.CSINodeDriver{Name: ebsDriver, NodeID: nodeName})
			Expect(k8sClient.Update(ctx, csiNode)).To(Succeed())
			later := metav1.NewTime(now.Add(10 * time.Second))
			r.Now = func() metav1.Time { return later }
			reconcileNode(r, nodeName)

			c = getNodeCondition(nodeName, testCondCSI)
			Expect(c.Status).To(Equal(corev1.ConditionTrue))
			Expect(c.Reason).To(Equal(readinessv1alpha1.ReasonCSIDriverRegistered))
			Expect(c.LastTransitionTime.Time).To(BeTemporally("==", later.Time))

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nodeName}, n)).To(Succeed())
			Expect(taintKeys(n)).NotTo(ContainElement(startTaint))
			Expect(taintKeys(n)).To(ContainElement("keep-me"), "only the referenced taint is removed")
		})

		It("skips nodes outside nodeSelector", func() {
			nodeName := uniq("skip-node")
			createNode(nodeName)
			check := &readinessv1alpha1.NodeReadinessCheck{
				ObjectMeta: metav1.ObjectMeta{Name: uniq("sel-check")},
				Spec: readinessv1alpha1.NodeReadinessCheckSpec{
					ConditionType: testCondCSI,
					CSIDriver:     &readinessv1alpha1.CSIDriverCheck{Name: ebsDriver},
					NodeSelector:  &metav1.LabelSelector{MatchLabels: map[string]string{testNodeLabel: "someone-else"}},
				},
			}
			Expect(k8sClient.Create(ctx, check)).To(Succeed())
			reconcileNode(r, nodeName)
			Expect(getNodeCondition(nodeName, testCondCSI)).To(BeNil())
		})

		It("does not rewrite an unchanged condition before the heartbeat period", func() {
			nodeName := uniq("hb-node")
			createNode(nodeName)
			check := &readinessv1alpha1.NodeReadinessCheck{
				ObjectMeta: metav1.ObjectMeta{Name: uniq("hb-check")},
				Spec: readinessv1alpha1.NodeReadinessCheckSpec{
					ConditionType: testCondCSI,
					CSIDriver:     &readinessv1alpha1.CSIDriverCheck{Name: ebsDriver},
					NodeSelector:  &metav1.LabelSelector{MatchLabels: map[string]string{testNodeLabel: nodeName}},
				},
			}
			Expect(k8sClient.Create(ctx, check)).To(Succeed())
			reconcileNode(r, nodeName)
			first := getNodeCondition(nodeName, testCondCSI)

			r.Now = func() metav1.Time { return metav1.NewTime(now.Add(1 * time.Minute)) }
			reconcileNode(r, nodeName)
			Expect(getNodeCondition(nodeName, testCondCSI).LastHeartbeatTime.Time).To(BeTemporally("==", first.LastHeartbeatTime.Time))

			r.Now = func() metav1.Time { return metav1.NewTime(now.Add(6 * time.Minute)) }
			reconcileNode(r, nodeName)
			c := getNodeCondition(nodeName, testCondCSI)
			Expect(c.LastHeartbeatTime.Time).To(BeTemporally("==", now.Add(6*time.Minute)))
			Expect(c.LastTransitionTime.Time).To(BeTemporally("==", first.LastTransitionTime.Time), "transition time is preserved on heartbeat")
		})
	})

	Context("daemonSet check", func() {
		It("follows the DaemonSet pod on the node", func() {
			nodeName := uniq("ds-node")
			createNode(nodeName)
			ds := &appsv1.DaemonSet{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: uniq("agent")},
				Spec: appsv1.DaemonSetSpec{
					Selector: &metav1.LabelSelector{MatchLabels: map[string]string{appLabel: agentApp}},
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{appLabel: agentApp}},
						Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "busybox"}}},
					},
				},
			}
			Expect(k8sClient.Create(ctx, ds)).To(Succeed())
			check := &readinessv1alpha1.NodeReadinessCheck{
				ObjectMeta: metav1.ObjectMeta{Name: uniq("ds-check")},
				Spec: readinessv1alpha1.NodeReadinessCheckSpec{
					ConditionType: testCondDS,
					DaemonSet:     &readinessv1alpha1.DaemonSetCheck{Namespace: ds.Namespace, Name: ds.Name},
					NodeSelector:  &metav1.LabelSelector{MatchLabels: map[string]string{testNodeLabel: nodeName}},
				},
			}
			Expect(k8sClient.Create(ctx, check)).To(Succeed())

			By("no pod yet")
			reconcileNode(r, nodeName)
			Expect(getNodeCondition(nodeName, testCondDS).Reason).To(Equal(readinessv1alpha1.ReasonDaemonSetPodNotFound))

			By("pod scheduled but not Ready")
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: ds.Namespace, Name: uniq("agent-pod"), Labels: map[string]string{appLabel: agentApp},
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion: "apps/v1", Kind: "DaemonSet", Name: ds.Name, UID: ds.UID, Controller: new(true),
					}},
				},
				Spec: corev1.PodSpec{NodeName: nodeName, Containers: []corev1.Container{{Name: "c", Image: "busybox"}}},
			}
			Expect(k8sClient.Create(ctx, pod)).To(Succeed())
			reconcileNode(r, nodeName)
			Expect(getNodeCondition(nodeName, testCondDS).Reason).To(Equal(readinessv1alpha1.ReasonDaemonSetPodNotReady))

			By("pod becomes Ready")
			pod.Status.Phase = corev1.PodRunning
			pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
			Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
			reconcileNode(r, nodeName)
			c := getNodeCondition(nodeName, testCondDS)
			Expect(c.Status).To(Equal(corev1.ConditionTrue))
			Expect(c.Reason).To(Equal(readinessv1alpha1.ReasonDaemonSetPodReady))
		})
	})
})

var _ = Describe("NodeReadinessCheckReconciler", func() {
	AfterEach(func() {
		Expect(k8sClient.DeleteAllOf(ctx, &readinessv1alpha1.NodeReadinessCheck{})).To(Succeed())
	})

	It("summarises satisfied and unsatisfied nodes and flags a missing DaemonSet", func() {
		label := uniq(testGroupLabel)
		for _, n := range []string{uniq("sum-a"), uniq("sum-b")} {
			node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: n, Labels: map[string]string{testGroupLabel: label}}}
			Expect(k8sClient.Create(ctx, node)).To(Succeed())
		}
		check := &readinessv1alpha1.NodeReadinessCheck{
			ObjectMeta: metav1.ObjectMeta{Name: uniq("sum-check")},
			Spec: readinessv1alpha1.NodeReadinessCheckSpec{
				ConditionType: testCondDS,
				DaemonSet:     &readinessv1alpha1.DaemonSetCheck{Namespace: "default", Name: "does-not-exist"},
				NodeSelector:  &metav1.LabelSelector{MatchLabels: map[string]string{testGroupLabel: label}},
			},
		}
		Expect(k8sClient.Create(ctx, check)).To(Succeed())

		nr := &NodeReconciler{Client: k8sClient}
		nodes := &corev1.NodeList{}
		Expect(k8sClient.List(ctx, nodes, client.MatchingLabels{testGroupLabel: label})).To(Succeed())
		for _, n := range nodes.Items {
			reconcileNode(nr, n.Name)
		}

		cr := &NodeReadinessCheckReconciler{Client: k8sClient}
		_, err := cr.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: check.Name}})
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: check.Name}, check)).To(Succeed())
		Expect(check.Status.MatchingNodes).To(Equal(int32(2)))
		Expect(check.Status.SatisfiedNodes).To(Equal(int32(0)))
		Expect(check.Status.UnsatisfiedNodes).To(HaveLen(2))
		acc := meta.FindStatusCondition(check.Status.Conditions, readinessv1alpha1.ConditionTypeAccepted)
		Expect(acc).NotTo(BeNil())
		Expect(acc.Status).To(Equal(metav1.ConditionFalse))
		Expect(acc.Reason).To(Equal(readinessv1alpha1.ReasonDaemonSetNotFound))
	})
})

var _ = Describe("NodeReadinessCheckReconciler finalizer", func() {
	It("removes the managed condition from nodes when the check is deleted", func() {
		nodeName := uniq("fin-node")
		createNode(nodeName)
		check := &readinessv1alpha1.NodeReadinessCheck{
			ObjectMeta: metav1.ObjectMeta{Name: uniq("fin-check")},
			Spec: readinessv1alpha1.NodeReadinessCheckSpec{
				ConditionType: testCondCSI,
				CSIDriver:     &readinessv1alpha1.CSIDriverCheck{Name: ebsDriver},
				NodeSelector:  &metav1.LabelSelector{MatchLabels: map[string]string{testNodeLabel: nodeName}},
			},
		}
		Expect(k8sClient.Create(ctx, check)).To(Succeed())

		cr := &NodeReadinessCheckReconciler{Client: k8sClient}
		req := reconcile.Request{NamespacedName: types.NamespacedName{Name: check.Name}}
		_, err := cr.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, req.NamespacedName, check)).To(Succeed())
		Expect(check.Finalizers).To(ContainElement(Finalizer))

		reconcileNode(&NodeReconciler{Client: k8sClient}, nodeName)
		Expect(getNodeCondition(nodeName, testCondCSI)).NotTo(BeNil())

		Expect(k8sClient.Delete(ctx, check)).To(Succeed())
		_, err = cr.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())

		Expect(getNodeCondition(nodeName, testCondCSI)).To(BeNil(), "condition must be removed from the node")
		err = k8sClient.Get(ctx, req.NamespacedName, check)
		Expect(client.IgnoreNotFound(err)).NotTo(HaveOccurred())
		Expect(err).To(HaveOccurred(), "check must be gone once the finalizer is removed")
	})
})

var _ = Describe("NodeReadinessCheck CRD validation", func() {
	AfterEach(func() {
		Expect(k8sClient.DeleteAllOf(ctx, &readinessv1alpha1.NodeReadinessCheck{})).To(Succeed())
	})

	It("rejects two check kinds at once", func() {
		c := &readinessv1alpha1.NodeReadinessCheck{
			ObjectMeta: metav1.ObjectMeta{Name: uniq("bad")},
			Spec: readinessv1alpha1.NodeReadinessCheckSpec{
				ConditionType: testCondCSI,
				CSIDriver:     &readinessv1alpha1.CSIDriverCheck{Name: "a"},
				DaemonSet:     &readinessv1alpha1.DaemonSetCheck{Namespace: "x", Name: "y"},
			},
		}
		Expect(k8sClient.Create(ctx, c)).NotTo(Succeed())
	})

	It("rejects no check kind", func() {
		c := &readinessv1alpha1.NodeReadinessCheck{
			ObjectMeta: metav1.ObjectMeta{Name: uniq("bad")},
			Spec:       readinessv1alpha1.NodeReadinessCheckSpec{ConditionType: testCondCSI},
		}
		Expect(k8sClient.Create(ctx, c)).NotTo(Succeed())
	})

	It("rejects Kubernetes-owned condition prefixes and unprefixed types", func() {
		for _, ct := range []string{"readiness.k8s.io/Foo", "node.kubernetes.io/Foo", "k8s.io/Foo", "Foo", "a/b/c"} {
			c := &readinessv1alpha1.NodeReadinessCheck{
				ObjectMeta: metav1.ObjectMeta{Name: uniq("bad")},
				Spec: readinessv1alpha1.NodeReadinessCheckSpec{
					ConditionType: ct,
					CSIDriver:     &readinessv1alpha1.CSIDriverCheck{Name: "a"},
				},
			}
			Expect(k8sClient.Create(ctx, c)).NotTo(Succeed(), ct)
		}
	})

	It("accepts a vendor-prefixed condition type", func() {
		c := &readinessv1alpha1.NodeReadinessCheck{
			ObjectMeta: metav1.ObjectMeta{Name: uniq("good")},
			Spec: readinessv1alpha1.NodeReadinessCheckSpec{
				ConditionType: "readiness.example.com/Secrets_Store.CSI-Ready",
				CSIDriver:     &readinessv1alpha1.CSIDriverCheck{Name: "secrets-store.csi.k8s.io"},
			},
		}
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
	})
})
