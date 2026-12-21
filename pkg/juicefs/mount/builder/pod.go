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

package builder

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/fuse/passfd"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
	"github.com/juicedata/juicefs-csi-driver/pkg/util/resource"
)

type PodBuilder struct {
	BaseBuilder
}

func NewPodBuilder(setting *config.JfsSetting, capacity int64) *PodBuilder {
	return &PodBuilder{
		BaseBuilder: BaseBuilder{
			jfsSetting: setting,
			capacity:   capacity,
		},
	}
}

// NewMountPod generates a pod with juicefs client
func (r *PodBuilder) NewMountPod(podName string) (*corev1.Pod, error) {
	pod := r.genCommonJuicePod(r.genCommonContainer)
	pod.Spec.RestartPolicy = corev1.RestartPolicyOnFailure

	pod.Name = podName
	mountCmd := r.genMountCommand()
	cmd := mountCmd
	initCmd := r.genInitCommand()
	if initCmd != "" {
		cmd = strings.Join([]string{initCmd, mountCmd}, "\n")
	}
	pod.Spec.Containers[0].Command = []string{"sh", "-c", cmd}
	pod.Spec.Containers[0].Env = append(pod.Spec.Containers[0].Env, corev1.EnvVar{
		Name:  "JFS_FOREGROUND",
		Value: "1",
	})

	// inject fuse fd
	if podName != "" && config.SupportFusePass(pod) {
		fdAddress, err := passfd.GetFdAddress(context.TODO(), r.jfsSetting.UpgradeUUID)
		if err != nil {
			return nil, err
		}
		pod.Spec.Containers[0].Env = append(pod.Spec.Containers[0].Env, corev1.EnvVar{
			Name:  common.JfsCommEnv,
			Value: fdAddress,
		})
	}

	// generate volumes and volumeMounts only used in mount pod
	volumes, volumeMounts := r.genPodVolumes()
	pod.Spec.Volumes = append(pod.Spec.Volumes, volumes...)
	pod.Spec.Containers[0].VolumeMounts = append(pod.Spec.Containers[0].VolumeMounts, volumeMounts...)

	// add cache-dir hostpath & PVC volume
	cacheVolumes, cacheVolumeMounts := r.genCacheDirVolumes()
	pod.Spec.Volumes = append(pod.Spec.Volumes, cacheVolumes...)
	pod.Spec.Containers[0].VolumeMounts = append(pod.Spec.Containers[0].VolumeMounts, cacheVolumeMounts...)

	// add mount path host path volume
	mountVolumes, mountVolumeMounts := r.genHostPathVolumes()
	pod.Spec.Volumes = append(pod.Spec.Volumes, mountVolumes...)
	pod.Spec.Containers[0].VolumeMounts = append(pod.Spec.Containers[0].VolumeMounts, mountVolumeMounts...)

	// add users custom volumes, volumeMounts, volumeDevices
	if r.jfsSetting.Attr.Volumes != nil {
		pod.Spec.Volumes = append(pod.Spec.Volumes, r.jfsSetting.Attr.Volumes...)
	}
	if r.jfsSetting.Attr.VolumeMounts != nil {
		pod.Spec.Containers[0].VolumeMounts = append(pod.Spec.Containers[0].VolumeMounts, r.jfsSetting.Attr.VolumeMounts...)
	}
	if r.jfsSetting.Attr.VolumeDevices != nil {
		pod.Spec.Containers[0].VolumeDevices = append(pod.Spec.Containers[0].VolumeDevices, r.jfsSetting.Attr.VolumeDevices...)
	}

	// add init containers from configuration
	if len(r.jfsSetting.Attr.InitContainers) > 0 {
		pod.Spec.InitContainers = append(pod.Spec.InitContainers, r.jfsSetting.Attr.InitContainers...)
	}

	// Mount pods never call the Kubernetes API. Unless juicefs/mount-service-account
	// picks another one, they run as the CSI node service account, so keep its token out.
	if pod.Spec.ServiceAccountName == config.CSIPod.Spec.ServiceAccountName {
		automount := false
		pod.Spec.AutomountServiceAccountToken = &automount
	}
	return pod, nil
}

