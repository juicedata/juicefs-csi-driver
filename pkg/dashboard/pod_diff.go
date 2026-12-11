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
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
)

func findMountContainer(pod *corev1.Pod) *corev1.Container {
	if pod == nil || len(pod.Spec.Containers) == 0 {
		return nil
	}
	for i := range pod.Spec.Containers {
		if pod.Spec.Containers[i].Name == common.MountContainerName {
			return &pod.Spec.Containers[i]
		}
	}
	return &pod.Spec.Containers[0]
}

func alignResourceList(actual, desired corev1.ResourceList) corev1.ResourceList {
	if len(actual) == 0 {
		return nil
	}
	out := make(corev1.ResourceList, len(actual))
	for k, v := range actual {
		if dv, ok := desired[k]; ok && v.Cmp(dv) == 0 {
			// Preserve formatting (e.g. "8000m" vs "8") when quantities are equal.
			out[k] = dv.DeepCopy()
		} else {
			out[k] = v.DeepCopy()
		}
	}
	return out
}

func alignResources(actual, desired corev1.ResourceRequirements) corev1.ResourceRequirements {
	return corev1.ResourceRequirements{
		Requests: alignResourceList(actual.Requests, desired.Requests),
		Limits:   alignResourceList(actual.Limits, desired.Limits),
	}
}

func optionKey(opt string) string {
	idx := strings.IndexByte(opt, '=')
	if idx >= 0 {
		return strings.TrimSpace(opt[:idx])
	}
	return strings.TrimSpace(opt)
}

func stripOuterQuotes(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '\'' && s[len(s)-1] == '\'') || (s[0] == '"' && s[len(s)-1] == '"') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// parseMountOptionsFromPod extracts the "-o <opts>" option list from the mount
// container command.
func parseMountOptionsFromPod(pod *corev1.Pod) ([]string, bool) {
	c := findMountContainer(pod)
	if c == nil || len(c.Command) == 0 {
		return nil, false
	}
	script := strings.Join(c.Command, " ")
	lines := strings.Split(script, "\n")
	var rawOpts string
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		idx := strings.Index(line, " -o ")
		if idx < 0 {
			continue
		}
		rest := strings.TrimSpace(line[idx+4:])
		if rest == "" {
			continue
		}
		if rest[0] == '\'' || rest[0] == '"' {
			quote := rest[0]
			if end := strings.IndexByte(rest[1:], quote); end >= 0 {
				rawOpts = rest[1 : 1+end]
				break
			}
		}
		fields := strings.Fields(rest)
		if len(fields) > 0 {
			rawOpts = stripOuterQuotes(fields[0])
			break
		}
	}
	if rawOpts == "" {
		return nil, false
	}

	parts := strings.Split(rawOpts, ",")
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		opt := strings.TrimSpace(p)
		if opt == "" {
			continue
		}
		if _, dup := seen[opt]; dup {
			continue
		}
		seen[opt] = struct{}{}
		out = append(out, opt)
	}
	return out, true
}

func isInternalMountVolume(name string) bool {
	if config.IsInterVolume(name) {
		return true
	}
	return name == config.JfsFuseFdPathName ||
		name == "updatedb" ||
		name == "jfs-root-dir" ||
		name == "jfs-check-mount" ||
		strings.HasPrefix(name, "jfs-dir") ||
		strings.HasPrefix(name, "cachedir-") ||
		strings.HasPrefix(name, "hostpath-") ||
		strings.HasPrefix(name, "kube-api-access-")
}

