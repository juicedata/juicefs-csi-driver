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

package juicefs

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pkg/errors"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/klog/v2"
	k8sexec "k8s.io/utils/exec"
	"k8s.io/utils/mount"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	podmount "github.com/juicedata/juicefs-csi-driver/pkg/juicefs/mount"
	"github.com/juicedata/juicefs-csi-driver/pkg/juicefs/mount/builder"
	"github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
	"github.com/juicedata/juicefs-csi-driver/pkg/util/resource"
)

const (
	defaultCheckTimeout = 2 * time.Second
	fsTypeNone          = "none"
	procMountInfoPath   = "/proc/self/mountinfo"
)

var (
	jfsLog                 = klog.NewKlogr().WithName("juicefs")
	restoreJobPollInterval = 2 * time.Second
)

// Interface of juicefs provider
type Interface interface {
	mount.Interface
	JfsMount(ctx context.Context, volumeID string, target string, secrets, volCtx map[string]string, options []string) (Jfs, error)
	JfsCreateVol(ctx context.Context, volumeID string, subPath string, secrets, volCtx map[string]string) error
	JfsDeleteVol(ctx context.Context, volumeID string, target string, secrets, volCtx map[string]string, options []string) error
	JfsUnmount(ctx context.Context, volumeID, mountPath string) error
	JfsCleanupMountPoint(ctx context.Context, mountPath string) error
	SetQuota(ctx context.Context, secrets map[string]string, jfsSetting *config.JfsSetting, quotaPath string, capacity int64) error
	Settings(ctx context.Context, volumeID, uniqueId, uuid string, secrets, volCtx map[string]string, options []string) (*config.JfsSetting, error)
	GetSubPath(ctx context.Context, volumeID string) (string, error)
	CreateTarget(ctx context.Context, target string) error
	AuthFs(ctx context.Context, secrets map[string]string, jfsSetting *config.JfsSetting, force bool) (string, error)
	Status(ctx context.Context, metaUrl string) error
	CreateSnapshot(ctx context.Context, snapshotID, sourceVolumeID string, secrets map[string]string, volCtx map[string]string) error
	DeleteSnapshot(ctx context.Context, snapshotID, sourceVolumeID string, secrets map[string]string) error
	RestoreSnapshot(ctx context.Context, snapshotID, sourceVolumeID, targetVolumeID string, targetPath string, secrets map[string]string, volCtx map[string]string) error
}

type juicefs struct {
	sync.Mutex
	mount.SafeFormatAndMount
	*k8sclient.K8sClient

	mnt          podmount.MntInterface
	UUIDMaps     map[string]string
	CacheDirMaps map[string][]string
}

var _ Interface = &juicefs{}

type jfs struct {
	Provider  *juicefs
	Name      string
	MountPath string
	Options   []string
	Setting   *config.JfsSetting `json:"-"`
}

// Jfs is the interface of a mounted file system
type Jfs interface {
	GetBasePath() string
	GetSetting() *config.JfsSetting
	CreateVol(ctx context.Context, volumeID, subPath string) (string, error)
	BindTarget(ctx context.Context, bindSource, target string) error
}

var _ Jfs = &jfs{}

func (fs *jfs) GetBasePath() string {
	return fs.MountPath
}

// CreateVol creates the directory needed
func (fs *jfs) CreateVol(ctx context.Context, volumeID, subPath string) (string, error) {
	log := util.GenLog(ctx, jfsLog, "CreateVol")
	if !config.StorageClassShareMount && !config.FSShareMount && !config.ByProcess {
		return fs.MountPath, nil
	}
	volPath := filepath.Join(fs.MountPath, subPath)
	log.V(1).Info("checking volPath exists", "volPath", volPath, "fs", fs)
	var exists bool
	if err := util.DoWithTimeout(ctx, defaultCheckTimeout, func(ctx context.Context) (err error) {
		exists, err = mount.PathExists(volPath)
		return
	}); err != nil {
		return "", fmt.Errorf("could not check volume path %q exists: %v", volPath, err)
	}
	if !exists {
		log.Info("volume not existed")
		if err := util.DoWithTimeout(ctx, defaultCheckTimeout, func(ctx context.Context) (err error) {
			return os.MkdirAll(volPath, os.FileMode(0777))
		}); err != nil {
			return "", fmt.Errorf("could not make directory for meta %q: %v", volPath, err)
		}
		var fi os.FileInfo
		if err := util.DoWithTimeout(ctx, defaultCheckTimeout, func(ctx context.Context) (err error) {
			fi, err = os.Stat(volPath)
			return err
		}); err != nil {
			return "", fmt.Errorf("could not stat directory %s: %q", volPath, err)
		} else if fi.Mode().Perm() != 0777 { // The perm of `volPath` may not be 0777 when the umask applied
			if err := util.DoWithTimeout(ctx, defaultCheckTimeout, func(ctx context.Context) (err error) {
				return os.Chmod(volPath, os.FileMode(0777))
			}); err != nil {
				return "", fmt.Errorf("could not chmod directory %s: %q", volPath, err)
			}
		}
	}

	return volPath, nil
}

func (fs *jfs) BindTarget(ctx context.Context, bindSource, target string) error {
	log := util.GenLog(ctx, jfsLog, "BindTarget")
	var mountInfos []mount.MountInfo
	var err error
	for i := range 5 {
		mountInfos, err = mount.ParseMountInfo(procMountInfoPath)
		if err == nil {
			break
		}
		if i < 4 {
			time.Sleep(time.Duration(i+1) * 100 * time.Millisecond)
		}
	}
	if err != nil {
		return err
	}
	var mountMinor, targetMinor *int
	for _, mi := range mountInfos {
		if mi.MountPoint == fs.MountPath {
			minor := mi.Minor
			mountMinor = &minor
		}
		if mi.MountPoint == target {
			targetMinor = &mi.Minor
		}
	}
	if mountMinor == nil {
		return fmt.Errorf("BindTarget: mountPath %s not mounted", fs.MountPath)
	}
	if targetMinor != nil {
		if *targetMinor == *mountMinor {
			// target already binded mountpath
			log.V(1).Info("target already bind mounted.", "target", target, "mountPath", fs.MountPath)
			return nil
		}
		// target is bind by other path, umount it
		log.Info("target bind mount to other path, umount it", "target", target)
		_ = util.DoWithTimeout(ctx, defaultCheckTimeout, func(ctx context.Context) error {
			return util.UmountPath(ctx, target, false)
		})
	}
	// bind target to mountpath
	log.Info("binding source at target", "source", bindSource, "target", target)
	if err := util.DoWithTimeout(ctx, 5*defaultCheckTimeout, func(ctx context.Context) error {
		if err := fs.Provider.Mount(bindSource, target, fsTypeNone, []string{"bind"}); err != nil {
			os.Remove(target)
			return err
		}
		return nil
	}); err != nil {
		log.Error(err, "bind mount target failed", "source", bindSource, "target", target)
		return err
	}
	return nil
}

func (fs *jfs) GetSetting() *config.JfsSetting {
	return fs.Setting
}

