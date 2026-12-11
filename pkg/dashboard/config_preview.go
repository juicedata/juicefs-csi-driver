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
	"context"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/dashboard/services/pvcs"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

// matchPatchPVC mirrors pkg/config.(*MountPodPatch).matchPVC so dashboard
// previews match the exact runtime behavior of the CSI driver.
func matchPatchPVC(selector *config.PVCSelector, pvc *corev1.PersistentVolumeClaim) bool {
	if selector == nil {
		return true
	}
	if pvc == nil {
		return false
	}
	if selector.MatchName != "" && selector.MatchName != pvc.Name {
		return false
	}
	if selector.MatchStorageClassName != "" {
		if pvc.Spec.StorageClassName == nil {
			return false
		}
		return *pvc.Spec.StorageClassName == selector.MatchStorageClassName
	}
	sel, err := metav1.LabelSelectorAsSelector(&selector.LabelSelector)
	if err != nil {
		return false
	}
	return sel.Matches(labels.Set(pvc.Labels))
}

// matchPatchNode mirrors pkg/config.(*MountPodPatch).matchNode.
func matchPatchNode(selector *metav1.LabelSelector, node *corev1.Node) bool {
	if selector == nil {
		return true
	}
	if node == nil || node.Labels == nil {
		return false
	}
	sel, err := metav1.LabelSelectorAsSelector(selector)
	if err != nil {
		return false
	}
	return sel.Matches(labels.Set(node.Labels))
}

func (api *API) listJuiceFSPVCs(ctx context.Context) ([]corev1.PersistentVolumeClaim, error) {
	basic, err := api.pvcSvc.ListPVCsBasicInfo(ctx)
	if err != nil {
		return nil, err
	}
	if basic == nil || len(basic.PVCs) == 0 {
		return []corev1.PersistentVolumeClaim{}, nil
	}

	if api.enableManager {
		result := make([]corev1.PersistentVolumeClaim, 0, len(basic.PVCs))
		for _, item := range basic.PVCs {
			var pvc corev1.PersistentVolumeClaim
			if err := api.cachedReader.Get(ctx, types.NamespacedName{
				Namespace: item.Namespace,
				Name:      item.Name,
			}, &pvc); err == nil {
				result = append(result, pvc)
			}
		}
		return result, nil
	}

	wanted := make(map[types.NamespacedName]struct{}, len(basic.PVCs))
	for _, item := range basic.PVCs {
		wanted[types.NamespacedName{Namespace: item.Namespace, Name: item.Name}] = struct{}{}
	}
	var all corev1.PersistentVolumeClaimList
	if err := api.cachedReader.List(ctx, &all, &client.ListOptions{}); err != nil {
		return nil, err
	}
	result := make([]corev1.PersistentVolumeClaim, 0, len(wanted))
	for _, pvc := range all.Items {
		if _, ok := wanted[types.NamespacedName{Namespace: pvc.Namespace, Name: pvc.Name}]; ok {
			result = append(result, pvc)
		}
	}
	return result, nil
}

type ConfigPreviewRequest struct {
	ConfigYAML   string `json:"configYaml"`
	PVCNamespace string `json:"pvcNamespace"`
	PVCName      string `json:"pvcName"`
	NodeName     string `json:"nodeName"`
}

type MatchedPatchInfo struct {
	Index        int                   `json:"index"`
	PVCSelector  *config.PVCSelector   `json:"pvcSelector,omitempty"`
	NodeSelector *metav1.LabelSelector `json:"nodeSelector,omitempty"`
	Fields       []string              `json:"fields"`
}

type FieldSource struct {
	Field      string `json:"field"`
	PatchIndex int    `json:"patchIndex"`
	Overridden []int  `json:"overridden,omitempty"`
	Mode       string `json:"mode"`
}

type ConfigPreviewResponse struct {
	PVC            pvcs.PVCBasicInfo    `json:"pvc"`
	StorageClass   string               `json:"storageClass,omitempty"`
	PVCLabels      map[string]string    `json:"pvcLabels,omitempty"`
	NodeName       string               `json:"nodeName,omitempty"`
	NodeLabels     map[string]string    `json:"nodeLabels,omitempty"`
	TotalPatches   int                  `json:"totalPatches"`
	MatchedPatches []MatchedPatchInfo   `json:"matchedPatches"`
	SkippedByNode  []int                `json:"skippedByNode,omitempty"`
	EffectivePatch config.MountPodPatch `json:"effectivePatch"`
	EffectiveYAML  string               `json:"effectiveYaml"`
	FieldSources   []FieldSource        `json:"fieldSources"`
}

type patchFieldContribution struct {
	field string
	mode  string // "replace" | "merge" | "append"
}