func BuildMountPodUpgrade(pod *corev1.Pod, setting *config.JfsSetting, podName string) (*corev1.Pod, *corev1.Secret, error) {
	podBuilder := NewPodBuilder(setting, 0)
	setting.SecretName = config.MountPodSecretName(pod)
	secret := podBuilder.NewSecret()
	var newPod *corev1.Pod
	restored := setting.PV != nil && setting.PV.Spec.CSI != nil && setting.PV.Spec.CSI.VolumeAttributes[common.RestoredSubdirKey] != ""
	if setting.JuiceFSSecret != nil || (restored && setting.CustomerSecret != nil && setting.PVC != nil) {
		var err error
		newPod, err = podBuilder.NewMountPod(podName)
		if err != nil {
			return nil, nil, err
		}
		newPod.Spec.Affinity = pod.Spec.Affinity
		newPod.Spec.SchedulerName = pod.Spec.SchedulerName
		newPod.Spec.Tolerations = util.CopySlice(pod.Spec.Tolerations)
		newPod.Spec.NodeSelector = pod.Spec.NodeSelector
	} else {
		attr := setting.Attr
		newPod = pod.DeepCopy()
		newPod.Labels, newPod.Annotations = GenMetadata(setting)
		newPod.Spec.HostAliases = attr.HostAliases
		newPod.Spec.HostNetwork = attr.HostNetwork
		newPod.Spec.HostPID = attr.HostPID
		newPod.Spec.HostIPC = attr.HostIPC
		newPod.Spec.DNSConfig = attr.DNSConfig
		newPod.Spec.DNSPolicy = attr.DNSPolicy
		if attr.TerminationGracePeriodSeconds != nil {
			newPod.Spec.TerminationGracePeriodSeconds = attr.TerminationGracePeriodSeconds
		}
		container := &newPod.Spec.Containers[0]
		container.Image = attr.Image
		container.LivenessProbe = attr.LivenessProbe
		container.ReadinessProbe = attr.ReadinessProbe
		container.StartupProbe = attr.StartupProbe
		container.Lifecycle = attr.Lifecycle
		container.Resources = attr.Resources
		resource.MergeEnvs(newPod, attr.Env)
		if !restored {
			resource.MergeMountOptions(newPod, setting)
		}
		resource.MergeVolumes(newPod, setting)
	}
	for key, value := range pod.Annotations {
		if key == util.GetReferenceKey(value) {
			newPod.Annotations[key] = value
		}
	}
	if setting.JuiceFSSecret == nil && setting.CustomerSecret == nil {
		return newPod, nil, nil
	}
	return newPod, &secret, nil
}

// genCommonContainer: generate common privileged container
func (r *PodBuilder) genCommonContainer() corev1.Container {
	isPrivileged := true
	rootUser := int64(0)
	return corev1.Container{
		Name:            common.MountContainerName,
		Image:           r.BaseBuilder.jfsSetting.Attr.Image,
		ImagePullPolicy: r.BaseBuilder.jfsSetting.Attr.ImagePullPolicy,
		SecurityContext: &corev1.SecurityContext{
			Privileged: &isPrivileged,
			RunAsUser:  &rootUser,
		},
		Env: []corev1.EnvVar{
			{
				Name:  common.JfsInsideContainer,
				Value: "1",
			},
		},
	}
}

func (r *PodBuilder) expandMountPodTemplate(value string) string {
	return config.ReplaceMountPodTemplate(value, *r.jfsSetting)
}