// syncOldSettingFromMountPod reconciles oldSetting with the actual running
// mount pod spec when the shared PV secret no longer matches the pod's hash
// (for example, another mount pod for the same PV updated the shared secret
// with newer config, or RevertSetting fell back to ParseSetting).
func syncOldSettingFromMountPod(oldSetting, newSetting *config.JfsSetting, pod *corev1.Pod) {
	if oldSetting == nil || pod == nil {
		return
	}
	c := findMountContainer(pod)
	if c == nil {
		return
	}
	if oldSetting.Attr == nil {
		oldSetting.Attr = &config.PodAttr{}
	}
	var newAttr *config.PodAttr
	if newSetting != nil {
		newAttr = newSetting.Attr
	}

	oldSetting.Attr.Image = c.Image

	if newAttr != nil && newAttr.ImagePullPolicy != "" {
		oldSetting.Attr.ImagePullPolicy = c.ImagePullPolicy
	} else if c.ImagePullPolicy != "" &&
		c.ImagePullPolicy != corev1.PullIfNotPresent &&
		c.ImagePullPolicy != corev1.PullAlways {
		oldSetting.Attr.ImagePullPolicy = c.ImagePullPolicy
	} else {
		oldSetting.Attr.ImagePullPolicy = ""
	}

	var desiredRes corev1.ResourceRequirements
	if newAttr != nil {
		desiredRes = newAttr.Resources
	}
	oldSetting.Attr.Resources = alignResources(c.Resources, desiredRes)

	oldSetting.Attr.HostNetwork = pod.Spec.HostNetwork
	oldSetting.Attr.HostPID = pod.Spec.HostPID
	oldSetting.Attr.DNSConfig = pod.Spec.DNSConfig
	if newAttr != nil && newAttr.DNSPolicy != "" {
		oldSetting.Attr.DNSPolicy = pod.Spec.DNSPolicy
	} else if pod.Spec.DNSPolicy != "" && pod.Spec.DNSPolicy != corev1.DNSClusterFirst {
		oldSetting.Attr.DNSPolicy = pod.Spec.DNSPolicy
	} else {
		oldSetting.Attr.DNSPolicy = ""
	}

	if newAttr != nil && newAttr.TerminationGracePeriodSeconds != nil {
		oldSetting.Attr.TerminationGracePeriodSeconds = pod.Spec.TerminationGracePeriodSeconds
	} else if pod.Spec.TerminationGracePeriodSeconds != nil && *pod.Spec.TerminationGracePeriodSeconds != 10 {
		oldSetting.Attr.TerminationGracePeriodSeconds = pod.Spec.TerminationGracePeriodSeconds
	} else {
		oldSetting.Attr.TerminationGracePeriodSeconds = nil
	}

	oldSetting.Attr.LivenessProbe = c.LivenessProbe
	oldSetting.Attr.ReadinessProbe = c.ReadinessProbe
	oldSetting.Attr.StartupProbe = c.StartupProbe
	if newAttr != nil && newAttr.Lifecycle != nil {
		oldSetting.Attr.Lifecycle = c.Lifecycle
	} else {
		oldSetting.Attr.Lifecycle = nil
	}
	oldSetting.Attr.InitContainers = pod.Spec.InitContainers

	var env []corev1.EnvVar
	for _, e := range c.Env {
		if _, internal := config.CSISetEnvMap[e.Name]; internal {
			continue
		}
		if e.ValueFrom != nil &&
			e.ValueFrom.SecretKeyRef != nil &&
			oldSetting.SecretName != "" &&
			e.ValueFrom.SecretKeyRef.Name == oldSetting.SecretName {
			continue
		}
		env = append(env, e)
	}
	oldSetting.Attr.Env = env

	var volumes []corev1.Volume
	for _, v := range pod.Spec.Volumes {
		if !isInternalMountVolume(v.Name) {
			volumes = append(volumes, v)
		}
	}
	oldSetting.Attr.Volumes = volumes

	var volumeMounts []corev1.VolumeMount
	for _, vm := range c.VolumeMounts {
		if !isInternalMountVolume(vm.Name) {
			volumeMounts = append(volumeMounts, vm)
		}
	}
	oldSetting.Attr.VolumeMounts = volumeMounts

	var volumeDevices []corev1.VolumeDevice
	for _, vd := range c.VolumeDevices {
		if !isInternalMountVolume(vd.Name) {
			volumeDevices = append(volumeDevices, vd)
		}
	}
	oldSetting.Attr.VolumeDevices = volumeDevices

	// Reconcile user-configured labels/annotations without pulling in K8s/CNI/CSI internals.
	reconcileMap := func(oldMap, newMap, podMap map[string]string) map[string]string {
		keys := make(map[string]struct{}, len(oldMap)+len(newMap))
		for k := range oldMap {
			keys[k] = struct{}{}
		}
		for k := range newMap {
			keys[k] = struct{}{}
		}
		if len(keys) == 0 {
			return nil
		}
		out := make(map[string]string)
		for k := range keys {
			if v, ok := podMap[k]; ok {
				out[k] = v
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	var newLabels, newAnnotations map[string]string
	if newAttr != nil {
		newLabels = newAttr.Labels
		newAnnotations = newAttr.Annotations
	}
	oldSetting.Attr.Labels = reconcileMap(oldSetting.Attr.Labels, newLabels, pod.Labels)
	oldSetting.Attr.Annotations = reconcileMap(oldSetting.Attr.Annotations, newAnnotations, pod.Annotations)

	if podOpts, ok := parseMountOptionsFromPod(pod); ok {
		newOptKeys := make(map[string]bool)
		if newSetting != nil {
			for _, o := range newSetting.Options {
				newOptKeys[optionKey(o)] = true
			}
		}
		filtered := make([]string, 0, len(podOpts))
		for _, opt := range podOpts {
			k := optionKey(opt)
			if _, auto := config.CSISetOptsMap[k]; auto && !newOptKeys[k] {
				continue
			}
			if k == "subdir" && !newOptKeys["subdir"] {
				continue
			}
			filtered = append(filtered, opt)
		}
		oldSetting.Options = filtered
	}
}

func normalizeSettingForDiff(s *config.JfsSetting) {
	if s == nil {
		return
	}
	if len(s.Options) > 0 {
		seen := make(map[string]struct{}, len(s.Options))
		dedup := make([]string, 0, len(s.Options))
		for _, opt := range s.Options {
			if _, ok := seen[opt]; ok {
				continue
			}
			seen[opt] = struct{}{}
			dedup = append(dedup, opt)
		}
		sort.Strings(dedup)
		s.Options = dedup
	}
	sort.Strings(s.HostPath)
	sort.Strings(s.CacheDirs)
	if s.Attr != nil {
		sort.Slice(s.Attr.Env, func(i, j int) bool { return s.Attr.Env[i].Name < s.Attr.Env[j].Name })
		sort.Slice(s.Attr.Volumes, func(i, j int) bool { return s.Attr.Volumes[i].Name < s.Attr.Volumes[j].Name })
		sort.Slice(s.Attr.VolumeMounts, func(i, j int) bool { return s.Attr.VolumeMounts[i].Name < s.Attr.VolumeMounts[j].Name })
		sort.Slice(s.Attr.VolumeDevices, func(i, j int) bool { return s.Attr.VolumeDevices[i].Name < s.Attr.VolumeDevices[j].Name })
		sort.Slice(s.Attr.CacheDirs, func(i, j int) bool { return s.Attr.CacheDirs[i].Name < s.Attr.CacheDirs[j].Name })
		sort.Slice(s.Attr.InitContainers, func(i, j int) bool { return s.Attr.InitContainers[i].Name < s.Attr.InitContainers[j].Name })
		if len(s.Attr.Labels) == 0 {
			s.Attr.Labels = nil
		}
		if len(s.Attr.Annotations) == 0 {
			s.Attr.Annotations = nil
		}
		if len(s.Attr.Env) == 0 {
			s.Attr.Env = nil
		}
		if len(s.Attr.Volumes) == 0 {
			s.Attr.Volumes = nil
		}
		if len(s.Attr.VolumeMounts) == 0 {
			s.Attr.VolumeMounts = nil
		}
		if len(s.Attr.VolumeDevices) == 0 {
			s.Attr.VolumeDevices = nil
		}
		if len(s.Attr.InitContainers) == 0 {
			s.Attr.InitContainers = nil
		}
	}
}
