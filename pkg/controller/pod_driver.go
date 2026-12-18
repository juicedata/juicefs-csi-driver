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

package controller

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	"k8s.io/utils/mount"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/fuse/passfd"
	podmount "github.com/juicedata/juicefs-csi-driver/pkg/juicefs/mount"
	"github.com/juicedata/juicefs-csi-driver/pkg/juicefs/mount/builder"
	"github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
	"github.com/juicedata/juicefs-csi-driver/pkg/util/resource"
)

const (
	defaultCheckoutTimeout   = 5 * time.Second
	defaultTargetMountCounts = 5
	// how often to check again a mount kept for its staging blocks
	flushStagingCheckInterval = 10 * time.Second
)

var (
	podDriverLog = klog.NewKlogr().WithName("pod-driver")
	// why a deleted mount pod keeps its mount while its mount container runs
	errMountContainerRunning = errors.New("its mount container is still running")
	// UIDs of the mount pods whose stuck check is running, kept out of PodDriver
	// as a new PodDriver handles each reconcile
	stuckChecks sync.Map
)

type PodDriver struct {
	lock          sync.Mutex
	Client        *k8sclient.K8sClient
	handlers      map[podStatus]podHandler
	uniqueIdIndex map[string][]podWithUpgradeUUID
	mit           mountInfoTable
	listNodePods  func(ctx context.Context) (*corev1.PodList, error)
	mount.SafeFormatAndMount
}

type podWithUpgradeUUID struct {
	upgradeUUID string
	status      podStatus
}

func NewPodDriver(client *k8sclient.K8sClient, mounter mount.SafeFormatAndMount, podList *corev1.PodList) *PodDriver {
	driver := newPodDriver(client, mounter)

	driver.mit.deletedPods = make(map[string]bool)
	if podList == nil {
		return driver
	}
	for _, pod := range podList.Items {
		deleted := podFinished(&pod)
		miLog.V(2).Info("set pod deleted status", "name", pod.Name, "deleted status", deleted)
		driver.mit.deletedPods[string(pod.UID)] = deleted
		status := getPodStatus(&pod)
		if uniqueId, ok := pod.Labels[common.PodUniqueIdLabelKey]; ok {
			driver.uniqueIdIndex[uniqueId] = append(driver.uniqueIdIndex[uniqueId], podWithUpgradeUUID{
				upgradeUUID: resource.GetUpgradeUUID(&pod),
				status:      status,
			})
		}
	}
	return driver
}

func newPodDriver(client *k8sclient.K8sClient, mounter mount.SafeFormatAndMount) *PodDriver {
	driver := &PodDriver{
		lock:               sync.Mutex{},
		Client:             client,
		handlers:           map[podStatus]podHandler{},
		SafeFormatAndMount: mounter,
		uniqueIdIndex:      map[string][]podWithUpgradeUUID{},
	}
	driver.handlers[podReady] = driver.podReadyHandler
	driver.handlers[podError] = driver.podErrorHandler
	driver.handlers[podPending] = driver.podPendingHandler
	driver.handlers[podDeleted] = driver.podDeletedHandler
	driver.handlers[podComplete] = driver.podCompleteHandler
	return driver
}

type podHandler func(ctx context.Context, pod *corev1.Pod) (Result, error)

type recoverOnlyKey struct{}

// withRecoverOnly marks a run that only recovers targets and never treats the mount pod as stuck.
func withRecoverOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, recoverOnlyKey{}, true)
}

func isRecoverOnly(ctx context.Context) bool {
	v, _ := ctx.Value(recoverOnlyKey{}).(bool)
	return v
}

type podStatus string
type Result struct {
	RequeueImmediately bool
	RequeueAfter       time.Duration
}

const (
	podReady    podStatus = "podReady"
	podError    podStatus = "podError"
	podDeleted  podStatus = "podDeleted"
	podPending  podStatus = "podPending"
	podComplete podStatus = "podComplete"
)

func (p *PodDriver) SetNodePodLister(lister func(ctx context.Context) (*corev1.PodList, error)) {
	p.listNodePods = lister
}

func (p *PodDriver) SetMountInfo(mit mountInfoTable) {
	mit.deletedPods = p.mit.deletedPods
	p.mit = mit
}

func (p *PodDriver) Run(ctx context.Context, pod *corev1.Pod) (Result, error) {
	if pod == nil {
		return Result{}, nil
	}
	log := klog.NewKlogr().WithName("pod-driver").WithValues("podName", pod.Name)
	ctxWithLog := util.WithLog(ctx, log)
	// resourceVersion of kubelet may be different from apiserver
	// so we need get latest pod resourceVersion from apiserver
	current, err := p.Client.GetPod(ctxWithLog, pod.Name, pod.Namespace)
	if err != nil {
		return Result{}, ctrlclient.IgnoreNotFound(err)
	}
	oldPs := getPodStatus(pod)
	ps := getPodStatus(current)
	if oldPs != ps {
		if uniqueId, ok := current.Labels[common.PodUniqueIdLabelKey]; ok {
			upgradeUUID := resource.GetUpgradeUUID(current)
			p.lock.Lock()
			for i := range p.uniqueIdIndex[uniqueId] {
				if p.uniqueIdIndex[uniqueId][i].upgradeUUID == upgradeUUID {
					p.uniqueIdIndex[uniqueId][i].status = ps
				}
			}
			p.lock.Unlock()
		}
	}
	log.V(1).Info("start handle pod", "namespace", current.Namespace, "status", ps)

	// check refs in mount pod annotation first, delete ref that target pod is not found
	result, err := p.checkAnnotations(ctxWithLog, current)
	if err != nil {
		return Result{}, ctrlclient.IgnoreNotFound(err)
	}
	if result.RequeueImmediately || result.RequeueAfter > 0 {
		return result, nil
	}

	if ps != podError && ps != podDeleted {
		return p.handlers[ps](ctxWithLog, current)
	}

	// set mount pod status in mit again, maybe deleted
	p.lock.Lock()
	p.mit.setPodStatus(current)
	p.lock.Unlock()
	return p.handlers[getPodStatus(current)](ctxWithLog, current)
}

// getPodStatus get pod status
func getPodStatus(pod *corev1.Pod) podStatus {
	if pod == nil {
		return podError
	}
	if pod.DeletionTimestamp != nil {
		return podDeleted
	}
	if resource.IsPodComplete(pod) {
		return podComplete
	}
	if resource.IsPodError(pod) {
		return podError
	}
	if resource.IsPodReady(pod) {
		return podReady
	}
	return podPending
}

