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
	NeedUpgrade bool              `json:"needUpgrade"`
	Current     *MountPodDiffView `json:"current"`
	Target      *MountPodDiffView `json:"target"`
}

// MountPodDiffResources preserves deterministic field ordering (requests before limits).
type MountPodDiffResources struct {
	Requests map[string]string `json:"requests,omitempty"`
	Limits   map[string]string `json:"limits,omitempty"`
}

// MountPodDiffCacheDir represents a cache volume projected from a mount pod spec.
type MountPodDiffCacheDir struct {
	Type             string                              `json:"type"`
	Path             string                              `json:"path,omitempty"`
	Name             string                              `json:"name,omitempty"`
	MountPath        string                              `json:"mountPath,omitempty"`
	Medium           corev1.StorageMedium                `json:"medium,omitempty"`
	SizeLimit        string                              `json:"sizeLimit,omitempty"`
	StorageClassName *string                             `json:"storageClassName,omitempty"`
	Storage          string                              `json:"storage,omitempty"`
	AccessModes      []corev1.PersistentVolumeAccessMode `json:"accessModes,omitempty"`
}

// MountPodDiffView is a normalized, deterministic projection of a mount pod for
// human-readable config diffing (current running pod vs forward-built target pod).
type MountPodDiffView struct {
	Image                         string                 `json:"image,omitempty"`
	ImagePullPolicy               corev1.PullPolicy      `json:"imagePullPolicy,omitempty"`
	Resources                     *MountPodDiffResources `json:"resources,omitempty"`
	MountOptions                  []string               `json:"mountOptions,omitempty"`
	Env                           []corev1.EnvVar        `json:"env,omitempty"`
	Labels                        map[string]string      `json:"labels,omitempty"`
	Annotations                   map[string]string      `json:"annotations,omitempty"`
	DeleteDelay                   string                 `json:"deleteDelay,omitempty"`
	CleanCache                    bool                   `json:"cleanCache,omitempty"`
	CacheDirs                     []MountPodDiffCacheDir `json:"cacheDirs,omitempty"`
	HostNetwork                   bool                   `json:"hostNetwork,omitempty"`
	HostPID                       bool                   `json:"hostPID,omitempty"`
	DNSPolicy                     corev1.DNSPolicy       `json:"dnsPolicy,omitempty"`
	DNSConfig                     *corev1.PodDNSConfig   `json:"dnsConfig,omitempty"`
	TerminationGracePeriodSeconds *int64                 `json:"terminationGracePeriodSeconds,omitempty"`
	LivenessProbe                 *corev1.Probe          `json:"livenessProbe,omitempty"`
	ReadinessProbe                *corev1.Probe          `json:"readinessProbe,omitempty"`
	StartupProbe                  *corev1.Probe          `json:"startupProbe,omitempty"`
	Lifecycle                     *corev1.Lifecycle      `json:"lifecycle,omitempty"`
	Volumes                       []corev1.Volume        `json:"volumes,omitempty"`
	VolumeMounts                  []corev1.VolumeMount   `json:"volumeMounts,omitempty"`
	VolumeDevices                 []corev1.VolumeDevice  `json:"volumeDevices,omitempty"`
	InitContainers                []corev1.Container     `json:"initContainers,omitempty"`
	Envs                          map[string]string      `json:"envs,omitempty"`
	Configs                       map[string]string      `json:"configs,omitempty"`
	Token                         string                 `json:"token,omitempty"`
	SecretKey                     string                 `json:"secretKey,omitempty"`
	SecretKey2                    string                 `json:"secretKey2,omitempty"`
	Passphrase                    string                 `json:"passphrase,omitempty"`
	EncryptRsaKey                 string                 `json:"encryptRsaKey,omitempty"`
	MetaUrl                       string                 `json:"metaUrl,omitempty"`
}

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