// NewJfsProvider creates a provider for JuiceFS file system
func NewJfsProvider(mounter *mount.SafeFormatAndMount, k8sClient *k8sclient.K8sClient) Interface {
	if mounter == nil {
		mounter = &mount.SafeFormatAndMount{
			Interface: mount.New(""),
			Exec:      k8sexec.New(),
		}
	}
	var mnt podmount.MntInterface
	if config.ByProcess {
		mnt = podmount.NewProcessMount(*mounter)
	} else {
		mnt = podmount.NewPodMount(k8sClient, *mounter)
	}

	uuidMaps := make(map[string]string)
	cacheDirMaps := make(map[string][]string)
	return &juicefs{
		Mutex:              sync.Mutex{},
		SafeFormatAndMount: *mounter,
		K8sClient:          k8sClient,
		mnt:                mnt,
		UUIDMaps:           uuidMaps,
		CacheDirMaps:       cacheDirMaps,
	}
}

// unused for now
func (j *juicefs) JfsCreateVol(ctx context.Context, volumeID string, subPath string, secrets, volCtx map[string]string) error {
	jfsSetting, err := j.genJfsSettings(ctx, volumeID, "", secrets, volCtx, []string{})
	if err != nil {
		return err
	}
	jfsSetting.SubPath = subPath
	jfsSetting.MountPath = filepath.Join(config.TmpPodMountBase, jfsSetting.VolumeId)
	return j.mnt.JCreateVolume(ctx, jfsSetting)
}

func (j *juicefs) JfsDeleteVol(ctx context.Context, volumeID string, subPath string, secrets, volCtx map[string]string, options []string) error {
	deletePath := filepath.Clean(strings.TrimLeft(subPath, "/"))
	if deletePath == "." || deletePath == ".." || strings.HasPrefix(deletePath, "../") {
		return fmt.Errorf("invalid deletion subPath %q: must be inside the mount directory and cannot be its root", subPath)
	}
	subPath = deletePath

	// if not process mode, get pv by volumeId
	if !config.ByProcess {
		pv, err := j.K8sClient.GetPersistentVolume(ctx, volumeID)
		if err != nil {
			return err
		}
		volCtx = pv.Spec.CSI.VolumeAttributes
		options = pv.Spec.MountOptions
	}
	jfsSetting, err := j.genJfsSettings(ctx, volumeID, "", secrets, volCtx, options)
	if err != nil {
		return err
	}
	jfsSetting.SubPath = subPath
	jfsSetting.MountPath = filepath.Join(config.TmpPodMountBase, jfsSetting.VolumeId)

	if err := j.mnt.JDeleteVolume(ctx, jfsSetting); err != nil {
		return err
	}
	return j.JfsCleanupMountPoint(ctx, jfsSetting.MountPath)
}

func (j *juicefs) JfsMount(ctx context.Context, volumeID string, target string, secrets, volCtx map[string]string, options []string) (Jfs, error) {
	if err := j.validTarget(target); err != nil {
		return nil, err
	}
	jfsSetting, err := j.genJfsSettings(ctx, volumeID, target, secrets, volCtx, options)
	if err != nil {
		return nil, err
	}
	appInfo, err := config.ParseAppInfo(volCtx)
	if err != nil {
		return nil, err
	}
	mountPath, err := j.MountFs(ctx, appInfo, jfsSetting)
	if err != nil {
		return nil, err
	}

	return &jfs{
		Provider:  j,
		Name:      secrets["name"],
		MountPath: mountPath,
		Options:   options,
		Setting:   jfsSetting,
	}, nil
}

func (j *juicefs) parseVolumeSettings(ctx context.Context, volumeID, uniqueId, uuid string, secrets, volCtx map[string]string, options []string) (*config.JfsSetting, error) {
	log := util.GenLog(ctx, jfsLog, "Settings")
	pv, pvc, err := resource.GetPVWithVolumeHandleOrAppInfo(ctx, j.K8sClient, volumeID, volCtx)
	if err != nil {
		log.Error(err, "Get PV with volumeID error", "volumeId", volumeID)
	}
	// overwrite volCtx with allowed pvc annotations
	if pvc != nil {
		if volCtx == nil {
			volCtx = make(map[string]string)
		}
		for k, v := range pvc.Annotations {
			if !isPVCMountPodAnnotationAllowed(k) {
				continue
			}
			volCtx[k] = v
		}
	}

	var node *corev1.Node
	if j.K8sClient != nil && config.NodeName != "" {
		node, err = j.K8sClient.GetNodeByCache(ctx, config.NodeName)
		if err != nil {
			log.V(1).Info("Get current node error, skip node-aware mount pod patch", "node", config.NodeName, "error", err)
			node = nil
		}
	}

	return config.ParseSettingWithNode(ctx, secrets, volCtx, options, volumeID, uniqueId, uuid, pv, pvc, node)
}

// Settings get all jfs settings and generate format/auth command
// do format/auth only in process mode
// volumeID: volumeHandle of PV
// uniqueId: volumeId or storageClassName
// uuid: uuid of juicefs volume. If equals "", will be generated by juicefs status
// secrets: customs secrets
// volCtx: volume context
// options: mount options
func (j *juicefs) Settings(ctx context.Context, volumeID, uniqueId, uuid string, secrets, volCtx map[string]string, options []string) (*config.JfsSetting, error) {
	log := util.GenLog(ctx, jfsLog, "Settings")
	jfsSetting, err := j.parseVolumeSettings(ctx, volumeID, uniqueId, uuid, secrets, volCtx, options)
	if err != nil {
		log.Error(err, "Parse config error", "secret", secrets["name"])
		return nil, err
	}

	if jfsSetting.FormatCmd != "" {
		log.Info("Format/Auth command", "cmd", jfsSetting.FormatCmd)
	} else {
		log.Info("Skip auth/format")
	}

	// do format/auth in process mode
	if config.ByProcess {
		if !jfsSetting.IsCe {
			if secrets["token"] == "" {
				log.Info("token is empty, skip authfs.")
			} else {
				_, err := j.AuthFs(ctx, secrets, jfsSetting, false)
				if err != nil {
					return nil, fmt.Errorf("juicefs auth error: %v", err)
				}
			}
		} else {
			noUpdate := false
			if secrets["storage"] == "" || secrets["bucket"] == "" {
				log.Info("JfsMount: storage or bucket is empty, format --no-update.")
				noUpdate = true
			}
			_, err := j.ceFormat(ctx, secrets, noUpdate, jfsSetting)
			if err != nil {
				return nil, fmt.Errorf("juicefs format error: %v", err)
			}
		}
	}
	return jfsSetting, nil
}

func isPVCMountPodAnnotationAllowed(key string) bool {
	if isPVCMountResourceAnnotation(key) {
		return true
	}
	return config.AllowUnsafePVCMountPodAnnotations && strings.HasPrefix(key, "juicefs")
}

func isPVCMountResourceAnnotation(key string) bool {
	switch key {
	case common.MountPodCpuLimitKey,
		common.MountPodMemLimitKey,
		common.MountPodCpuRequestKey,
		common.MountPodMemRequestKey:
		return true
	default:
		return false
	}
}

