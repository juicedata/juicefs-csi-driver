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

package pods

import (
	"context"
	"sort"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func appPodFixtures() []client.Object {
	created := time.Now().Add(-time.Hour)
	pod := func(name string, lbls map[string]string, claim string) *corev1.Pod {
		// the app pod index dedups by UID and orders by creation time
		created = created.Add(time.Second)
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name, Labels: lbls,
			UID: types.UID("uid-" + name), CreationTimestamp: metav1.NewTime(created)}}
		if claim != "" {
			p.Spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}}}
		}
		return p
	}
	pvc := func(name, volume string) *corev1.PersistentVolumeClaim {
		return &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name},
			Spec: corev1.PersistentVolumeClaimSpec{VolumeName: volume}}
	}
	pv := func(name, driver string) *corev1.PersistentVolume {
		return &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: corev1.PersistentVolumeSpec{PersistentVolumeSource: corev1.PersistentVolumeSource{
				CSI: &corev1.CSIPersistentVolumeSource{Driver: driver}}}}
	}
	return []client.Object{
		pv("jfs-pv", "csi.juicefs.com"), pv("ebs-pv", "ebs.csi.aws.com"),
		pvc("jfs-claim", "jfs-pv"), pvc("ebs-claim", "ebs-pv"), pvc("unbound-claim", ""),
		pod("labelled", map[string]string{"juicefs-uniqueid": "jfs-pv"}, ""),
		pod("sidecar", map[string]string{"done.sidecar.juicefs.com/inject": "true"}, ""),
		pod("jfs-pvc-only", nil, "jfs-claim"),
		// the app pod list shows pods with an unbound PVC, as it can't tell yet
		pod("unbound-pvc", nil, "unbound-claim"),
		pod("ebs-only", nil, "ebs-claim"),
		pod("no-volume", nil, ""),
		// system pods are never app pods, even with the label
		pod("mount-pod", map[string]string{"app.kubernetes.io/name": "juicefs-mount", "juicefs-uniqueid": "jfs-pv"}, ""),
	}
}

func appPodNames(t *testing.T, svc PodService) []string {
	t.Helper()
	pods, err := svc.ListAllAppPods(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(pods))
	for _, p := range pods {
		names = append(names, p.Name)
	}
	sort.Strings(names)
	return names
}

func newFakeClient(t *testing.T, objs []client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func TestCachePodServiceListAllAppPods(t *testing.T) {
	objs := appPodFixtures()
	c := newFakeClient(t, objs)
	svc := NewPodService(c, nil, nil, true).(*CachePodService)
	// populate the app pod index the same way the manager does
	for _, o := range objs {
		if _, ok := o.(*corev1.Pod); !ok {
			continue
		}
		req := reconcile.Request{NamespacedName: types.NamespacedName{Namespace: o.GetNamespace(), Name: o.GetName()}}
		if _, err := svc.Reconcile(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}

	got := appPodNames(t, svc)
	want := []string{"jfs-pvc-only", "labelled", "sidecar", "unbound-pvc"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}

	// a pod deleted after indexing is skipped, not an error
	if err := c.Delete(context.Background(), &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "sidecar"}}); err != nil {
		t.Fatal(err)
	}
	if got := appPodNames(t, svc); len(got) != 3 {
		t.Fatalf("after delete got %v, want 3 pods", got)
	}
}

func TestPodServiceListAllAppPods(t *testing.T) {
	svc := NewPodService(newFakeClient(t, appPodFixtures()), nil, nil, false)
	if _, ok := svc.(*podService); !ok {
		t.Fatalf("expected the uncached service, got %T", svc)
	}
	// without the cache only labelled pods are found
	got := appPodNames(t, svc)
	if len(got) != 2 || got[0] != "labelled" || got[1] != "sidecar" {
		t.Fatalf("got %v, want [labelled sidecar]", got)
	}
}
