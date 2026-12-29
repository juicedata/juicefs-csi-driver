/*
Copyright 2026 Juicedata Inc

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
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
)

func TestRequeueOf(t *testing.T) {
	passed := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	tests := []struct {
		name        string
		annotations map[string]string
		result      Result
		want        reconcile.Result
	}{
		{
			name:   "driver asks to look again later",
			result: Result{RequeueAfter: 10 * time.Second},
			want:   reconcile.Result{Requeue: true, RequeueAfter: 10 * time.Second},
		},
		{
			name:        "driver asks to look again later after the delete delay has passed",
			annotations: map[string]string{common.DeleteDelayAtKey: passed},
			result:      Result{RequeueAfter: 10 * time.Second},
			want:        reconcile.Result{Requeue: true, RequeueAfter: 10 * time.Second},
		},
		{
			name:        "delete delay has passed",
			annotations: map[string]string{common.DeleteDelayAtKey: passed},
			want:        reconcile.Result{Requeue: true},
		},
		{
			name:   "requeue immediately",
			result: Result{RequeueImmediately: true},
			want:   reconcile.Result{Requeue: true},
		},
		{
			name: "nothing to do",
			want: reconcile.Result{Requeue: true, RequeueAfter: 10 * time.Minute},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "mount-pod", Annotations: tt.annotations}}
			got, err := requeueOf(pod, tt.result)
			if err != nil {
				t.Fatalf("requeueOf() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("requeueOf() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