// appPodExists rechecks pods missing from the snapshot against a fresh node pod list.
func (p *PodDriver) appPodExists(uid string, refresh func() error) (bool, error) {
	p.lock.Lock()
	_, ok := p.mit.deletedPods[uid]
	p.lock.Unlock()
	if ok || p.listNodePods == nil {
		return ok, nil
	}
	if err := refresh(); err != nil {
		return false, err
	}
	p.lock.Lock()
	defer p.lock.Unlock()
	_, ok = p.mit.deletedPods[uid]
	return ok, nil
}

func (p *PodDriver) refreshNodePods(ctx context.Context) error {
	podList, err := p.listNodePods(ctx)
	if err != nil {
		return err
	}
	p.lock.Lock()
	defer p.lock.Unlock()
	for i := range podList.Items {
		if _, ok := p.mit.deletedPods[string(podList.Items[i].UID)]; !ok {
			p.mit.deletedPods[string(podList.Items[i].UID)] = podFinished(&podList.Items[i])
		}
	}
	return nil
}

// checkAnnotations
// 1. check refs in mount pod annotation
// 2. delete ref that target pod is not found
func (p *PodDriver) checkAnnotations(ctx context.Context, pod *corev1.Pod) (Result, error) {
	log := util.GenLog(ctx, podDriverLog, "")
	// read the staging blocks of a mount no target refers to before taking the lock,
	// as reading them is a request to the mount
	notUploaded := resource.ErrStagingNotRead
	if pod.Annotations[common.FlushStagingKey] == common.True && pod.DeletionTimestamp == nil && len(resource.GetAllRefKeys(*pod)) == 0 {
		notUploaded = resource.StagingUploaded(ctx, pod)
	}
	// check refs in mount pod, the corresponding pod exists or not
	unlock, err := config.LockPod(ctx, config.GetPodLockKey(pod, ""))
	if err != nil {
		return Result{}, err
	}
	defer unlock()

	delAnnotations := []string{}
	var existTargets int
	refresh := sync.OnceValue(func() error { return p.refreshNodePods(ctx) })
	for k, target := range pod.Annotations {
		if k == util.GetReferenceKey(target) {
			targetUid := getPodUid(target)
			// Only it is not in pod lists can be seen as deleted
			exists, err := p.appPodExists(targetUid, refresh)
			if err != nil {
				log.Error(err, "refresh node pods error, keep ref", "appId", targetUid, "target", target)
				existTargets++
				continue
			}
			if !exists {
				if acquired := resource.SharedVolumeLocks.TryAcquire(target); !acquired {
					log.Info("target path operation is in progress, skip deleting annotation", "target", target)
					existTargets++
					continue
				}
				// target pod is deleted
				log.Info("get app pod deleted in annotations of mount pod, remove its ref.", "appId", targetUid)
				delAnnotations = append(delAnnotations, k)
				resource.SharedVolumeLocks.Release(target)
				continue
			}
			existTargets++
		}
	}

	if existTargets != 0 && pod.Annotations[common.DeleteDelayAtKey] != "" {
		delAnnotations = append(delAnnotations, common.DeleteDelayAtKey)
	}
	if len(delAnnotations) != 0 {
		if err := resource.DelPodAnnotation(ctx, p.Client, pod.Name, pod.Namespace, delAnnotations); err != nil {
			return Result{}, err
		}
	}
	if existTargets == 0 && pod.DeletionTimestamp == nil {
		// The pod may have been reused while waiting for the lock.
		readVersion := pod.ResourceVersion
		pod, err = p.Client.GetPod(ctx, pod.Name, pod.Namespace)
		if err != nil {
			return Result{}, err
		}
		if pod.DeletionTimestamp != nil || len(resource.GetAllRefKeys(*pod)) != 0 {
			return Result{RequeueImmediately: true}, nil
		}
		// a target added, written to and removed meanwhile leaves no refs, but changes the version
		if notUploaded == nil && pod.ResourceVersion != readVersion {
			notUploaded = resource.ErrStagingChanged
		}

		var shouldDelay bool
		shouldDelay, err := resource.ShouldDelay(ctx, pod, p.Client)
		if err != nil {
			return Result{}, err
		}
		if !shouldDelay {
			// keep the mount until its staging blocks are uploaded
			if pod.Annotations[common.FlushStagingKey] == common.True {
				if err := resource.HoldForStaging(ctx, p.Client, pod, notUploaded); err != nil {
					log.Info("There are no refs in pod annotation, keep it", "reason", err.Error())
					return Result{RequeueAfter: flushStagingCheckInterval}, nil
				}
			}
			// close socket
			sourcePath, _, err := util.GetMountPathOfPod(*pod)
			if err == nil {
				util.SaveFuseDevMinor(pod.Name, sourcePath)
			}
			if config.SupportFusePass(pod) {
				passfd.GlobalFds.StopFd(ctx, pod)
			}
			if err == nil {
				_ = util.DoWithTimeout(ctx, defaultCheckoutTimeout, func(ctx context.Context) error {
					return util.UmountPath(ctx, sourcePath, true)
				})
			}

			// if there are no refs or after delay time, delete it
			log.Info("There are no refs in pod annotation, delete it")
			if err := p.Client.DeletePod(ctx, pod); err != nil && !apierrors.IsNotFound(err) {
				log.Error(err, "Delete pod")
				return Result{}, err
			}
			// for old version
			// delete related secret
			secretName := pod.Name + "-secret"
			log.V(1).Info("delete related secret of pod", "secretName", secretName)
			if err := p.Client.DeleteSecret(ctx, secretName, pod.Namespace); !apierrors.IsNotFound(err) && err != nil {
				log.V(1).Info("Delete secret error", "secretName", secretName)
			}
			return Result{RequeueImmediately: true}, nil
		}
	}
	return Result{}, nil
}