// defaultPullPolicyForImage mirrors Kubernetes apiserver container defaulting:
// PullAlways when image has tag ":latest" or no tag and no digest; otherwise PullIfNotPresent.
func defaultPullPolicyForImage(image string) corev1.PullPolicy {
	if image == "" {
		return corev1.PullIfNotPresent
	}
	if strings.Contains(image, "@") {
		return corev1.PullIfNotPresent
	}
	lastSlash := strings.LastIndexByte(image, '/')
	namePart := image
	if lastSlash >= 0 {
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

func alignQuantityString(actual, desired *resource.Quantity) string {
	if actual == nil || actual.IsZero() {
		return ""
	}
	if desired != nil && actual.Cmp(*desired) == 0 {
		return desired.String()
	}
	return actual.String()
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

func toDiffResources(actual, alignWith corev1.ResourceRequirements) *MountPodDiffResources {
	toMap := func(rl, ref corev1.ResourceList) map[string]string {
		if len(rl) == 0 {
			return nil
		}
		m := make(map[string]string, len(rl))
		for k, v := range rl {
			if rv, ok := ref[k]; ok && v.Cmp(rv) == 0 {
				m[string(k)] = rv.String()
			} else {
				m[string(k)] = v.String()
			}
		}
		return m
	}
	reqs := toMap(actual.Requests, alignWith.Requests)
	lims := toMap(actual.Limits, alignWith.Limits)
	if len(reqs) == 0 && len(lims) == 0 {
		return nil
	}
	return &MountPodDiffResources{
		Requests: reqs,
		Limits:   lims,
	}
}

func optionKey(opt string) string {
	idx := strings.IndexByte(opt, '=')
	if idx >= 0 {
		return strings.TrimSpace(opt[:idx])
	}
	return strings.TrimSpace(opt)
}

// extractShellToken parses the first shell token at the start of rest, handling
// ANSI-C quoting ($'...'), single quotes ('...'), double quotes ("..."), and
// unquoted tokens (including util.QuoteForShell escaped parens).
func extractShellToken(rest string) string {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return ""
	}
	if strings.HasPrefix(rest, "$'") {
		var b strings.Builder
		for i := 2; i < len(rest); i++ {
			if rest[i] == '\\' && i+1 < len(rest) {
				next := rest[i+1]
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
			if rest[i] == '\'' {
				return b.String()
			}
			b.WriteByte(rest[i])
		}
		return b.String()
	}
	if rest[0] == '\'' || rest[0] == '"' {
		quote := rest[0]
		if end := strings.IndexByte(rest[1:], quote); end >= 0 {
			return rest[1 : 1+end]
		}
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return ""
	}
	tok := fields[0]
	tok = strings.ReplaceAll(tok, `\(`, `(`)
	tok = strings.ReplaceAll(tok, `\)`, `)`)
	return tok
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
		tok := extractShellToken(line[idx+4:])
		if tok != "" {
			rawOpts = tok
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

func normalizeVolume(v corev1.Volume) corev1.Volume {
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
	return cp
}

func normalizeInitContainer(ic corev1.Container) corev1.Container {
	cp := *ic.DeepCopy()
	if cp.TerminationMessagePath == corev1.TerminationMessagePathDefault {
		cp.TerminationMessagePath = ""
	}
	if cp.TerminationMessagePolicy == corev1.TerminationMessageReadFile {
		cp.TerminationMessagePolicy = ""
	}
	if cp.ImagePullPolicy == defaultPullPolicyForImage(cp.Image) {
		cp.ImagePullPolicy = ""
	}
	if len(cp.Resources.Requests) == 0 {
		cp.Resources.Requests = nil
	}
	if len(cp.Resources.Limits) == 0 {
		cp.Resources.Limits = nil
	}
	var mounts []corev1.VolumeMount
	for _, vm := range cp.VolumeMounts {
		if strings.HasPrefix(vm.Name, "kube-api-access-") {
			continue
		}
		mounts = append(mounts, vm)
	}
	sortVolumeMounts(mounts)
	cp.VolumeMounts = mounts
	for i := range cp.Env {
		cp.Env[i] = normalizeEnvVar(cp.Env[i])
	}
	sort.Slice(cp.Env, func(i, j int) bool { return cp.Env[i].Name < cp.Env[j].Name })
	cp.LivenessProbe = normalizeProbe(cp.LivenessProbe)
	cp.ReadinessProbe = normalizeProbe(cp.ReadinessProbe)
	cp.StartupProbe = normalizeProbe(cp.StartupProbe)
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

func isInternalMountAnnotation(k string) bool {
	switch k {
	case common.JuiceFSUUID,
		common.UniqueId,
		common.DeleteDelayTimeKey,
		common.CleanCache,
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

func extractCacheDirsFromPod(pod *corev1.Pod, refPod *corev1.Pod) []MountPodDiffCacheDir {
	c := findMountContainer(pod)
	if pod == nil || c == nil {
		return nil
	}
	mountPaths := make(map[string]string, len(c.VolumeMounts))
	for _, vm := range c.VolumeMounts {
		mountPaths[vm.Name] = vm.MountPath
	}

	// Collect reference quantities from refPod for formatting alignment (e.g. "1024Mi" vs "1Gi").
	var refEmptySize *resource.Quantity
	refEphemeralSizes := make(map[string]*resource.Quantity)
	if refPod != nil {
		for _, rv := range refPod.Spec.Volumes {
			if rv.Name == "cachedir-empty-dir" && rv.EmptyDir != nil && rv.EmptyDir.SizeLimit != nil {
				q := rv.EmptyDir.SizeLimit.DeepCopy()
				refEmptySize = &q
			}
			if strings.HasPrefix(rv.Name, "cachedir-ephemeral-") && rv.Ephemeral != nil && rv.Ephemeral.VolumeClaimTemplate != nil {
				if q, ok := rv.Ephemeral.VolumeClaimTemplate.Spec.Resources.Requests[corev1.ResourceStorage]; ok {
					cp := q.DeepCopy()
					refEphemeralSizes[rv.Name] = &cp
				}
			}
		}
	}

	var out []MountPodDiffCacheDir
	for _, v := range pod.Spec.Volumes {
		if !strings.HasPrefix(v.Name, "cachedir-") {
			continue
		}
		mp := mountPaths[v.Name]
		switch {
		case v.HostPath != nil:
			out = append(out, MountPodDiffCacheDir{
				Type: string(config.MountPatchCacheDirTypeHostPath),
				Path: v.HostPath.Path,
			})
		case v.PersistentVolumeClaim != nil:
			out = append(out, MountPodDiffCacheDir{
				Type:      string(config.MountPatchCacheDirTypePVC),
				Name:      v.PersistentVolumeClaim.ClaimName,
				MountPath: mp,
			})
		case v.EmptyDir != nil:
			out = append(out, MountPodDiffCacheDir{
				Type:      string(config.MountPatchCacheDirTypeEmptyDir),
				Medium:    v.EmptyDir.Medium,
				SizeLimit: alignQuantityString(v.EmptyDir.SizeLimit, refEmptySize),
			})
		case v.Ephemeral != nil && v.Ephemeral.VolumeClaimTemplate != nil:
			spec := v.Ephemeral.VolumeClaimTemplate.Spec
			var storageQ *resource.Quantity
			if q, ok := spec.Resources.Requests[corev1.ResourceStorage]; ok {
				cp := q.DeepCopy()
				storageQ = &cp
			}
			out = append(out, MountPodDiffCacheDir{
				Type:             string(config.MountPatchCacheDirTypeEphemeral),
				StorageClassName: spec.StorageClassName,
				Storage:          alignQuantityString(storageQ, refEphemeralSizes[v.Name]),
				AccessModes:      spec.AccessModes,
			})
		case v.CSI != nil:
			out = append(out, MountPodDiffCacheDir{
				Type:      "InlineVolume",
				MountPath: mp,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Type != b.Type {
			return a.Type < b.Type
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Medium != b.Medium {
			return a.Medium < b.Medium
		}
		if a.MountPath != b.MountPath {
			return a.MountPath < b.MountPath
		}
		return a.SizeLimit < b.SizeLimit
	})
	return out
}

func projectMountPodForDiff(pod, refPod *corev1.Pod, secretName, uniqueId string) *MountPodDiffView {
	if pod == nil {
		return nil
	}
	c := findMountContainer(pod)
	if c == nil {
		return nil
	}
	var refRes corev1.ResourceRequirements
	if rc := findMountContainer(refPod); rc != nil {
		refRes = rc.Resources
	}

	view := &MountPodDiffView{
		Image:           c.Image,
		ImagePullPolicy: effectivePullPolicy(c.Image, c.ImagePullPolicy),
		Resources:       toDiffResources(c.Resources, refRes),
		HostNetwork:     pod.Spec.HostNetwork,
		HostPID:         pod.Spec.HostPID,
		DNSPolicy:       pod.Spec.DNSPolicy,
		DNSConfig:       pod.Spec.DNSConfig.DeepCopy(),
		LivenessProbe:   normalizeProbe(c.LivenessProbe),
		ReadinessProbe:  normalizeProbe(c.ReadinessProbe),
		StartupProbe:    normalizeProbe(c.StartupProbe),
		CacheDirs:       extractCacheDirsFromPod(pod, refPod),
	}
	if view.DNSPolicy == "" {
		view.DNSPolicy = corev1.DNSClusterFirst
	}
	if pod.Spec.TerminationGracePeriodSeconds != nil {
		v := *pod.Spec.TerminationGracePeriodSeconds
		view.TerminationGracePeriodSeconds = &v
	}
	if c.Lifecycle != nil && !isDefaultUmountLifecycle(c.Lifecycle) {
		view.Lifecycle = c.Lifecycle.DeepCopy()
	}

	// Mount options parsed from command on BOTH runningPod and targetPod.
	if opts, ok := parseMountOptionsFromPod(pod); ok {
		filtered := make([]string, 0, len(opts))
		for _, opt := range opts {
			k := optionKey(opt)
			if k == "foreground" || k == "no-update" || opt == "rsa-key=/root/.rsa/rsa-key.pem" {
				continue
			}
			filtered = append(filtered, opt)
		}
		sort.Strings(filtered)
		if len(filtered) > 0 {
			view.MountOptions = filtered
		}
	}

	// Env (excluding CSI internals and mount-secret refs).
	var env []corev1.EnvVar
	for _, e := range c.Env {
		if _, internal := config.CSISetEnvMap[e.Name]; internal {
			continue
		}
		if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil &&
			isMountSecretRef(e.ValueFrom.SecretKeyRef.Name, secretName, uniqueId) {
			continue
		}
		env = append(env, normalizeEnvVar(e))
	}
	sort.Slice(env, func(i, j int) bool { return env[i].Name < env[j].Name })
	if len(env) > 0 {
		view.Env = env
	}

	// User labels.
	labels := make(map[string]string)
	for k, v := range pod.Labels {
		if !isInternalMountLabel(k) {
			labels[k] = v
		}
	}
	if len(labels) > 0 {
		view.Labels = labels
	}

	// DeleteDelay, CleanCache, and user annotations.
	if delay := pod.Annotations[common.DeleteDelayTimeKey]; delay != "" {
		view.DeleteDelay = delay
	}
	if pod.Annotations[common.CleanCache] == "true" {
		view.CleanCache = true
	}
	annotations := make(map[string]string)
	for k, v := range pod.Annotations {
		if !isInternalMountAnnotation(k) {
			annotations[k] = v
		}
	}
	if len(annotations) > 0 {
		view.Annotations = annotations
	}

	// User volumes, volumeMounts, volumeDevices.
	var volumes []corev1.Volume
	for _, v := range pod.Spec.Volumes {
		if !isInternalMountVolume(v.Name) {
			volumes = append(volumes, normalizeVolume(v))
		}
	}
	sort.Slice(volumes, func(i, j int) bool { return volumes[i].Name < volumes[j].Name })
	if len(volumes) > 0 {
		view.Volumes = volumes
	}

	var volumeMounts []corev1.VolumeMount
	for _, vm := range c.VolumeMounts {
		if !isInternalMountVolume(vm.Name) {
			volumeMounts = append(volumeMounts, *vm.DeepCopy())
		}
	}
	sortVolumeMounts(volumeMounts)
	if len(volumeMounts) > 0 {
		view.VolumeMounts = volumeMounts
	}

	var volumeDevices []corev1.VolumeDevice
	for _, vd := range c.VolumeDevices {
		if !isInternalMountVolume(vd.Name) {
			volumeDevices = append(volumeDevices, *vd.DeepCopy())
		}
	}
	sort.Slice(volumeDevices, func(i, j int) bool { return volumeDevices[i].Name < volumeDevices[j].Name })
	if len(volumeDevices) > 0 {
		view.VolumeDevices = volumeDevices
	}

	// Init containers.
	if len(pod.Spec.InitContainers) > 0 {
		ics := make([]corev1.Container, 0, len(pod.Spec.InitContainers))
		for _, ic := range pod.Spec.InitContainers {
			ics = append(ics, normalizeInitContainer(ic))
		}
		sort.Slice(ics, func(i, j int) bool { return ics[i].Name < ics[j].Name })
		view.InitContainers = ics
	}

	return view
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

// buildMountPodDiff projects both the running pod and the forward-generated
// target pod into normalized views, and surfaces masked secret/config diffs if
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

	cur := projectMountPodForDiff(runningPod, targetPod, secretName, uniqueId)
	tgt := projectMountPodForDiff(targetPod, runningPod, secretName, uniqueId)

	// Surface secret credential / envs / configs changes when comparing against
	// an intact previous setting (without ever exposing plaintext credentials).
	if cur != nil && tgt != nil && oldSetting != nil && newSetting != nil {
		if !mapsEqual(oldSetting.Envs, newSetting.Envs) {
			cur.Envs, tgt.Envs = maskSecretMapDiff(oldSetting.Envs, newSetting.Envs)
		}
		if !mapsEqual(oldSetting.Configs, newSetting.Configs) {
			cur.Configs = cloneStringMap(oldSetting.Configs)
			tgt.Configs = cloneStringMap(newSetting.Configs)
		}
		applySecretDiff := func(oldVal, newVal string, setCur, setTgt func(string)) {
			if oldVal == newVal {
				return
			}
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
		applySecretDiff(oldSetting.Token, newSetting.Token, func(v string) { cur.Token = v }, func(v string) { tgt.Token = v })
		applySecretDiff(oldSetting.SecretKey, newSetting.SecretKey, func(v string) { cur.SecretKey = v }, func(v string) { tgt.SecretKey = v })
		applySecretDiff(oldSetting.SecretKey2, newSetting.SecretKey2, func(v string) { cur.SecretKey2 = v }, func(v string) { tgt.SecretKey2 = v })
		applySecretDiff(oldSetting.Passphrase, newSetting.Passphrase, func(v string) { cur.Passphrase = v }, func(v string) { tgt.Passphrase = v })
		applySecretDiff(oldSetting.EncryptRsaKey, newSetting.EncryptRsaKey, func(v string) { cur.EncryptRsaKey = v }, func(v string) { tgt.EncryptRsaKey = v })
		applySecretDiff(oldSetting.MetaUrl, newSetting.MetaUrl, func(v string) { cur.MetaUrl = v }, func(v string) { tgt.MetaUrl = v })
	}

	return MountPodDiffResponse{
		NeedUpgrade: needUpgrade,
		Current:     cur,
		Target:      tgt,
	}
}

// syncOldSettingFromMountPod reconciles oldSetting with the actual running
// mount pod spec for the exported GenPodDiffs API (used by kubectl-jfs-plugin).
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
	secretName := oldSetting.SecretName
	if secretName == "" && newSetting != nil {
		secretName = newSetting.SecretName
	}
	uniqueId := oldSetting.UniqueId
	if uniqueId == "" {
		uniqueId = pod.Annotations[common.UniqueId]
	}

	oldSetting.Attr.Image = c.Image

	if newAttr != nil && newAttr.ImagePullPolicy != "" {
		oldSetting.Attr.ImagePullPolicy = c.ImagePullPolicy
	} else if c.ImagePullPolicy != "" && c.ImagePullPolicy != defaultPullPolicyForImage(c.Image) {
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
	oldSetting.Attr.DNSConfig = pod.Spec.DNSConfig.DeepCopy()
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

	oldSetting.Attr.LivenessProbe = normalizeProbe(c.LivenessProbe)
	oldSetting.Attr.ReadinessProbe = normalizeProbe(c.ReadinessProbe)
	oldSetting.Attr.StartupProbe = normalizeProbe(c.StartupProbe)
	if c.Lifecycle != nil && !isDefaultUmountLifecycle(c.Lifecycle) {
		oldSetting.Attr.Lifecycle = c.Lifecycle.DeepCopy()
	} else {
		oldSetting.Attr.Lifecycle = nil
	}
	if len(pod.Spec.InitContainers) > 0 {
		ics := make([]corev1.Container, 0, len(pod.Spec.InitContainers))
		for _, ic := range pod.Spec.InitContainers {
			ics = append(ics, normalizeInitContainer(ic))
		}
		oldSetting.Attr.InitContainers = ics
	} else {
		oldSetting.Attr.InitContainers = nil
	}

	var env []corev1.EnvVar
	for _, e := range c.Env {
		if _, internal := config.CSISetEnvMap[e.Name]; internal {
			continue
		}
		if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil &&
			isMountSecretRef(e.ValueFrom.SecretKeyRef.Name, secretName, uniqueId) {
			continue
		}
		env = append(env, normalizeEnvVar(e))
	}
	oldSetting.Attr.Env = env

	var volumes []corev1.Volume
	for _, v := range pod.Spec.Volumes {
		if !isInternalMountVolume(v.Name) {
			volumes = append(volumes, normalizeVolume(v))
		}
	}
	oldSetting.Attr.Volumes = volumes

	var volumeMounts []corev1.VolumeMount
	for _, vm := range c.VolumeMounts {
		if !isInternalMountVolume(vm.Name) {
			volumeMounts = append(volumeMounts, *vm.DeepCopy())
		}
	}
	oldSetting.Attr.VolumeMounts = volumeMounts

	var volumeDevices []corev1.VolumeDevice
	for _, vd := range c.VolumeDevices {
		if !isInternalMountVolume(vd.Name) {
			volumeDevices = append(volumeDevices, *vd.DeepCopy())
		}
	}
	oldSetting.Attr.VolumeDevices = volumeDevices

	oldSetting.DeletedDelay = pod.Annotations[common.DeleteDelayTimeKey]
	oldSetting.CleanCache = pod.Annotations[common.CleanCache] == "true"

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
			if k == "metrics" && !newOptKeys["metrics"] && (opt == "metrics=0.0.0.0:9567" || opt == "metrics=0.0.0.0:0") {
				continue
			}
			if _, auto := config.CSISetOptsMap[k]; auto && k != "metrics" && !newOptKeys[k] {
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
		for i := range s.Attr.Env {
			s.Attr.Env[i] = normalizeEnvVar(s.Attr.Env[i])
		}
		sort.Slice(s.Attr.Env, func(i, j int) bool { return s.Attr.Env[i].Name < s.Attr.Env[j].Name })
		for i := range s.Attr.Volumes {
			s.Attr.Volumes[i] = normalizeVolume(s.Attr.Volumes[i])
		}
		sort.Slice(s.Attr.Volumes, func(i, j int) bool { return s.Attr.Volumes[i].Name < s.Attr.Volumes[j].Name })
		sortVolumeMounts(s.Attr.VolumeMounts)
		sort.Slice(s.Attr.VolumeDevices, func(i, j int) bool { return s.Attr.VolumeDevices[i].Name < s.Attr.VolumeDevices[j].Name })
		sort.Slice(s.Attr.CacheDirs, func(i, j int) bool {
			a, b := s.Attr.CacheDirs[i], s.Attr.CacheDirs[j]
			if a.Type != b.Type {
				return a.Type < b.Type
			}
			if a.Name != b.Name {
				return a.Name < b.Name
			}
			return a.Path < b.Path
		})
		for i := range s.Attr.InitContainers {
			s.Attr.InitContainers[i] = normalizeInitContainer(s.Attr.InitContainers[i])
		}
		sort.Slice(s.Attr.InitContainers, func(i, j int) bool { return s.Attr.InitContainers[i].Name < s.Attr.InitContainers[j].Name })
		s.Attr.LivenessProbe = normalizeProbe(s.Attr.LivenessProbe)
		s.Attr.ReadinessProbe = normalizeProbe(s.Attr.ReadinessProbe)
		s.Attr.StartupProbe = normalizeProbe(s.Attr.StartupProbe)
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
