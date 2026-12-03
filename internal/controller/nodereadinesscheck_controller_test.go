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
	"fmt"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus/testutil"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	controllerconfig "sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	readinessv1alpha1 "github.com/node-readiness-provider/node-readiness-provider/api/v1alpha1"
	"github.com/node-readiness-provider/node-readiness-provider/internal/metrics"
)

const (
	testCondCSI        = "readiness.example.com/EBSCSIReady"
	testCondDS         = "readiness.example.com/AgentReady"
	startTaint         = "readiness.example.com/not-ready"
	testNodeLabel      = "test-node"
	testGroupLabel     = "grp"
	ebsDriver          = "ebs.csi.aws.com"
	firstDriver        = "first.csi.example.com"
	secondDriver       = "second.csi.example.com"
	agentApp           = "agent"
	appLabel           = "app"
	defaultNamespace   = "default"
	selectedLabel      = "selected"
	otherLabel         = "other"
	fanoutGroupLabel   = "fanout-group"
	dsFanoutGroupLabel = "ds-fanout-group"
	testImage          = "busybox"
	daemonSetKind      = "DaemonSet"
	appsAPIVersion     = "apps/v1"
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

func requestNames(requests []reconcile.Request) []string {
	names := make([]string, 0, len(requests))
	for _, request := range requests {
		names = append(names, request.Name)
	}
	return names
}

func createNode(name string, taints ...corev1.Taint) {
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{testNodeLabel: name}}}
	n.Spec.Taints = taints
	ExpectWithOffset(1, k8sClient.Create(ctx, n)).To(Succeed())
}

func startNodeControllerManager() (context.CancelFunc, <-chan error) {
	return startNodeControllerManagerWithClient(nil)
}

// startNodeControllerManagerWithClient starts a real Manager; newClient, when
// non-nil, wraps the manager client (used to inject API errors).
func startNodeControllerManagerWithClient(newClient client.NewClientFunc) (context.CancelFunc, <-chan error) {
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		NewClient:              newClient,
		Scheme:                 scheme.Scheme,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		WebhookServer:          webhook.NewServer(webhook.Options{Port: 0}),
		Cache: cache.Options{
			ByObject: map[client.Object]cache.ByObject{&corev1.Pod{}: PodCacheByObject()},
		},
		Controller: controllerconfig.Controller{
			SkipNameValidation: new(true),
		},
	})
	ExpectWithOffset(1, err).NotTo(HaveOccurred())
	ExpectWithOffset(1, (&NodeReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr)).To(Succeed())

	managerCtx, cancelManager := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- mgr.Start(managerCtx)
	}()
	ExpectWithOffset(1, mgr.GetCache().WaitForCacheSync(managerCtx)).To(BeTrue())
	return cancelManager, done
}

