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

// Package metrics defines the controller-owned Prometheus metrics. They are
// registered with the controller-runtime registry so they are served from the
// same /metrics endpoint as the workqueue and reconcile metrics.
package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

const (
	namespace          = "node_readiness_provider"
	labelConditionType = "condition_type"
)

var (
	// ConditionWrites counts Node condition writes, by condition type and the
	// reason the write happened. A stable cluster should show ~0/s.
	ConditionWrites = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "node_condition_writes_total",
		Help:      "Node conditions written to nodes/status, by condition type and cause (created, transition, detail, heartbeat, removed).",
	}, []string{labelConditionType, "cause"})

	// ConditionSkips counts evaluations whose result matched the Node and
	// therefore produced no write. Compare with ConditionWrites to confirm
	// writes happen only on change.
	ConditionSkips = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "node_condition_skips_total",
		Help:      "Condition evaluations that matched the Node and were not written.",
	}, []string{labelConditionType})

	// NodeStatusPatches counts nodes/status patch requests by outcome.
	NodeStatusPatches = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "node_status_patches_total",
		Help:      "nodes/status patch requests issued by the controller, by result (success, conflict, too_many_requests, error).",
	}, []string{"result"})

	// TaintRemovals counts startup-taint removals in standalone mode.
	TaintRemovals = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace,
		Name:      "taint_removals_total",
		Help:      "Startup taints removed in standalone mode, by result (success, stale, error).",
	}, []string{"result"})

	// CheckNodes reports, per NodeReadinessCheck, how many selected nodes are
	// satisfied / unsatisfied as of the last status reconcile.
	CheckNodes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "check_nodes",
		Help:      "Selected nodes per NodeReadinessCheck, by state (satisfied, unsatisfied).",
	}, []string{"check", labelConditionType, "state"})

	// CheckAccepted is 1 when the check's Accepted condition is True.
	CheckAccepted = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "check_accepted",
		Help:      "1 if the NodeReadinessCheck is Accepted (configuration valid, no condition-type conflict), else 0.",
	}, []string{"check", labelConditionType})
)

func init() {
	metrics.Registry.MustRegister(
		ConditionWrites, ConditionSkips, NodeStatusPatches, TaintRemovals, CheckNodes, CheckAccepted,
	)
}

// Causes for ConditionWrites.
const (
	CauseCreated    = "created"
	CauseTransition = "transition"
	CauseDetail     = "detail"
	CauseHeartbeat  = "heartbeat"
	CauseRemoved    = "removed"
)

// Results for NodeStatusPatches / TaintRemovals.
const (
	ResultSuccess         = "success"
	ResultConflict        = "conflict"
	ResultTooManyRequests = "too_many_requests"
	ResultStale           = "stale"
	ResultError           = "error"
)
