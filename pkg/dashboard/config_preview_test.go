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
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/dashboard/services/pods"
	"github.com/juicedata/juicefs-csi-driver/pkg/dashboard/services/pvcs"
)

type stubPodService struct {
	pods.PodService
	mountPods []corev1.Pod
}

func (s *stubPodService) ListMountPods(context.Context) ([]corev1.Pod, error) {
	return s.mountPods, nil
}

func TestListPVCWithSelectorHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, storagev1.AddToScheme(scheme))

	scFast := "jfs-fast"
	scSlow := "jfs-slow"
	scObjFast := &storagev1.StorageClass{
		ObjectMeta:  metav1.ObjectMeta{Name: scFast},
		Provisioner: config.DriverName,
	}
	scObjSlow := &storagev1.StorageClass{
		ObjectMeta:  metav1.ObjectMeta{Name: scSlow},
		Provisioner: config.DriverName,
	}
	pv1 := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "pv-1"},
		Spec: corev1.PersistentVolumeSpec{
			ClaimRef: &corev1.ObjectReference{Namespace: "ns-a", Name: "shared-pvc"},
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				CSI: &corev1.CSIPersistentVolumeSource{Driver: config.DriverName, VolumeHandle: "vol-1"},
			},
		},
	}
	pv2 := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "pv-2"},
		Spec: corev1.PersistentVolumeSpec{
			ClaimRef: &corev1.ObjectReference{Namespace: "ns-b", Name: "shared-pvc"},
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				CSI: &corev1.CSIPersistentVolumeSource{Driver: config.DriverName, VolumeHandle: "vol-2"},
			},
		},
	}
	pvc1 := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ns-a",
			Name:      "shared-pvc",
			Labels:    map[string]string{"team": "ai"},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			VolumeName:       "pv-1",
			StorageClassName: &scFast,
		},
	}
	pvc2 := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ns-b",
			Name:      "shared-pvc",
			Labels:    map[string]string{"team": "data"},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			VolumeName:       "pv-2",
			StorageClassName: &scSlow,
		},
	}

	pendingPVC := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "ns-c",
			Name:      "pending-pvc",
			Labels:    map[string]string{"team": "data"},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			StorageClassName: &scFast,
		},
	}

	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(scObjFast, scObjSlow, pv1, pv2, pvc1, pvc2, pendingPVC).Build()
	api := &API{
		cachedReader: cli,
		pvcSvc:       pvcs.NewPVCService(cli, false),
		podSvc:       &stubPodService{},
	}

	router := gin.New()
	router.POST("/api/v1/config/pvcs/selector", api.listPVCWithSelectorHandler())

	cm := corev1.ConfigMap{
		Data: map[string]string{
			"config.yaml": `mountPodPatch:
  - ceMountImage: juicedata/mount:ce-v1.4.0
  - pvcSelector:
      matchName: shared-pvc
  - pvcSelector:
      matchName: shared-pvc
      matchStorageClassName: jfs-fast
  - pvcSelector:
      matchLabels:
        team: data
`,
		},
	}
	body, err := json.Marshal(cm)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/config/pvcs/selector", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	var got [][]PVCWithMountPod
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	require.Len(t, got, 4)

	// Patch 0 has empty selector -> nil (all PVCs)
	assert.Nil(t, got[0])
	// Patch 1 matches shared-pvc across both namespaces
	require.Len(t, got[1], 2)
	assert.Equal(t, "ns-a", got[1][0].PVC.Namespace)
	assert.Equal(t, "ns-b", got[1][1].PVC.Namespace)
	// Patch 2 requires both matchName and matchStorageClassName -> only ns-a
	require.Len(t, got[2], 1)
	assert.Equal(t, "ns-a", got[2][0].PVC.Namespace)
	// Patch 3 matches label team=data -> ns-b (bound) and ns-c (pending with JuiceFS SC)
	require.Len(t, got[3], 2)
	assert.Equal(t, "ns-b", got[3][0].PVC.Namespace)
	assert.Equal(t, "ns-c", got[3][1].PVC.Namespace)
}

func TestPreviewConfigHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))

	scFast := "jfs-fast"
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "default",
			Name:      "train-pvc",
			UID:       "pvc-uid-1",
			Labels:    map[string]string{"app": "train"},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			StorageClassName: &scFast,
		},
	}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "gpu-node-1",
			Labels: map[string]string{"gpu": "true"},
		},
	}

	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pvc, node).Build()
	api := &API{cachedReader: cli}
	router := gin.New()
	router.POST("/api/v1/config/preview", api.previewConfig())

	draftYAML := `mountPodPatch:
  - eeMountImage: juicedata/mount:ee-5.4.0
    labels:
      tier: default
      shared: base
    mountOptions:
      - buffer-size=1G
  - pvcSelector:
      matchStorageClassName: jfs-fast
    eeMountImage: juicedata/mount:ee-5.4.6
    labels:
      shared: fast
  - pvcSelector:
      matchName: train-pvc
    nodeSelector:
      matchLabels:
        gpu: "true"
    mountOptions:
      - buffer-size=4G
`

	t.Run("without node skips nodeSelector patch and reports skippedByNode", func(t *testing.T) {
		payload, _ := json.Marshal(ConfigPreviewRequest{
			ConfigYAML:   &draftYAML,
			PVCNamespace: "default",
			PVCName:      "train-pvc",
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/config/preview", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)

		var resp ConfigPreviewResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, 3, resp.TotalPatches)
		assert.Equal(t, []int{2}, resp.SkippedByNode)
		require.Len(t, resp.MatchedPatches, 2)
		assert.Equal(t, 0, resp.MatchedPatches[0].Index)
		assert.Equal(t, 1, resp.MatchedPatches[1].Index)
		assert.Equal(t, "juicedata/mount:ee-5.4.6", resp.EffectivePatch.EEMountImage)
		assert.Equal(t, []string{"buffer-size=1G"}, resp.EffectivePatch.MountOptions)
		assert.Equal(t, map[string]string{"tier": "default", "shared": "fast"}, resp.EffectivePatch.Labels)

		byField := map[string]FieldSource{}
		for _, fs := range resp.FieldSources {
			byField[fs.Field] = fs
		}
		assert.Equal(t, 1, byField["eeMountImage"].PatchIndex)
		assert.Equal(t, []int{0}, byField["eeMountImage"].Overridden)
		assert.Equal(t, 1, byField["labels.shared"].PatchIndex)
		assert.Equal(t, []int{0}, byField["labels.shared"].Overridden)
		assert.Equal(t, 0, byField["labels.tier"].PatchIndex)
		assert.Empty(t, byField["labels.tier"].Overridden)
	})

	t.Run("with matching node includes nodeSelector patch", func(t *testing.T) {
		payload, _ := json.Marshal(ConfigPreviewRequest{
			ConfigYAML:   &draftYAML,
			PVCNamespace: "default",
			PVCName:      "train-pvc",
			NodeName:     "gpu-node-1",
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/config/preview", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)

		var resp ConfigPreviewResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Empty(t, resp.SkippedByNode)
		require.Len(t, resp.MatchedPatches, 3)
		assert.Equal(t, []string{"buffer-size=4G"}, resp.EffectivePatch.MountOptions)
		assert.Contains(t, resp.EffectiveYAML, "eeMountImage: juicedata/mount:ee-5.4.6")
		assert.Contains(t, resp.EffectiveYAML, "buffer-size=4G")
	})

	t.Run("empty draft previews empty config instead of reloading ConfigMap", func(t *testing.T) {
		empty := ""
		payload, _ := json.Marshal(ConfigPreviewRequest{
			ConfigYAML:   &empty,
			PVCNamespace: "default",
			PVCName:      "train-pvc",
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/config/preview", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)

		var resp ConfigPreviewResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, 0, resp.TotalPatches)
		assert.Empty(t, resp.MatchedPatches)
		assert.Empty(t, resp.EffectiveYAML)
	})

	t.Run("volume attribution matches first-wins merge and omits startupProbe", func(t *testing.T) {
		volYAML := `mountPodPatch:
  - volumes:
      - name: extra-a
        emptyDir: {}
    startupProbe:
      exec:
        command: ["true"]
  - volumes:
      - name: extra-a
        emptyDir: {}
  - volumes:
      - name: extra-b
        emptyDir: {}
`
		payload, _ := json.Marshal(ConfigPreviewRequest{
			ConfigYAML:   &volYAML,
			PVCNamespace: "default",
			PVCName:      "train-pvc",
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/config/preview", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)

		var resp ConfigPreviewResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		byField := map[string]FieldSource{}
		for _, fs := range resp.FieldSources {
			byField[fs.Field] = fs
		}
		assert.NotContains(t, byField, "startupProbe")
		assert.Equal(t, 0, byField["volumes"].PatchIndex)
		assert.Equal(t, []int{0, 2}, byField["volumes"].Contributors)
	})
}