// genJfsSettings get jfs settings and unique id
func (j *juicefs) genJfsSettings(ctx context.Context, volumeID string, target string, secrets, volCtx map[string]string, options []string) (*config.JfsSetting, error) {
	log := util.GenLog(ctx, jfsLog, "Settings")
	// get unique id
	uniqueId, storageClass, err := j.getUniqueId(ctx, volumeID, secrets)
	if err != nil {
		log.Error(err, "Get volume name by volume id error", "volumeID", volumeID)
		return nil, err
	}
	log.V(1).Info("Get uniqueId of volume", "volumeId", volumeID, "uniqueId", uniqueId)
	// get settings
	jfsSetting, err := j.Settings(ctx, volumeID, uniqueId, "", secrets, volCtx, options)
	if err != nil {
		return nil, err
	}
	jfsSetting.SC = storageClass
	jfsSetting.TargetPath = target

	if jfsSetting.CleanCache {
		uuid := jfsSetting.UUID
		if config.ByProcess {
			j.Lock()
			j.UUIDMaps[uniqueId] = uuid
			j.CacheDirMaps[uniqueId] = jfsSetting.CacheDirs
			j.Unlock()
		}
		log.V(1).Info("Get uuid of volume", "volumeId", volumeID, "uuid", uuid)
	}
	return jfsSetting, nil
}

// shouldUseFSNameAsUniqueId checks if the file system name (`fsname`) can be used as the unique ID.
//
// Using `fsname` as the unique ID is possible under the following conditions:
// 1. If no other secret with the same name exists in the cluster.
// 2. If a secret with the same name exists, the configuration must be consistent:
//   - For Community Edition (CE): The `metaurl` must be the same.
//   - For Enterprise Edition (EE):
//   - The `token` must be the same.
//   - The console URL (`BASE_URL`) must either not exist or be the same.
//
// If these conditions are not met, the function returns `false`, and the system should
// fall back to using the `volumeId` as the unique ID.
func (j *juicefs) shouldUseFSNameAsUniqueId(ctx context.Context, fsname string, secrets map[string]string) (bool, error) {
	log := util.GenLog(ctx, jfsLog, "shouldUseFSNameAsUniqueId")
	if fsname == "" {
		return false, nil
	}

	secretName := fmt.Sprintf("juicefs-%s-secret", fsname)
	existSecret, err := j.K8sClient.GetSecret(ctx, secretName, config.Namespace)
	if err != nil {
		if k8serrors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	}

	v1, isCe := secrets["metaurl"]
	v2, existIsCe := existSecret.Data["metaurl"]

	if isCe != existIsCe {
		log.Info("fallback to volumeId", "secretName", secretName, "fsname", fsname, "isCe", isCe, "existIsCe", existIsCe)
		return false, nil
	}

	if isCe {
		r := v1 == string(v2)
		if !r {
			log.Info("metaurl is not equal with exist secret, fallback to volumeId", "secretName", secretName, "fsname", fsname)
		}
		return r, nil
	}

	// EE
	if secrets["token"] != string(existSecret.Data["token"]) {
		log.V(1).Info("token is not equal with exist secret, fallback to volumeId", "secretName", secretName, "fsname", fsname)
		return false, nil
	}

	consoleUrl := ""
	if envs, ok := secrets["envs"]; ok {
		var envsMap map[string]string
		if err := config.ParseYamlOrJson(envs, &envsMap); err != nil {
			return false, err
		}
		if val, ok := envsMap["BASE_URL"]; ok {
			consoleUrl = val
		}
	}

	existConsoleUrl := ""
	if val, ok := existSecret.Data["BASE_URL"]; ok {
		existConsoleUrl = string(val)
	}
	r := consoleUrl == existConsoleUrl
	if !r {
		log.Info("console url is not equal with exist secret, fallback to volumeId", "secretName", secretName, "consoleUrl", consoleUrl)
	}
	return r, nil
}

// getUniqueId: get UniqueId from volumeId (volumeHandle of PV)
// When STORAGE_CLASS_SHARE_MOUNT env is set:
//
//	in dynamic provision, UniqueId set as SC name
//	if sc secrets is template. UniqueId set as volumeId
//	in static provision, UniqueId set as volumeId
//
// When STORAGE_CLASS_SHARE_MOUNT env not set:
//
//	UniqueId set as volumeId
func (j *juicefs) getUniqueId(ctx context.Context, volumeId string, secrets map[string]string) (string, *storagev1.StorageClass, error) {
	log := util.GenLog(ctx, jfsLog, "getUniqueId")
	if config.StorageClassShareMount && !config.ByProcess {
		pv, err := j.K8sClient.GetPersistentVolume(ctx, volumeId)
		// In static provision, volumeId may not be PV name, it is expected that PV cannot be found by volumeId
		if err != nil && !k8serrors.IsNotFound(err) {
			return "", nil, err
		}

		// In dynamic provision, PV.spec.StorageClassName is which SC(StorageClass) it belongs to.
		// if SC has template secrets, UniqueId set as volumeId
		if err == nil && pv.Spec.StorageClassName != "" {
			if sc, err := j.K8sClient.GetStorageClass(ctx, pv.Spec.StorageClassName); err != nil {
				log.Error(err, "Get storage class error", "sc", pv.Spec.StorageClassName)
				return "", nil, err
			} else {
				secret := sc.Parameters[common.PublishSecretName]
				secretNamespace := sc.Parameters[common.PublishSecretNamespace]
				if strings.Contains(secret, "$") || strings.Contains(secretNamespace, "$") {
					log.Info("storageClass has template secrets, cannot use `STORAGE_CLASS_SHARE_MOUNT`", "volumeId", volumeId)
					return volumeId, nil, nil
				}
				return pv.Spec.StorageClassName, sc, nil
			}
		}
	}
	if config.FSShareMount && !config.ByProcess {
		if fsname, ok := secrets["name"]; ok {
			ok, err := j.shouldUseFSNameAsUniqueId(ctx, fsname, secrets)
			if err != nil {
				return "", nil, err
			}
			if ok {
				return fsname, nil, nil
			}
			return volumeId, nil, nil
		}
		pv, err := j.K8sClient.GetPersistentVolume(ctx, volumeId)
		// In static provision, volumeId may not be PV name, it is expected that PV cannot be found by volumeId
		if err != nil {
			pvs, err := j.K8sClient.ListPersistentVolumesByVolumeHandle(ctx, volumeId)
			if err != nil {
				return "", nil, err
			}
			if len(pvs) == 0 {
				log.Info("no persistent volume found for volumeHandle, fallback to volumeId", "volumeHandle", volumeId)
				return volumeId, nil, nil
			}
			pv = &pvs[0]
		}
		// get secret
		if pv.Spec.CSI != nil && pv.Spec.CSI.NodePublishSecretRef != nil {
			secretName := pv.Spec.CSI.NodePublishSecretRef.Name
			secretNamespace := pv.Spec.CSI.NodePublishSecretRef.Namespace
			log.V(1).Info("Get secret from PV", "secretName", secretName, "secretNamespace", secretNamespace)
			secret, err := j.K8sClient.GetSecret(ctx, secretName, secretNamespace)
			if err != nil {
				return "", nil, err
			}
			secretData := make(map[string]string)
			for k, v := range secret.Data {
				secretData[k] = string(v)
			}
			if fsname, ok := secretData["name"]; ok {
				ok, err := j.shouldUseFSNameAsUniqueId(ctx, string(fsname), secretData)
				if err != nil {
					return "", nil, err
				}
				if ok {
					return string(fsname), nil, nil
				}
				return volumeId, nil, nil
			}
		}
	}
	return volumeId, nil, nil
}