func collectPatchContributions(mp config.MountPodPatch) []patchFieldContribution {
	var out []patchFieldContribution
	add := func(field, mode string) {
		out = append(out, patchFieldContribution{field: field, mode: mode})
	}
	if mp.CEMountImage != "" {
		add("ceMountImage", "replace")
	}
	if mp.EEMountImage != "" {
		add("eeMountImage", "replace")
	}
	if mp.ImagePullPolicy != "" {
		add("imagePullPolicy", "replace")
	}
	if mp.HostNetwork != nil {
		add("hostNetwork", "replace")
	}
	if mp.HostPID != nil {
		add("hostPID", "replace")
	}
	if mp.DNSConfig != nil {
		add("dnsConfig", "replace")
	}
	if mp.DNSPolicy != "" {
		add("dnsPolicy", "replace")
	}
	if mp.HostnameKey != "" {
		add("hostnameKey", "replace")
	}
	if mp.LivenessProbe != nil {
		add("livenessProbe", "replace")
	}
	if mp.ReadinessProbe != nil {
		add("readinessProbe", "replace")
	}
	if mp.StartupProbe != nil {
		add("startupProbe", "replace")
	}
	if mp.Lifecycle != nil {
		add("lifecycle", "replace")
	}
	if len(mp.Labels) > 0 {
		keys := make([]string, 0, len(mp.Labels))
		for k := range mp.Labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			add("labels."+k, "merge")
		}
	}
	if len(mp.Annotations) > 0 {
		keys := make([]string, 0, len(mp.Annotations))
		for k := range mp.Annotations {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			add("annotations."+k, "merge")
		}
	}
	if mp.Resources != nil {
		add("resources", "replace")
	}
	if mp.ResourcePercentages != nil {
		add("resourcePercentages", "replace")
	}
	if mp.TerminationGracePeriodSeconds != nil {
		add("terminationGracePeriodSeconds", "replace")
	}
	if len(mp.Volumes) > 0 {
		add("volumes", "append")
	}
	if len(mp.VolumeMounts) > 0 {
		add("volumeMounts", "append")
	}
	if len(mp.VolumeDevices) > 0 {
		add("volumeDevices", "append")
	}
	if mp.InitContainers != nil {
		add("initContainers", "replace")
	}
	if mp.Env != nil {
		add("env", "replace")
	}
	if mp.MountOptions != nil {
		add("mountOptions", "replace")
	}
	if mp.CacheDirs != nil {
		add("cacheDirs", "replace")
	}
	return out
}

func buildConfigPreview(cfg *config.Config, pvc *corev1.PersistentVolumeClaim, node *corev1.Node) ConfigPreviewResponse {
	resp := ConfigPreviewResponse{
		PVC: pvcs.PVCBasicInfo{
			Namespace: pvc.Namespace,
			Name:      pvc.Name,
			UID:       string(pvc.UID),
		},
		PVCLabels:      pvc.Labels,
		TotalPatches:   len(cfg.MountPodPatch),
		MatchedPatches: []MatchedPatchInfo{},
		FieldSources:   []FieldSource{},
	}
	if pvc.Spec.StorageClassName != nil {
		resp.StorageClass = *pvc.Spec.StorageClassName
	}
	if node != nil {
		resp.NodeName = node.Name
		resp.NodeLabels = node.Labels
	}

	fieldIndex := make(map[string]int)
	for i, mp := range cfg.MountPodPatch {
		if !matchPatchPVC(mp.PVCSelector, pvc) {
			continue
		}
		if mp.NodeSelector != nil && !matchPatchNode(mp.NodeSelector, node) {
			resp.SkippedByNode = append(resp.SkippedByNode, i)
			continue
		}
		contribs := collectPatchContributions(mp)
		fieldNames := make([]string, 0, len(contribs))
		for _, ct := range contribs {
			fieldNames = append(fieldNames, ct.field)
			if pos, exists := fieldIndex[ct.field]; exists {
				prev := &resp.FieldSources[pos]
				if ct.mode != "append" {
					prev.Overridden = append(prev.Overridden, prev.PatchIndex)
				}
				prev.PatchIndex = i
			} else {
				fieldIndex[ct.field] = len(resp.FieldSources)
				resp.FieldSources = append(resp.FieldSources, FieldSource{
					Field:      ct.field,
					PatchIndex: i,
					Mode:       ct.mode,
				})
			}
		}
		resp.MatchedPatches = append(resp.MatchedPatches, MatchedPatchInfo{
			Index:        i,
			PVCSelector:  mp.PVCSelector,
			NodeSelector: mp.NodeSelector,
			Fields:       fieldNames,
		})
	}

	effective := cfg.GenMountPodPatch(config.JfsSetting{PVC: pvc}, false, node)
	if len(effective.Labels) == 0 {
		effective.Labels = nil
	}
	if len(effective.Annotations) == 0 {
		effective.Annotations = nil
	}
	resp.EffectivePatch = effective

	if raw, err := yaml.Marshal(effective); err == nil {
		s := strings.TrimSpace(string(raw))
		if s == "{}" {
			s = ""
		}
		resp.EffectiveYAML = s
	}

	return resp
}

func (api *API) previewConfig() gin.HandlerFunc {
	return func(c *gin.Context) {
		var req ConfigPreviewRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		req.PVCNamespace = strings.TrimSpace(req.PVCNamespace)
		req.PVCName = strings.TrimSpace(req.PVCName)
		req.NodeName = strings.TrimSpace(req.NodeName)
		if req.PVCNamespace == "" || req.PVCName == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "pvcNamespace and pvcName are required"})
			return
		}

		cfg := &config.Config{}
		if strings.TrimSpace(req.ConfigYAML) != "" {
			if err := cfg.Unmarshal([]byte(req.ConfigYAML)); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
		} else {
			if err := config.LoadFromConfigMap(c, api.client); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			cfg = config.GlobalConfig
		}

		var pvc corev1.PersistentVolumeClaim
		if err := api.cachedReader.Get(c, types.NamespacedName{
			Namespace: req.PVCNamespace,
			Name:      req.PVCName,
		}, &pvc); err != nil {
			if k8serrors.IsNotFound(err) {
				c.JSON(http.StatusNotFound, gin.H{"error": "PVC not found"})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}

		var node *corev1.Node
		if req.NodeName != "" {
			var n corev1.Node
			if err := api.cachedReader.Get(c, types.NamespacedName{Name: req.NodeName}, &n); err != nil {
				if k8serrors.IsNotFound(err) {
					c.JSON(http.StatusNotFound, gin.H{"error": "Node not found"})
					return
				}
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			node = &n
		}

		c.JSON(http.StatusOK, buildConfigPreview(cfg, &pvc, node))
	}
}
