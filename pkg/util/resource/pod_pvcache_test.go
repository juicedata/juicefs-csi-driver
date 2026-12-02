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

package resource

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	k8s "github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
)

func newBoundPVAndPVC(pvcUID types.UID, mountOption string) (*corev1.PersistentVolume, *corev1.PersistentVolumeClaim) {
	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "pv-a"},
		Spec: corev1.PersistentVolumeSpec{
			MountOptions: []string{mountOption},
			ClaimRef:     &corev1.ObjectReference{Name: "pvc-a", Namespace: "default", UID: pvcUID},
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				CSI: &corev1.CSIPersistentVolumeSource{Driver: config.DriverName, VolumeHandle: "pv-a"},
			},
		},
		Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeBound},
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "pvc-a", Namespace: "default", UID: pvcUID},
		Spec:       corev1.PersistentVolumeClaimSpec{VolumeName: "pv-a"},
		Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
	}
	return pv, pvc
}

func TestIsPVAndPVCConsistent(t *testing.T) {
	pv, pvc := newBoundPVAndPVC("uid-1", "a")
	if !isPVAndPVCConsistent(pv, pvc) {
		t.Fatal("expected consistent")
	}

	// claimRef UID not filled yet (pre-bound static pv)
	pv2 := pv.DeepCopy()
	pv2.Spec.ClaimRef.UID = ""
	if !isPVAndPVCConsistent(pv2, pvc) {
		t.Fatal("empty claimRef UID should be treated as consistent")
	}

	pvc2 := pvc.DeepCopy()
	pvc2.UID = "uid-2"
	if isPVAndPVCConsistent(pv, pvc2) {
		t.Fatal("different UID should be inconsistent")
	}

	pvc3 := pvc.DeepCopy()
	pvc3.Spec.VolumeName = "pv-b"
	if isPVAndPVCConsistent(pv, pvc3) {
		t.Fatal("different volumeName should be inconsistent")
	}
}

func TestGetPVWithVolumeHandleOrAppInfo_RefreshOnRecreate(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset()
	client := k8s.NewClientWithInterface(clientset)
	ttl := time.Minute

	oldPV, oldPVC := newBoundPVAndPVC("uid-old", "old")
	if _, err := clientset.CoreV1().PersistentVolumes().Create(ctx, oldPV, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := clientset.CoreV1().PersistentVolumeClaims("default").Create(ctx, oldPVC, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	// warm the cache
	pv, pvc, err := getPVWithVolumeHandleOrAppInfo(ctx, client, "pv-a", nil, ttl)
	if err != nil || pv.Spec.MountOptions[0] != "old" || pvc.UID != "uid-old" {
		t.Fatalf("unexpected first result: pv=%v pvc=%v err=%v", pv, pvc, err)
	}

	// recreate pvc only with the same name: the cached pv still points to the old pvc UID,
	// and the pvc is not cached yet, so the mismatch must be detected and refreshed.
	newPV, newPVC := newBoundPVAndPVC("uid-new", "new")
	_ = clientset.CoreV1().PersistentVolumeClaims("default").Delete(ctx, "pvc-a", metav1.DeleteOptions{})
	_ = clientset.CoreV1().PersistentVolumes().Delete(ctx, "pv-a", metav1.DeleteOptions{})
	client.InvalidatePersistentVolumeClaimCache("pvc-a", "default")
	if _, err := clientset.CoreV1().PersistentVolumes().Create(ctx, newPV, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := clientset.CoreV1().PersistentVolumeClaims("default").Create(ctx, newPVC, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	pv, pvc, err = getPVWithVolumeHandleOrAppInfo(ctx, client, "pv-a", nil, ttl)
	if err != nil {
		t.Fatal(err)
	}
	if pv.Spec.MountOptions[0] != "new" || pvc.UID != "uid-new" {
		t.Fatalf("expected refreshed pv/pvc, got mountOptions=%v pvcUID=%s", pv.Spec.MountOptions, pvc.UID)
	}

	// the next lookup is served from the refreshed cache
	pv, pvc, err = getPVWithVolumeHandleOrAppInfo(ctx, client, "pv-a", nil, ttl)
	if err != nil || pv.Spec.MountOptions[0] != "new" || pvc.UID != "uid-new" {
		t.Fatalf("unexpected cached result: pv=%v pvc=%v err=%v", pv, pvc, err)
	}
}

func TestGetPVWithVolumeHandleOrAppInfo_PVCDeletedInvalidatesPV(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset()
	client := k8s.NewClientWithInterface(clientset)
	ttl := time.Minute

	oldPV, _ := newBoundPVAndPVC("uid-old", "old")
	if _, err := clientset.CoreV1().PersistentVolumes().Create(ctx, oldPV, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// pvc does not exist: pv is cached on first lookup, then must be dropped
	if _, _, err := getPVWithVolumeHandleOrAppInfo(ctx, client, "pv-a", nil, ttl); err != nil {
		t.Fatal(err)
	}

	updated := oldPV.DeepCopy()
	updated.Spec.MountOptions = []string{"updated"}
	if _, err := clientset.CoreV1().PersistentVolumes().Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	pv, _, err := getPVWithVolumeHandleOrAppInfo(ctx, client, "pv-a", nil, ttl)
	if err != nil {
		t.Fatal(err)
	}
	if pv.Spec.MountOptions[0] != "updated" {
		t.Fatalf("expected pv re-read from api-server, got %v", pv.Spec.MountOptions)
	}
}