func (j *juicefs) validTarget(target string) error {
	var msg string
	if strings.Contains(target, "../") || strings.Contains(target, "/..") || strings.Contains(target, "..") {
		msg = msg + fmt.Sprintf("Path %s has illegal access.", target)
		return errors.New(msg)
	}
	if strings.Contains(target, "./") || strings.Contains(target, "/.") {
		msg = msg + fmt.Sprintf("Path %s has illegal access.", target)
		return errors.New(msg)
	}
	if config.ByProcess {
		// do not check target when by process, because it may not in kubernetes
		return nil
	}
	kubeletDir := "/var/lib/kubelet"
	for _, v := range config.CSIPod.Spec.Volumes {
		if v.Name == "kubelet-dir" {
			kubeletDir = v.HostPath.Path
			break
		}
	}
	dirs := strings.Split(target, "/pods/")
	if len(dirs) == 0 {
		return fmt.Errorf("can't parse kubelet rootdir from target %s", target)
	}
	if kubeletDir != dirs[0] {
		return fmt.Errorf("target kubelet rootdir %s is not equal csi mounted kubelet root-dir %s", dirs[0], kubeletDir)
	}
	return nil
}

var errorNotFound = fmt.Errorf("not found")

func (j *juicefs) findMountPod(ctx context.Context, uniqueId, mountPath string) (*corev1.Pod, error) {
	log := util.GenLog(ctx, jfsLog, "JfsUmount/findMountPod")
	mountPods := []corev1.Pod{}
	var mountPod *corev1.Pod
	// get pod by exact name
	oldPodName := podmount.GenPodNameByUniqueId(uniqueId, false)
	pod, err := j.K8sClient.GetPod(ctx, oldPodName, config.Namespace)
	if err != nil {
		if !k8serrors.IsNotFound(err) {
			log.Error(err, "Get mount pod error", "pod", oldPodName)
			return nil, err
		}
	}
	if pod != nil {
		mountPods = append(mountPods, *pod)
	}
	labelSelector := &metav1.LabelSelector{MatchLabels: map[string]string{
		common.PodTypeKey:          common.PodTypeValue,
		common.PodUniqueIdLabelKey: uniqueId,
	}}
	fieldSelector := &fields.Set{"spec.nodeName": config.NodeName}
	pods, err := j.K8sClient.ListPod(ctx, config.Namespace, labelSelector, fieldSelector)
	if err != nil {
		log.Error(err, "List pods of uniqueId error", "uniqueId", uniqueId)
		return nil, err
	}
	mountPods = append(mountPods, pods...)
	key := util.GetReferenceKey(mountPath)
	for _, po := range mountPods {
		if po.DeletionTimestamp != nil || resource.IsPodComplete(&po) {
			continue
		}
		if _, ok := po.Annotations[key]; ok {
			mountPod = &po
			return mountPod, nil
		}
	}

	return nil, errorNotFound
}

func (j *juicefs) JfsUnmount(ctx context.Context, volumeId, mountPath string) error {
	log := util.GenLog(ctx, jfsLog, "JfsUmount")
	// umount target path
	if err := j.mnt.UmountTarget(ctx, mountPath, ""); err != nil {
		return err
	}
	// umount mount pod
	uniqueId, _, err := j.getUniqueId(ctx, volumeId, nil)
	if err != nil {
		log.Error(err, "Get volume name by volume id error", "volumeId", volumeId)
		return err
	}
	if config.ByProcess {
		ref, err := j.mnt.GetMountRef(ctx, mountPath, "")
		if err != nil {
			log.Error(err, "Get mount ref error")
		}
		err = j.mnt.JUmount(ctx, mountPath, "")
		if err != nil {
			log.Error(err, "umount error")
		}
		if ref == 1 {
			func() {
				j.Lock()
				defer j.Unlock()
				uuid := j.UUIDMaps[uniqueId]
				cacheDirs := j.CacheDirMaps[uniqueId]
				if uuid == "" && len(cacheDirs) == 0 {
					log.Info("Can't get uuid and cacheDirs. skip cache clean.", "uniqueId", uniqueId)
					return
				}
				delete(j.UUIDMaps, uniqueId)
				delete(j.CacheDirMaps, uniqueId)

				log.Info("Cleanup cache of volume", "uniqueId", uniqueId, "node", config.NodeName)
				// clean cache should be done even when top context timeout
				go func() {
					_ = j.mnt.CleanCache(context.TODO(), "", uuid, uniqueId, cacheDirs)
				}()
			}()
		}
		return err
	}

	mountPod, err := j.findMountPod(ctx, uniqueId, mountPath)
	if err != nil && errors.Is(err, errorNotFound) && volumeId != uniqueId {
		mountPod, err = j.findMountPod(ctx, volumeId, mountPath)
	}
	if err != nil && !errors.Is(err, errorNotFound) {
		return err
	}
	if mountPod == nil {
		log.Info("No mount pod found, skip umount mount pod", "mountPath", mountPath, "uniqueId", uniqueId, "volumeId", volumeId)
		return nil
	}
	unlock, err := config.LockPod(ctx, config.GetPodLockKey(mountPod, ""))
	if err != nil {
		return err
	}
	defer unlock()
	return j.mnt.JUmount(ctx, mountPath, mountPod.Name)
}

func (j *juicefs) CreateTarget(ctx context.Context, target string) error {
	var corruptedMnt bool

	for {
		err := util.DoWithTimeout(ctx, defaultCheckTimeout, func(ctx context.Context) (err error) {
			_, err = mount.PathExists(target)
			return
		})
		if err == nil {
			return os.MkdirAll(target, os.FileMode(0755))
		} else if corruptedMnt = mount.IsCorruptedMnt(err); corruptedMnt {
			// if target is a corrupted mount, umount it
			_ = util.DoWithTimeout(ctx, defaultCheckTimeout*2, func(ctx context.Context) error {
				return util.UmountPath(ctx, target, false)
			})
			continue
		} else {
			return err
		}
	}
}

func (j *juicefs) JfsCleanupMountPoint(ctx context.Context, mountPath string) error {
	log := util.GenLog(ctx, jfsLog, "JfsCleanupMountPoint")
	log.Info("clean up mount point", "mountPath", mountPath)
	return util.DoWithTimeout(ctx, 2*defaultCheckTimeout, func(ctx context.Context) (err error) {
		return mount.CleanupMountPoint(mountPath, j.SafeFormatAndMount.Interface, false)
	})
}