func (p *PodDriver) podCompleteHandler(ctx context.Context, pod *corev1.Pod) (Result, error) {
	if pod == nil {
		return Result{}, nil
	}
	log := util.GenLog(ctx, podDriverLog, "podCompleteHandler")

	setting, err := config.GenSettingAttrWithMountPod(ctx, p.Client, pod)
	if err != nil {
		log.Error(err, "gen setting error")
		return Result{}, err
	}
	hashVal := setting.HashVal

	unlock, err := config.LockPod(ctx, config.GetPodLockKey(pod, hashVal))
	if err != nil {
		return Result{}, err
	}
	defer unlock()

	hasAvailPod := p.getAvailableMountPod(pod.Labels[common.PodUniqueIdLabelKey], resource.GetUpgradeUUID(pod))
	if !hasAvailPod {
		newPodName := podmount.GenPodNameByUniqueId(resource.GetUniqueId(*pod), true)
		log.Info("need to create a new one", "newPodName", newPodName)
		newPod, err := p.newMountPod(ctx, pod, newPodName)
		if err != nil {
			return Result{}, err
		}
		// get sid and state path
		sid := passfd.GlobalFds.GetSid(pod)
		statePath := passfd.GlobalFds.GetStatePath(pod)
		if sid != 0 || statePath != "" {
			env := []corev1.EnvVar{}
			oldEnv := newPod.Spec.Containers[0].Env
			for _, v := range oldEnv {
				if v.Name != "_JFS_META_SID" && v.Name != common.JfsStatePathEnv {
					env = append(env, v)
				}
			}
			if sid != 0 {
				env = append(env, corev1.EnvVar{
					Name:  "_JFS_META_SID",
					Value: fmt.Sprintf("%d", sid),
				})
			}
			if statePath != "" {
				env = append(env, corev1.EnvVar{
					Name:  common.JfsStatePathEnv,
					Value: statePath,
				})
			}
			newPod.Spec.Containers[0].Env = env
		}

		_, err = p.Client.CreatePod(ctx, newPod)
		if err != nil {
			log.Error(err, "Create pod")
			return Result{}, err
		}
		p.recordPod(newPod.Labels[common.PodUniqueIdLabelKey], resource.GetUpgradeUUID(newPod))
	}

	// delete the old one
	log.Info("delete the old complete mount pod")
	err = p.Client.DeletePod(ctx, pod)
	return Result{}, err
}

// podErrorHandler handles mount pod error status
func (p *PodDriver) podErrorHandler(ctx context.Context, pod *corev1.Pod) (Result, error) {
	if pod == nil {
		return Result{}, nil
	}
	log := util.GenLog(ctx, podDriverLog, "podErrorHandler")
	unlock, err := config.LockPod(ctx, config.GetPodLockKey(pod, ""))
	if err != nil {
		return Result{}, err
	}
	defer unlock()

	// check resource err
	if resource.IsPodResourceError(pod) {
		log.Info("Pod failed because of resource.")
		if resource.IsPodHasResource(*pod) {
			// if pod is failed because of resource, delete resource and deploy pod again.
			_ = resource.RemoveFinalizer(ctx, p.Client, pod, common.Finalizer)
			log.Info("Delete it and deploy again with no resource.")
			if err := p.Client.DeletePod(ctx, pod); err != nil {
				log.Error(err, "delete pod err")
				return Result{}, nil
			}
			isDeleted := false
			// wait pod delete for 1min
			for {
				_, err := p.Client.GetPod(ctx, pod.Name, pod.Namespace)
				if err == nil {
					log.V(1).Info("pod still exists wait.")
					time.Sleep(time.Microsecond * 500)
					continue
				}
				if apierrors.IsNotFound(err) {
					isDeleted = true
					break
				}
				if apierrors.IsTimeout(err) {
					break
				}
				if ctx.Err() == context.Canceled || ctx.Err() == context.DeadlineExceeded {
					break
				}
				log.Error(err, "get mountPod err")
			}
			if !isDeleted {
				log.Info("Old pod deleting timeout")
				return Result{RequeueImmediately: true}, nil
			}
			var newPod = &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:        pod.Name,
					Namespace:   pod.Namespace,
					Labels:      pod.Labels,
					Annotations: pod.Annotations,
				},
				Spec: pod.Spec,
			}
			controllerutil.AddFinalizer(newPod, common.Finalizer)
			resource.SetRequestToZeroOfPod(newPod)
			err := mkrMp(ctx, *newPod)
			if err != nil {
				log.Error(err, "mkdir mount point of pod")
			}
			_, err = p.Client.CreatePod(ctx, newPod)
			if err != nil {
				log.Error(err, "create pod")
			}
		} else {
			log.Info("mountPod PodResourceError, but pod no resource, do nothing.")
		}
	}
	log.Info("Pod is error", "reason", pod.Status.Reason, "message", pod.Status.Message)
	return Result{}, nil
}

