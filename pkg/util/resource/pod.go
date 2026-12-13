/*
 Copyright 2023 Juicedata Inc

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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/types"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
	k8s "github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
)

func IsPodReady(pod *corev1.Pod) bool {
	conditionsTrue := 0
	for _, cond := range pod.Status.Conditions {
		if cond.Status == corev1.ConditionTrue && (cond.Type == corev1.ContainersReady || cond.Type == corev1.PodReady) {
			conditionsTrue++
		}
	}
	return conditionsTrue == 2
}

func containError(statuses []corev1.ContainerStatus) bool {
	for _, status := range statuses {
		if (status.State.Waiting != nil && status.State.Waiting.Reason != "ContainerCreating") ||
			(status.State.Terminated != nil && status.State.Terminated.Reason == "OOMKilled") ||
			(status.State.Terminated != nil && status.State.Terminated.ExitCode != 0) {
			return true
		}
	}
	return false
}

func IsPodError(pod *corev1.Pod) bool {
	if pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodUnknown {
		return true
	}
	return containError(pod.Status.ContainerStatuses)
}

func IsPodComplete(pod *corev1.Pod) bool {
	var reason string
	for i := len(pod.Status.ContainerStatuses) - 1; i >= 0; i-- {
		container := pod.Status.ContainerStatuses[i]

		if container.State.Waiting != nil && container.State.Waiting.Reason != "" {
			reason = container.State.Waiting.Reason
		} else if container.State.Terminated != nil && container.State.Terminated.Reason != "" {
			reason = container.State.Terminated.Reason
		} else if container.State.Terminated != nil && container.State.Terminated.Reason == "" {
			if container.State.Terminated.Signal != 0 {
				reason = fmt.Sprintf("Signal:%d", container.State.Terminated.Signal)
			} else {
				reason = fmt.Sprintf("ExitCode:%d", container.State.Terminated.ExitCode)
			}
		}
	}
	return reason == "Completed"
}

func IsPodResourceError(pod *corev1.Pod) bool {
	if pod.Status.Phase == corev1.PodFailed {
		if strings.Contains(pod.Status.Reason, "OutOf") {
			return true
		}
		if pod.Status.Reason == "UnexpectedAdmissionError" &&
			strings.Contains(pod.Status.Message, "to reclaim resources") {
			return true
		}
	}
	for _, cond := range pod.Status.Conditions {
		if cond.Status == corev1.ConditionFalse && cond.Type == corev1.PodScheduled && cond.Reason == corev1.PodReasonUnschedulable &&
			(strings.Contains(cond.Message, "Insufficient cpu") || strings.Contains(cond.Message, "Insufficient memory")) {
			return true
		}
	}
	return false
}

func DeleteResourceOfPod(pod *corev1.Pod) {
	for i := range pod.Spec.Containers {
		pod.Spec.Containers[i].Resources.Requests = nil
		pod.Spec.Containers[i].Resources.Limits = nil
	}
}

func SetRequestToZeroOfPod(pod *corev1.Pod) {
	for i := range pod.Spec.Containers {
		pod.Spec.Containers[i].Resources.Requests = corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("0"),
			corev1.ResourceMemory: resource.MustParse("0"),
		}
	}
}

func IsPodHasResource(pod corev1.Pod) bool {
	for _, cn := range pod.Spec.Containers {
		if len(cn.Resources.Requests) != 0 {
			return true
		}
	}
	return false
}

func GetPodStatus(pod *corev1.Pod) string {
	if pod == nil {
		return ""
	}
	for _, container := range pod.Status.ContainerStatuses {
		if container.State.Waiting != nil && container.State.Waiting.Reason != "" {
			return container.State.Waiting.Reason
		} else if container.State.Terminated != nil && container.State.Terminated.Reason != "" {
			return container.State.Terminated.Reason
		} else if container.State.Terminated != nil && container.State.Terminated.Reason == "" {
			if container.State.Terminated.Signal != 0 {
				return fmt.Sprintf("Signal:%d", container.State.Terminated.Signal)
			} else {
				return fmt.Sprintf("ExitCode:%d", container.State.Terminated.ExitCode)
			}
		}
	}
	return string(pod.Status.Phase)
}

func RemoveFinalizer(ctx context.Context, client *k8sclient.K8sClient, pod *corev1.Pod, finalizer string) error {
	f := pod.GetFinalizers()
	for i := 0; i < len(f); i++ {
		if f[i] == finalizer {
			f = append(f[:i], f[i+1:]...)
			i--
		}
	}
	payload := []k8sclient.PatchListValue{{
		Op:    "replace",
		Path:  "/metadata/finalizers",
		Value: f,
	}}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		resourceLog.Error(err, "Parse json error")
		return err
	}
	if err := client.PatchPod(ctx, pod.Name, pod.Namespace, payloadBytes, types.JSONPatchType); err != nil {
		resourceLog.Error(err, "Patch pod err")
		return err
	}
	return nil
}

func AddPodLabel(ctx context.Context, client *k8sclient.K8sClient, podName, namespace string, addLabels map[string]string) error {
	log := util.GenLog(ctx, resourceLog, "AddPodLabel")
	payloads := map[string]interface{}{
		"metadata": map[string]interface{}{
			"labels": addLabels,
		},
	}

	payloadBytes, err := json.Marshal(payloads)
	if err != nil {
		log.Error(err, "Parse json error")
		return err
	}
	log.V(1).Info("add labels in pod", "labels", addLabels, "pod", podName)
	if err := client.PatchPod(ctx, podName, namespace, payloadBytes, types.StrategicMergePatchType); err != nil {
		log.Error(err, "Patch pod error", "podName", podName)
		return err
	}
	return nil
}

func AddPodAnnotation(ctx context.Context, client *k8sclient.K8sClient, podName, namespace string, addAnnotations map[string]string) error {
	payloads := map[string]interface{}{
		"metadata": map[string]interface{}{
			"annotations": addAnnotations,
		},
	}
	payloadBytes, err := json.Marshal(payloads)
	if err != nil {
		resourceLog.Error(err, "Parse json error")
		return err
	}
	resourceLog.V(1).Info("add annotation in pod", "annotations", addAnnotations, "podName", podName)
	if err := client.PatchPod(ctx, podName, namespace, payloadBytes, types.StrategicMergePatchType); err != nil {
		resourceLog.Error(err, "Patch pod error", "podName", podName)
		return err
	}
	return nil
}

func DelPodAnnotation(ctx context.Context, client *k8sclient.K8sClient, podName, namespace string, delAnnotations []string) error {
	payloads := []k8sclient.PatchDelValue{}
	for _, k := range delAnnotations {
		payloads = append(payloads, k8sclient.PatchDelValue{
			Op:   "remove",
			Path: fmt.Sprintf("/metadata/annotations/%s", k),
		})
	}
	payloadBytes, err := json.Marshal(payloads)
	if err != nil {
		resourceLog.Error(err, "Parse json error")
		return err
	}
	resourceLog.V(1).Info("remove annotations of pod", "annotations", delAnnotations, "podName", podName)
	if err := client.PatchPod(ctx, podName, namespace, payloadBytes, types.JSONPatchType); err != nil {
		resourceLog.Error(err, "Patch pod error", "podName", podName)
		return err
	}
	return nil
}

func ReplacePodAnnotation(ctx context.Context, client *k8sclient.K8sClient, podName, namespace string, annotation map[string]string) error {
	payload := []k8sclient.PatchMapValue{{
		Op:    "replace",
		Path:  "/metadata/annotations",
		Value: annotation,
	}}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		resourceLog.Error(err, "Parse json error")
		return err
	}
	resourceLog.V(1).Info("Replace annotations of pod", "annotations", annotation, "podName", podName)
	if err := client.PatchPod(ctx, podName, namespace, payloadBytes, types.JSONPatchType); err != nil {
		resourceLog.Error(err, "Patch pod error", "podName", podName)
		return err
	}
	return nil
}

func GetAllRefKeys(pod corev1.Pod) map[string]string {
	annos := make(map[string]string)
	for k, v := range pod.Annotations {
		if k == util.GetReferenceKey(v) {
			annos[k] = v
		}
	}
	return annos
}

func WaitUntilPodRunning(ctx context.Context, client *k8sclient.K8sClient, podName string, timeout time.Duration) error {
	log := util.GenLog(ctx, resourceLog, "")
	waitCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var lastPod *corev1.Pod
	// Wait until the mount pod is running
	for {
		if err := util.DoWithTimeout(waitCtx, timeout, func(ctx context.Context) (err error) {
			pod, perr := client.GetPod(ctx, podName, config.Namespace)
			if perr != nil {
				return perr
			}
			lastPod = pod
			if pod.Status.Phase == corev1.PodRunning {
				return nil
			}
			return fmt.Errorf("pod %s is not running yet", podName)
		}); err != nil {
			if err == context.Canceled || err == context.DeadlineExceeded {
				break
			}
			log.V(1).Info("Mount pod is not running, wait for it.", "podName", podName, "error", err)
			time.Sleep(timeout)
			continue
		}
		log.Info("Mount pod is running", "podName", podName)
		return nil
	}

	var reason string
	if lastPod != nil {
		reason = GetPodStatus(lastPod)
	}
	return fmt.Errorf("mount pod is not running in 60s, reason: %s, please check its event, mountpod: %s", reason, podName)
}

func WaitUntilMountReady(ctx context.Context, podName, mntPath string, timeout time.Duration) error {
	log := util.GenLog(ctx, resourceLog, "")
	waitCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	// Wait until the mount point is ready
	for {
		var finfo os.FileInfo
		if err := util.DoWithTimeout(waitCtx, timeout, func(ctx context.Context) (err error) {
			finfo, err = os.Stat(mntPath)
			return err
		}); err != nil {
			if err == context.Canceled || err == context.DeadlineExceeded {
				break
			}
			log.V(1).Info("Mount path is not ready, wait for it.", "mountPath", mntPath, "podName", podName, "error", err)
			time.Sleep(time.Millisecond * 500)
			continue
		}
		if st, ok := finfo.Sys().(*syscall.Stat_t); ok {
			if st.Ino == 1 {
				log.Info("Mount point is ready", "podName", podName)
				return nil
			}
			log.V(1).Info("Mount point is not ready, wait for it", "mountPath", mntPath, "podName", podName)
		}
		time.Sleep(time.Millisecond * 500)
	}

	return fmt.Errorf("mount point is not ready in 60s, mountpod: %s", podName)
}

func ShouldDelay(ctx context.Context, pod *corev1.Pod, Client *k8s.K8sClient) (shouldDelay bool, err error) {
	delayStr, delayExist := pod.Annotations[common.DeleteDelayTimeKey]
	if !delayExist {
		// not set delete delay
		return false, nil
	}
	delayAtStr, delayAtExist := pod.Annotations[common.DeleteDelayAtKey]
	if !delayAtExist {
		// need to add delayAt annotation
		d, err := util.GetTimeAfterDelay(delayStr)
		if err != nil {
			resourceLog.Error(err, "delayDelete: can't parse delay time", "time", d)
			return false, nil
		}
		delayAt, _ := util.GetTime(d)
		if !time.Now().Before(delayAt) {
			resourceLog.V(1).Info("delayDelete: computed delay time already passed, skip adding annotation", "time", d, "podName", pod.Name)
			return false, nil
		}
		addAnnotation := map[string]string{common.DeleteDelayAtKey: d}
		resourceLog.Info("delayDelete: add annotation to pod", "annotations", addAnnotation, "podName", pod.Name)
		if err := AddPodAnnotation(ctx, Client, pod.Name, pod.Namespace, addAnnotation); err != nil {
			resourceLog.Error(err, "delayDelete: Update pod error", "podName", pod.Name)
			return true, err
		}
		return true, nil
	}
	delayAt, err := util.GetTime(delayAtStr)
	if err != nil {
		resourceLog.Error(err, "delayDelete: can't parse delayAt", "delayAt", delayAtStr)
		return false, nil
	}
	return time.Now().Before(delayAt), nil
}

// ErrStagingNotRead tells that the staging blocks of a mount pod are not read, so they may not be uploaded yet
var ErrStagingNotRead = errors.New("its staging blocks are not read yet")

// ErrStagingChanged tells that the mount pod changed after its staging blocks were read, so the count may be stale
var ErrStagingChanged = errors.New("the mount pod changed after its staging blocks were read")

// stats files with a read in flight, so that a mount that doesn't answer holds one read, not one for each check
var statsReads sync.Map

// StagingUploaded returns nil once the mount of the mount pod has uploaded all its staging blocks,
// and an error while it has not, or when it can't tell.
func StagingUploaded(ctx context.Context, pod *corev1.Pod) error {
	mntPath, _, err := util.GetMountPathOfPod(*pod)
	if err != nil {
		return err
	}
	statsFile := path.Join(mntPath, util.GetJfsInternalFileName(pod, ".stats"))
	if _, reading := statsReads.LoadOrStore(statsFile, struct{}{}); reading {
		return fmt.Errorf("can't read %s: a read of it is still in flight", statsFile)
	}
	var stats []byte
	// reading the file is a request to the mount, which may not answer, and the read goes on until it does
	err = util.DoWithTimeout(ctx, 5*time.Second, func(ctx context.Context) (err error) {
		defer statsReads.Delete(statsFile)
		stats, err = os.ReadFile(statsFile)
		return err
	})
	if err != nil {
		return fmt.Errorf("can't read %s: %w", statsFile, err)
	}
	for _, line := range strings.Split(string(stats), "\n") {
		if value, ok := strings.CutPrefix(line, "juicefs_staging_blocks "); ok {
			blocks, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return fmt.Errorf("can't parse %q in %s: %w", line, statsFile, err)
			}
			if blocks != 0 {
				return fmt.Errorf("%d staging blocks are not uploaded yet", blocks)
			}
			return nil
		}
	}
	return fmt.Errorf("no juicefs_staging_blocks in %s", statsFile)
}

// HoldForStaging returns an error, to keep the mount of the mount pod, when notUploaded tells that
// its staging blocks may not be uploaded yet. It tells so in an event of the mount pod when it
// starts to keep the mount, and in a warning every 10 minutes after.
func HoldForStaging(ctx context.Context, client *k8s.K8sClient, pod *corev1.Pod, notUploaded error) error {
	if notUploaded == nil {
		return nil
	}
	err := fmt.Errorf("keep the mount of %s until its staging blocks are uploaded: %w", pod.Name, notUploaded)
	eventType, message := corev1.EventTypeNormal, err.Error()
	if warnAt, e := util.GetTime(pod.Annotations[common.FlushStagingWarnAtKey]); e == nil {
		if time.Now().Before(warnAt) {
			return err
		}
		eventType = corev1.EventTypeWarning
		message += fmt.Sprintf("; to unmount it anyway, remove annotation %s from the mount pod", common.FlushStagingKey)
	}
	nextWarnAt := time.Now().UTC().Add(10 * time.Minute).Format(time.RFC3339)
	if e := AddPodAnnotation(ctx, client, pod.Name, pod.Namespace, map[string]string{common.FlushStagingWarnAtKey: nextWarnAt}); e != nil {
		resourceLog.Error(e, "can't set when to warn next", "podName", pod.Name)
	}
	// the event needs the kind of its object to be listed with the pod
	po := pod.DeepCopy()
	po.Kind, po.APIVersion = "Pod", "v1"
	if e := client.CreateEvent(ctx, *po, eventType, "StagingNotUploaded", message); e != nil {
		resourceLog.Error(e, "can't create event", "podName", pod.Name)
	}
	return err
}

func GetPVWithVolumeHandleOrAppInfo(ctx context.Context, client *k8s.K8sClient, volumeHandle string, volCtx map[string]string) (*corev1.PersistentVolume, *corev1.PersistentVolumeClaim, error) {
	if client == nil {
		return nil, nil, fmt.Errorf("k8s client is nil")
	}
	pv, err := client.GetPersistentVolume(ctx, volumeHandle)
	if k8serrors.IsNotFound(err) {
		// failed to get pv by volumeHandle, try to get pv by appName and appNamespace
		appName, appNamespace := volCtx[common.PodInfoName], volCtx[common.PodInfoNamespace]
		appPod, err := client.GetPod(ctx, appName, appNamespace)
		if err != nil {
			return nil, nil, err
		}
		for _, ref := range appPod.Spec.Volumes {
			if ref.PersistentVolumeClaim != nil {
				pvc, err := client.GetPersistentVolumeClaim(ctx, ref.PersistentVolumeClaim.ClaimName, appNamespace)
				if err != nil {
					return nil, nil, err
				}
				if pvc.Spec.VolumeName == "" {
					continue
				}
				appPV, err := client.GetPersistentVolume(ctx, pvc.Spec.VolumeName)
				if err != nil {
					return nil, nil, err
				}
				if appPV.Spec.CSI != nil && appPV.Spec.CSI.Driver == config.DriverName && appPV.Spec.CSI.VolumeHandle == volumeHandle {
					return appPV, pvc, nil
				}
			}
		}
	} else if err != nil {
		return nil, nil, err
	}

	if pv == nil {
		return nil, nil, fmt.Errorf("pv not found by volumeHandle %s", volumeHandle)
	}

	if pv.Spec.ClaimRef == nil {
		return pv, nil, fmt.Errorf("pv %s has no ClaimRef", pv.Name)
	}

	pvc, err := client.GetPersistentVolumeClaim(ctx, pv.Spec.ClaimRef.Name, pv.Spec.ClaimRef.Namespace)
	if err != nil {
		// maybe pvc is already deleted
		if k8serrors.IsNotFound(err) {
			return pv, &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{
					Name:      pv.Spec.ClaimRef.Name,
					Namespace: pv.Spec.ClaimRef.Namespace,
				},
			}, nil
		}
		return nil, nil, err
	}
	return pv, pvc, nil
}

func GetCommPath(basePath string, pod corev1.Pod, pid int) (string, error) {
	upgradeUUID := GetUpgradeUUID(&pod)
	if upgradeUUID == "" {
		return "", fmt.Errorf("pod %s/%s has no hash label", pod.Namespace, pod.Name)
	}
	return path.Join(basePath, upgradeUUID, fmt.Sprintf("fuse_fd_comm.%d", pid)), nil
}

func GetUniqueId(pod corev1.Pod) string {
	if pod.Labels[common.PodUniqueIdLabelKey] != "" {
		return pod.Labels[common.PodUniqueIdLabelKey]
	}

	// for backward compatibility
	// pod created by version before: https://github.com/juicedata/juicefs-csi-driver/pull/370
	nodeName := pod.Spec.NodeName
	uniqueId := strings.SplitN(pod.Name, fmt.Sprintf("%s-", nodeName), 2)[1]
	return uniqueId
}

func MergeEnvs(pod *corev1.Pod, env []corev1.EnvVar) {
	newEnvs := []corev1.EnvVar{}
	for _, existsEnv := range pod.Spec.Containers[0].Env {
		if _, ok := config.CSISetEnvMap[existsEnv.Name]; ok {
			if !util.ContainsEnv(env, existsEnv.Name) {
				newEnvs = append(newEnvs, existsEnv)
			}
		}
	}
	newEnvs = append(newEnvs, env...)
	pod.Spec.Containers[0].Env = newEnvs
}

func MergeMountOptions(pod *corev1.Pod, jfsSetting *config.JfsSetting) {
	newOpts := []string{}
	for _, existsOpt := range util.GetMountOptionsOfPod(pod) {
		pair := strings.Split(existsOpt, "=")
		if _, ok := config.CSISetOptsMap[pair[0]]; ok {
			if !util.ContainsPrefix(jfsSetting.Options, pair[0]) {
				newOpts = append(newOpts, existsOpt)
			}
		}
	}
	newOpts = append(newOpts, jfsSetting.Options...)

	if len(pod.Spec.Containers[0].Command) < 3 {
		return
	}
	command := strings.Split(pod.Spec.Containers[0].Command[2], "\n")
	mountCmds := strings.Fields(command[len(command)-1])

	// not valid cmd
	if len(mountCmds) < 3 || mountCmds[len(mountCmds)-2] != "-o" {
		return
	}
	mountCmds[len(mountCmds)-1] = strings.Join(newOpts, ",")
	command[len(command)-1] = strings.Join(mountCmds, " ")
	pod.Spec.Containers[0].Command[2] = strings.Join(command, "\n")
}

// MergeVolumes merges the cache volumes and volume mounts specified in the JfsSetting
// into the given pod's spec.
func MergeVolumes(pod *corev1.Pod, jfsSetting *config.JfsSetting) {
	cacheVolumes := []corev1.Volume{}
	cacheVolumeMounts := []corev1.VolumeMount{}
	hostPathType := corev1.HostPathDirectoryOrCreate
	for idx, cacheDir := range jfsSetting.CacheDirs {
		name := fmt.Sprintf("cachedir-%d", idx)
		cacheVolumes = append(cacheVolumes, corev1.Volume{
			Name: name,
			VolumeSource: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{
					Path: cacheDir,
					Type: &hostPathType,
				},
			},
		})
		cacheVolumeMounts = append(cacheVolumeMounts, corev1.VolumeMount{
			Name:      name,
			MountPath: cacheDir,
		})
	}

	for i, cache := range jfsSetting.CachePVCs {
		name := fmt.Sprintf("cachedir-pvc-%d", i)
		cacheVolumes = append(cacheVolumes, corev1.Volume{
			Name: name,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
					ClaimName: cache.PVCName,
					ReadOnly:  false,
				},
			},
		})
		cacheVolumeMounts = append(cacheVolumeMounts, corev1.VolumeMount{
			Name:      name,
			ReadOnly:  false,
			MountPath: cache.Path,
		})
	}
	volumes := cacheVolumes
	for _, volume := range pod.Spec.Volumes {
		if !strings.HasPrefix(volume.Name, "cachedir-") &&
			(jfsSetting.Attr == nil || !util.ContainsVolumes(jfsSetting.Attr.Volumes, volume.Name)) {
			volumes = append(volumes, volume)
		}
	}
	vms := cacheVolumeMounts
	for _, vm := range pod.Spec.Containers[0].VolumeMounts {
		if !strings.HasPrefix(vm.Name, "cachedir-") &&
			(jfsSetting.Attr == nil || !util.ContainsVolumeMounts(jfsSetting.Attr.VolumeMounts, vm.Name)) {
			vms = append(vms, vm)
		}
	}
	vds := []corev1.VolumeDevice{}
	for i, vd := range pod.Spec.Containers[0].VolumeDevices {
		if !util.ContainsVolumeDevices(jfsSetting.Attr.VolumeDevices, vd.Name) {
			vds = append(vds, pod.Spec.Containers[0].VolumeDevices[i])
		}
	}
	if jfsSetting.Attr != nil {
		volumes = append(volumes, jfsSetting.Attr.Volumes...)
		vms = append(vms, jfsSetting.Attr.VolumeMounts...)
		vds = append(vds, jfsSetting.Attr.VolumeDevices...)
	}
	pod.Spec.Volumes = volumes
	pod.Spec.Containers[0].VolumeMounts = vms
	pod.Spec.Containers[0].VolumeDevices = vds
}

func FilterVars[T any](vars []T, excludeName string, getName func(T) string) []T {
	var filteredVars []T
	for _, v := range vars {
		if getName(v) != excludeName {
			filteredVars = append(filteredVars, v)
		}
	}
	return filteredVars
}

// used by kubectl plugin
func FilterPodsToUpgrade(podLists corev1.PodList, recreate bool) []corev1.Pod {
	var pods = []corev1.Pod{}
	for _, pod := range podLists.Items {
		canUpgrade, reason, err := CanUpgrade(pod, recreate)
		if err != nil {
			log.Error(err, "check pod upgrade error", "pod", pod.Name)
			continue
		}
		if !canUpgrade {
			log.V(1).Info("pod can not upgrade", "pod", pod.Name, "reason", reason)
			continue
		}
		pods = append(pods, pod)
	}
	return pods
}

// CanUpgrade if the pod can be upgraded
// 1. pod has hash label
// 2. pod image support upgrade
// 3. pod is ready
func CanUpgrade(pod corev1.Pod, recreate bool) (bool, string, error) {
	if config.DisableGraceUpgrade {
		return false, "smooth upgrade is disabled", nil
	}
	if len(pod.Spec.Containers) == 0 {
		return false, fmt.Sprintf("pod %s has no container", pod.Name), nil
	}
	hashVal := pod.Labels[common.PodJuiceHashLabelKey]
	if hashVal == "" {
		return false, "pod has no hash label", nil
	}
	// check mount pod now support upgrade or not
	if !recreate && !util.ImageSupportBinary(pod.Spec.Containers[0].Image) {
		return false, fmt.Sprintf("image %s do not support smooth binary upgrade", pod.Spec.Containers[0].Image), nil
	}
	if recreate && !config.SupportFusePass(&pod) {
		return false, fmt.Sprintf("image %s do not support recreate smooth upgrade", pod.Spec.Containers[0].Image), nil
	}

	// check prestop hook
	if pod.Spec.Containers[0].Lifecycle != nil && pod.Spec.Containers[0].Lifecycle.PreStop != nil && pod.Spec.Containers[0].Lifecycle.PreStop.Exec != nil {
		prestopCmd := pod.Spec.Containers[0].Lifecycle.PreStop.Exec.Command
		for _, cmd := range prestopCmd {
			if strings.Contains(cmd, "umount") {
				return false, "mount pod has umount prestop hook, can not upgrade", nil
			}
		}
	}

	// check status
	if !IsPodReady(&pod) {
		return false, "mount pod is not ready yet", nil
	}
	return true, "", nil
}

func CanUpgradeWithHash(ctx context.Context, client *k8sclient.K8sClient, pod corev1.Pod, recreate bool) (bool, string, error) {
	return CanUpgrade(pod, recreate)
}

func GetUpgradeUUID(pod *corev1.Pod) string {
	if pod == nil {
		return ""
	}
	if pod.Labels[common.PodUpgradeUUIDLabelKey] != "" {
		return pod.Labels[common.PodUpgradeUUIDLabelKey]
	}
	return pod.Labels[common.PodJuiceHashLabelKey]
}

// TriggerImmediateReconcile marks the mount pod so that the pod reconciler in csi node checks it
// right away instead of waiting for the next periodic sync, which recovers corrupted target paths
// of app pods as soon as possible.
func TriggerImmediateReconcile(ctx context.Context, client *k8sclient.K8sClient, mountPod *corev1.Pod) error {
	if mountPod == nil {
		return nil
	}
	if mountPod.Status.Phase != corev1.PodRunning || !mountPod.DeletionTimestamp.IsZero() {
		return nil
	}
	if err := AddPodAnnotation(ctx, client, mountPod.Name, mountPod.Namespace,
		map[string]string{common.ImmediateReconcilerKey: time.Now().Format(time.RFC3339Nano)}); err != nil {
		resourceLog.Error(err, "add immediate reconciler annotation to pod error", "podName", mountPod.Name)
		return err
	}
	resourceLog.Info("trigger immediate reconcile of mount pod", "podName", mountPod.Name)
	return nil
}

func HandleCorruptedMountPath(client *k8sclient.K8sClient, volumeId string, volumePath string) error {
	if config.NodeName == "" {
		resourceLog.Info("node name is empty, skip handle corrupted mount path", "volumeId", volumeId, "volumePath", volumePath)
		return nil
	}
	labelSelector := &metav1.LabelSelector{
		MatchLabels: map[string]string{
			common.PodTypeKey: common.PodTypeValue,
		},
	}
	fieldSelector := &fields.Set{
		"spec.nodeName": config.NodeName,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	mountpods, err := client.ListPod(ctx, config.Namespace, labelSelector, fieldSelector)
	if err != nil {
		return err
	}

	refKey := util.GetReferenceKey(volumePath)
	found := false
	for i := range mountpods {
		mountpod := &mountpods[i]
		if mountpod.Annotations[refKey] != volumePath {
			continue
		}
		found = true
		if err := TriggerImmediateReconcile(ctx, client, mountpod); err != nil {
			return err
		}
	}
	if !found {
		resourceLog.Info("mount pod not found, skip handle corrupted mount path", "volumeId", volumeId, "volumePath", volumePath)
	}
	return nil
}

// IsPodWithSidecar checks if a pod has the sidecar injection label
func IsPodWithSidecar(pod *corev1.Pod) bool {
	if pod == nil || pod.Labels == nil {
		return false
	}

	val, ok := pod.Labels[common.InjectSidecarDone]
	return ok && val == common.True
}

// IsSidecarContainerName checks if a container name matches sidecar naming patterns
// Valid patterns: "jfs-mount" or "jfs-mount-<digit>"
func IsSidecarContainerName(name string) bool {
	if name == common.MountContainerName {
		return true
	}

	// Check if it matches jfs-mount-<digit>+
	if len(name) > len(common.MountContainerName)+1 &&
		name[:len(common.MountContainerName)+1] == common.MountContainerName+"-" {
		suffix := name[len(common.MountContainerName)+1:]
		// All characters in suffix must be digits
		for _, c := range suffix {
			if c < '0' || c > '9' {
				return false
			}
		}
		return true
	}

	return false
}

// GetSidecarContainers returns all traditional sidecar containers (spec.containers) from a pod
func GetSidecarContainers(pod *corev1.Pod) []corev1.Container {
	if !IsPodWithSidecar(pod) {
		return nil
	}

	var result []corev1.Container
	for _, container := range pod.Spec.Containers {
		if IsSidecarContainerName(container.Name) {
			result = append(result, container)
		}
	}

	return result
}

// GetNativeSidecarContainers returns all native sidecar containers (spec.initContainers)
// Native sidecars must have restartPolicy=Always
func GetNativeSidecarContainers(pod *corev1.Pod) []corev1.Container {
	if !IsPodWithSidecar(pod) {
		return nil
	}

	// Native sidecars require restartPolicy=Always
	if pod.Spec.RestartPolicy != corev1.RestartPolicyAlways {
		return nil
	}

	var result []corev1.Container
	for _, container := range pod.Spec.InitContainers {
		if IsSidecarContainerName(container.Name) {
			result = append(result, container)
		}
	}

	return result
}
