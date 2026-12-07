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
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestExecAllowed(t *testing.T) {
	const sysNamespace = "juicefs-system"
	newPod := func(namespace string, labels map[string]string, containers ...string) *corev1.Pod {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Labels: labels}}
		for _, name := range containers {
			pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: name})
		}
		return pod
	}
	mountLabels := map[string]string{"app.kubernetes.io/name": "juicefs-mount"}
	sidecarLabels := map[string]string{"done.sidecar.juicefs.com/inject": "true"}

	tests := []struct {
		name      string
		pod       *corev1.Pod
		container string
		want      bool
	}{
		{"mount pod", newPod(sysNamespace, mountLabels, "jfs-mount"), "jfs-mount", true},
		{"mount pod in another namespace", newPod("default", mountLabels, "jfs-mount"), "jfs-mount", false},
		{"missing container", newPod(sysNamespace, mountLabels, "jfs-mount"), "other", false},
		{"csi node", newPod(sysNamespace, map[string]string{"app": "juicefs-csi-node"}, "juicefs-plugin"), "juicefs-plugin", true},
		{"csi controller", newPod(sysNamespace, map[string]string{"app": "juicefs-csi-controller"}, "juicefs-plugin"), "juicefs-plugin", true},
		{"csi node in another namespace", newPod("default", map[string]string{"app": "juicefs-csi-node"}, "juicefs-plugin"), "juicefs-plugin", false},
		{"dashboard", newPod(sysNamespace, map[string]string{"app": "juicefs-csi-dashboard", "app.kubernetes.io/name": "juicefs-csi-driver"}, "dashboard"), "dashboard", false},
		{"cache group worker", newPod("cache", map[string]string{"app.kubernetes.io/name": "juicefs-cache-group-worker", "app.kubernetes.io/managed-by": "juicefs-operator"}, "juicefs-cg-worker"), "juicefs-cg-worker", true},
		{"sync worker", newPod("sync", map[string]string{"app.kubernetes.io/name": "juicefs-sync-worker", "app.kubernetes.io/managed-by": "juicefs-operator"}, "juicefs-sync"), "juicefs-sync", true},
		{"operator itself", newPod("juicefs-operator", map[string]string{"app.kubernetes.io/name": "juicefs-operator", "app.kubernetes.io/managed-by": "Helm"}, "manager"), "manager", false},
		{"sidecar container", newPod("default", sidecarLabels, "app", "jfs-mount"), "jfs-mount", true},
		{"numbered sidecar container", newPod("default", sidecarLabels, "app", "jfs-mount-1"), "jfs-mount-1", true},
		{"app container next to sidecar", newPod("default", sidecarLabels, "app", "jfs-mount"), "app", false},
		{"app pod", newPod("default", map[string]string{"app": "web"}, "web"), "web", false},
		{"system pod", newPod("kube-system", nil, "coredns"), "coredns", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := execAllowed(tt.pod, tt.container, sysNamespace); got != tt.want {
				t.Errorf("execAllowed() = %v, want %v", got, tt.want)
			}
		})
	}
}
