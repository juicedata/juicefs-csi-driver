/*
Copyright 2021 Juicedata Inc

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

package config

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"os"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/klog/v2"

	corev1 "k8s.io/api/core/v1"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	k8s "github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
)

var (
	log                               = klog.NewKlogr().WithName("config")
	WebPort                           = MustGetWebPort() // web port used by metrics
	ByProcess                         = false            // csi driver runs juicefs in process or not
	Provisioner                       = false            // provisioner in controller
	CacheClientConf                   = false            // cache client config files and use directly in mount containers
	MountManager                      = false            // manage mount pod in controller (only in k8s)
	Webhook                           = false            // start webhook server, used in sidecar mode or validating/mutating webhook
	ValidatingWebhook                 = false            // start validating webhook, applicable to ee only
	Immutable                         = false            // csi driver is running in an immutable environment
	StorageClassShareMount            = false            // share mount pod for the same storage class
	FSShareMount                      = false            // share mount pod for the same file system
	AccessToKubelet                   = false            // access kubelet or not
	AllowUnsafePVCMountPodAnnotations = os.Getenv("JUICEFS_ALLOW_UNSAFE_PVC_MOUNT_POD_ANNOTATIONS") == "true"

	DriverName               = "csi.juicefs.com"
	NodeName                 = ""
	Namespace                = ""
	PodName                  = ""
	HostIp                   = ""
	KubeletPort              = ""
	ReconcileTimeout         = 5 * time.Minute
	ReconcilerInterval       = 5
	SecretReconcilerInterval = 1 * time.Hour
	DisableGraceUpgrade      = false

	ProvisionWorkerThreads = 100 // Number of provisioner worker threads, in other words nr. of simultaneous CSI calls

	CSIPod = corev1.Pod{}

	MountPointPath           = "/var/lib/juicefs/volume"
	JFSConfigPath            = "/var/lib/juicefs/config"
	JFSMountPriorityName     = "system-node-critical"
	JFSMountPreemptionPolicy = ""

	TmpPodMountBase       = "/tmp"
	PodMountBase          = "/jfs"
	MountBase             = "/var/lib/jfs"
	FsType                = "juicefs"
	CliPath               = "/usr/bin/juicefs"
	CeCliPath             = "/usr/local/bin/juicefs"
	CeMountPath           = "/bin/mount.juicefs"
	JfsMountPath          = "/sbin/mount.juicefs"
	DefaultClientConfPath = "/root/.juicefs"
	ROConfPath            = "/etc/juicefs"
	ShutdownSockPath      = "/tmp/juicefs-csi-shutdown.sock"
	JfsFuseFdPathName     = "jfs-fuse-fd"

	DefaultCEMountImage = "juicedata/mount:ce-nightly" // mount pod ce image, override by ENV
	DefaultEEMountImage = "juicedata/mount:ee-nightly" // mount pod ee image, override by ENV

	BuiltinCeVersion = "nightly"
	BuiltinEeVersion = "nightly"
)

// env auto set by the csi side
var CSISetEnvMap = map[string]interface{}{
	"_JFS_META_SID":                     nil,
	"JFS_NO_UMOUNT":                     nil,
	"JFS_NO_UPDATE":                     nil,
	"JFS_FOREGROUND":                    nil,
	"JFS_SUPER_COMM":                    nil,
	"JFS_INSIDE_CONTAINER":              nil,
	"JUICEFS_CLIENT_PATH":               nil,
	"JUICEFS_CLIENT_SIDERCAR_CONTAINER": nil,
	"JFS_NO_CHECK_OBJECT_STORAGE":       nil,
	common.JfsStatePathEnv:              nil,
}

// opts auto set by the csi side
var CSISetOptsMap = map[string]interface{}{
	"no-update":  nil,
	"foreground": nil,
	"metrics":    nil,
	"rsa-key":    nil,
}

// volume set by the csi side
var interVolumesPrefix = []string{
	"rsa-key",
	"init-config",
	"config-",
	"jfs-dir",
	"update-db",
	"cachedir-",
}

func IsInterVolume(name string) bool {
	for _, prefix := range interVolumesPrefix {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

var PodLocks [1024]sync.Mutex

func GetPodLockKey(pod *corev1.Pod, newHash string) string {
	if newHash != "" {
		return newHash
	}
	if pod == nil {
		return ""
	}
	podHashVal := pod.Labels[common.PodJuiceHashLabelKey]
	if podHashVal == "" {
		return pod.Name
	}
	return podHashVal
}

func GetPodLock(podHashVal string) *sync.Mutex {
	h := fnv.New32a()
	h.Write([]byte(podHashVal))
	index := h.Sum32() % 1024
	return &PodLocks[index]
}

func LockPod(ctx context.Context, podHashVal string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lock := GetPodLock(podHashVal)
	if lock.TryLock() {
		return lock.Unlock, nil
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
			if lock.TryLock() {
				return lock.Unlock, nil
			}
		}
	}
}

func MustGetWebPort() int {
	value, exists := os.LookupEnv("JUICEFS_CSI_WEB_PORT")
	if exists {
		port, err := strconv.Atoi(value)
		if err == nil {
			return port
		}
		log.Error(err, "Fail to parse JUICEFS_CSI_WEB_PORT", "port", value)
	}
	return 8080
}

func SupportFusePass(pod *corev1.Pod) bool {
	if DisableGraceUpgrade {
		return false
	}
	return util.SupportFusePass(pod)
}

type PVCSelector struct {
	metav1.LabelSelector
	MatchStorageClassName string `json:"matchStorageClassName,omitempty"`
	MatchName             string `json:"matchName,omitempty"`
}

type MountPatchCacheDirType string

var (
	MountPatchCacheDirTypeHostPath  MountPatchCacheDirType = "HostPath"
	MountPatchCacheDirTypePVC       MountPatchCacheDirType = "PVC"
	MountPatchCacheDirTypeEmptyDir  MountPatchCacheDirType = "EmptyDir"
	MountPatchCacheDirTypeEphemeral MountPatchCacheDirType = "Ephemeral"
)

type MountPatchCacheDir struct {
	Type MountPatchCacheDirType `json:"type,omitempty"`

	// required for HostPath type
	Path string `json:"path,omitempty"`

	// required for PVC type
	Name string `json:"name,omitempty"`

	// Required for EmptyDir type
	SizeLimit *resource.Quantity   `json:"sizeLimit,omitempty"`
	Medium    corev1.StorageMedium `json:"medium,omitempty"`

	// Required for Ephemeral type
	StorageClassName *string                             `json:"storageClassName,omitempty"`
	Storage          *resource.Quantity                  `json:"storage,omitempty"`
	AccessModes      []corev1.PersistentVolumeAccessMode `json:"accessModes,omitempty"`
}

type ResourcePercentages struct {
	Limits    ResourcePercentageList `json:"limits,omitempty"`
	Requests  ResourcePercentageList `json:"requests,omitempty"`
	MinLimits corev1.ResourceList    `json:"minLimits,omitempty"`
}

type ResourcePercentageList map[corev1.ResourceName]string

type MountPodPatch struct {
	// used to specify the selector for the PVC that will be patched
	// omit will patch for all PVC
	PVCSelector *PVCSelector `json:"pvcSelector,omitempty"`
	// used to specify the node selector to match nodes
	// omit will patch for all nodes
	NodeSelector *metav1.LabelSelector `json:"nodeSelector,omitempty"`

	CEMountImage string               `json:"ceMountImage,omitempty"`
	EEMountImage string               `json:"eeMountImage,omitempty"`
	CacheDirs    []MountPatchCacheDir `json:"cacheDirs,omitempty"`

	Image                         string                       `json:"-"`
	ImagePullPolicy               corev1.PullPolicy            `json:"imagePullPolicy,omitempty"`
	Labels                        map[string]string            `json:"labels,omitempty"`
	Annotations                   map[string]string            `json:"annotations,omitempty"`
	HostNetwork                   *bool                        `json:"hostNetwork,omitempty" `
	HostPID                       *bool                        `json:"hostPID,omitempty" `
	DNSConfig                     *corev1.PodDNSConfig         `json:"dnsConfig,omitempty"`
	DNSPolicy                     corev1.DNSPolicy             `json:"dnsPolicy,omitempty"`
	HostnameKey                   string                       `json:"hostnameKey,omitempty"`
	LivenessProbe                 *corev1.Probe                `json:"livenessProbe,omitempty"`
	ReadinessProbe                *corev1.Probe                `json:"readinessProbe,omitempty"`
	StartupProbe                  *corev1.Probe                `json:"startupProbe,omitempty"`
	Lifecycle                     *corev1.Lifecycle            `json:"lifecycle,omitempty"`
	Resources                     *corev1.ResourceRequirements `json:"resources,omitempty"`
	ResourcePercentages           *ResourcePercentages         `json:"resourcePercentages,omitempty"`
	TerminationGracePeriodSeconds *int64                       `json:"terminationGracePeriodSeconds,omitempty"`
	Volumes                       []corev1.Volume              `json:"volumes,omitempty"`
	VolumeDevices                 []corev1.VolumeDevice        `json:"volumeDevices,omitempty"`
	VolumeMounts                  []corev1.VolumeMount         `json:"volumeMounts,omitempty"`
	Env                           []corev1.EnvVar              `json:"env,omitempty"`
	InitContainers                []corev1.Container           `json:"initContainers,omitempty"`
	MountOptions                  []string                     `json:"mountOptions,omitempty"`
}

func SubdirOption(option string) (string, bool) {
	key, value, ok := strings.Cut(option, "=")
	return strings.TrimSpace(value), ok && strings.TrimSpace(key) == "subdir"
}

func ValidateRestoreMountOptions(options []string) error {
	for _, opt := range options {
		for part := range strings.SplitSeq(opt, ",") {
			if _, ok := SubdirOption(part); part != opt && ok {
				return fmt.Errorf("specify subdir as a separate mountOptions entry")
			}
		}
	}
	return nil
}

func nodeSelectorCovers(later, earlier *metav1.LabelSelector) bool {
	if later == nil {
		return true
	}
	return earlier != nil && labels.ValidatedSetSelector(later.MatchLabels).Matches(labels.Set(earlier.MatchLabels)) &&
		(len(later.MatchExpressions) == 0 || reflect.DeepEqual(later.MatchExpressions, earlier.MatchExpressions))
}

func (s *JfsSetting) uniqueSubdir(options []string, templatedPrefixLen int) (string, error) {
	if s.PV == nil || s.MountShareMode == "" {
		if err := ValidateRestoreMountOptions(options); err != nil {
			return "", err
		}
	}

	// Mount Pod hashing may reorder options, so every subdir must resolve to the same path.
	var root string
	for i, opt := range options {
		for part := range strings.SplitSeq(opt, ",") {
			value, ok := SubdirOption(part)
			if !ok {
				continue
			}
			if i < templatedPrefixLen {
				if strings.Contains(value, "${MOUNT_POINT}") {
					return "", fmt.Errorf("snapshot subdir depends on the published MOUNT_POINT")
				}
				value = ReplaceMountPodTemplate(value, *s)
			} else if s.PV == nil && ReplaceMountPodTemplate(value, *s) != value {
				return "", fmt.Errorf("specify subdir templates in mountPodPatch instead of volume mountOptions")
			}
			if slices.Contains(strings.Split(value, "/"), "..") {
				return "", fmt.Errorf("invalid subdir %q", value)
			}
			dir := path.Join("/", value)
			if root != "" && root != dir {
				return "", fmt.Errorf("conflicting subdir options")
			}
			root = dir
		}
	}
	return path.Join("/", root), nil
}

func (c *Config) CheckSnapshotEndpoint(setting JfsSetting, unknownPVC bool) error {
	key, expected := "BASE_URL", setting.Envs["BASE_URL"]
	if setting.IsCe {
		key, expected = "metaurl", setting.MetaUrl
	}
	for _, patch := range c.MountPodPatch {
		if patch.PVCSelector != nil && !unknownPVC && !patch.matchPVC(setting.PVC) {
			continue
		}
		for _, env := range patch.Env {
			if env.Name == key && (env.ValueFrom != nil || env.Value != expected) {
				return fmt.Errorf("cannot verify snapshot filesystem with a mount patch overriding %s", key)
			}
		}
	}
	return nil
}

func (c *Config) SnapshotSubdir(setting JfsSetting, options []string, unknownPVC bool) (string, error) {
	// A snapshot can outlive a publication or be restored before a target node exists.
	// Keep every possible last matching mountOptions patch until an unconditional one replaces it.
	candidates := []MountPodPatch{{}}
	for _, patch := range c.MountPodPatch {
		if len(patch.MountOptions) == 0 || (patch.PVCSelector != nil && !unknownPVC && !patch.matchPVC(setting.PVC)) {
			continue
		}
		candidates = slices.DeleteFunc(candidates, func(earlier MountPodPatch) bool {
			return nodeSelectorCovers(patch.NodeSelector, earlier.NodeSelector) &&
				(!unknownPVC || patch.PVCSelector == nil || reflect.DeepEqual(earlier.PVCSelector, patch.PVCSelector))
		})
		candidates = append(candidates, patch)
	}
	var root string
	for _, candidate := range candidates {
		merged := mergeMountOptions(options, candidate.MountOptions)
		value, err := setting.uniqueSubdir(merged, len(candidate.MountOptions))
		if err != nil {
			return "", err
		}
		if root != "" && root != value {
			if unknownPVC && slices.ContainsFunc(candidates, func(p MountPodPatch) bool { return p.PVCSelector != nil }) {
				return "", fmt.Errorf("snapshot subdir depends on the publishing node or target PVC: enable --extra-create-metadata on the external CSI provisioner")
			}
			return "", fmt.Errorf("snapshot subdir depends on the publishing node: omit nodeSelector to use the same subdir on every node")
		}
		root = value
	}
	return root, nil
}

func (mpp *MountPodPatch) isMatch(pvc *corev1.PersistentVolumeClaim, node *corev1.Node) bool {
	if mpp.PVCSelector != nil && !mpp.matchPVC(pvc) {
		return false
	}
	if mpp.NodeSelector != nil && !mpp.matchNode(node) {
		return false
	}
	return true
}

func (mpp *MountPodPatch) matchPVC(pvc *corev1.PersistentVolumeClaim) bool {
	if pvc == nil {
		return false
	}
	if mpp.PVCSelector.MatchName != "" && mpp.PVCSelector.MatchName != pvc.Name {
		return false
	}
	if mpp.PVCSelector.MatchStorageClassName != "" {
		if pvc.Spec.StorageClassName == nil {
			return false
		}
		return *pvc.Spec.StorageClassName == mpp.PVCSelector.MatchStorageClassName
	}
	selector, err := metav1.LabelSelectorAsSelector(&mpp.PVCSelector.LabelSelector)
	if err != nil {
		return false
	}
	return selector.Matches(labels.Set(pvc.Labels))
}

func (mpp *MountPodPatch) matchNode(node *corev1.Node) bool {
	if node == nil || node.Labels == nil {
		return false
	}
	selector, err := metav1.LabelSelectorAsSelector(mpp.NodeSelector)
	if err != nil {
		return false
	}
	return selector.Matches(labels.Set(node.Labels))
}
func (mpp *MountPodPatch) deepCopy() MountPodPatch {
	var copy MountPodPatch
	data, _ := json.Marshal(mpp)
	_ = json.Unmarshal(data, &copy)
	return copy
}

func (mpp *MountPodPatch) merge(mp MountPodPatch) {
	if mp.CEMountImage != "" {
		mpp.CEMountImage = mp.CEMountImage
	}
	if mp.EEMountImage != "" {
		mpp.EEMountImage = mp.EEMountImage
	}
	if mp.ImagePullPolicy != "" {
		mpp.ImagePullPolicy = mp.ImagePullPolicy
	}
	if mp.HostNetwork != nil {
		mpp.HostNetwork = mp.HostNetwork
	}
	if mp.HostPID != nil {
		mpp.HostPID = mp.HostPID
	}
	if mp.DNSConfig != nil {
		mpp.DNSConfig = mp.DNSConfig
	}
	if mp.DNSPolicy != "" {
		mpp.DNSPolicy = mp.DNSPolicy
	}
	if mp.LivenessProbe != nil {
		mpp.LivenessProbe = mp.LivenessProbe
	}
	if mp.ReadinessProbe != nil {
		mpp.ReadinessProbe = mp.ReadinessProbe
	}
	if mp.ReadinessProbe != nil {
		mpp.ReadinessProbe = mp.ReadinessProbe
	}
	if mp.Lifecycle != nil {
		mpp.Lifecycle = mp.Lifecycle
	}
	if mp.Labels != nil {
		if mpp.Labels == nil {
			mpp.Labels = map[string]string{}
		}
		for k, v := range mp.Labels {
			mpp.Labels[k] = v
		}
	}
	if mp.Annotations != nil {
		if mpp.Annotations == nil {
			mpp.Annotations = map[string]string{}
		}
		for k, v := range mp.Annotations {
			mpp.Annotations[k] = v
		}
	}
	if mp.Resources != nil {
		mpp.Resources = mp.Resources
	}
	if mp.ResourcePercentages != nil {
		mpp.ResourcePercentages = mp.ResourcePercentages
	}
	if mp.TerminationGracePeriodSeconds != nil {
		mpp.TerminationGracePeriodSeconds = mp.TerminationGracePeriodSeconds
	}
	vok := make(map[string]bool)
	if mp.Volumes != nil {
		if mpp.Volumes == nil {
			mpp.Volumes = []corev1.Volume{}
		}
		for _, v := range mp.Volumes {
			if IsInterVolume(v.Name) {
				log.Info("applyConfig: volume uses an internal volume name, ignore", "volume", v.Name)
				continue
			}
			found := false
			for _, vv := range mpp.Volumes {
				if vv.Name == v.Name {
					found = true
					break
				}
			}
			if found {
				log.Info("applyConfig: volume already exists, ignore", "volume", v.Name)
				continue
			}
			vok[v.Name] = true
			mpp.Volumes = append(mpp.Volumes, v)
		}
	}
	if mp.VolumeMounts != nil {
		if mpp.VolumeMounts == nil {
			mpp.VolumeMounts = []corev1.VolumeMount{}
		}
		for _, vm := range mp.VolumeMounts {
			if !vok[vm.Name] {
				log.Info("applyConfig: volumeMount not exists in volumes, ignore", "volume", vm.Name)
				continue
			}
			mpp.VolumeMounts = append(mpp.VolumeMounts, vm)
		}
	}
	if mp.VolumeDevices != nil {
		if mpp.VolumeDevices == nil {
			mpp.VolumeDevices = []corev1.VolumeDevice{}
		}
		for _, vm := range mp.VolumeDevices {
			if !vok[vm.Name] {
				log.Info("applyConfig: volumeDevices not exists in volumes, ignore", "volume", vm.Name)
				continue
			}
			mpp.VolumeDevices = append(mpp.VolumeDevices, vm)
		}
	}
	if mp.InitContainers != nil {
		mpp.InitContainers = mp.InitContainers
	}
	if mp.Env != nil {
		mpp.Env = mp.Env
	}
	if mp.MountOptions != nil {
		mpp.MountOptions = mp.MountOptions
	}
	if mp.CacheDirs != nil {
		mpp.CacheDirs = mp.CacheDirs
	}
	if mp.HostnameKey != "" {
		mpp.HostnameKey = mp.HostnameKey
	}
}

// TODO: migrate more config for here
//
// NOTE: top-level switches are rendered as a form in the dashboard, see
// globalSwitches in dashboard-ui-v2/src/types/config.ts. Keep them in sync.
type Config struct {
	// arrange mount pod to node with node selector instead nodeName
	EnableNodeSelector bool `json:"enableNodeSelector,omitempty"`
	// in sidecar mode, use k8s native sidecar instead of container
	// If the k8s version is 1.29 and later, the default is true.
	EnableNativeSidecar *bool `json:"enableNativeSidecar,omitempty"`
	// enable set quota according to capacity settings, the default is true.
	EnableSetQuota *bool `json:"enableSetQuota,omitempty"`
	// enable set quota in controller (CreateVolume/Provisioner)
	// if enabled, SetQuota will be called in controller
	// if disabled, SetQuota will be called in node (NodePublishVolume)
	EnableControllerSetQuota *bool `json:"enableControllerSetQuota,omitempty"`
	// enable auto remove request resources when pod has resources error, the default is true
	EnableAutoRemoveRequestResources *bool `json:"enableAutoRemoveRequestResources,omitempty"`
	// enable auto abort stuck mount pod after timeout, the default is true
	EnableAutoAbortStuckMountPod *bool `json:"enableAutoAbortStuckMountPod,omitempty"`
	// enable lazy umount target, the default is true
	EnableLazyUmountTarget *bool `json:"enableLazyUmountTarget,omitempty"`
	// use kubelet API to list mount pods on the node
	// if enabled, the driver will try to use kubelet API to list mount pods on the node, and fall back to request api-server if kubelet API fails
	// Kubelet synchronization of pods may have delays, which in high-concurrency scenarios could lead to mountpods not being reused.
	EnableKubeletListMountPod bool            `json:"enableKubeletListMountPod,omitempty"`
	MountPodPatch             []MountPodPatch `json:"mountPodPatch"`
}

func (c *Config) Unmarshal(data []byte) error {
	return yaml.Unmarshal(data, c)
}

// Validate checks the config for invalid fields such as env var names,
// label/annotation keys and label values that would cause pod creation to fail.
//
// NOTE: This method mirrors the frontend validateConfigData() in
// dashboard-ui-v2/src/pages/config-detail.tsx. When changing validation rules
// here, update the frontend validators and vice versa.
func (c *Config) Validate() error {
	for i, patch := range c.MountPodPatch {
		for _, env := range patch.Env {
			if errs := validation.IsRelaxedEnvVarName(env.Name); len(errs) > 0 {
				return fmt.Errorf("mountPodPatch[%d].env: invalid environment variable name %q: %s", i, env.Name, strings.Join(errs, "; "))
			}
		}
		for k, v := range patch.Labels {
			if errs := validation.IsQualifiedName(k); len(errs) > 0 {
				return fmt.Errorf("mountPodPatch[%d].labels: invalid key %q: %s", i, k, strings.Join(errs, "; "))
			}
			if errs := validation.IsValidLabelValue(v); len(errs) > 0 {
				return fmt.Errorf("mountPodPatch[%d].labels: invalid value %q for key %q: %s", i, v, k, strings.Join(errs, "; "))
			}
		}
		for k := range patch.Annotations {
			if errs := validation.IsQualifiedName(k); len(errs) > 0 {
				return fmt.Errorf("mountPodPatch[%d].annotations: invalid key %q: %s", i, k, strings.Join(errs, "; "))
			}
		}
		volumeNames := make(map[string]bool, len(patch.Volumes))
		usedVolumes := make(map[string]bool, len(patch.VolumeMounts)+len(patch.VolumeDevices))
		for _, volume := range patch.Volumes {
			volumeNames[volume.Name] = true
		}
		for j, volumeMount := range patch.VolumeMounts {
			if !volumeNames[volumeMount.Name] {
				return fmt.Errorf("mountPodPatch[%d].volumeMounts[%d]: volume %q not found in volumes", i, j, volumeMount.Name)
			}
			usedVolumes[volumeMount.Name] = true
		}
		for j, volumeDevice := range patch.VolumeDevices {
			if !volumeNames[volumeDevice.Name] {
				return fmt.Errorf("mountPodPatch[%d].volumeDevices[%d]: volume %q not found in volumes", i, j, volumeDevice.Name)
			}
			usedVolumes[volumeDevice.Name] = true
		}
		for j, volume := range patch.Volumes {
			if !usedVolumes[volume.Name] {
				return fmt.Errorf("mountPodPatch[%d].volumes[%d]: volume %q not found in volumeMounts or volumeDevices", i, j, volume.Name)
			}
		}
		// Note: resource.Quantity fields are already validated during Unmarshal()
		// via resource.Quantity.UnmarshalJSON; no redundant check needed here.
		for j, cd := range patch.CacheDirs {
			switch cd.Type {
			case MountPatchCacheDirTypeHostPath:
				if cd.Path == "" {
					return fmt.Errorf("mountPodPatch[%d].cacheDirs[%d]: path is required for HostPath type", i, j)
				}
			case MountPatchCacheDirTypePVC:
				if cd.Name == "" {
					return fmt.Errorf("mountPodPatch[%d].cacheDirs[%d]: name is required for PVC type", i, j)
				}
			case MountPatchCacheDirTypeEmptyDir, MountPatchCacheDirTypeEphemeral:
				// no required fields
			default:
				return fmt.Errorf("mountPodPatch[%d].cacheDirs[%d]: invalid type %q, must be one of HostPath, PVC, EmptyDir, Ephemeral", i, j, cd.Type)
			}
		}
		if patch.DNSPolicy != "" {
			switch patch.DNSPolicy {
			case corev1.DNSClusterFirst, corev1.DNSClusterFirstWithHostNet, corev1.DNSDefault, corev1.DNSNone:
				// valid
			default:
				return fmt.Errorf("mountPodPatch[%d].dnsPolicy: invalid value %q, must be one of ClusterFirst, ClusterFirstWithHostNet, Default, None", i, patch.DNSPolicy)
			}
		}
	}
	return nil
}

// GenMountPodPatch generate mount pod patch from jfsSetting
// 1. match pvc selector and node selector
// 2. parse template value
// 3. return the merged mount pod patch
func (c *Config) GenMountPodPatch(setting JfsSetting, replaceTemplate bool, node *corev1.Node) MountPodPatch {
	patch := &MountPodPatch{
		Labels:      map[string]string{},
		Annotations: map[string]string{},
	}

	// merge each patch
	for _, mp := range c.MountPodPatch {
		if mp.isMatch(setting.PVC, node) {
			patch.merge(mp.deepCopy())
		}
	}
	if setting.IsCe {
		patch.Image = patch.CEMountImage
	} else {
		patch.Image = patch.EEMountImage
	}

	if replaceTemplate {
		data, _ := json.Marshal(patch)
		strData := ReplaceMountPodTemplate(string(data), setting)
		_ = json.Unmarshal([]byte(strData), patch)
		log.V(1).Info("volume using patch", "volumeId", setting.VolumeId, "patch", patch)
	}
	return *patch
}

func ReplaceMountPodTemplate(value string, setting JfsSetting) string {
	value = strings.ReplaceAll(value, "${MOUNT_POINT}", setting.MountPath)
	value = strings.ReplaceAll(value, "${VOLUME_ID}", setting.VolumeId)
	value = strings.ReplaceAll(value, "${VOLUME_NAME}", setting.Name)
	value = strings.ReplaceAll(value, "${SUB_PATH}", setting.SubPath)
	return value
}

// reset to default value
// used to unit tests
func (c *Config) Reset() {
	*c = Config{}
}

func newCfg() *Config {
	c := &Config{}
	c.Reset()
	return c
}

var GlobalConfig = newCfg()

func LoadConfig(configPath string) error {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("fail to read config file %s: %v", configPath, err)
	}

	cfg := newCfg()

	// compatible with old version
	if os.Getenv("ENABLE_NODE_SELECTOR") == "1" {
		cfg.EnableNodeSelector = true
	}

	err = cfg.Unmarshal(data)
	if err != nil {
		return err
	}

	GlobalConfig = cfg
	log.V(1).Info("config loaded", "global config", *GlobalConfig)
	return err
}

func LoadFromConfigMap(ctx context.Context, client *k8s.K8sClient) error {
	cmName := GetGlobalConfigName()
	sysNamespace := os.Getenv("SYS_NAMESPACE")
	if sysNamespace == "" {
		sysNamespace = "kube-system"
	}
	cm, err := client.GetConfigMap(ctx, cmName, sysNamespace)
	if err != nil {
		return err
	}

	cfg := newCfg()

	// compatible with old version
	if os.Getenv("ENABLE_NODE_SELECTOR") == "1" {
		cfg.EnableNodeSelector = true
	}

	err = cfg.Unmarshal([]byte(cm.Data["config.yaml"]))
	if err != nil {
		return err
	}

	GlobalConfig = cfg
	log.V(1).Info("config loaded", "global config", *GlobalConfig)
	return err
}

// ConfigReloader reloads config file when it is updated
func StartConfigReloader(configPath string) error {
	// load first
	if err := LoadConfig(configPath); err != nil {
		return err
	}
	fsnotifyWatcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	if err := fsnotifyWatcher.Add(configPath); err != nil {
		return err
	}

	go func(watcher *fsnotify.Watcher) {
		defer watcher.Close()
		for {
			select {
			case event, ok := <-watcher.Events:
				if !ok {
					log.Info("fsnotify watcher closed")
					continue
				}
				if event.Op != fsnotify.Write && event.Op != fsnotify.Remove {
					continue
				}
				// k8s configmaps uses symlinks, we need this workaround to detect the real file change
				if event.Op == fsnotify.Remove {
					_ = watcher.Remove(event.Name)
					// add a new watcher pointing to the new symlink/file
					_ = watcher.Add(configPath)
				}

				log.Info("config file updated, reload config", "config file", configPath)
				err := LoadConfig(configPath)
				if err != nil {
					log.Error(err, "fail to reload config")
					continue
				}
			case err, ok := <-watcher.Errors:
				if !ok {
					continue
				}
				log.Error(err, "fsnotify error")
			}
		}
	}(fsnotifyWatcher)

	// fallback policy: reload config every 5 minutes
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			err = LoadConfig(configPath)
			if err != nil {
				log.Error(err, "fail to load config")
			}
		}
	}()

	return nil
}

func GetGlobalConfigName() string {
	cmName := os.Getenv("JUICEFS_CONFIG_NAME")
	if cmName == "" {
		cmName = "juicefs-csi-driver-config"
	}
	return cmName
}
