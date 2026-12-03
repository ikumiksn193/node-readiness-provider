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
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	readinessv1alpha1 "github.com/node-readiness-provider/node-readiness-provider/api/v1alpha1"
)

const (
	benchmarkSelected = "selected"
	benchmarkOther    = "other"
)

func BenchmarkRequestsForCheck5000Nodes(b *testing.B) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		b.Fatal(err)
	}

	objects := make([]client.Object, 0, 5000)
	for i := range 5000 {
		group := benchmarkOther
		if i%10 == 0 {
			group = benchmarkSelected
		}
		objects = append(objects, &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name:   fmt.Sprintf("node-%04d", i),
				Labels: map[string]string{"benchmark-group": group},
			},
		})
	}

	r := &NodeReconciler{
		Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build(),
	}
	ctx := context.Background()

	benchmarks := []struct {
		name     string
		selector *metav1.LabelSelector
		want     int
	}{
		{name: "all-nodes", want: 5000},
		{
			name:     "ten-percent-selector",
			selector: &metav1.LabelSelector{MatchLabels: map[string]string{"benchmark-group": benchmarkSelected}},
			want:     500,
		},
	}

	for _, benchmark := range benchmarks {
		b.Run(benchmark.name, func(b *testing.B) {
			check := &readinessv1alpha1.NodeReadinessCheck{
				Spec: readinessv1alpha1.NodeReadinessCheckSpec{NodeSelector: benchmark.selector},
			}
			b.ReportAllocs()
			b.ReportMetric(5000, "cluster-nodes")
			b.ResetTimer()
			for range b.N {
				requests := r.requestsForCheck(ctx, check)
				if len(requests) != benchmark.want {
					b.Fatalf("got %d requests, want %d", len(requests), benchmark.want)
				}
			}
		})
	}
}
