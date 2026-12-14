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
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
)

// MountPodDiffResponse is returned by GET /api/v1/pod/:namespace/:name/diff.
type MountPodDiffResponse struct {
	NeedUpgrade bool                `json:"needUpgrade"`
	Current     *NormalizedMountPod `json:"current"`
	Target      *NormalizedMountPod `json:"target"`
}

// NormalizedMountPod wraps the real corev1.PodSpec with runtime/K8s-default
// noise stripped so any future Pod/Container field added to MountPodPatch or
// PodBuilder automatically participates in diffing without maintaining a manual
// allowlist.
type NormalizedMountPod struct {
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
	Spec        corev1.PodSpec    `json:"spec"`
	Secret      *SecretDiffView   `json:"secret,omitempty"`
}

// SecretDiffView surfaces changes stored only in the volume Secret (never
// reflected in PodSpec directly) with all credential and secret env values masked.
type SecretDiffView struct {
	Envs          map[string]string `json:"envs,omitempty"`
	Configs       map[string]string `json:"configs,omitempty"`
	Token         string            `json:"token,omitempty"`
	SecretKey     string            `json:"secretKey,omitempty"`
	SecretKey2    string            `json:"secretKey2,omitempty"`
	Passphrase    string            `json:"passphrase,omitempty"`
	EncryptRsaKey string            `json:"encryptRsaKey,omitempty"`
	MetaUrl       string            `json:"metaUrl,omitempty"`
}

func defaultPullPolicyForImage(image string) corev1.PullPolicy {
	if image == "" || strings.Contains(image, "@") {
		return corev1.PullIfNotPresent
	}
	namePart := image
	if lastSlash := strings.LastIndexByte(image, '/'); lastSlash >= 0 {
		namePart = image[lastSlash+1:]
	}
	colon := strings.LastIndexByte(namePart, ':')
	if colon < 0 {
		return corev1.PullAlways
	}
	tag := namePart[colon+1:]
	if tag == "" || tag == "latest" {
		return corev1.PullAlways
	}
	return corev1.PullIfNotPresent
}

func effectivePullPolicy(image string, policy corev1.PullPolicy) corev1.PullPolicy {
	if policy != "" {
		return policy
	}
	return defaultPullPolicyForImage(image)
}

func alignQuantityPtr(actual, desired *resource.Quantity) *resource.Quantity {
	if actual == nil || actual.IsZero() {
		return nil
	}
	if desired != nil && actual.Cmp(*desired) == 0 {
		cp := desired.DeepCopy()
		return &cp
	}
	cp := actual.DeepCopy()
	return &cp
}