// podDeletedHandler handles mount pod that will be deleted
func (p *PodDriver) podDeletedHandler(ctx context.Context, pod *corev1.Pod) (Result, error) {
	if pod == nil {
		podDriverLog.Info("get nil pod")
		return Result{}, nil
	}
	log := util.GenLog(ctx, podDriverLog, "podDeletedHandler")
	log.Info("Pod is to be deleted.")

	// pod with no finalizer
	if !util.ContainsString(pod.GetFinalizers(), common.Finalizer) {
		log.V(1).Info("Pod has no finalizer, skip deleting")
		// do nothing
		return Result{}, nil
	}

	go p.checkMountPodStuck(pod)

	// pod with resource error
	if resource.IsPodResourceError(pod) {
		log.V(1).Info("The pod is PodResourceError, skip delete the pod")
		// remove finalizer of pod
		if err := resource.RemoveFinalizer(ctx, p.Client, pod, common.Finalizer); err != nil {
			log.Error(err, "remove pod finalizer error")
			return Result{}, err
		}
		return Result{}, nil
	}

	// check if it needs to create new one
	log.V(1).Info("Get pod annotations", "annotations", pod.Annotations)
	if pod.Annotations == nil {
		return Result{}, nil
	}
	existTargets := make(map[string]string)

	setting, err := config.GenSettingAttrWithMountPod(ctx, p.Client, pod)
	if err != nil {
		log.Error(err, "gen setting error")
		return Result{}, err
	}
	hashVal := setting.HashVal

	unlock, err := config.LockPod(ctx, config.GetPodLockKey(pod, hashVal))
	if err != nil {
		return Result{}, err
	}
	defer unlock()

	// refs may have been removed since the pod was read, by checkAnnotations or an unmount, so use the pod as it is now
	pod, err = p.Client.GetPod(ctx, pod.Name, pod.Namespace)
	if err != nil {
		return Result{}, ctrlclient.IgnoreNotFound(err)
	}
	if !util.ContainsString(pod.GetFinalizers(), common.Finalizer) {
		log.V(1).Info("Pod has no finalizer, skip deleting")
		return Result{}, nil
	}

	for k, v := range pod.Annotations {
		// annotation is checked in beginning, don't double-check here
		if k == util.GetReferenceKey(v) {
			existTargets[k] = v
		}
	}

	hasAvailPod := p.getAvailableMountPod(pod.Labels[common.PodUniqueIdLabelKey], resource.GetUpgradeUUID(pod))

	// if no reference, clean up
	if len(existTargets) == 0 && !hasAvailPod {
		// keep the mount while the mount container runs, it may still upload staging blocks, e.g. in its preStop
		if pod.Annotations[common.FlushStagingKey] == common.True && isMountContainerRunning(pod) {
			err := resource.HoldForStaging(ctx, p.Client, pod, errMountContainerRunning)
			log.Info("Mount container is running, keep the mount until it exits", "reason", err.Error())
			return Result{RequeueAfter: flushStagingCheckInterval}, nil
		}
		if res, err := p.cleanBeforeDeleted(ctx, pod); err != nil {
			return res, err
		}
	}

	// create
	if len(existTargets) != 0 && !hasAvailPod {
		// create pod
		newPodName := podmount.GenPodNameByUniqueId(resource.GetUniqueId(*pod), true)
		log.Info("pod targetPath not empty, need to create a new one", "newPodName", newPodName)
		// delete tmp file
		log.Info("delete tmp state file because it is not smoothly upgrade")
		_ = util.DoWithTimeout(ctx, defaultCheckoutTimeout, func(ctx context.Context) error {
			stateFiles, err := filepath.Glob(path.Join("/tmp", resource.GetUpgradeUUID(pod), "state*.json"))
			if err != nil {
				return err
			}
			for _, stateFile := range stateFiles {
				if err := os.Remove(stateFile); err != nil {
					return err
				}
			}
			return nil
		})
		newPod, err := p.newMountPod(ctx, pod, newPodName)
		if err == nil {
			_, err = p.Client.CreatePod(ctx, newPod)
			if err != nil {
				log.Error(err, "Create pod")
				return Result{}, err
			}
			p.recordPod(newPod.Labels[common.PodUniqueIdLabelKey], resource.GetUpgradeUUID(newPod))
		}
		// remove finalizer of pod
		if err := resource.RemoveFinalizer(ctx, p.Client, pod, common.Finalizer); err != nil {
			log.Error(err, "remove pod finalizer error")
			return Result{}, err
		}
		return Result{RequeueImmediately: true}, err
	}

	// remove finalizer of pod
	if err := resource.RemoveFinalizer(ctx, p.Client, pod, common.Finalizer); err != nil {
		log.Error(err, "remove pod finalizer error")
		return Result{}, err
	}
	return Result{}, nil
}

func isMountContainerRunning(pod *corev1.Pod) bool {
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == common.MountContainerName {
			return status.State.Running != nil
		}
	}
	return false
}

func (p *PodDriver) cleanBeforeDeleted(ctx context.Context, pod *corev1.Pod) (Result, error) {
	log := util.GenLog(ctx, podDriverLog, "")

	// get mount point
	sourcePath, _, err := util.GetMountPathOfPod(*pod)
	if err != nil {
		log.Error(err, "get mount point error")
		return Result{}, err
	}

	// stop fuse fd and clean up socket
	passfd.GlobalFds.StopFd(ctx, pod)

	// do not need to create new one or available pod has different mount path, umount
	_ = util.DoWithTimeout(ctx, defaultCheckoutTimeout, func(ctx context.Context) error {
		return util.UmountPath(ctx, sourcePath, true)
	})
	// clean mount point
	err = util.DoWithTimeout(ctx, defaultCheckoutTimeout, func(ctx context.Context) error {
		log.Info("Clean mount point", "mountPath", sourcePath)
		return mount.CleanupMountPoint(sourcePath, p.SafeFormatAndMount.Interface, false)
	})
	if err != nil {
		log.Error(err, "Clean mount point error", "mountPath", sourcePath)
	}

	// only clean cache when there is no available pod
	hasUniquePod := p.getUniqueMountPod(ctx, pod.Labels[common.PodUniqueIdLabelKey])
	if !hasUniquePod {
		// cleanup cache should always complete, don't set timeout
		go p.CleanUpCache(context.TODO(), pod)
	}
	return Result{}, nil
}

// podPendingHandler handles mount pod that is pending
func (p *PodDriver) podPendingHandler(ctx context.Context, pod *corev1.Pod) (Result, error) {
	if pod == nil {
		return Result{}, nil
	}
	log := util.GenLog(ctx, podDriverLog, "podPendingHandler")
	unlock, err := config.LockPod(ctx, config.GetPodLockKey(pod, ""))
	if err != nil {
		return Result{}, err
	}
	defer unlock()

	enableAutoRemove := config.GlobalConfig.EnableAutoRemoveRequestResources == nil || *config.GlobalConfig.EnableAutoRemoveRequestResources
	// check resource err
	if resource.IsPodResourceError(pod) && enableAutoRemove {
		log.Info("Pod failed because of resource.")
		if resource.IsPodHasResource(*pod) {
			// if pod is failed because of resource, delete resource and deploy pod again.
			_ = resource.RemoveFinalizer(ctx, p.Client, pod, common.Finalizer)
			log.Info("Delete it and deploy again with no resource.")
			if err := p.Client.DeletePod(ctx, pod); err != nil {
				log.Error(err, "delete pod error")
				return Result{}, nil
			}
			isDeleted := false
			// wait pod delete for 1min
			for {
				_, err := p.Client.GetPod(ctx, pod.Name, pod.Namespace)
				if err == nil {
					log.V(1).Info("pod still exists wait.")
					time.Sleep(time.Microsecond * 500)
					continue
				}
				if apierrors.IsNotFound(err) {
					isDeleted = true
					break
				}
				if apierrors.IsTimeout(err) {
					break
				}
				if ctx.Err() == context.Canceled || ctx.Err() == context.DeadlineExceeded {
					break
				}
				log.Error(err, "get mountPod err")
			}
			if !isDeleted {
				log.Info("Old pod deleting timeout")
				return Result{}, nil
			}
			var newPod = &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:        pod.Name,
					Namespace:   pod.Namespace,
					Labels:      pod.Labels,
					Annotations: pod.Annotations,
				},
				Spec: pod.Spec,
			}
			controllerutil.AddFinalizer(newPod, common.Finalizer)
			resource.SetRequestToZeroOfPod(newPod)
			err := mkrMp(ctx, *newPod)
			if err != nil {
				log.Error(err, "mkdir mount point of pod error")
			}
			_, err = p.Client.CreatePod(ctx, newPod)
			if err != nil {
				log.Error(err, "create pod error")
			}
		} else {
			log.Info("mountPod PodResourceError, but pod no resource, do nothing.")
		}
	}
	return Result{}, nil
}

