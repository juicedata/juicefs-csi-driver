/*
Copyright 2018 The Kubernetes Authors.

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

package driver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	k8sexec "k8s.io/utils/exec"
	"k8s.io/utils/mount"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/juicefs"
	"github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
	"github.com/juicedata/juicefs-csi-driver/pkg/util/dispatch"
	"github.com/juicedata/juicefs-csi-driver/pkg/util/resource"
	k8sMount "k8s.io/utils/mount"
)

var (
	nodeCaps = []csi.NodeServiceCapability_RPC_Type{csi.NodeServiceCapability_RPC_GET_VOLUME_STATS}
)

const (
	defaultCheckTimeout = 5 * time.Second
	defaultQuotaPoolNum = 4
	// kubelet's NodeGetVolumeStats cycle per pod is 1-2 minutes.
	volumeInfoLookupTTL = 3 * time.Minute
)

type nodeService struct {
	quotaPool *dispatch.Pool
	csi.UnimplementedNodeServer
	mount.SafeFormatAndMount
	juicefs             juicefs.Interface
	nodeID              string
	k8sClient           *k8sclient.K8sClient
	metrics             *nodeMetrics
	unmountedPaths      *sync.Map
	volLocks            *resource.VolumeLocks
	publishedVolumeInfo *sync.Map
	claimRefCache       *cache.Expiring // PV name -> claim
	podNameCache        *cache.Expiring // namespace -> pod UID -> pod name
}

type volumeInfoKey struct {
	volumeID string
	podUID   string
}

type nodeMetrics struct {
	volumeErrors     prometheus.Counter
	volumeDelErrors  prometheus.Counter
	volumePathHealth *prometheus.GaugeVec
	volumeInfo       *prometheus.GaugeVec
}

func newNodeMetrics(reg prometheus.Registerer) *nodeMetrics {
	metrics := &nodeMetrics{}
	metrics.volumeErrors = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "volume_errors",
		Help: "number of volume errors",
	})
	reg.MustRegister(metrics.volumeErrors)
	metrics.volumeDelErrors = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "volume_del_errors",
		Help: "number of volume delete errors",
	})
	reg.MustRegister(metrics.volumeDelErrors)
	metrics.volumePathHealth = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "volume_path_health",
		Help: "health status of volume path (1 = healthy, 0 = unhealthy)",
	}, []string{"volume_id", "volume_path", "pod_uid"})
	reg.MustRegister(metrics.volumePathHealth)
	metrics.volumeInfo = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "volume_info",
		Help: "Identifying labels for a JuiceFS volume mount on this node (value is always 1)",
	}, []string{"volume_id", "pod_uid", "pod_namespace", "pod_name", "pvc_name"})
	reg.MustRegister(metrics.volumeInfo)
	return metrics
}

func newNodeService(nodeID string, k8sClient *k8sclient.K8sClient, reg prometheus.Registerer) (*nodeService, error) {
	mounter := &mount.SafeFormatAndMount{
		Interface: mount.New(""),
		Exec:      k8sexec.New(),
	}
	metrics := newNodeMetrics(reg)
	jfsProvider := juicefs.NewJfsProvider(mounter, k8sClient)
	ns := &nodeService{
		quotaPool:           dispatch.NewPool(defaultQuotaPoolNum),
		SafeFormatAndMount:  *mounter,
		juicefs:             jfsProvider,
		nodeID:              nodeID,
		k8sClient:           k8sClient,
		metrics:             metrics,
		unmountedPaths:      &sync.Map{},
		volLocks:            resource.SharedVolumeLocks,
		publishedVolumeInfo: &sync.Map{},
		claimRefCache:       cache.NewExpiring(),
		podNameCache:        cache.NewExpiring(),
	}
	go ns.cleanupUnmountedPaths()

	return ns, nil
}

func (d *nodeService) cleanupUnmountedPaths() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		now := time.Now()
		d.unmountedPaths.Range(func(path, unmountTime interface{}) bool {
			if now.Sub(unmountTime.(time.Time)) > 5*time.Minute {
				d.unmountedPaths.Delete(path)
			}
			return true
		})
	}
}

func (d *nodeService) isPathUnmounted(path string) bool {
	// for sanity test, ignore temp mount paths
	if strings.HasPrefix(path, "/tmp/csi-mount") {
		return false
	}
	_, exists := d.unmountedPaths.Load(path)
	return exists
}

func (d *nodeService) markPathUnmounted(path string) {
	d.unmountedPaths.Store(path, time.Now())
}

// NodeStageVolume is called by the CO prior to the volume being consumed by any workloads on the node by `NodePublishVolume`
func (d *nodeService) NodeStageVolume(ctx context.Context, req *csi.NodeStageVolumeRequest) (*csi.NodeStageVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

// NodeUnstageVolume is a reverse operation of `NodeStageVolume`
func (d *nodeService) NodeUnstageVolume(ctx context.Context, req *csi.NodeUnstageVolumeRequest) (*csi.NodeUnstageVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

// NodePublishVolume is called by the CO when a workload that wants to use the specified volume is placed (scheduled) on a node
func (d *nodeService) NodePublishVolume(ctx context.Context, req *csi.NodePublishVolumeRequest) (*csi.NodePublishVolumeResponse, error) {
	start := time.Now()
	volCtx := req.GetVolumeContext()
	log := klog.NewKlogr().WithName("NodePublishVolume")
	if volCtx != nil && volCtx[common.PodInfoName] != "" {
		log = log.WithValues("appName", volCtx[common.PodInfoName])
	}
	volumeID := req.GetVolumeId()
	log = log.WithValues("volumeId", volumeID)

	ctxWithLog := util.WithLog(ctx, log)
	secrets := req.Secrets
	req.Secrets = nil
	log.V(1).Info("called with args", "args", req, "secrets", util.StripSecret(secrets))

	target := req.GetTargetPath()
	if len(target) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Target path not provided")
	}

	volCap := req.GetVolumeCapability()
	if volCap == nil {
		return nil, status.Error(codes.InvalidArgument, "Volume capability not provided")
	}
	log.Info("get volume_capability", "volCap", volCap.String())

	if !isValidVolumeCapabilities([]*csi.VolumeCapability{volCap}) {
		return nil, status.Error(codes.InvalidArgument, "Volume capability not supported")
	}

	if acquired := d.volLocks.TryAcquire(target); !acquired {
		return nil, status.Errorf(codes.Aborted, "volume %s target %s operation is already in progress, try again later", volumeID, target)
	}
	defer d.volLocks.Release(target)

	notMnt, notMntErr := d.IsLikelyNotMountPoint(target)
	if notMntErr != nil && !errors.Is(notMntErr, os.ErrNotExist) {
		return nil, status.Errorf(codes.Internal, "Could not check if %q is a mount point: %v", target, notMntErr)
	}
	if !notMnt {
		log.Info("Volume already published at target path", "volumeId", volumeID, "target", target)
		return &csi.NodePublishVolumeResponse{}, nil
	}

	log.Info("creating dir", "target", target)
	if err := d.juicefs.CreateTarget(ctxWithLog, target); err != nil {
		return nil, status.Errorf(codes.Internal, "Could not create dir %q: %v", target, err)
	}

	options := []string{}
	if req.GetReadonly() || req.VolumeCapability.AccessMode.GetMode() == csi.VolumeCapability_AccessMode_MULTI_NODE_READER_ONLY {
		options = append(options, "ro")
	}
	if m := volCap.GetMount(); m != nil {
		// get mountOptions from PV.spec.mountOptions or StorageClass.mountOptions
		options = append(options, m.MountFlags...)
	}

	log.Info("get volume context", "volCtx", volCtx)

	mountOptions := []string{}
	// get mountOptions from PV.volumeAttributes or StorageClass.parameters
	if opts, ok := volCtx["mountOptions"]; ok {
		mountOptions = strings.Split(opts, ",")
	}
	mountOptions = append(mountOptions, options...)

	log.Info("mounting juicefs", "secret", fmt.Sprintf("%+v", reflect.ValueOf(secrets).MapKeys()), "options", mountOptions)
	jfs, err := d.juicefs.JfsMount(ctxWithLog, volumeID, target, secrets, volCtx, mountOptions)
	if err != nil {
		d.metrics.volumeErrors.Inc()
		return nil, status.Errorf(codes.Internal, "Could not mount juicefs: %v", err)
	}

	bindSource, err := jfs.CreateVol(ctxWithLog, volumeID, volCtx["subPath"])
	if err != nil {
		d.metrics.volumeErrors.Inc()
		return nil, status.Errorf(codes.Internal, "Could not create volume: %s, %v", volumeID, err)
	}

	if err := jfs.BindTarget(ctxWithLog, bindSource, target); err != nil {
		if strings.Contains(err.Error(), "mount point does not exist") {
			log.Info("mount point does not exist, maybe pod is deleted, ignore it", "target", target)
			return &csi.NodePublishVolumeResponse{}, nil
		}
		d.metrics.volumeErrors.Inc()
		return nil, status.Errorf(codes.Internal, "Could not bind %q at %q: %v", bindSource, target, err)
	}

	if podName := volCtx[common.PodInfoName]; podName != "" {
		var pvcName string
		if pv := jfs.GetSetting().PV; pv != nil && pv.Spec.ClaimRef != nil {
			pvcName = pv.Spec.ClaimRef.Name
		}
		// Without a client the stats path cannot fill in the PVC name later.
		if pvcName != "" || d.k8sClient == nil {
			podUID := extractPodUIDFromVolumePath(target)
			d.metrics.volumeInfo.WithLabelValues(
				volumeID, podUID, volCtx[common.PodInfoNamespace], podName, pvcName,
			).Set(1)
			d.publishedVolumeInfo.Store(volumeInfoKey{volumeID, podUID}, struct{}{})
		}
	}

	// Check if quota was already set in controller
	if _, ok := volCtx[common.ControllerQuotaSetKey]; ok {
		log.Info("quota already set in controller, skipping SetQuota in node")
	} else if config.GlobalConfig.EnableSetQuota != nil && !*config.GlobalConfig.EnableSetQuota {
		log.Info("quota setting disabled, skipping SetQuota")
	} else if cap, exist := volCtx["capacity"]; exist {
		capacity, err := strconv.ParseInt(cap, 10, 64)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "invalid capacity %s: %v", cap, err)
		}
		settings := jfs.GetSetting()
		if settings.PV != nil {
			capacity = settings.PV.Spec.Capacity.Storage().Value()
		}
		quotaPath := settings.SubPath
		var subdir string
		for _, o := range settings.Options {
			pair := strings.Split(o, "=")
			if len(pair) != 2 {
				continue
			}
			if pair[0] == "subdir" {
				subdir = path.Join("/", pair[1])
			}
		}

		d.quotaPool.Run(context.Background(), func(ctx context.Context) {
			err := retry.OnError(retry.DefaultRetry, func(err error) bool { return true }, func() error {
				quotaCap := capacity
				if config.GlobalConfig.EnablePVCCache && d.k8sClient != nil && settings.PV != nil {
					pv, err := d.k8sClient.GetPersistentVolume(ctx, settings.PV.Name)
					if err != nil {
						return err
					}
					quotaCap = pv.Spec.Capacity.Storage().Value()
				}
				return d.juicefs.SetQuota(ctx, secrets, settings, path.Join(subdir, quotaPath), quotaCap)
			})
			if err != nil {
				log.Error(err, "set quota failed")
			}
		})
	}

	log.Info("juicefs volume mounted", "volumeId", volumeID, "target", target, "elapsed", time.Since(start).String())
	return &csi.NodePublishVolumeResponse{}, nil
}

// NodeUnpublishVolume is a reverse operation of NodePublishVolume. This RPC is typically called by the CO when the workload using the volume is being moved to a different node, or all the workload using the volume on a node has finished.
func (d *nodeService) NodeUnpublishVolume(ctx context.Context, req *csi.NodeUnpublishVolumeRequest) (*csi.NodeUnpublishVolumeResponse, error) {
	log := klog.NewKlogr().WithName("NodeUnpublishVolume")
	ctxWithLog := util.WithLog(ctx, log)
	log.V(1).Info("called with args", "args", req)

	target := req.GetTargetPath()
	if len(target) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Target path not provided")
	}

	volumeId := req.GetVolumeId()
	log.Info("get volume_id", "volumeId", volumeId)
	if acquired := d.volLocks.TryAcquire(target); !acquired {
		return nil, status.Errorf(codes.Aborted, "volume %s target %s operation is in progress, try again later", volumeId, target)
	}
	defer d.volLocks.Release(target)

	err := d.juicefs.JfsUnmount(ctxWithLog, volumeId, target)
	if err != nil {
		d.metrics.volumeDelErrors.Inc()
		return nil, status.Errorf(codes.Internal, "Could not unmount %q: %v", target, err)
	}

	d.markPathUnmounted(target)
	podUID := extractPodUIDFromVolumePath(target)
	d.metrics.volumePathHealth.DeleteLabelValues(volumeId, target, podUID)
	d.metrics.volumeInfo.DeletePartialMatch(prometheus.Labels{
		"volume_id": volumeId,
		"pod_uid":   podUID,
	})
	d.publishedVolumeInfo.Delete(volumeInfoKey{volumeId, podUID})
	log.Info("Cleaned up volume health metric", "volumeId", volumeId, "target", target, "podUID", podUID)

	return &csi.NodeUnpublishVolumeResponse{}, nil
}

// NodeGetCapabilities response node capabilities to CO
func (d *nodeService) NodeGetCapabilities(ctx context.Context, req *csi.NodeGetCapabilitiesRequest) (*csi.NodeGetCapabilitiesResponse, error) {
	log := klog.NewKlogr().WithName("NodeGetCapabilities")
	log.V(1).Info("called with args", "args", req)
	var caps []*csi.NodeServiceCapability
	for _, cap := range nodeCaps {
		c := &csi.NodeServiceCapability{
			Type: &csi.NodeServiceCapability_Rpc{
				Rpc: &csi.NodeServiceCapability_RPC{
					Type: cap,
				},
			},
		}
		caps = append(caps, c)
	}
	return &csi.NodeGetCapabilitiesResponse{Capabilities: caps}, nil
}

// NodeGetInfo is called by CO for the node at which it wants to place the workload. The result of this call will be used by CO in ControllerPublishVolume.
func (d *nodeService) NodeGetInfo(ctx context.Context, req *csi.NodeGetInfoRequest) (*csi.NodeGetInfoResponse, error) {
	log := klog.NewKlogr().WithName("NodeGetInfo")
	log.V(1).Info("called with args", "args", req)

	return &csi.NodeGetInfoResponse{
		NodeId: d.nodeID,
	}, nil
}

// NodeExpandVolume unimplemented
func (d *nodeService) NodeExpandVolume(ctx context.Context, req *csi.NodeExpandVolumeRequest) (*csi.NodeExpandVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

func (d *nodeService) NodeGetVolumeStats(ctx context.Context, req *csi.NodeGetVolumeStatsRequest) (*csi.NodeGetVolumeStatsResponse, error) {
	log := klog.NewKlogr().WithName("NodeGetVolumeStats")
	log.V(1).Info("called with args", "args", req)

	volumeID := req.GetVolumeId()
	if len(volumeID) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Volume ID not provided")
	}

	volumePath := req.GetVolumePath()
	if len(volumePath) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Volume path not provided")
	}

	if d.isPathUnmounted(volumePath) {
		log.Info("Volume path was unmounted due to app pod unpublish or exit, ignoring stats request", "volumePath", volumePath)
		return nil, status.Errorf(codes.NotFound, "Volume path %s was unmounted due to app pod unpublish or exit", volumePath)
	}

	podUID := extractPodUIDFromVolumePath(volumePath)
	d.ensureVolumeInfo(ctx, volumeID, volumePath, podUID)
	var exists bool

	err := util.DoWithTimeout(ctx, defaultCheckTimeout, func(ctx context.Context) (err error) {
		exists, err = mount.PathExists(volumePath)
		return
	})
	if err == nil {
		if !exists {
			log.Info("Volume path not exists", "volumePath", volumePath)
			d.metrics.volumePathHealth.WithLabelValues(volumeID, volumePath, podUID).Set(0)
			return nil, status.Error(codes.NotFound, "Volume path not exists")
		}
		if d.SafeFormatAndMount.Interface != nil {
			var notMnt bool
			err := util.DoWithTimeout(ctx, defaultCheckTimeout, func(ctx context.Context) (err error) {
				notMnt, err = mount.IsNotMountPoint(d.SafeFormatAndMount.Interface, volumePath)
				return err
			})
			if err != nil {
				log.Info("Check volume path is mountpoint failed", "volumePath", volumePath, "error", err)
				d.metrics.volumePathHealth.WithLabelValues(volumeID, volumePath, podUID).Set(0)
				return nil, status.Errorf(codes.Internal, "Check volume path is mountpoint failed: %s", err)
			}
			if notMnt { // target exists but not a mountpoint
				log.Info("volume path not mounted", "volumePath", volumePath)
				d.metrics.volumePathHealth.WithLabelValues(volumeID, volumePath, podUID).Set(0)
				return nil, status.Error(codes.Internal, "Volume path not mounted")
			}
		}
	} else {
		if k8sMount.IsCorruptedMnt(err) {
			go func() {
				if err := resource.HandleCorruptedMountPath(d.k8sClient, volumeID, volumePath); err != nil {
					log.Error(err, "HandleCorruptedMountPath failed", "volumeID", volumeID, "volumePath", volumePath)
				}
			}()
		}
		log.Error(err, "check volume path", "volumePath", volumePath, "error", err)
		d.metrics.volumePathHealth.WithLabelValues(volumeID, volumePath, podUID).Set(0)
		return nil, status.Errorf(codes.Internal, "Check volume path, err: %s", err)
	}

	totalSize, freeSize, totalInodes, freeInodes := util.GetDiskUsage(volumePath)
	usedSize := int64(totalSize) - int64(freeSize)
	usedInodes := int64(totalInodes) - int64(freeInodes)

	d.metrics.volumePathHealth.WithLabelValues(volumeID, volumePath, podUID).Set(1)

	return &csi.NodeGetVolumeStatsResponse{
		Usage: []*csi.VolumeUsage{
			{
				Available: int64(freeSize),
				Total:     int64(totalSize),
				Used:      usedSize,
				Unit:      csi.VolumeUsage_BYTES,
			},
			{
				Available: int64(freeInodes),
				Total:     int64(totalInodes),
				Used:      usedInodes,
				Unit:      csi.VolumeUsage_INODES,
			},
		},
	}, nil
}

func extractPodUIDFromVolumePath(volumePath string) string {
	parts := strings.Split(volumePath, "/")
	for i, part := range parts {
		if part == "pods" && i+1 < len(parts) {
			return parts[i+1]
		}
	}
	return volumePath
}

// kubelet never re-issues NodePublishVolume for a mount that survived a csi-node
// restart, so the labels are rebuilt from the API server here.
func (d *nodeService) ensureVolumeInfo(ctx context.Context, volumeID, volumePath, podUID string) {
	if d.k8sClient == nil {
		return
	}
	key := volumeInfoKey{volumeID, podUID}
	if _, exists := d.publishedVolumeInfo.Load(key); exists {
		return
	}
	log := klog.NewKlogr().WithName("ensureVolumeInfo")

	ctx, cancel := context.WithTimeout(ctx, defaultCheckTimeout)
	defer cancel()

	pvName := config.GetPVNameFromTarget(volumePath)
	if pvName == "" {
		return
	}
	var claim types.NamespacedName
	if v, ok := d.claimRefCache.Get(pvName); ok {
		claim = v.(types.NamespacedName)
	} else {
		pv, err := d.k8sClient.GetPersistentVolumeByCache(ctx, pvName, config.GlobalConfig.GetPVCCacheTTL())
		if err != nil {
			log.V(1).Info("get PV failed", "pv", pvName, "error", err)
			return
		}
		if pv.Spec.ClaimRef == nil || pv.Spec.ClaimRef.Name == "" {
			return
		}
		claim = types.NamespacedName{Namespace: pv.Spec.ClaimRef.Namespace, Name: pv.Spec.ClaimRef.Name}
		d.claimRefCache.Set(pvName, claim, volumeInfoLookupTTL)
	}

	var podNames map[string]string
	if v, ok := d.podNameCache.Get(claim.Namespace); ok {
		podNames = v.(map[string]string)
	} else {
		pods, err := d.k8sClient.ListPod(ctx, claim.Namespace, nil,
			&fields.Set{"spec.nodeName": d.nodeID})
		if err != nil {
			log.V(1).Info("list pods failed", "namespace", claim.Namespace, "error", err)
			return
		}
		podNames = make(map[string]string, len(pods))
		for i := range pods {
			podNames[string(pods[i].UID)] = pods[i].Name
		}
		d.podNameCache.Set(claim.Namespace, podNames, volumeInfoLookupTTL)
	}

	podName, ok := podNames[podUID]
	if !ok {
		return
	}
	d.metrics.volumeInfo.WithLabelValues(
		volumeID, podUID, claim.Namespace, podName, claim.Name,
	).Set(1)
	d.publishedVolumeInfo.Store(key, struct{}{})
}