// AuthFs authenticates JuiceFS, enterprise edition only
func (j *juicefs) AuthFs(ctx context.Context, secrets map[string]string, setting *config.JfsSetting, force bool) (string, error) {
	log := util.GenLog(ctx, jfsLog, "AuthFs")
	args, cmdArgs, err := config.GenAuthCmd(secrets, setting)
	if err != nil {
		return "", err
	}

	// only run command when in process mode
	if !force && !config.ByProcess {
		cmd := strings.Join(cmdArgs, " ")
		return cmd, nil
	}

	log.Info("AuthFs cmd", "args", cmdArgs)
	cmdCtx, cmdCancel := context.WithTimeout(ctx, 8*defaultCheckTimeout)
	defer cmdCancel()
	authCmd := j.Exec.CommandContext(cmdCtx, config.CliPath, args...)
	envs := syscall.Environ()
	for key, val := range setting.Envs {
		envs = append(envs, fmt.Sprintf("%s=%s", key, val))
	}

	authCmd.SetEnv(envs)
	res, err := authCmd.CombinedOutput()
	log.Info("auth output", "output", res)
	if err != nil {
		re := string(res)
		log.Error(err, "auth error")
		if cmdCtx.Err() == context.DeadlineExceeded {
			re = fmt.Sprintf("juicefs auth %s timed out", 8*defaultCheckTimeout)
			return "", errors.New(re)
		}
		return "", errors.Wrap(err, re)
	}
	return string(res), nil
}

func (j *juicefs) SetQuota(ctx context.Context, secrets map[string]string, jfsSetting *config.JfsSetting, quotaPath string, capacity int64) error {
	log := util.GenLog(ctx, jfsLog, "SetQuota")
	cap := capacity / 1024 / 1024 / 1024
	if cap <= 0 {
		return fmt.Errorf("capacity %d is too small, at least 1GiB for quota", capacity)
	}

	var args, cmdArgs []string
	if jfsSetting.IsCe {
		args = []string{"quota", "set", fmt.Sprintf("'%s'", secrets["metaurl"]), "--path", quotaPath, "--capacity", strconv.FormatInt(cap, 10)}
		cmdArgs = []string{config.CeCliPath, "quota", "set", "${metaurl}", "--path", quotaPath, "--capacity", strconv.FormatInt(cap, 10)}
		if util.SupportQuotaPathCreate(true, config.BuiltinCeVersion) {
			args = append(args, "--create")
			cmdArgs = append(cmdArgs, "--create")
		}
	} else {
		args = []string{"quota", "set", secrets["name"], "--path", quotaPath, "--capacity", strconv.FormatInt(cap, 10)}
		cmdArgs = []string{config.CliPath, "quota", "set", secrets["name"], "--path", quotaPath, "--capacity", strconv.FormatInt(cap, 10)}
		if util.SupportQuotaPathCreate(false, config.BuiltinEeVersion) {
			args = append(args, "--create")
			cmdArgs = append(cmdArgs, "--create")
		}
	}
	log.Info("quota cmd", "command", strings.Join(cmdArgs, " "))
	cmdCtx, cmdCancel := context.WithTimeout(ctx, 10*defaultCheckTimeout)
	defer cmdCancel()
	envs := syscall.Environ()
	for key, val := range jfsSetting.Envs {
		envs = append(envs, fmt.Sprintf("%s=%s", key, val))
	}
	var err error
	if !jfsSetting.IsCe {
		var authRes string
		authRes, err = j.AuthFs(ctx, secrets, jfsSetting, true)
		if err != nil {
			return errors.Wrap(err, authRes)
		}
		cmdStr := fmt.Sprintf("umask 000; %s %s", config.CliPath, strings.Join(args, " "))
		quotaCmd := j.Exec.CommandContext(cmdCtx, "sh", "-c", cmdStr)
		quotaCmd.SetEnv(envs)
		res, err := quotaCmd.CombinedOutput()

		if err == nil {
			log.Info("quota set success", "output", string(res))
		}
		return wrapSetQuotaErr(string(res), err)
	}

	cmdStr := fmt.Sprintf("umask 000; %s %s", config.CeCliPath, strings.Join(args, " "))
	quotaCmd := j.Exec.CommandContext(ctx, "sh", "-c", cmdStr)
	quotaCmd.SetEnv(envs)
	res, err := quotaCmd.CombinedOutput()
	if err == nil {
		log.Info("quota set success", "output", string(res))
	}

	return wrapSetQuotaErr(string(res), err)
}

func wrapSetQuotaErr(res string, err error) error {
	if err != nil {
		re := string(res)
		if strings.Contains(re, "invalid command: quota") || strings.Contains(re, "No help topic for 'quota'") {
			jfsLog.Info("juicefs inside do not support quota, skip it.")
			return nil
		}
		return errors.Wrap(err, re)
	}
	return err
}

func wrapStatusErr(res string, err error) error {
	if err != nil {
		re := string(res)
		if strings.Contains(re, "database is not formatted") {
			jfsLog.Info("juicefs not formatted, ignore status command error")
			return nil
		}
		return errors.Wrap(err, re)
	}
	return err
}

func (j *juicefs) GetSubPath(ctx context.Context, volumeID string) (string, error) {
	if config.Provisioner {
		pv, err := j.K8sClient.GetPersistentVolume(ctx, volumeID)
		if err != nil {
			return "", err
		}
		return pv.Spec.CSI.VolumeAttributes["subPath"], nil
	}
	return volumeID, nil
}

// MountFs mounts JuiceFS with idempotency
func (j *juicefs) MountFs(ctx context.Context, appInfo *config.AppInfo, jfsSetting *config.JfsSetting) (string, error) {
	log := util.GenLog(ctx, jfsLog, "MountFs")
	if jfsSetting.UsePod {
		jfsSetting.MountPath = filepath.Join(config.PodMountBase, jfsSetting.UniqueId)
	} else {
		jfsSetting.MountPath = filepath.Join(config.MountBase, jfsSetting.UniqueId)
	}

	err := j.mnt.JMount(ctx, appInfo, jfsSetting)
	if err != nil {
		return "", err
	}
	log.Info("mounting with options", "source", util.StripPasswd(jfsSetting.Source), "mountPath", jfsSetting.MountPath, "options", jfsSetting.Options)
	return jfsSetting.MountPath, nil
}