// podReadyHandler handles mount pod that is ready
func (p *PodDriver) podReadyHandler(ctx context.Context, pod *corev1.Pod) (Result, error) {
	if pod == nil {
		return Result{}, nil
	}
	log := util.GenLog(ctx, podDriverLog, "podReadyHandler")

	if pod.Annotations == nil {
		return Result{}, nil
	}
	// get mount point
	mntPath, _, err := util.GetMountPathOfPod(*pod)
	if err != nil {
		log.Error(err, "get mount point error")
		return Result{}, err
	}

	supFusePass := config.SupportFusePass(pod)

	unlock, err := config.LockPod(ctx, config.GetPodLockKey(pod, ""))
	if err != nil {
		return Result{}, err
	}
	defer unlock()

	err = resource.WaitUntilMountReady(ctx, pod.Name, mntPath, defaultCheckoutTimeout)
	if err != nil {
		if isRecoverOnly(ctx) {
			log.Error(err, "mount point is not ready, leave it to periodic reconcile")
			return Result{}, nil
		}
		if supFusePass {
			log.Error(err, "pod is not ready within 60s")
			var (
				devMinor uint32
				foundDev bool
			)
			if runtime.GOOS == "linux" && (config.GlobalConfig.EnableAutoAbortStuckMountPod == nil || *config.GlobalConfig.EnableAutoAbortStuckMountPod) {
				devMinor, foundDev = util.GetFuseDevMinor(mntPath)
			}
			// mount pod hang probably, close fd and delete it
			log.Info("close fd and delete pod")
			passfd.GlobalFds.CloseFd(pod)
			// umount it
			log.Info("umount mount path")
			_ = util.DoWithTimeout(ctx, defaultCheckoutTimeout, func(ctx context.Context) error {
				return util.UmountPath(ctx, mntPath, true)
			})
			if runtime.GOOS == "linux" {
				if config.GlobalConfig.EnableAutoAbortStuckMountPod == nil || *config.GlobalConfig.EnableAutoAbortStuckMountPod {
					if foundDev {
						log.Info("do abort fuse connection if stuck", "mount path", mntPath)
						if err := p.DoAbortFuse(pod, devMinor); err != nil {
							log.Error(err, "abort fuse connection error")
						}
					} else {
						log.Info("can't find devMinor of mountPoint", "mount path", mntPath)
					}
				}
			}
			log.Info("delete pod for recreating")
			return Result{RequeueImmediately: true}, p.Client.DeletePod(ctx, pod)
		}
		log.Error(err, "pod is err, don't do recovery")
		return Result{}, err
	}

	return Result{}, p.recover(ctx, pod, mntPath)
}