// genCacheDirVolumes: generate cache-dir hostpath & PVC volume
func (r *PodBuilder) genCacheDirVolumes() ([]corev1.Volume, []corev1.VolumeMount) {
	cacheVolumes := []corev1.Volume{}
	cacheVolumeMounts := []corev1.VolumeMount{}

	hostPathType := corev1.HostPathDirectoryOrCreate

	for idx, cacheDir := range r.jfsSetting.CacheDirs {
		cacheDir = r.expandMountPodTemplate(cacheDir)
		name := fmt.Sprintf("cachedir-%d", idx)

		hostPath := corev1.HostPathVolumeSource{
			Path: cacheDir,
			Type: &hostPathType,
		}
		hostPathVolume := corev1.Volume{
			Name: name,
			VolumeSource: corev1.VolumeSource{
				HostPath: &hostPath,
			},
		}
		cacheVolumes = append(cacheVolumes, hostPathVolume)

		volumeMount := corev1.VolumeMount{
			Name:      name,
			MountPath: cacheDir,
		}
		cacheVolumeMounts = append(cacheVolumeMounts, volumeMount)
	}

	for i, cache := range r.jfsSetting.CachePVCs {
		name := fmt.Sprintf("cachedir-pvc-%d", i)
		pvcVolume := corev1.Volume{
			Name: name,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: cache.PVCName,
					ReadOnly:  false,
				},
			},
		}
		cacheVolumes = append(cacheVolumes, pvcVolume)
		volumeMount := corev1.VolumeMount{
			Name:      name,
			ReadOnly:  false,
			MountPath: cache.Path,
		}
		cacheVolumeMounts = append(cacheVolumeMounts, volumeMount)
	}

	if r.jfsSetting.CacheEmptyDir != nil {
		name := "cachedir-empty-dir"
		emptyVolume := corev1.Volume{
			Name: name,
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{
					Medium:    corev1.StorageMedium(r.jfsSetting.CacheEmptyDir.Medium),
					SizeLimit: &r.jfsSetting.CacheEmptyDir.SizeLimit,
				},
			},
		}
		cacheVolumes = append(cacheVolumes, emptyVolume)
		volumeMount := corev1.VolumeMount{
			Name:      name,
			ReadOnly:  false,
			MountPath: r.jfsSetting.CacheEmptyDir.Path,
		}
		cacheVolumeMounts = append(cacheVolumeMounts, volumeMount)
	}

	if r.jfsSetting.CacheInlineVolumes != nil {
		for i, inlineVolume := range r.jfsSetting.CacheInlineVolumes {
			name := fmt.Sprintf("cachedir-inline-volume-%d", i)
			cacheVolumes = append(cacheVolumes, corev1.Volume{
				Name:         name,
				VolumeSource: corev1.VolumeSource{CSI: inlineVolume.CSI},
			})
			volumeMount := corev1.VolumeMount{
				Name:      name,
				ReadOnly:  false,
				MountPath: inlineVolume.Path,
			}
			cacheVolumeMounts = append(cacheVolumeMounts, volumeMount)
		}
	}

	// generic ephemeral volumes
	for i, ephemeral := range r.jfsSetting.CacheEphemeral {
		name := fmt.Sprintf("cachedir-ephemeral-%d", i)
		cacheVolumes = append(cacheVolumes, corev1.Volume{
			Name: name,
			VolumeSource: corev1.VolumeSource{
				Ephemeral: &corev1.EphemeralVolumeSource{
					// Mount pods set spec.nodeName directly, bypassing the scheduler.
					// Without the selected-node annotation, WaitForFirstConsumer PVCs
					// created from this template would remain Pending forever because
					// the scheduler never runs to set the annotation itself.
					VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
						ObjectMeta: metav1.ObjectMeta{
							Annotations: map[string]string{
								"volume.kubernetes.io/selected-node": config.NodeName,
							},
						},
						Spec: corev1.PersistentVolumeClaimSpec{
							AccessModes:      ephemeral.AccessModes,
							StorageClassName: ephemeral.StorageClassName,
							Resources: corev1.VolumeResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceStorage: ephemeral.Storage,
								},
							},
						},
					},
				},
			},
		})
		cacheVolumeMounts = append(cacheVolumeMounts, corev1.VolumeMount{
			Name:      name,
			ReadOnly:  false,
			MountPath: ephemeral.Path,
		})
	}

	return cacheVolumes, cacheVolumeMounts
}