// Upgrade upgrades binary file in `cliPath` to newest version
func (j *juicefs) Upgrade() {
	if v, ok := os.LookupEnv("JFS_AUTO_UPGRADE"); !ok || v != "enabled" {
		return
	}

	timeout := 10
	if t, ok := os.LookupEnv("JFS_AUTO_UPGRADE_TIMEOUT"); ok {
		if v, err := strconv.Atoi(t); err == nil {
			timeout = v
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()

	err := exec.CommandContext(ctx, config.CliPath, "version", "-u").Run()
	if ctx.Err() == context.DeadlineExceeded {
		jfsLog.Info("Upgrade: did not finish", "time", timeout)
		return
	}

	if err != nil {
		jfsLog.Error(err, "Upgrade juicefs err")
		return
	}

	jfsLog.Info("Upgrade: successfully upgraded to newest version")
}

func (j *juicefs) ceFormat(ctx context.Context, secrets map[string]string, noUpdate bool, setting *config.JfsSetting) (string, error) {
	log := util.GenLog(ctx, jfsLog, "ceFormat")
	args, cmdArgs, err := config.GenFormatCmd(secrets, noUpdate, setting)
	if err != nil {
		return "", err
	}

	// only run command when in process mode
	if !config.ByProcess {
		cmd := strings.Join(cmdArgs, " ")
		return cmd, nil
	}

	log.Info("ce format cmd", "args", cmdArgs)
	cmdCtx, cmdCancel := context.WithTimeout(ctx, 8*defaultCheckTimeout)
	defer cmdCancel()

	shArgs := append([]string{config.CeCliPath}, args...)
	formatCmd := j.Exec.CommandContext(cmdCtx, "/bin/bash", "-c", strings.Join(shArgs, " "))
	envs := syscall.Environ()
	for key, val := range setting.Envs {
		envs = append(envs, fmt.Sprintf("%s=%s", key, val))
	}
	formatCmd.SetEnv(envs)
	res, err := formatCmd.CombinedOutput()
	log.Info("format output", "output", res)
	if err != nil {
		re := string(res)
		log.Error(err, "format error")
		if cmdCtx.Err() == context.DeadlineExceeded {
			re = fmt.Sprintf("juicefs format %s timed out", 8*defaultCheckTimeout)
			return "", errors.New(re)
		}
		return "", errors.Wrap(err, re)
	}
	return string(res), nil
}

// Status checks the status of JuiceFS, only for community edition
func (j *juicefs) Status(ctx context.Context, metaUrl string) error {
	log := util.GenLog(ctx, jfsLog, "status")
	args := []string{"status", metaUrl}
	cmdArgs := []string{config.CeCliPath, "status", "${metaurl}"}

	log.Info("juicefs status cmd", "command", strings.Join(cmdArgs, " "))
	cmdCtx, cmdCancel := context.WithTimeout(ctx, 2*defaultCheckTimeout)
	defer cmdCancel()

	done := make(chan error, 1)
	go func() {
		res, err := j.Exec.CommandContext(context.Background(), config.CeCliPath, args...).CombinedOutput()
		done <- wrapStatusErr(string(res), err)
		close(done)
	}()

	select {
	case <-cmdCtx.Done():
		err := fmt.Errorf("juicefs status %s timed out", 2*defaultCheckTimeout)
		return err
	case err := <-done:
		return err
	}
}

func (j *juicefs) snapshotSourcePath(ctx context.Context, job *config.JfsSetting) (string, error) {
	if j.K8sClient == nil {
		return "", errors.New("Kubernetes client is required to resolve the snapshot source")
	}
	source := *job
	pvs, err := j.K8sClient.ListPersistentVolumesByVolumeHandle(ctx, job.VolumeId)
	if err != nil {
		return "", err
	}
	pvs = slices.DeleteFunc(pvs, func(pv corev1.PersistentVolume) bool {
		return pv.Spec.CSI.Driver != config.DriverName
	})
	if len(pvs) != 1 {
		return "", fmt.Errorf("expected one JuiceFS PV for volume handle %q, found %d", job.VolumeId, len(pvs))
	}
	source.PV, source.PVC = &pvs[0], nil
	if claim := source.PV.Spec.ClaimRef; claim != nil {
		source.PVC, err = j.K8sClient.GetPersistentVolumeClaim(ctx, claim.Name, claim.Namespace)
		if err != nil {
			return "", err
		}
		if claim.UID != "" && source.PVC.UID != claim.UID {
			return "", fmt.Errorf("claim UID changed for PV %s", source.PV.Name)
		}
	}

	attrs := source.PV.Spec.CSI.VolumeAttributes
	source.SubPath = attrs["subPath"]
	if slices.Contains(strings.Split(source.SubPath, "/"), "..") {
		return "", fmt.Errorf("invalid volume subPath %q", source.SubPath)
	}
	published, err := j.publishedSnapshotPath(ctx, source)
	if err != nil {
		return "", err
	}
	if published == "" {
		published, err = snapshotVolumePath(source, slices.Concat(source.PV.Spec.MountOptions, strings.Split(attrs["mountOptions"], ",")), false)
		if err != nil {
			return "", err
		}
	}
	if source.PVC != nil {
		if err := j.checkSidecarSnapshotPath(ctx, source.PVC, published); err != nil {
			return "", err
		}
	}
	return published, nil
}

func (j *juicefs) publishedSnapshotPath(ctx context.Context, source config.JfsSetting) (string, error) {
	pods, err := j.K8sClient.ListPod(ctx, config.Namespace, &metav1.LabelSelector{MatchLabels: map[string]string{common.PodTypeKey: common.PodTypeValue}}, nil)
	if err != nil {
		return "", err
	}
	var published string
	for i := range pods {
		pod := &pods[i]
		for _, ref := range resource.GetAllRefKeys(*pod) {
			if config.GetPVNameFromTarget(ref) != source.PV.Name {
				continue
			}
			root, err := publishedMountRoot(util.GetMountOptionsOfPod(pod))
			if err != nil {
				return "", fmt.Errorf("mount root for pod %s: %w", pod.Name, err)
			}
			if pod.Annotations[common.JuicefsMountShareMode] != "" {
				root = path.Join(root, source.SubPath)
			} else if pod.Labels[common.PodUniqueIdLabelKey] != source.VolumeId {
				return "", fmt.Errorf("cannot determine sharing mode of Mount Pod %s", pod.Name)
			}
			if published != "" && published != root {
				return "", fmt.Errorf("published directories disagree for PV %s", source.PV.Name)
			}
			published = root
			break
		}
	}
	return published, nil
}

// CreateSnapshot creates a snapshot using JuiceFS CLI clone command via a Job
func (j *juicefs) CreateSnapshot(ctx context.Context, snapshotID, sourceVolumeID string, secrets map[string]string, volCtx map[string]string) error {
	log := util.GenLog(ctx, jfsLog, "CreateSnapshot")
	if j.K8sClient == nil || len(secrets) == 0 {
		return errors.New("snapshot requires Kubernetes and volume credentials")
	}
	jfsSetting, err := j.Settings(ctx, sourceVolumeID, sourceVolumeID, "", secrets, volCtx, nil)
	if err != nil {
		return errors.Wrap(err, "failed to get settings")
	}
	absolute, err := j.snapshotSourcePath(ctx, jfsSetting)
	if err != nil {
		return errors.Wrap(err, "failed to resolve snapshot source")
	}
	jobName := fmt.Sprintf("juicefs-snapshot-%s", snapshotID)
	jfsSetting.SecretName = fmt.Sprintf("%s-secret", jobName)
	jobBuilder := builder.NewJobBuilder(jfsSetting, 0)
	job, err := jobBuilder.NewJobForSnapshotVolume(jobName, snapshotID, sourceVolumeID, absolute)
	if err != nil {
		return err
	}
	secret := jobBuilder.NewSecret()
	_, err = j.K8sClient.CreateSecret(ctx, &secret)
	if k8serrors.IsAlreadyExists(err) {
		existing, err := j.K8sClient.GetSecret(ctx, secret.Name, secret.Namespace)
		if err != nil {
			return err
		}
		if err := jobBuilder.CheckSnapshotSecret(existing, sourceVolumeID); err != nil {
			return err
		}
	} else if err != nil {
		return errors.Wrap(err, "failed to create snapshot secret")
	}

	log.Info("creating snapshot job", "jobName", jobName, "sourceVolume", sourceVolumeID, "snapshot", snapshotID)

	// Create the job and wait for completion
	_, err = j.K8sClient.CreateJob(ctx, job)
	if err != nil {
		if strings.Contains(err.Error(), "already exists") {
			log.Info("snapshot job already exists, waiting for completion")
		} else {
			return errors.Wrap(err, "failed to create snapshot job")
		}
	}

	// Wait for job to complete (with timeout)
	log.Info("waiting for snapshot job to complete", "jobName", jobName)
	timeout := time.After(120 * time.Second)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-timeout:
			return errors.New("snapshot job timed out after 120 seconds")
		case <-ticker.C:
			jobStatus, err := j.K8sClient.GetJob(ctx, jobName, config.Namespace)
			if err != nil {
				log.Info("waiting for job to be created", "jobName", jobName)
				continue
			}

			if jobStatus.Status.Succeeded > 0 {
				log.Info("snapshot job completed successfully", "jobName", jobName)
				return nil
			}

			if jobStatus.Status.Failed > 0 {
				pods, _ := j.K8sClient.ListPod(ctx, config.Namespace, &metav1.LabelSelector{
					MatchLabels: map[string]string{"job": jobName},
				}, nil)
				if len(pods) > 0 {
					logs, _ := j.K8sClient.GetPodLog(ctx, pods[0].Name, pods[0].Namespace, pods[0].Spec.Containers[0].Name)
					log.Error(nil, "snapshot job failed", "logs", logs)
				}
				return errors.New("snapshot job failed")
			}

			log.Info("snapshot job still running", "jobName", jobName)
		}
	}
}