func (p *PodDriver) recover(ctx context.Context, pod *corev1.Pod, mntPath string) error {
	log := util.GenLog(ctx, podDriverLog, "recover")
	mit := newMountInfoTable()
	if err := mit.parse(); err != nil {
		log.Error(err, "parse mount info error")
		return err
	}
	p.lock.Lock()
	maps.Copy(mit.deletedPods, p.mit.deletedPods)
	p.lock.Unlock()
	for _, ti := range mit.resolveStaleSubPaths(ctx, mntPath) {
		log.Info("umount stale subPath target", "target", ti.target, "count", ti.count)
		p.umountTarget(ti.target, ti.count)
	}
	for k, target := range pod.Annotations {
		if k == util.GetReferenceKey(target) {
			var mi *mountItem
			err := util.DoWithTimeout(ctx, defaultCheckoutTimeout, func(ctx context.Context) error {
				mi = mit.resolveTarget(ctx, target)
				return nil
			})
			if err != nil || mi == nil {
				log.Info("pod target resolve fail", "target", target, "err", err)
				continue
			}
			if err := p.recoverTarget(ctx, pod.Name, mntPath, mi.baseTarget, mi); err != nil {
				return err
			}
			for _, ti := range mi.subPathTarget {
				if err := p.recoverTarget(ctx, pod.Name, mntPath, ti, mi); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// recoverTarget recovers target path
func (p *PodDriver) recoverTarget(ctx context.Context, podName, sourcePath string, ti *targetItem, mi *mountItem) error {
	log := util.GenLog(ctx, podDriverLog, "recover")
	switch ti.status {
	case targetStatusNotExist:
		log.Info("pod target not exists", "target", ti.target, "item count", ti.count)
		if ti.count > 0 {
			// target exist in /proc/self/mountinfo file
			// refer to this case: local target exist, but source which target binded has beed deleted
			// if target is for pod subpath (volumeMount.subpath), this will cause user pod delete failed, so we help kubelet umount it
			if mi.podDeleted {
				log.Info("umount target", "count", ti.count)
				p.umountTarget(ti.target, ti.count)
			}
		}

	case targetStatusMounted:
		// normal, most likely happen
		log.V(1).Info("target is normal mounted", "target", ti.target)

	case targetStatusNotMount:
		log.Info("target is not mounted", "target", ti.target)

	case targetStatusCorrupt:
		if ti.inconsistent {
			// source paths (found in /proc/self/mountinfo) which target binded is inconsistent
			// some unexpected things happened
			log.Info("pod source inconsistent", "target", ti.target)
			break
		}
		if mi.podDeleted {
			log.V(1).Info("user pod has been deleted, don't do recovery", "target", ti.target)
			break
		}
		// if not umountTarget, mountinfo file will increase unlimited
		// if we umount all the target items, `mountPropagation` will lose efficacy
		log.Info("umount pod target before recover", "target", ti.target, "remain mount count", defaultTargetMountCounts)
		// avoid umount target all, it will cause pod to write files in disk.
		err := p.umountTargetUntilRemain(ctx, mi, ti.target, defaultTargetMountCounts)
		if err != nil {
			log.Error(err, "umount target until remain error")
			return err
		}
		if ti.subpath != "" {
			sourcePath += "/" + ti.subpath
			err = util.DoWithTimeout(ctx, defaultCheckoutTimeout, func(ctx context.Context) error {
				_, err = os.Stat(sourcePath)
				return err
			})
			if err != nil {
				log.Error(err, "stat volPath error, don't do recovery", "target", ti.target, "mountPath", sourcePath)
				break
			}
		}
		log.Info("recover volPath", "target", ti.target, "mountPath", sourcePath)
		mountOption := []string{"bind"}
		err = util.DoWithTimeout(ctx, defaultCheckoutTimeout, func(ctx context.Context) error {
			return p.Mount(sourcePath, ti.target, "none", mountOption)
		})
		if err != nil {
			ms := fmt.Sprintf("exec cmd: mount -o bind %s %s err:%v", sourcePath, ti.target, err)
			log.Error(err, "bind mount error")
			return fmt.Errorf("%s", ms)
		}

	case targetStatusUnexpect:
		log.Error(ti.err, "resolve target error")
		return fmt.Errorf("pod %s target %s reslove err: %v", podName, ti.target, ti.err)
	}
	return nil
}

// umountTarget umount target path
func (p *PodDriver) umountTarget(target string, count int) {
	if count <= 0 {
		return
	}
	for i := 0; i < count; i++ {
		// ignore error
		_ = p.Unmount(target)
	}
}

// umountTargetUntilRemain umount target path with remaining count
func (p *PodDriver) umountTargetUntilRemain(ctx context.Context, basemi *mountItem, target string, remainCount int) error {
	subCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	ti := time.NewTicker(1 * time.Second)
	defer func() {
		cancel()
		ti.Stop()
	}()

	for {
		select {
		case <-subCtx.Done():
			return fmt.Errorf("umountTargetWithRemain timeout")
		case <-ti.C:
			// parse mountinfo everytime before umount target
			mit := newMountInfoTable()
			if err := mit.parse(); err != nil {
				return fmt.Errorf("umountTargetWithRemain ParseMountInfo: %v", err)
			}

			mi := mit.resolveTarget(ctx, basemi.baseTarget.target)
			if mi == nil {
				return fmt.Errorf("pod target %s resolve fail", target)
			}
			count := mi.baseTarget.count
			if mi.baseTarget.target != target {
				for _, t := range mi.subPathTarget {
					if t.target == target {
						count = t.count
					}
				}
			}
			// return if target count in mountinfo is less than remainCount
			if count < remainCount {
				return nil
			}

			_ = util.DoWithTimeout(subCtx, defaultCheckoutTimeout, func(ctx context.Context) error {
				err := util.UmountPath(ctx, target, false)
				if err != nil {
					// umount error, try lazy umount
					return util.UmountPath(ctx, target, true)
				}
				return nil
			})
		}
	}
}

// CleanUpCache clean up cache
func (p *PodDriver) CleanUpCache(ctx context.Context, pod *corev1.Pod) {
	log := util.GenLog(ctx, podDriverLog, "CleanUpCache")
	if pod.Annotations[common.CleanCache] != "true" {
		return
	}
	uuid := pod.Annotations[common.JuiceFSUUID]
	uniqueId := pod.Annotations[common.UniqueId]
	if uuid == "" && uniqueId == "" {
		// no necessary info, return
		log.Info("Can't get uuid and uniqueId from pod annotation. skip cache clean.")
		return
	}

	// wait for pod deleted.
	isDeleted := false
	getCtx, getCancel := context.WithTimeout(ctx, 3*time.Minute)
	defer getCancel()
	for {
		if _, err := p.Client.GetPod(getCtx, pod.Name, pod.Namespace); err != nil {
			if apierrors.IsNotFound(err) {
				isDeleted = true
				break
			}
			if apierrors.IsTimeout(err) {
				break
			}
			log.Info("Get pod error. Skip clean cache.", "error", err)
			return
		}
		time.Sleep(time.Microsecond * 500)
	}

	if !isDeleted {
		log.Info("Mount pod not deleted in 3 min. Skip clean cache.")
		return
	}
	log.Info("Cleanup cache of volume", "uniqueId", uniqueId, "node", config.NodeName)
	podMnt := podmount.NewPodMount(p.Client, p.SafeFormatAndMount)
	cacheDirs := []string{}
	for _, dir := range pod.Spec.Volumes {
		if strings.HasPrefix(dir.Name, "cachedir-") && dir.HostPath != nil {
			cacheDirs = append(cacheDirs, dir.HostPath.Path)
		}
	}
	image := pod.Spec.Containers[0].Image
	if err := podMnt.CleanCache(ctx, image, uuid, uniqueId, cacheDirs); err != nil {
		log.Error(err, "Cleanup cache of volume error", "uniqueId", uniqueId)
	}
}

func (p *PodDriver) applyConfigPatch(ctx context.Context, pod *corev1.Pod) error {
	log := util.GenLog(ctx, podDriverLog, "applyConfigPatch")
	setting, err := config.GenSettingAttrWithMountPod(ctx, p.Client, pod)
	if err != nil {
		log.Error(err, "gen setting error")
		return err
	}
	podBuilder := builder.NewPodBuilder(setting, 0)
	setting.SecretName = fmt.Sprintf("juicefs-%s-secret", pod.Labels[common.PodUniqueIdLabelKey])
	secret := podBuilder.NewSecret()
	if setting.JuiceFSSecret != nil {
		// regenerate pod spec
		newPod, err := podBuilder.NewMountPod(pod.Name)
		if err != nil {
			return err
		}
		for k, v := range pod.Annotations {
			if k == util.GetReferenceKey(v) {
				newPod.Annotations[k] = v
			}
		}
		newPod.Spec.Affinity = pod.Spec.Affinity
		newPod.Spec.SchedulerName = pod.Spec.SchedulerName
		newPod.Spec.Tolerations = util.CopySlice(pod.Spec.Tolerations)
		newPod.Spec.NodeSelector = pod.Spec.NodeSelector
		if err := resource.CreateOrUpdateSecret(ctx, p.Client, &secret); err != nil {
			return err
		}
		pod.Spec = newPod.Spec
		pod.ObjectMeta = newPod.ObjectMeta
		return nil
	}
	attr := setting.Attr
	newPod := pod.DeepCopy()
	// update pod spec
	newPod.Labels, newPod.Annotations = builder.GenMetadata(setting)
	for k, v := range pod.Annotations {
		if k == util.GetReferenceKey(v) {
			newPod.Annotations[k] = v
		}
	}
	newPod.Spec.HostAliases = attr.HostAliases
	newPod.Spec.HostNetwork = attr.HostNetwork
	newPod.Spec.HostPID = attr.HostPID
	newPod.Spec.HostIPC = attr.HostIPC
	newPod.Spec.DNSConfig = attr.DNSConfig
	newPod.Spec.DNSPolicy = attr.DNSPolicy
	if attr.TerminationGracePeriodSeconds != nil {
		newPod.Spec.TerminationGracePeriodSeconds = attr.TerminationGracePeriodSeconds
	}
	newPod.Spec.Containers[0].Image = attr.Image
	newPod.Spec.Containers[0].Env = pod.Spec.Containers[0].Env
	newPod.Spec.Containers[0].LivenessProbe = attr.LivenessProbe
	newPod.Spec.Containers[0].ReadinessProbe = attr.ReadinessProbe
	newPod.Spec.Containers[0].StartupProbe = attr.StartupProbe
	newPod.Spec.Containers[0].Lifecycle = attr.Lifecycle
	newPod.Spec.Containers[0].Image = attr.Image
	newPod.Spec.Containers[0].Resources = attr.Resources

	resource.MergeEnvs(newPod, attr.Env)
	resource.MergeMountOptions(newPod, setting)
	resource.MergeVolumes(newPod, setting)
	if setting.CustomerSecret != nil {
		if err := resource.CreateOrUpdateSecret(ctx, p.Client, &secret); err != nil {
			return err
		}
	}
	pod.Spec = newPod.Spec
	pod.ObjectMeta = newPod.ObjectMeta
	return nil
}

// checkMountPodStuck check mount pod is stuck or not
// maybe fuse deadlock issue, they symptoms are:
//
// 1. pod in terminating state
// 2. after max(pod.spec.terminationGracePeriodSeconds*2, 1min), the pod is still alive
// 3. /sys/fs/fuse/connections/$dev_minor/waiting > 0
//
// if those conditions are true, we need to manually abort the fuse
// connection so the pod doesn't get stuck.
// we can do this to abort fuse connection:
//
//	echo 1 >> /sys/fs/fuse/connections/$dev_minor/abort
func (p *PodDriver) checkMountPodStuck(pod *corev1.Pod) {
	if pod == nil || getPodStatus(pod) != podDeleted {
		return
	}
	if config.GlobalConfig.EnableAutoAbortStuckMountPod != nil &&
		!*config.GlobalConfig.EnableAutoAbortStuckMountPod {
		return
	}
	log := klog.NewKlogr().WithName("abortFuse").WithValues("podName", pod.Name)
	mountPoint, _, _ := util.GetMountPathOfPod(*pod)
	var (
		devMinor uint32
		foundDev bool
	)
	if runtime.GOOS == "linux" {
		devMinor, foundDev = util.GetSavedFuseDevMinor(pod.Name)
		if !foundDev {
			devMinor, foundDev = util.GetFuseDevMinor(mountPoint)
		}
	}
	if !foundDev {
		log.Info("can't find devMinor of mountPoint, maybe not fuse mount, skip checking", "mount point", mountPoint)
		return
	}
	// the pod is handled again while it's kept, one check of it is enough
	if _, running := stuckChecks.LoadOrStore(pod.UID, struct{}{}); running {
		return
	}
	defer stuckChecks.Delete(pod.UID)

	defer util.DeleteFuseDevMinor(pod.Name)

	timeout := 1 * time.Minute
	if pod.Spec.TerminationGracePeriodSeconds != nil {
		gracePeriod := time.Second * time.Duration(*pod.Spec.TerminationGracePeriodSeconds) * 2
		if gracePeriod > timeout {
			timeout = gracePeriod
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			log.Info("mount pod may be stuck in terminating state, create a job to abort fuse connection")
			if runtime.GOOS == "linux" {
				if err := p.DoAbortFuse(pod, devMinor); err != nil {
					log.Error(err, "abort fuse connection error")
				}
			}
			return
		default:
			newPod, err := p.Client.GetPod(ctx, pod.Name, pod.Namespace)
			if apierrors.IsNotFound(err) || getPodStatus(newPod) != podDeleted {
				return
			}
			time.Sleep(10 * time.Second)
		}
	}
}

func (p *PodDriver) DoAbortFuse(mountpod *corev1.Pod, devMinor uint32) error {
	log := klog.NewKlogr().WithName("abortFuse").WithValues("podName", mountpod.Name)
	mntPath, _, err := util.GetMountPathOfPod(*mountpod)
	if err != nil {
		log.Error(err, "get mount point error")
		return err
	}
	supFusePass := config.SupportFusePass(mountpod)
	if supFusePass {
		err = util.DoWithTimeout(context.Background(), defaultCheckoutTimeout, func(ctx context.Context) error {
			finfo, err := os.Stat(mntPath)
			if err != nil {
				return err
			}
			if st, ok := finfo.Sys().(*syscall.Stat_t); ok {
				if st.Ino == 1 {
					return nil
				} else {
					return fmt.Errorf("mount point is not fuse mount")
				}
			}
			return err
		})
		if err == nil {
			log.Info("mount point is normal, don't need to abort fuse connection")
			return nil
		}
	}
	job := builder.NewFuseAbortJob(mountpod, devMinor, mntPath)
	if _, err := p.Client.CreateJob(context.Background(), job); err != nil {
		log.Error(err, "create fuse abort job error")
		return err
	}

	// wait for job to finish
	waitCtx, cancel := context.WithTimeout(context.Background(), 1*time.Minute)
	defer cancel()
	for {
		if waitCtx.Err() == context.Canceled || waitCtx.Err() == context.DeadlineExceeded {
			log.Error(waitCtx.Err(), "fuse abort job timeout", "namespace", job.Namespace, "name", job.Name)
			break
		}
		currentJob, err := p.Client.GetJob(waitCtx, job.Name, job.Namespace)
		if apierrors.IsNotFound(err) {
			break
		}
		if err != nil {
			log.Error(err, "get fuse abort job error", "namespace", job.Namespace, "name", job.Name)
			time.Sleep(10 * time.Second)
			continue
		}
		if resource.IsJobCompleted(currentJob) {
			log.Info("fuse abort job completed", "namespace", currentJob.Namespace, "name", currentJob.Name)
			break
		}
		time.Sleep(10 * time.Second)
	}
	return nil
}

func mkrMp(ctx context.Context, pod corev1.Pod) error {
	log := util.GenLog(ctx, podDriverLog, "mkrMp")
	log.V(1).Info("Prepare mountpoint for pod")
	// mkdir mountpath
	// get mount point
	var mntPath string
	var err error
	mntPath, _, err = util.GetMountPathOfPod(pod)
	if err != nil {
		log.Error(err, "get mount point error")
		return err
	}
	return util.MkdirIfNotExist(ctx, mntPath)
}

func (p *PodDriver) getAvailableMountPod(uniqueId, upgradeUUID string) bool {
	// check pods in which get from kubelet
	p.lock.Lock()
	defer p.lock.Unlock()
	for _, u := range p.uniqueIdIndex[uniqueId] {
		if u.upgradeUUID == upgradeUUID {
			if u.status != podDeleted && u.status != podComplete {
				return true
			}
		}
	}
	return false
}

func (p *PodDriver) recordPod(uniqueId, upgradeUUID string) {
	// record pod in pool which get from kubelet
	p.lock.Lock()
	defer p.lock.Unlock()
	if p.uniqueIdIndex[uniqueId] == nil {
		p.uniqueIdIndex[uniqueId] = make([]podWithUpgradeUUID, 0)
	}
	p.uniqueIdIndex[uniqueId] = append(p.uniqueIdIndex[uniqueId], podWithUpgradeUUID{
		upgradeUUID: upgradeUUID,
		status:      podPending,
	})
}

func (p *PodDriver) getUniqueMountPod(ctx context.Context, uniqueId string) bool {
	// check pods in which get from kubelet
	p.lock.Lock()
	defer p.lock.Unlock()
	for _, u := range p.uniqueIdIndex[uniqueId] {
		if u.status != podDeleted && u.status != podComplete {
			return true
		}
	}
	return false
}

func (p *PodDriver) newMountPod(ctx context.Context, pod *corev1.Pod, newPodName string) (*corev1.Pod, error) {
	log := util.GenLog(ctx, podDriverLog, "newMountPod")
	upgradeUUID := resource.GetUpgradeUUID(pod)
	// get mount point
	sourcePath, _, err := util.GetMountPathOfPod(*pod)
	if err != nil {
		log.Error(err, "get mount point error")
		return nil, err
	}
	oldSupportFusePass := config.SupportFusePass(pod)
	var newPod = &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        newPodName,
			Namespace:   pod.Namespace,
			Labels:      pod.Labels,
			Annotations: pod.Annotations,
		},
		Spec: pod.Spec,
	}
	controllerutil.AddFinalizer(newPod, common.Finalizer)
	if err := p.applyConfigPatch(ctx, newPod); err != nil {
		log.Error(err, "apply config patch error, will ignore")
	}
	newSupportFusePass := config.SupportFusePass(newPod)
	if !newSupportFusePass {
		if oldSupportFusePass {
			// old image support fuse pass and new image do not support, stop fd in csi
			passfd.GlobalFds.StopFd(ctx, pod)
		}
		// umount mount point before recreate mount pod
		err := util.DoWithTimeout(ctx, defaultCheckoutTimeout, func(ctx context.Context) error {
			exist, _ := mount.PathExists(sourcePath)
			if !exist {
				return fmt.Errorf("%s not exist", sourcePath)
			}
			return nil
		})
		if err == nil {
			log.Info("start to umount", "mountPath", sourcePath)
			_ = util.DoWithTimeout(ctx, defaultCheckoutTimeout, func(ctx context.Context) error {
				return util.UmountPath(ctx, sourcePath, false)
			})
		}
	}
	// new image support fuse pass and old image do not support
	if !oldSupportFusePass && newSupportFusePass {
		// add fd address to env
		fdAddress, err := passfd.GetFdAddress(ctx, upgradeUUID)
		if err != nil {
			return nil, err
		}
		newPod.Spec.Containers[0].Env = append(
			resource.FilterVars(newPod.Spec.Containers[0].Env, common.JfsCommEnv, func(envVar corev1.EnvVar) string {
				return envVar.Name
			}),
			corev1.EnvVar{
				Name:  common.JfsCommEnv,
				Value: fdAddress,
			},
		)

		// add fd address to volume and volumeMount
		newPod.Spec.Containers[0].VolumeMounts = append(
			resource.FilterVars(newPod.Spec.Containers[0].VolumeMounts, config.JfsFuseFdPathName, func(volumeMount corev1.VolumeMount) string {
				return volumeMount.Name
			}),
			corev1.VolumeMount{
				Name:      config.JfsFuseFdPathName,
				MountPath: common.JfsFuseFsPathInPod,
			})
		dir := corev1.HostPathDirectoryOrCreate
		newPod.Spec.Volumes = append(
			resource.FilterVars(newPod.Spec.Volumes, config.JfsFuseFdPathName, func(volume corev1.Volume) string {
				return volume.Name
			}),
			corev1.Volume{
				Name: config.JfsFuseFdPathName,
				VolumeSource: corev1.VolumeSource{
					HostPath: &corev1.HostPathVolumeSource{
						Path: path.Join(common.JfsFuseFsPathInHost, upgradeUUID),
						Type: &dir,
					},
				},
			},
		)

		// start fd in csi
		if err := passfd.GlobalFds.ServeFuseFd(ctx, newPod); err != nil {
			log.Error(err, "serve fuse fd error")
		}
	}

	// exclude token volume
	// sa token is bound by secret volume (<saName>-token-<random-suffix>) before k8s 1.22
	// sa token will be bound by projected volume since k8s 1.22: https://kubernetes.io/docs/reference/access-authn-authz/service-accounts-admin/#bound-service-account-token-volume
	newPod.Spec.Volumes = resource.FilterVars(
		newPod.Spec.Volumes,
		newPod.Spec.ServiceAccountName,
		func(volume corev1.Volume) string {
			saTokenPrefix := fmt.Sprintf("%s-token", newPod.Spec.ServiceAccountName)
			if strings.HasPrefix(volume.Name, saTokenPrefix) {
				return newPod.Spec.ServiceAccountName
			}
			return volume.Name
		},
	)
	newPod.Spec.Containers[0].VolumeMounts = resource.FilterVars(
		newPod.Spec.Containers[0].VolumeMounts,
		newPod.Spec.ServiceAccountName,
		func(volumeMount corev1.VolumeMount) string {
			saTokenPrefix := fmt.Sprintf("%s-token", newPod.Spec.ServiceAccountName)
			if strings.HasPrefix(volumeMount.Name, saTokenPrefix) {
				return newPod.Spec.ServiceAccountName
			}
			return volumeMount.Name
		},
	)

	err = mkrMp(ctx, *newPod)
	if err != nil {
		log.Error(err, "mkdir mount point of pod")
	}
	return newPod, nil
}