func alignResourceList(actual, desired corev1.ResourceList) corev1.ResourceList {
	if len(actual) == 0 {
		return nil
	}
	out := make(corev1.ResourceList, len(actual))
	for k, v := range actual {
		if dv, ok := desired[k]; ok && v.Cmp(dv) == 0 {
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

// extractShellToken parses the first shell token at the start of rest, returning
// the unescaped value and its raw byte length inside rest.
func extractShellToken(rest string) (string, int) {
	trimmed := strings.TrimLeft(rest, " \t")
	lead := len(rest) - len(trimmed)
	if trimmed == "" {
		return "", 0
	}
	if strings.HasPrefix(trimmed, "$'") {
		var b strings.Builder
		for i := 2; i < len(trimmed); i++ {
			if trimmed[i] == '\\' && i+1 < len(trimmed) {
				next := trimmed[i+1]
				switch next {
				case '\'', '\\', '(', ')':
					b.WriteByte(next)
				default:
					b.WriteByte('\\')
					b.WriteByte(next)
				}
				i++
				continue
			}
			if trimmed[i] == '\'' {
				return b.String(), lead + i + 1
			}
			b.WriteByte(trimmed[i])
		}
		return b.String(), len(rest)
	}
	if trimmed[0] == '\'' || trimmed[0] == '"' {
		quote := trimmed[0]
		if end := strings.IndexByte(trimmed[1:], quote); end >= 0 {
			return trimmed[1 : 1+end], lead + end + 2
		}
	}
	end := strings.IndexAny(trimmed, " \t\r\n")
	rawTok := trimmed
	if end >= 0 {
		rawTok = trimmed[:end]
	}
	tok := strings.ReplaceAll(rawTok, `\(`, `(`)
	tok = strings.ReplaceAll(tok, `\)`, `)`)
	return tok, lead + len(rawTok)
}

// normalizeMountCommand canonicalizes the "-o <opts>" option list inside a
// mount container command in place (deduplicating and sorting options) so
// option-order or quoting differences do not produce false diffs.
func normalizeMountCommand(cmd []string) []string {
	if len(cmd) == 0 {
		return cmd
	}
	// Mount command is normally ["sh", "-c", "<script>"].
	scriptIdx := len(cmd) - 1
	lines := strings.Split(cmd[scriptIdx], "\n")
	changed := false
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		idx := strings.Index(line, " -o ")
		if idx < 0 {
			continue
		}
		tok, rawLen := extractShellToken(line[idx+4:])
		if tok == "" {
			continue
		}
		parts := strings.Split(tok, ",")
		seen := make(map[string]struct{}, len(parts))
		opts := make([]string, 0, len(parts))
		for _, p := range parts {
			opt := strings.TrimSpace(p)
			if opt == "" {
				continue
			}
			if _, dup := seen[opt]; dup {
				continue
			}
			seen[opt] = struct{}{}
			opts = append(opts, opt)
		}
		sort.Strings(opts)
		lines[i] = line[:idx] + " -o " + strings.Join(opts, ",") + line[idx+4+rawLen:]
		changed = true
		break
	}
	if !changed {
		return cmd
	}
	newCmd := make([]string, len(cmd))
	copy(newCmd, cmd)
	newCmd[scriptIdx] = strings.Join(lines, "\n")
	return newCmd
}

// isInternalPlumbingVolume matches CSI/K8s internal volumes that are not user
// configuration. cachedir-* and hostpath-* are intentionally kept so cache and
// hostPath changes diff directly in PodSpec.
func isInternalPlumbingVolume(name string) bool {
	if name == "rsa-key" ||
		name == "init-config" ||
		name == config.JfsFuseFdPathName ||
		name == "updatedb" ||
		name == "update-db" ||
		name == "jfs-root-dir" ||
		name == "jfs-check-mount" ||
		strings.HasPrefix(name, "jfs-dir") ||
		strings.HasPrefix(name, "config-") ||
		strings.HasPrefix(name, "kube-api-access-") {
		return true
	}
	return false
}

func isMountSecretRef(secretRefName, expectedSecretName, uniqueId string) bool {
	if secretRefName == "" {
		return false
	}
	if expectedSecretName != "" && secretRefName == expectedSecretName {
		return true
	}
	if uniqueId != "" && secretRefName == fmt.Sprintf("juicefs-%s-secret", uniqueId) {
		return true
	}
	return getUniqueIdFromSecretName(secretRefName) != ""
}

func isDefaultUmountLifecycle(lc *corev1.Lifecycle) bool {
	if lc == nil || lc.PostStart != nil || lc.PreStop == nil || lc.PreStop.Exec == nil {
		return false
	}
	cmd := lc.PreStop.Exec.Command
	return len(cmd) == 4 &&
		cmd[0] == "sh" &&
		cmd[1] == "-c" &&
		cmd[2] == "+e" &&
		strings.Contains(cmd[3], "umount ") &&
		strings.Contains(cmd[3], "rmdir ")
}

func normalizeProbe(p *corev1.Probe) *corev1.Probe {
	if p == nil {
		return nil
	}
	cp := p.DeepCopy()
	if cp.TimeoutSeconds == 1 {
		cp.TimeoutSeconds = 0
	}
	if cp.PeriodSeconds == 10 {
		cp.PeriodSeconds = 0
	}
	if cp.SuccessThreshold == 1 {
		cp.SuccessThreshold = 0
	}
	if cp.FailureThreshold == 3 {
		cp.FailureThreshold = 0
	}
	if cp.HTTPGet != nil {
		if cp.HTTPGet.Scheme == corev1.URISchemeHTTP {
			cp.HTTPGet.Scheme = ""
		}
		if cp.HTTPGet.Path == "/" {
			cp.HTTPGet.Path = ""
		}
	}
	return cp
}

func normalizeEnvVar(e corev1.EnvVar) corev1.EnvVar {
	cp := *e.DeepCopy()
	if cp.ValueFrom != nil && cp.ValueFrom.FieldRef != nil && cp.ValueFrom.FieldRef.APIVersion == "v1" {
		cp.ValueFrom.FieldRef.APIVersion = ""
	}
	return cp
}

func normalizeVolume(v corev1.Volume, refVol *corev1.Volume) corev1.Volume {
	cp := *v.DeepCopy()
	if cp.Secret != nil && cp.Secret.DefaultMode != nil && *cp.Secret.DefaultMode == corev1.SecretVolumeSourceDefaultMode {
		cp.Secret.DefaultMode = nil
	}
	if cp.ConfigMap != nil && cp.ConfigMap.DefaultMode != nil && *cp.ConfigMap.DefaultMode == corev1.ConfigMapVolumeSourceDefaultMode {
		cp.ConfigMap.DefaultMode = nil
	}
	if cp.Projected != nil && cp.Projected.DefaultMode != nil && *cp.Projected.DefaultMode == corev1.ProjectedVolumeSourceDefaultMode {
		cp.Projected.DefaultMode = nil
	}
	if cp.DownwardAPI != nil && cp.DownwardAPI.DefaultMode != nil && *cp.DownwardAPI.DefaultMode == corev1.DownwardAPIVolumeSourceDefaultMode {
		cp.DownwardAPI.DefaultMode = nil
	}
	if cp.HostPath != nil && cp.HostPath.Type != nil && *cp.HostPath.Type == corev1.HostPathUnset {
		cp.HostPath.Type = nil
	}
	if cp.EmptyDir != nil {
		var refLimit *resource.Quantity
		if refVol != nil && refVol.EmptyDir != nil {
			refLimit = refVol.EmptyDir.SizeLimit
		}
		cp.EmptyDir.SizeLimit = alignQuantityPtr(cp.EmptyDir.SizeLimit, refLimit)
	}
	if cp.Ephemeral != nil && cp.Ephemeral.VolumeClaimTemplate != nil {
		tpl := cp.Ephemeral.VolumeClaimTemplate
		if tpl.Annotations != nil {
			delete(tpl.Annotations, "volume.kubernetes.io/selected-node")
			if len(tpl.Annotations) == 0 {
				tpl.Annotations = nil
			}
		}
		if refVol != nil && refVol.Ephemeral != nil && refVol.Ephemeral.VolumeClaimTemplate != nil {
			tpl.Spec.Resources.Requests = alignResourceList(
				tpl.Spec.Resources.Requests,
				refVol.Ephemeral.VolumeClaimTemplate.Spec.Resources.Requests,
			)
		}
	}
	return cp
}

func sortVolumeMounts(mounts []corev1.VolumeMount) {
	sort.Slice(mounts, func(i, j int) bool {
		if mounts[i].Name != mounts[j].Name {
			return mounts[i].Name < mounts[j].Name
		}
		if mounts[i].MountPath != mounts[j].MountPath {
			return mounts[i].MountPath < mounts[j].MountPath
		}
		return mounts[i].SubPath < mounts[j].SubPath
	})
}

func normalizeContainer(c corev1.Container, ref *corev1.Container, isMount bool, secretName, uniqueId string) corev1.Container {
	cp := *c.DeepCopy()
	if cp.TerminationMessagePath == corev1.TerminationMessagePathDefault {
		cp.TerminationMessagePath = ""
	}
	if cp.TerminationMessagePolicy == corev1.TerminationMessageReadFile {
		cp.TerminationMessagePolicy = ""
	}
	cp.ImagePullPolicy = effectivePullPolicy(cp.Image, cp.ImagePullPolicy)

	var refRes corev1.ResourceRequirements
	if ref != nil {
		refRes = ref.Resources
	}
	cp.Resources = alignResources(cp.Resources, refRes)

	if len(cp.Ports) > 0 {
		for i := range cp.Ports {
			if cp.Ports[i].Protocol == corev1.ProtocolTCP {
				cp.Ports[i].Protocol = ""
			}
		}
		sort.Slice(cp.Ports, func(i, j int) bool {
			if cp.Ports[i].Name != cp.Ports[j].Name {
				return cp.Ports[i].Name < cp.Ports[j].Name
			}
			return cp.Ports[i].ContainerPort < cp.Ports[j].ContainerPort
		})
	} else {
		cp.Ports = nil
	}

	if isMount {
		cp.Command = normalizeMountCommand(cp.Command)
	}

	var env []corev1.EnvVar
	for _, e := range cp.Env {
		if isMount {
			if _, internal := config.CSISetEnvMap[e.Name]; internal {
				continue
			}
			if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil &&
				isMountSecretRef(e.ValueFrom.SecretKeyRef.Name, secretName, uniqueId) {
				continue
			}
		}
		env = append(env, normalizeEnvVar(e))
	}
	sort.Slice(env, func(i, j int) bool { return env[i].Name < env[j].Name })
	cp.Env = env

	var mounts []corev1.VolumeMount
	for _, vm := range cp.VolumeMounts {
		if isMount && isInternalPlumbingVolume(vm.Name) {
			continue
		}
		if !isMount && strings.HasPrefix(vm.Name, "kube-api-access-") {
			continue
		}
		if vm.MountPropagation != nil && *vm.MountPropagation == corev1.MountPropagationNone {
			vm.MountPropagation = nil
		}
		mounts = append(mounts, vm)
	}
	sortVolumeMounts(mounts)
	cp.VolumeMounts = mounts

	var devices []corev1.VolumeDevice
	for _, vd := range cp.VolumeDevices {
		if isMount && isInternalPlumbingVolume(vd.Name) {
			continue
		}
		devices = append(devices, vd)
	}
	sort.Slice(devices, func(i, j int) bool {
		if devices[i].Name != devices[j].Name {
			return devices[i].Name < devices[j].Name
		}
		return devices[i].DevicePath < devices[j].DevicePath
	})
	cp.VolumeDevices = devices

	cp.LivenessProbe = normalizeProbe(cp.LivenessProbe)
	cp.ReadinessProbe = normalizeProbe(cp.ReadinessProbe)
	cp.StartupProbe = normalizeProbe(cp.StartupProbe)
	if isMount && isDefaultUmountLifecycle(cp.Lifecycle) {
		cp.Lifecycle = nil
	}
	return cp
}

func isInternalMountLabel(k string) bool {
	return k == common.PodTypeKey ||
		k == common.PodUniqueIdLabelKey ||
		k == common.PodJuiceHashLabelKey ||
		k == common.PodUpgradeUUIDLabelKey
}

var runtimeAnnotationPrefixes = []string{
	"cni.projectcalico.org/",
	"k8s.v1.cni.cncf.io/",
	"kubernetes.io/",
	"kubectl.kubernetes.io/",
	"seccomp.security.alpha.kubernetes.io/",
	"container.apparmor.security.beta.kubernetes.io/",
	"eks.amazonaws.com/",
	"cloud.google.com/",
	"vpc.amazonaws.com/",
	"cilium.io/",
	"flannel.alpha.coreos.com/",
}

// isInternalRuntimeAnnotation strips CSI identity/ref annotations and K8s/CNI
// runtime annotations while preserving user annotations as well as
// juicefs-delete-delay and juicefs-clean-cache.
func isInternalRuntimeAnnotation(k string) bool {
	switch k {
	case common.JuiceFSUUID,
		common.UniqueId,
		common.JuicefsMountShareMode,
		common.JfsUpgradeProcess:
		return true
	}
	// Mount target reference annotations: "juicefs-<64-char hash>"
	if strings.HasPrefix(k, "juicefs-") && len(k) > 32 {
		return true
	}
	for _, prefix := range runtimeAnnotationPrefixes {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

func isEmptyPodSecurityContext(sc *corev1.PodSecurityContext) bool {
	if sc == nil {
		return true
	}
	return sc.SELinuxOptions == nil &&
		sc.WindowsOptions == nil &&
		sc.RunAsUser == nil &&
		sc.RunAsGroup == nil &&
		sc.RunAsNonRoot == nil &&
		len(sc.SupplementalGroups) == 0 &&
		sc.SupplementalGroupsPolicy == nil &&
		sc.FSGroup == nil &&
		len(sc.Sysctls) == 0 &&
		sc.FSGroupChangePolicy == nil &&
		sc.SeccompProfile == nil &&
		sc.AppArmorProfile == nil &&
		sc.SELinuxChangePolicy == nil
}

func normalizePodForDiff(pod, refPod *corev1.Pod, secretName, uniqueId string) *NormalizedMountPod {
	if pod == nil {
		return nil
	}
	spec := *pod.Spec.DeepCopy()

	// Strip K8s runtime / scheduler-assigned defaults.
	spec.NodeName = ""
	spec.Priority = nil
	spec.DeprecatedServiceAccount = ""
	if spec.SchedulerName == corev1.DefaultSchedulerName {
		spec.SchedulerName = ""
	}
	if spec.EnableServiceLinks != nil && *spec.EnableServiceLinks {
		spec.EnableServiceLinks = nil
	}
	if isEmptyPodSecurityContext(spec.SecurityContext) {
		spec.SecurityContext = nil
	}
	if spec.DNSPolicy == "" {
		spec.DNSPolicy = corev1.DNSClusterFirst
	}
	if spec.PreemptionPolicy == nil {
		p := corev1.PreemptLowerPriority
		spec.PreemptionPolicy = &p
	}

	sort.Slice(spec.Tolerations, func(i, j int) bool {
		a, b := spec.Tolerations[i], spec.Tolerations[j]
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		if a.Operator != b.Operator {
			return a.Operator < b.Operator
		}
		if a.Value != b.Value {
			return a.Value < b.Value
		}
		return a.Effect < b.Effect
	})
	if len(spec.Tolerations) == 0 {
		spec.Tolerations = nil
	}
	sort.Slice(spec.ImagePullSecrets, func(i, j int) bool {
		return spec.ImagePullSecrets[i].Name < spec.ImagePullSecrets[j].Name
	})
	if len(spec.ImagePullSecrets) == 0 {
		spec.ImagePullSecrets = nil
	}
	sort.Slice(spec.HostAliases, func(i, j int) bool {
		return spec.HostAliases[i].IP < spec.HostAliases[j].IP
	})
	if len(spec.HostAliases) == 0 {
		spec.HostAliases = nil
	}

	refVols := make(map[string]*corev1.Volume)
	refContainers := make(map[string]*corev1.Container)
	refInitContainers := make(map[string]*corev1.Container)
	if refPod != nil {
		for i := range refPod.Spec.Volumes {
			v := &refPod.Spec.Volumes[i]
			refVols[v.Name] = v
		}
		for i := range refPod.Spec.Containers {
			c := &refPod.Spec.Containers[i]
			refContainers[c.Name] = c
		}
		for i := range refPod.Spec.InitContainers {
			ic := &refPod.Spec.InitContainers[i]
			refInitContainers[ic.Name] = ic
		}
	}

	// Normalize Volumes (keeping cachedir-*, hostpath-*, and user volumes).
	var volumes []corev1.Volume
	for _, v := range spec.Volumes {
		if isInternalPlumbingVolume(v.Name) {
			continue
		}
		volumes = append(volumes, normalizeVolume(v, refVols[v.Name]))
	}
	sort.Slice(volumes, func(i, j int) bool { return volumes[i].Name < volumes[j].Name })
	spec.Volumes = volumes

	// Normalize Containers.
	for i := range spec.Containers {
		isMount := spec.Containers[i].Name == common.MountContainerName || len(spec.Containers) == 1
		spec.Containers[i] = normalizeContainer(spec.Containers[i], refContainers[spec.Containers[i].Name], isMount, secretName, uniqueId)
	}

	// Normalize InitContainers.
	if len(spec.InitContainers) > 0 {
		for i := range spec.InitContainers {
			spec.InitContainers[i] = normalizeContainer(spec.InitContainers[i], refInitContainers[spec.InitContainers[i].Name], false, secretName, uniqueId)
		}
		sort.Slice(spec.InitContainers, func(i, j int) bool {
			return spec.InitContainers[i].Name < spec.InitContainers[j].Name
		})
	} else {
		spec.InitContainers = nil
	}

	labels := make(map[string]string)
	for k, v := range pod.Labels {
		if !isInternalMountLabel(k) {
			labels[k] = v
		}
	}
	if len(labels) == 0 {
		labels = nil
	}

	annotations := make(map[string]string)
	for k, v := range pod.Annotations {
		if !isInternalRuntimeAnnotation(k) {
			annotations[k] = v
		}
	}
	if len(annotations) == 0 {
		annotations = nil
	}

	return &NormalizedMountPod{
		Labels:      labels,
		Annotations: annotations,
		Spec:        spec,
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func maskSecretMapDiff(oldMap, newMap map[string]string) (map[string]string, map[string]string) {
	cur := make(map[string]string, len(oldMap))
	tgt := make(map[string]string, len(newMap))
	for k, oldVal := range oldMap {
		cur[k] = "***"
		if newVal, ok := newMap[k]; ok {
			if oldVal == newVal {
				tgt[k] = "***"
			} else {
				tgt[k] = "****"
			}
		}
	}
	for k := range newMap {
		if _, ok := oldMap[k]; !ok {
			tgt[k] = "***"
		}
	}
	if len(cur) == 0 {
		cur = nil
	}
	if len(tgt) == 0 {
		tgt = nil
	}
	return cur, tgt
}

// buildMountPodDiff normalizes both the running pod and the forward-generated
// target pod directly on corev1.PodSpec, and surfaces masked secret diffs when
// the volume's customer secret changed.
func buildMountPodDiff(runningPod, targetPod *corev1.Pod, oldSetting, newSetting *config.JfsSetting, needUpgrade bool) MountPodDiffResponse {
	secretName := ""
	uniqueId := ""
	if newSetting != nil {
		secretName = newSetting.SecretName
		uniqueId = newSetting.UniqueId
	}
	if uniqueId == "" && runningPod != nil {
		uniqueId = runningPod.Annotations[common.UniqueId]
	}

	// Preserve CSI Node's configured priorityClassName from the setting so a
	// non-default --mount-priority-name does not produce a false diff.
	if targetPod != nil && newSetting != nil && newSetting.Attr != nil && newSetting.Attr.JFSMountPriorityName != "" {
		targetPod = targetPod.DeepCopy()
		targetPod.Spec.PriorityClassName = newSetting.Attr.JFSMountPriorityName
	}

	cur := normalizePodForDiff(runningPod, targetPod, secretName, uniqueId)
	tgt := normalizePodForDiff(targetPod, runningPod, secretName, uniqueId)

	// Surface secret credential / envs / configs changes (masked) when comparing
	// against an intact previous setting.
	if cur != nil && tgt != nil && oldSetting != nil && newSetting != nil {
		curSec := &SecretDiffView{}
		tgtSec := &SecretDiffView{}
		hasSecDiff := false

		if !mapsEqual(oldSetting.Envs, newSetting.Envs) {
			curSec.Envs, tgtSec.Envs = maskSecretMapDiff(oldSetting.Envs, newSetting.Envs)
			hasSecDiff = true
		}
		if !mapsEqual(oldSetting.Configs, newSetting.Configs) {
			curSec.Configs = cloneStringMap(oldSetting.Configs)
			tgtSec.Configs = cloneStringMap(newSetting.Configs)
			hasSecDiff = true
		}
		applySecretDiff := func(oldVal, newVal string, setCur, setTgt func(string)) {
			if oldVal == newVal {
				return
			}
			hasSecDiff = true
			if oldVal != "" {
				setCur("***")
			}
			if newVal != "" {
				if oldVal != "" {
					setTgt("****")
				} else {
					setTgt("***")
				}
			}
		}
		applySecretDiff(oldSetting.Token, newSetting.Token, func(v string) { curSec.Token = v }, func(v string) { tgtSec.Token = v })
		applySecretDiff(oldSetting.SecretKey, newSetting.SecretKey, func(v string) { curSec.SecretKey = v }, func(v string) { tgtSec.SecretKey = v })
		applySecretDiff(oldSetting.SecretKey2, newSetting.SecretKey2, func(v string) { curSec.SecretKey2 = v }, func(v string) { tgtSec.SecretKey2 = v })
		applySecretDiff(oldSetting.Passphrase, newSetting.Passphrase, func(v string) { curSec.Passphrase = v }, func(v string) { tgtSec.Passphrase = v })
		applySecretDiff(oldSetting.EncryptRsaKey, newSetting.EncryptRsaKey, func(v string) { curSec.EncryptRsaKey = v }, func(v string) { tgtSec.EncryptRsaKey = v })
		applySecretDiff(oldSetting.MetaUrl, newSetting.MetaUrl, func(v string) { curSec.MetaUrl = v }, func(v string) { tgtSec.MetaUrl = v })

		if hasSecDiff {
			cur.Secret = curSec
			tgt.Secret = tgtSec
		}
	}

	return MountPodDiffResponse{
		NeedUpgrade: needUpgrade,
		Current:     cur,
		Target:      tgt,
	}
}