func snapshotArchiveRoot(ctx context.Context, secret *corev1.Secret, target *config.JfsSetting) (string, error) {
	var saved config.JfsSetting
	if err := saved.Load(string(secret.Data["jfsSettings"])); err != nil {
		return "", fmt.Errorf("invalid settings in snapshot secret %s: %w", secret.Name, err)
	}
	if saved.VolumeId != target.VolumeId {
		return "", fmt.Errorf("snapshot secret %s belongs to a different source volume", secret.Name)
	}
	if saved.IsCe != target.IsCe {
		return "", errors.New("snapshot and target use different filesystem editions")
	}
	if saved.IsCe {
		if saved.UUID == "" {
			saved.Source = string(secret.Data["metaurl"])
			if saved.Source == "" {
				return "", errors.New("snapshot filesystem metadata URL is missing")
			}
			if !strings.Contains(saved.Source, "://") {
				saved.Source = "redis://" + saved.Source
			}
			var err error
			saved.UUID, err = config.GetJfsVolUUID(ctx, &saved)
			if err != nil {
				return "", errors.New("cannot identify the snapshot filesystem")
			}
		}
		if saved.UUID == "" || saved.UUID != target.UUID {
			return "", errors.New("snapshot and target must use the same JuiceFS filesystem")
		}
	}
	// Older secrets stored the pre-expansion Job options. Snapshot Jobs had an empty MountPath.
	saved.MountPath = ""
	options := config.ReplaceMountPodTemplate(strings.Join(saved.Options, ","), saved)
	return builder.SnapshotMountRoot(strings.Split(options, ",")), nil
}