// genHostPathVolumes: generate host path volumes
func (r *PodBuilder) genHostPathVolumes() (volumes []corev1.Volume, volumeMounts []corev1.VolumeMount) {
	volumes = []corev1.Volume{}
	volumeMounts = []corev1.VolumeMount{}
	if len(r.jfsSetting.HostPath) == 0 {
		return
	}
	for idx, hostPath := range r.jfsSetting.HostPath {
		hostPath = r.expandMountPodTemplate(hostPath)
		name := fmt.Sprintf("hostpath-%d", idx)
		volumes = append(volumes, corev1.Volume{
			Name: name,
			VolumeSource: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{
					Path: hostPath,
				},
			},
		})
		volumeMounts = append(volumeMounts, corev1.VolumeMount{
			Name:      name,
			MountPath: hostPath,
		})
	}
	return
}

// genPodVolumes: generate volumes for mount pod
// 1. jfs dir: mount point used to propagate the mount point in the mount container to host
// 2. update db dir: mount updatedb.conf from host to mount pod
// 3. jfs fuse fd path: mount fuse fd pass socket to mount pod
func (r *PodBuilder) genPodVolumes() ([]corev1.Volume, []corev1.VolumeMount) {
	dir := corev1.HostPathDirectoryOrCreate
	file := corev1.HostPathFileOrCreate
	mp := corev1.MountPropagationBidirectional
	volumes := []corev1.Volume{
		{
			Name: JfsDirName,
			VolumeSource: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{
					Path: config.MountPointPath,
					Type: &dir,
				},
			},
		},
		{
			Name: config.JfsFuseFdPathName,
			VolumeSource: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{
					Path: path.Join(common.JfsFuseFsPathInHost, r.jfsSetting.UpgradeUUID),
					Type: &dir,
				},
			},
		},
	}
	volumeMounts := []corev1.VolumeMount{
		{
			Name:             JfsDirName,
			MountPath:        config.PodMountBase,
			MountPropagation: &mp,
		},
		{
			Name:      config.JfsFuseFdPathName,
			MountPath: common.JfsFuseFsPathInPod,
		},
	}

	if !config.Immutable {
		volumes = append(volumes, corev1.Volume{
			Name: UpdateDBDirName,
			VolumeSource: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{
					Path: UpdateDBCfgFile,
					Type: &file,
				},
			}},
		)
		volumeMounts = append(volumeMounts, corev1.VolumeMount{
			Name:      UpdateDBDirName,
			MountPath: UpdateDBCfgFile,
		})
	}

	return volumes, volumeMounts
}

// genCleanCachePod: generate pod to clean cache in host
func (r *PodBuilder) genCleanCachePod() *corev1.Pod {
	volumeMountPrefix := "/var/jfsCache"
	cacheVolumes := []corev1.Volume{}
	cacheVolumeMounts := []corev1.VolumeMount{}

	hostPathType := corev1.HostPathDirectoryOrCreate

	for idx, cacheDir := range r.jfsSetting.CacheDirs {
		cacheDir = r.expandMountPodTemplate(cacheDir)
		name := fmt.Sprintf("cachedir-%d", idx)

		hostPathVolume := corev1.Volume{
			Name: name,
			VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{
				Path: filepath.Join(cacheDir, r.jfsSetting.UUID, "raw"),
				Type: &hostPathType,
			}},
		}
		cacheVolumes = append(cacheVolumes, hostPathVolume)

		volumeMount := corev1.VolumeMount{
			Name:      name,
			MountPath: filepath.Join(volumeMountPrefix, name),
		}
		cacheVolumeMounts = append(cacheVolumeMounts, volumeMount)
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: r.jfsSetting.Attr.Namespace,
			Labels: map[string]string{
				common.PodTypeKey: common.PodTypeValue,
			},
			Annotations: make(map[string]string),
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name:         "jfs-cache-clean",
				Image:        r.jfsSetting.Attr.Image,
				Command:      []string{"sh", "-c", "rm -rf /var/jfsCache/*/chunks"},
				VolumeMounts: cacheVolumeMounts,
			}},
			Volumes: cacheVolumes,
		},
	}
	return pod
}
