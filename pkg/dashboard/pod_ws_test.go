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

package dashboard

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type recordingPodService struct {
	SimpleMockPodService
	calls []string
}

func (r *recordingPodService) WatchPodLogs(_ *gin.Context, namespace, name, container string) error {
	r.calls = append(r.calls, "logs")
	return nil
}

func (r *recordingPodService) StatsPod(_ *gin.Context, namespace, name, container string) {
	r.calls = append(r.calls, "stats")
}

func podWithContainer(namespace, name, container string, labels map[string]string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: labels},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: container}}},
	}
}

func TestWebsocketPodEndpointsScope(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		podWithContainer("kube-system", "juicefs-mount-pod", "jfs-mount",
			map[string]string{"app.kubernetes.io/name": "juicefs-mount"}),
		podWithContainer("kube-system", "juicefs-csi-node-abc", "juicefs-plugin",
			map[string]string{"app.kubernetes.io/name": "juicefs-csi-driver", "app": "juicefs-csi-node"}),
		podWithContainer("other-team", "unrelated", "app", nil),
	).Build()
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		path   string
		accept bool
	}{
		{"kube-system/juicefs-mount-pod/jfs-mount/logs", true},
		{"kube-system/juicefs-mount-pod/jfs-mount/stats", true},
		{"kube-system/juicefs-mount-pod/other/stats", false},
		{"kube-system/juicefs-csi-node-abc/juicefs-plugin/logs", true},
		{"kube-system/juicefs-csi-node-abc/juicefs-plugin/stats", false},
		{"other-team/unrelated/app/logs", false},
		{"other-team/does-not-exist/app/logs", false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			svc := &recordingPodService{}
			router := gin.New()
			(&API{cachedReader: reader, mgrClient: reader, podSvc: svc}).Handle(router.Group("/api/v1"))
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/ws/pod/"+tc.path, nil))
			if got := len(svc.calls) == 1; got != tc.accept {
				t.Fatalf("accepted = %v, want %v (status %d, calls %v)", got, tc.accept, w.Code, svc.calls)
			}
			if !tc.accept && w.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404", w.Code)
			}
		})
	}
}