// RestoreSnapshot restores a volume from a snapshot.
// It waits for the restore Job to finish cloning the directory.
func (j *juicefs) RestoreSnapshot(ctx context.Context, snapshotID, sourceVolumeID, targetVolumeID string, targetPath string, secrets map[string]string, volCtx map[string]string) error {
	log := util.GenLog(ctx, jfsLog, "RestoreSnapshot")
	log.Info("restoring volume from snapshot", "snapshotID", snapshotID, "sourceVolumeID", sourceVolumeID, "targetVolumeID", targetVolumeID)

	if j.K8sClient == nil || len(secrets) == 0 {
		return errors.New("restore requires Kubernetes and volume credentials")
	}
	jfsSetting, err := j.Settings(ctx, sourceVolumeID, sourceVolumeID, "", secrets, nil, nil)
	if err != nil {
		return errors.Wrap(err, "failed to get settings")
	}

	target := *jfsSetting
	target.VolumeId, target.UniqueId, target.SubPath = targetVolumeID, targetVolumeID, targetPath
	target.PV, target.PVC = nil, nil
	if name, ns := volCtx[common.PVCNameKey], volCtx[common.PVCNamespaceKey]; name != "" && ns != "" {
		target.PVC, err = j.K8sClient.GetPersistentVolumeClaim(ctx, name, ns)
		if err != nil {
			return errors.Wrap(err, "failed to get restore target PVC")
		}
	}
	absolute, err := snapshotVolumePath(target, strings.Split(volCtx["mountOptions"], ","), target.PVC == nil)
	if err != nil {
		return errors.Wrap(err, "failed to resolve snapshot restore target")
	}
	jfsSetting.SecretName = fmt.Sprintf("juicefs-snapshot-%s-secret", snapshotID)
	secret, err := j.K8sClient.GetSecret(ctx, jfsSetting.SecretName, jfsSetting.Attr.Namespace)
	if err != nil {
		return errors.Wrap(err, "failed to read snapshot secret")
	}
	archiveRoot, err := snapshotArchiveRoot(ctx, secret, jfsSetting)
	if err != nil {
		return err
	}
	targetPath, err = builder.RelativeSnapshotPath(archiveRoot, absolute)
	if err != nil {
		return errors.Wrap(err, "invalid restore target")
	}
	if slices.Contains(strings.Split(targetPath, "/"), ".snapshots") {
		return errors.New("restore target is inside a snapshot archive directory")
	}

	jobName := builder.GenRestoreJobName(snapshotID, targetVolumeID)
	jobBuilder := builder.NewRestoreJobBuilder(jfsSetting, archiveRoot)
	job := jobBuilder.NewJobForRestore(jobName, snapshotID, sourceVolumeID, targetVolumeID, targetPath)
	const identityKey = "juicefs.com/restore-operation"
	identity := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join([]string{
		string(secret.UID), jfsSetting.UUID, snapshotID, sourceVolumeID, targetVolumeID, archiveRoot, absolute,
	}, "\x00"))))
	job.Annotations = map[string]string{identityKey: identity}
	var legacyBuilder *builder.JobBuilder
	matchesRestore := func(ctx context.Context, existing *batchv1.Job) (bool, error) {
		if id, ok := existing.Annotations[identityKey]; ok {
			return id == identity, nil
		}
		script := jobBuilder.LegacyRestoreScript(existing, snapshotID, sourceVolumeID, targetVolumeID, targetPath)
		if script == "" {
			return false, nil
		}
		if jobBuilder.MatchesLegacyMount(script) {
			return true, nil
		}
		if legacyBuilder == nil {
			// Older drivers rendered the restore Job using the target volume's settings.
			setting, err := j.parseVolumeSettings(ctx, targetVolumeID, targetVolumeID, jfsSetting.UUID, secrets, nil, nil)
			if err != nil {
				return false, errors.Wrap(err, "failed to get legacy restore settings")
			}
			if err := config.GenPodAttrWithCfg(setting, nil, true); err != nil {
				return false, err
			}
			legacyBuilder = builder.NewRestoreJobBuilder(setting, archiveRoot)
		}
		return legacyBuilder.MatchesLegacyMount(script), nil
	}
	legacyName := "juicefs-restore-" + snapshotID
	legacy, err := j.K8sClient.GetJob(ctx, legacyName, job.Namespace)
	if err != nil && !k8serrors.IsNotFound(err) {
		return err
	}
	var reuseLegacy bool
	if err == nil {
		reuseLegacy, err = matchesRestore(ctx, legacy)
		if err != nil {
			return err
		}
	}
	if reuseLegacy {
		if legacy.Status.Succeeded > 0 {
			return nil
		}
		jobName = legacyName
	} else {
		_, err = j.K8sClient.CreateJob(ctx, job)
		if err != nil && !k8serrors.IsAlreadyExists(err) {
			return errors.Wrap(err, "failed to create restore job")
		}
	}

	// Wait for job to complete (with timeout)
	log.Info("waiting for restore job to complete", "jobName", jobName)
	waitCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	ticker := time.NewTicker(restoreJobPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-waitCtx.Done():
			return errors.Wrap(waitCtx.Err(), "waiting for restore job to complete")
		case <-ticker.C:
			jobStatus, err := j.K8sClient.GetJob(waitCtx, jobName, job.Namespace)
			if err != nil {
				if k8serrors.IsNotFound(err) {
					return errors.Errorf("restore job %s not found", jobName)
				}
				log.Error(err, "failed to get restore job, retrying", "jobName", jobName)
				continue
			}

			matches, err := matchesRestore(waitCtx, jobStatus)
			if err != nil {
				return err
			}
			if !matches {
				return errors.New("existing restore Job has a different source or destination")
			}
			if resource.IsJobCompleted(jobStatus) || jobStatus.Status.Succeeded > 0 {
				log.Info("restore job completed successfully", "jobName", jobName)
				return nil
			}

			if jobStatus.DeletionTimestamp != nil {
				return errors.Errorf("restore job %s is being deleted", jobName)
			}

			if resource.IsJobFailed(jobStatus) {
				var logs string
				pods, _ := j.K8sClient.ListPod(waitCtx, job.Namespace, &metav1.LabelSelector{
					MatchLabels: map[string]string{"job": jobName},
				}, nil)
				for i := range pods {
					if len(pods[i].Spec.Containers) == 0 {
						continue
					}
					if jobStatus.UID != "" && len(pods[i].OwnerReferences) > 0 && !metav1.IsControlledBy(&pods[i], jobStatus) {
						continue
					}
					if podLogs, _ := j.K8sClient.GetPodLog(waitCtx, pods[i].Name, pods[i].Namespace, pods[i].Spec.Containers[0].Name); podLogs != "" {
						logs = podLogs
						break
					}
				}
				log.Error(nil, "restore job failed", "jobName", jobName, "logs", logs)

				delCtx, delCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				if delErr := j.K8sClient.DeleteJobWithUID(delCtx, jobName, job.Namespace, jobStatus.UID); delErr != nil {
					if k8serrors.IsConflict(delErr) {
						log.Info("failed restore job was already replaced, skipping cleanup", "jobName", jobName, "uid", jobStatus.UID)
					} else if !k8serrors.IsNotFound(delErr) {
						log.Error(delErr, "failed to delete failed restore job", "jobName", jobName)
					}
				}
				delCancel()

				if logs != "" {
					return errors.Errorf("restore job failed: %s", logs)
				}
				return errors.New("restore job failed")
			}

			log.Info("restore job still running", "jobName", jobName)
		}
	}
}

// DeleteSnapshot deletes a snapshot from parent-level storage
func (j *juicefs) DeleteSnapshot(ctx context.Context, snapshotID, sourceVolumeID string, secrets map[string]string) error {
	log := util.GenLog(ctx, jfsLog, "DeleteSnapshot")
	log.Info("deleting snapshot", "snapshotID", snapshotID, "sourceVolumeID", sourceVolumeID)
	// Get proper JfsSetting using Settings method
	jfsSetting, err := j.Settings(ctx, sourceVolumeID, sourceVolumeID, "", secrets, nil, nil)
	if err != nil {
		return errors.Wrap(err, "failed to get settings")
	}

	// Use JobBuilder to create snapshot job
	jobName := fmt.Sprintf("juicefs-delete-%s", snapshotID)
	// reuse snapshot secret
	jfsSetting.SecretName = fmt.Sprintf("juicefs-snapshot-%s-secret", snapshotID)
	jobBuilder := builder.NewJobBuilder(jfsSetting, 0)
	job := jobBuilder.NewJobForDeleteSnapshot(jobName, snapshotID, sourceVolumeID)

	// ensure secret exists
	if _, err = j.K8sClient.GetSecret(ctx, jfsSetting.SecretName, config.Namespace); err != nil {
		// secret not found, may be already deleted, skip delete
		if k8serrors.IsNotFound(err) {
			return nil
		}
		return errors.Wrap(err, "failed to get delete snapshot secret")
	}

	log.Info("creating delete job", "jobName", jobName, "sourceVolume", sourceVolumeID, "snapshot", snapshotID)
	_, err = j.K8sClient.CreateJob(ctx, job)
	if err != nil {
		if strings.Contains(err.Error(), "already exists") {
			log.Info("delete job already exists, waiting for completion", "jobName", jobName)
		} else {
			return errors.Wrap(err, "failed to create delete job")
		}
	}
	// Wait for job to complete (with timeout)
	log.Info("waiting for delete job to complete", "jobName", jobName)
	timeout := time.After(120 * time.Second)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-timeout:
			return errors.New("delete snapshot job timed out after 120 seconds")
		case <-ticker.C:
			jobStatus, err := j.K8sClient.GetJob(ctx, jobName, config.Namespace)
			if err != nil {
				continue
			}
			if jobStatus.Status.Succeeded > 0 {
				log.Info("delete snapshot job completed successfully", "jobName", jobName)
				return client.IgnoreNotFound(j.K8sClient.DeleteSecret(ctx, fmt.Sprintf("juicefs-snapshot-%s-secret", snapshotID), config.Namespace))
			}
		}
	}
}