func stopControllerManager(cancelManager context.CancelFunc, done <-chan error) {
	cancelManager()
	EventuallyWithOffset(1, done, 10*time.Second).Should(Receive(BeNil()))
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

		It("never rewrites an unchanged condition when heartbeats are disabled (default)", func() {
			nodeName := uniq("nohb-node")
			createNode(nodeName)
			check := &readinessv1alpha1.NodeReadinessCheck{
				ObjectMeta: metav1.ObjectMeta{Name: uniq("nohb-check")},
				Spec: readinessv1alpha1.NodeReadinessCheckSpec{
					ConditionType: testCondCSI,
					CSIDriver:     &readinessv1alpha1.CSIDriverCheck{Name: ebsDriver},
					NodeSelector:  &metav1.LabelSelector{MatchLabels: map[string]string{testNodeLabel: nodeName}},
				},
			}
			Expect(k8sClient.Create(ctx, check)).To(Succeed())
			reconcileNode(r, nodeName)
			first := getNodeCondition(nodeName, testCondCSI)

			r.Now = func() metav1.Time { return metav1.NewTime(now.Add(24 * time.Hour)) }
			reconcileNode(r, nodeName)
			c := getNodeCondition(nodeName, testCondCSI)
			Expect(c.LastHeartbeatTime.Time).To(BeTemporally("==", first.LastHeartbeatTime.Time))
			Expect(c.LastTransitionTime.Time).To(BeTemporally("==", first.LastTransitionTime.Time))

			res, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: nodeName}})
			Expect(err).NotTo(HaveOccurred())
			Expect(res.RequeueAfter).To(Equal(DefaultResyncPeriod), "cache-only resync still scheduled")
		})

		It("does not rewrite an unchanged condition before the heartbeat period", func() {
			r.HeartbeatPeriod = 5 * time.Minute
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
				ObjectMeta: metav1.ObjectMeta{Namespace: defaultNamespace, Name: uniq("agent")},
				Spec: appsv1.DaemonSetSpec{
					Selector: &metav1.LabelSelector{MatchLabels: map[string]string{appLabel: agentApp}},
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{appLabel: agentApp}},
						Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: testImage}}},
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
						APIVersion: appsAPIVersion, Kind: daemonSetKind, Name: ds.Name, UID: ds.UID, Controller: new(true),
					}},
				},
				Spec: corev1.PodSpec{NodeName: nodeName, Containers: []corev1.Container{{Name: "c", Image: testImage}}},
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

	Context("event fan-out", func() {
		It("enqueues only nodes selected by a NodeReadinessCheck", func() {
			selectedA := uniq("fanout-selected-a")
			selectedB := uniq("fanout-selected-b")
			other := uniq("fanout-other")
			for _, node := range []*corev1.Node{
				{ObjectMeta: metav1.ObjectMeta{Name: selectedA, Labels: map[string]string{fanoutGroupLabel: selectedLabel}}},
				{ObjectMeta: metav1.ObjectMeta{Name: selectedB, Labels: map[string]string{fanoutGroupLabel: selectedLabel}}},
				{ObjectMeta: metav1.ObjectMeta{Name: other, Labels: map[string]string{fanoutGroupLabel: otherLabel}}},
			} {
				Expect(k8sClient.Create(ctx, node)).To(Succeed())
			}
			check := &readinessv1alpha1.NodeReadinessCheck{
				Spec: readinessv1alpha1.NodeReadinessCheckSpec{
					NodeSelector: &metav1.LabelSelector{MatchLabels: map[string]string{fanoutGroupLabel: selectedLabel}},
				},
			}

			requests := r.requestsForCheck(ctx, check)
			Expect(requestNames(requests)).To(ConsistOf(selectedA, selectedB))
		})

		It("enqueues only selected nodes for checks that reference a changed DaemonSet", func() {
			selectedA := uniq("ds-fanout-selected-a")
			selectedB := uniq("ds-fanout-selected-b")
			other := uniq("ds-fanout-other")
			for _, node := range []*corev1.Node{
				{ObjectMeta: metav1.ObjectMeta{Name: selectedA, Labels: map[string]string{dsFanoutGroupLabel: selectedLabel, "overlap": "yes"}}},
				{ObjectMeta: metav1.ObjectMeta{Name: selectedB, Labels: map[string]string{dsFanoutGroupLabel: selectedLabel}}},
				{ObjectMeta: metav1.ObjectMeta{Name: other, Labels: map[string]string{dsFanoutGroupLabel: otherLabel}}},
			} {
				Expect(k8sClient.Create(ctx, node)).To(Succeed())
			}
			ds := &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Namespace: defaultNamespace, Name: uniq("fanout-agent")}}
			for _, selector := range []*metav1.LabelSelector{
				{MatchLabels: map[string]string{dsFanoutGroupLabel: selectedLabel}},
				{MatchLabels: map[string]string{"overlap": "yes"}},
			} {
				check := &readinessv1alpha1.NodeReadinessCheck{
					ObjectMeta: metav1.ObjectMeta{Name: uniq("ds-fanout-check")},
					Spec: readinessv1alpha1.NodeReadinessCheckSpec{
						ConditionType: fmt.Sprintf("readiness.example.com/Fanout%d", seq),
						DaemonSet:     &readinessv1alpha1.DaemonSetCheck{Namespace: ds.Namespace, Name: ds.Name},
						NodeSelector:  selector,
					},
				}
				Expect(k8sClient.Create(ctx, check)).To(Succeed())
			}
			unrelated := &readinessv1alpha1.NodeReadinessCheck{
				ObjectMeta: metav1.ObjectMeta{Name: uniq("unrelated-fanout-check")},
				Spec: readinessv1alpha1.NodeReadinessCheckSpec{
					ConditionType: "readiness.example.com/UnrelatedFanout",
					DaemonSet:     &readinessv1alpha1.DaemonSetCheck{Namespace: defaultNamespace, Name: "different-agent"},
				},
			}
			Expect(k8sClient.Create(ctx, unrelated)).To(Succeed())

			requests := r.requestsForDaemonSet(ctx, ds)
			Expect(requestNames(requests)).To(ConsistOf(selectedA, selectedB), "overlapping selectors must not enqueue a node twice")
		})
	})

	Context("condition ownership and concurrent updates", func() {
		It("removes a managed condition when the node stops matching the check selector", func() {
			nodeName := uniq("selector-change-node")
			createNode(nodeName)
			check := &readinessv1alpha1.NodeReadinessCheck{
				ObjectMeta: metav1.ObjectMeta{Name: uniq("selector-change-check")},
				Spec: readinessv1alpha1.NodeReadinessCheckSpec{
					ConditionType: testCondCSI,
					CSIDriver:     &readinessv1alpha1.CSIDriverCheck{Name: ebsDriver},
					NodeSelector:  &metav1.LabelSelector{MatchLabels: map[string]string{testNodeLabel: nodeName}},
				},
			}
			Expect(k8sClient.Create(ctx, check)).To(Succeed())

			reconcileNode(r, nodeName)
			Expect(getNodeCondition(nodeName, testCondCSI)).NotTo(BeNil())

			node := &corev1.Node{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nodeName}, node)).To(Succeed())
			node.Labels[testNodeLabel] = "different-group"
			Expect(k8sClient.Update(ctx, node)).To(Succeed())

			reconcileNode(r, nodeName)
			Expect(getNodeCondition(nodeName, testCondCSI)).To(BeNil())
		})

		It("preserves an unrelated condition added after the node was read", func() {
			nodeName := uniq("concurrent-condition-node")
			createNode(nodeName)

			stale := &corev1.Node{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nodeName}, stale)).To(Succeed())

			current := stale.DeepCopy()
			current.Status.Conditions = append(current.Status.Conditions, corev1.NodeCondition{
				Type:   corev1.NodeReady,
				Status: corev1.ConditionTrue,
				Reason: "KubeletReady",
			})
			Expect(k8sClient.Status().Update(ctx, current)).To(Succeed())

			desired := []corev1.NodeCondition{{
				Type:    corev1.NodeConditionType(testCondCSI),
				Status:  corev1.ConditionTrue,
				Reason:  readinessv1alpha1.ReasonCSIDriverRegistered,
				Message: "driver registered",
			}}
			managed := map[corev1.NodeConditionType]struct{}{
				corev1.NodeConditionType(testCondCSI): {},
			}
			Expect(r.patchConditions(ctx, stale, desired, managed)).To(Succeed())

			node := &corev1.Node{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nodeName}, node)).To(Succeed())
			Expect(findNodeCondition(node.Status.Conditions, corev1.NodeReady)).NotTo(BeNil())
			Expect(findNodeCondition(node.Status.Conditions, corev1.NodeConditionType(testCondCSI))).NotTo(BeNil())
		})

		It("rejects a stale taint removal without overwriting a concurrent taint change", func() {
			nodeName := uniq("concurrent-taint-node")
			createNode(nodeName, corev1.Taint{Key: startTaint, Effect: corev1.TaintEffectNoSchedule})

			stale := &corev1.Node{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nodeName}, stale)).To(Succeed())

			current := stale.DeepCopy()
			current.Spec.Taints = append(current.Spec.Taints, corev1.Taint{Key: "added-concurrently", Effect: corev1.TaintEffectNoSchedule})
			Expect(k8sClient.Update(ctx, current)).To(Succeed())

			refs := []readinessv1alpha1.TaintReference{{Key: startTaint, Effect: corev1.TaintEffectNoSchedule}}
			Expect(r.removeTaints(ctx, stale, refs)).NotTo(Succeed())

			node := &corev1.Node{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nodeName}, node)).To(Succeed())
			Expect(taintKeys(node)).To(ContainElements(startTaint, "added-concurrently"))

			Expect(r.removeTaints(ctx, node, refs)).To(Succeed())
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nodeName}, node)).To(Succeed())
			Expect(taintKeys(node)).NotTo(ContainElement(startTaint))
			Expect(taintKeys(node)).To(ContainElement("added-concurrently"))
		})

		It("fails closed when multiple checks declare the same condition type", func() {
			nodeName := uniq("condition-conflict-node")
			createNode(nodeName)
			for _, driver := range []string{firstDriver, secondDriver} {
				check := &readinessv1alpha1.NodeReadinessCheck{
					ObjectMeta: metav1.ObjectMeta{Name: uniq("condition-conflict-check")},
					Spec: readinessv1alpha1.NodeReadinessCheckSpec{
						ConditionType: testCondCSI,
						CSIDriver:     &readinessv1alpha1.CSIDriverCheck{Name: driver},
						NodeSelector:  &metav1.LabelSelector{MatchLabels: map[string]string{testNodeLabel: nodeName}},
					},
				}
				Expect(k8sClient.Create(ctx, check)).To(Succeed())
			}

			reconcileNode(r, nodeName)
			condition := getNodeCondition(nodeName, testCondCSI)
			Expect(condition).NotTo(BeNil())
			Expect(condition.Status).To(Equal(corev1.ConditionFalse))
			Expect(condition.Reason).To(Equal(readinessv1alpha1.ReasonConditionTypeConflict))
		})

		It("rebuilds conditions from existing objects after a controller restart", func() {
			nodeName := uniq("restart-node")
			createNode(nodeName)
			check := &readinessv1alpha1.NodeReadinessCheck{
				ObjectMeta: metav1.ObjectMeta{Name: uniq("restart-check")},
				Spec: readinessv1alpha1.NodeReadinessCheckSpec{
					ConditionType: testCondCSI,
					CSIDriver:     &readinessv1alpha1.CSIDriverCheck{Name: ebsDriver},
					NodeSelector:  &metav1.LabelSelector{MatchLabels: map[string]string{testNodeLabel: nodeName}},
				},
			}
			Expect(k8sClient.Create(ctx, check)).To(Succeed())
			csiNode := &storagev1.CSINode{ObjectMeta: metav1.ObjectMeta{Name: nodeName}}
			Expect(k8sClient.Create(ctx, csiNode)).To(Succeed())

			cancelFirst, firstDone := startNodeControllerManager()
			Eventually(func(g Gomega) {
				condition := getNodeCondition(nodeName, testCondCSI)
				g.Expect(condition).NotTo(BeNil())
				g.Expect(condition.Status).To(Equal(corev1.ConditionFalse))
			}, 10*time.Second).Should(Succeed())
			stopControllerManager(cancelFirst, firstDone)

			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nodeName}, csiNode)).To(Succeed())
			csiNode.Spec.Drivers = append(csiNode.Spec.Drivers, storagev1.CSINodeDriver{Name: ebsDriver, NodeID: nodeName})
			Expect(k8sClient.Update(ctx, csiNode)).To(Succeed())

			cancelSecond, secondDone := startNodeControllerManager()
			Eventually(func(g Gomega) {
				condition := getNodeCondition(nodeName, testCondCSI)
				g.Expect(condition).NotTo(BeNil())
				g.Expect(condition.Status).To(Equal(corev1.ConditionTrue))
			}, 10*time.Second).Should(Succeed())
			stopControllerManager(cancelSecond, secondDone)
		})

		It("recovers from injected 429 and 409 responses on nodes/status patches", func() {
			nodeName := uniq("flaky-api-node")
			createNode(nodeName)
			check := &readinessv1alpha1.NodeReadinessCheck{
				ObjectMeta: metav1.ObjectMeta{Name: uniq("flaky-api-check")},
				Spec: readinessv1alpha1.NodeReadinessCheckSpec{
					ConditionType: testCondCSI,
					CSIDriver:     &readinessv1alpha1.CSIDriverCheck{Name: ebsDriver},
					NodeSelector:  &metav1.LabelSelector{MatchLabels: map[string]string{testNodeLabel: nodeName}},
				},
			}
			Expect(k8sClient.Create(ctx, check)).To(Succeed())

			// First two status patches for this node fail: 429 then 409. Everything
			// else passes through to the real API server.
			var attempts atomic.Int32
			injected := interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, c client.Client, subResourceName string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
					if n, ok := obj.(*corev1.Node); ok && n.Name == nodeName {
						switch attempts.Add(1) {
						case 1:
							return apierrors.NewTooManyRequests("injected throttling", 1)
						case 2:
							return apierrors.NewConflict(schema.GroupResource{Resource: "nodes"}, nodeName, fmt.Errorf("injected conflict"))
						}
					}
					return c.SubResource(subResourceName).Patch(ctx, obj, patch, opts...)
				},
			}
			newClient := func(cfg *rest.Config, opts client.Options) (client.Client, error) {
				c, err := client.NewWithWatch(cfg, opts)
				if err != nil {
					return nil, err
				}
				return interceptor.NewClient(c, injected), nil
			}

			cancelMgr, mgrDone := startNodeControllerManagerWithClient(newClient)
			defer stopControllerManager(cancelMgr, mgrDone)

			Eventually(func(g Gomega) {
				c := getNodeCondition(nodeName, testCondCSI)
				g.Expect(c).NotTo(BeNil())
				g.Expect(c.Status).To(Equal(corev1.ConditionFalse))
			}, 30*time.Second).Should(Succeed(), "workqueue backoff must retry past the injected failures")
			Expect(attempts.Load()).To(BeNumerically(">=", 3), "two failures then a successful patch")
			Expect(testutil.ToFloat64(metrics.NodeStatusPatches.WithLabelValues(metrics.ResultTooManyRequests))).To(BeNumerically(">=", 1))
			Expect(testutil.ToFloat64(metrics.NodeStatusPatches.WithLabelValues(metrics.ResultConflict))).To(BeNumerically(">=", 1))
			Expect(testutil.ToFloat64(metrics.ConditionWrites.WithLabelValues(testCondCSI, metrics.CauseCreated))).To(BeNumerically(">=", 1))
		})

		It("sees DaemonSet pods through the filtered cache only when they carry the DaemonSet label", func() {
			nodeName := uniq("podcache-node")
			createNode(nodeName)
			ds := &appsv1.DaemonSet{
				ObjectMeta: metav1.ObjectMeta{Namespace: defaultNamespace, Name: uniq("cache-agent")},
				Spec: appsv1.DaemonSetSpec{
					Selector: &metav1.LabelSelector{MatchLabels: map[string]string{appLabel: agentApp}},
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{appLabel: agentApp}},
						Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: testImage}}},
					},
				},
			}
			Expect(k8sClient.Create(ctx, ds)).To(Succeed())
			check := &readinessv1alpha1.NodeReadinessCheck{
				ObjectMeta: metav1.ObjectMeta{Name: uniq("podcache-check")},
				Spec: readinessv1alpha1.NodeReadinessCheckSpec{
					ConditionType: testCondDS,
					DaemonSet:     &readinessv1alpha1.DaemonSetCheck{Namespace: ds.Namespace, Name: ds.Name},
					NodeSelector:  &metav1.LabelSelector{MatchLabels: map[string]string{testNodeLabel: nodeName}},
				},
			}
			Expect(k8sClient.Create(ctx, check)).To(Succeed())

			newPod := func(name string, podLabels map[string]string) *corev1.Pod {
				return &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: ds.Namespace, Name: name, Labels: podLabels,
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion: appsAPIVersion, Kind: daemonSetKind, Name: ds.Name, UID: ds.UID, Controller: new(true),
						}},
					},
					Spec: corev1.PodSpec{NodeName: nodeName, Containers: []corev1.Container{{Name: "c", Image: testImage}}},
				}
			}
			markReady := func(pod *corev1.Pod) {
				pod.Status.Phase = corev1.PodRunning
				pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
				Expect(k8sClient.Status().Update(ctx, pod)).To(Succeed())
			}

			By("a Ready pod without pod-template-generation is not in the cache: fail closed")
			unlabeled := newPod(uniq("unlabeled-agent"), map[string]string{appLabel: agentApp})
			Expect(k8sClient.Create(ctx, unlabeled)).To(Succeed())
			markReady(unlabeled)

			cancelMgr, mgrDone := startNodeControllerManager()
			defer stopControllerManager(cancelMgr, mgrDone)
			expectNotFound := func(g Gomega) {
				c := getNodeCondition(nodeName, testCondDS)
				g.Expect(c).NotTo(BeNil())
				g.Expect(c.Status).To(Equal(corev1.ConditionFalse))
				g.Expect(c.Reason).To(Equal(readinessv1alpha1.ReasonDaemonSetPodNotFound))
			}
			Eventually(expectNotFound, 10*time.Second).Should(Succeed())
			Consistently(expectNotFound, 3*time.Second).Should(Succeed())

			By("a Ready pod with the DaemonSet label is observed")
			labeled := newPod(uniq("labeled-agent"), map[string]string{appLabel: agentApp, DaemonSetPodTemplateGenerationLabel: "1"})
			Expect(k8sClient.Create(ctx, labeled)).To(Succeed())
			markReady(labeled)
			Eventually(func(g Gomega) {
				c := getNodeCondition(nodeName, testCondDS)
				g.Expect(c).NotTo(BeNil())
				g.Expect(c.Status).To(Equal(corev1.ConditionTrue))
				g.Expect(c.Reason).To(Equal(readinessv1alpha1.ReasonDaemonSetPodReady))
			}, 10*time.Second).Should(Succeed())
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
				DaemonSet:     &readinessv1alpha1.DaemonSetCheck{Namespace: defaultNamespace, Name: "does-not-exist"},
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

	It("marks checks with duplicate condition types as not accepted", func() {
		conditionType := "readiness.example.com/DuplicateCondition"
		names := make([]string, 0, 2)
		for _, driver := range []string{firstDriver, secondDriver} {
			check := &readinessv1alpha1.NodeReadinessCheck{
				ObjectMeta: metav1.ObjectMeta{Name: uniq("accepted-conflict-check")},
				Spec: readinessv1alpha1.NodeReadinessCheckSpec{
					ConditionType: conditionType,
					CSIDriver:     &readinessv1alpha1.CSIDriverCheck{Name: driver},
				},
			}
			Expect(k8sClient.Create(ctx, check)).To(Succeed())
			names = append(names, check.Name)
		}

		r := &NodeReadinessCheckReconciler{Client: k8sClient}
		for _, name := range names {
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}
			_, err := r.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())

			check := &readinessv1alpha1.NodeReadinessCheck{}
			Expect(k8sClient.Get(ctx, req.NamespacedName, check)).To(Succeed())
			accepted := meta.FindStatusCondition(check.Status.Conditions, readinessv1alpha1.ConditionTypeAccepted)
			Expect(accepted).NotTo(BeNil())
			Expect(accepted.Status).To(Equal(metav1.ConditionFalse))
			Expect(accepted.Reason).To(Equal(readinessv1alpha1.ReasonConditionTypeConflict))
		}

		for _, name := range names {
			req := reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}
			check := &readinessv1alpha1.NodeReadinessCheck{}
			Expect(k8sClient.Get(ctx, req.NamespacedName, check)).To(Succeed())
			Expect(k8sClient.Delete(ctx, check)).To(Succeed())
			_, err := r.Reconcile(ctx, req)
			Expect(err).NotTo(HaveOccurred())
		}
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

	It("leaves the condition in place when another live check declares the same conditionType", func() {
		nodeName := uniq("takeover-node")
		createNode(nodeName)
		conditionType := "readiness.example.com/Takeover"
		checks := make([]*readinessv1alpha1.NodeReadinessCheck, 0, 2)
		cr := &NodeReadinessCheckReconciler{Client: k8sClient}
		for _, driver := range []string{firstDriver, secondDriver} {
			check := &readinessv1alpha1.NodeReadinessCheck{
				ObjectMeta: metav1.ObjectMeta{Name: uniq("takeover-check")},
				Spec: readinessv1alpha1.NodeReadinessCheckSpec{
					ConditionType: conditionType,
					CSIDriver:     &readinessv1alpha1.CSIDriverCheck{Name: driver},
					NodeSelector:  &metav1.LabelSelector{MatchLabels: map[string]string{testNodeLabel: nodeName}},
				},
			}
			Expect(k8sClient.Create(ctx, check)).To(Succeed())
			_, err := cr.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: check.Name}})
			Expect(err).NotTo(HaveOccurred())
			checks = append(checks, check)
		}

		reconcileNode(&NodeReconciler{Client: k8sClient}, nodeName)
		before := getNodeCondition(nodeName, conditionType)
		Expect(before).NotTo(BeNil())
		Expect(before.Reason).To(Equal(readinessv1alpha1.ReasonConditionTypeConflict))

		By("deleting one of the two conflicting checks")
		req := reconcile.Request{NamespacedName: types.NamespacedName{Name: checks[0].Name}}
		Expect(k8sClient.Delete(ctx, checks[0])).To(Succeed())
		_, err := cr.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, req.NamespacedName, &readinessv1alpha1.NodeReadinessCheck{}))).To(BeTrue())

		By("the surviving check takes the condition over without a flicker")
		after := getNodeCondition(nodeName, conditionType)
		Expect(after).NotTo(BeNil(), "condition must not be removed while another live check owns its type")
		Expect(after.LastTransitionTime).To(Equal(before.LastTransitionTime))

		reconcileNode(&NodeReconciler{Client: k8sClient}, nodeName)
		final := getNodeCondition(nodeName, conditionType)
		Expect(final).NotTo(BeNil())
		Expect(final.Reason).NotTo(Equal(readinessv1alpha1.ReasonConditionTypeConflict))
		Expect(final.Status).To(Equal(corev1.ConditionFalse))
		Expect(final.LastTransitionTime).To(Equal(before.LastTransitionTime), "False -> False must keep lastTransitionTime")

		Expect(k8sClient.Delete(ctx, checks[1])).To(Succeed())
		_, err = cr.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: checks[1].Name}})
		Expect(err).NotTo(HaveOccurred())
		Expect(getNodeCondition(nodeName, conditionType)).To(BeNil(), "last owner's deletion must clean the condition up")
	})

	It("does not recreate a condition for a deleting check the cache has not caught up with", func() {
		nodeName := uniq("stale-cache-node")
		createNode(nodeName)
		check := &readinessv1alpha1.NodeReadinessCheck{
			ObjectMeta: metav1.ObjectMeta{Name: uniq("stale-cache-check")},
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

		reconcileNode(&NodeReconciler{Client: k8sClient}, nodeName)
		Expect(getNodeCondition(nodeName, testCondCSI)).NotTo(BeNil())

		By("marking the check deleted and simulating its finalizer having already cleaned the node")
		Expect(k8sClient.Delete(ctx, check)).To(Succeed()) // finalizer keeps the object, deletionTimestamp set
		node := &corev1.Node{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: nodeName}, node)).To(Succeed())
		kept := make([]corev1.NodeCondition, 0, len(node.Status.Conditions))
		for _, c := range node.Status.Conditions {
			if c.Type != corev1.NodeConditionType(testCondCSI) {
				kept = append(kept, c)
			}
		}
		node.Status.Conditions = kept
		Expect(k8sClient.Status().Update(ctx, node)).To(Succeed())

		By("a reconciler whose cache sees the deletion skips the check outright")
		reconcileNode(&NodeReconciler{Client: k8sClient}, nodeName)
		Expect(getNodeCondition(nodeName, testCondCSI)).To(BeNil())

		By("a reconciler with a stale cache view must not recreate the condition either")
		watchClient, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme.Scheme})
		Expect(err).NotTo(HaveOccurred())
		staleClient := interceptor.NewClient(watchClient, interceptor.Funcs{
			List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if err := c.List(ctx, list, opts...); err != nil {
					return err
				}
				if checks, ok := list.(*readinessv1alpha1.NodeReadinessCheckList); ok {
					for i := range checks.Items {
						checks.Items[i].DeletionTimestamp = nil // the cache has not seen the delete yet
					}
				}
				return nil
			},
		})
		reconcileNode(&NodeReconciler{Client: staleClient, APIReader: k8sClient}, nodeName)
		Expect(getNodeCondition(nodeName, testCondCSI)).To(BeNil(), "stale cache must not resurrect a condition the finalizer cleaned up")

		By("letting the finalizer finish")
		_, err = cr.Reconcile(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, req.NamespacedName, &readinessv1alpha1.NodeReadinessCheck{}))).To(BeTrue())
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

	It("rejects malformed referenced names", func() {
		bad := []readinessv1alpha1.NodeReadinessCheckSpec{
			{ConditionType: testCondCSI, CSIDriver: &readinessv1alpha1.CSIDriverCheck{Name: "NOT A DNS NAME!"}},
			{ConditionType: testCondDS, DaemonSet: &readinessv1alpha1.DaemonSetCheck{Namespace: "Bad_NS", Name: "agent"}},
			{ConditionType: testCondDS, DaemonSet: &readinessv1alpha1.DaemonSetCheck{Namespace: "monitoring", Name: "agent..x"}},
			{ConditionType: testCondCSI, CSIDriver: &readinessv1alpha1.CSIDriverCheck{Name: ebsDriver},
				RemoveTaint: &readinessv1alpha1.TaintReference{Key: "bad key!", Effect: corev1.TaintEffectNoSchedule}},
		}
		for i, spec := range bad {
			c := &readinessv1alpha1.NodeReadinessCheck{ObjectMeta: metav1.ObjectMeta{Name: uniq("bad-name")}, Spec: spec}
			Expect(k8sClient.Create(ctx, c)).NotTo(Succeed(), "case %d must be rejected", i)
		}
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
