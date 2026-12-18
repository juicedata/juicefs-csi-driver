package driver

import (
	"context"
	"maps"
	"os"
	"path"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/klog/v2"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/juicefs"
	"github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
	"github.com/juicedata/juicefs-csi-driver/pkg/util/dispatch"
	"github.com/juicedata/juicefs-csi-driver/pkg/util/resource"
)

var (
	volumeCaps = []csi.VolumeCapability_AccessMode{
		{
			Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER,
		},
		{
			Mode: csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER,
		},
		{
			Mode: csi.VolumeCapability_AccessMode_MULTI_NODE_READER_ONLY,
		},
	}

	controllerCaps = []csi.ControllerServiceCapability_RPC_Type{
		csi.ControllerServiceCapability_RPC_CREATE_DELETE_VOLUME,
		csi.ControllerServiceCapability_RPC_EXPAND_VOLUME,
		csi.ControllerServiceCapability_RPC_CREATE_DELETE_SNAPSHOT,
		// csi.ControllerServiceCapability_RPC_LIST_SNAPSHOTS,
	}
)

type controllerService struct {
	csi.UnimplementedControllerServer
	juicefs   juicefs.Interface
	vols      map[string]int64
	volsLock  sync.RWMutex
	volLocks  resource.VolumeLocks
	quotaPool *dispatch.Pool
}

func newControllerService(k8sClient *k8sclient.K8sClient) (*controllerService, error) {
	jfs := juicefs.NewJfsProvider(nil, k8sClient)

	return &controllerService{
		juicefs:   jfs,
		vols:      make(map[string]int64),
		quotaPool: dispatch.NewPool(defaultQuotaPoolNum),
	}, nil
}

func (d *controllerService) setQuotaInController(
	ctx context.Context,
	volumeId string,
	capacityRange *csi.CapacityRange,
	mountOptions []string,
	subPath string,
	secrets map[string]string,
	volCtx map[string]string) error {

	log := klog.NewKlogr().WithName("setQuotaInController")
	subdir := util.ParseSubdirFromMountOptions(mountOptions)
	quotaPath := path.Join("/", subdir, subPath)
	if capacityRange != nil && capacityRange.RequiredBytes > 0 {
		capacity := capacityRange.RequiredBytes

		settings, err := d.juicefs.Settings(ctx, volumeId, volumeId, secrets["name"], secrets, volCtx, mountOptions)
		if err != nil {
			log.Error(err, "failed to get settings for quota")
			return status.Errorf(codes.Internal, "Could not get settings for quota: %v", err)
		}

		if settings == nil || (volCtx == nil && settings.UsePod && (settings.PV == nil || settings.PV.Spec.CSI == nil)) {
			return status.Error(codes.Internal, "cannot resolve settings for quota")
		}
		if pv := settings.PV; pv != nil && pv.Spec.CSI != nil {
			if root := pv.Spec.CSI.VolumeAttributes[common.RestoredSubdirKey]; root != "" {
				quotaPath = path.Join(root, subPath)
			}
		}
		log.V(1).Info("setting quota in controller", "volumeId", volumeId, "name", secrets["name"], "path", quotaPath, "capacity", capacity)
		if err := d.juicefs.SetQuota(ctx, secrets, settings, quotaPath, capacity); err != nil {
			log.Error(err, "failed to set quota in controller", "quotaPath", quotaPath, "capacity", capacity)
			return status.Errorf(codes.Internal, "Could not set quota: %v", err)
		}
	}
	return nil
}

func restoreVolumeContext(attrs map[string]string, mountOptions []string) (map[string]string, error) {
	if err := config.ValidateRestoreMountOptions(mountOptions); err != nil {
		return nil, err
	}
	ctx := make(map[string]string, len(attrs)+2)
	maps.Copy(ctx, attrs)
	if len(mountOptions) > 0 {
		flags := strings.Join(mountOptions, ",")
		if existing := attrs["mountOptions"]; existing != "" {
			flags += "," + existing
		}
		ctx["mountOptions"] = flags
	}
	return ctx, nil
}

// CreateVolume create directory in an existing JuiceFS filesystem
func (d *controllerService) CreateVolume(ctx context.Context, req *csi.CreateVolumeRequest) (*csi.CreateVolumeResponse, error) {
	log := klog.NewKlogr().WithName("CreateVolume")
	// DEBUG only, secrets exposed in args
	// klog.Infof("CreateVolume: called with args: %#v", req)

	if len(req.Name) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Volume Name cannot be empty")
	}
	if req.VolumeCapabilities == nil {
		return nil, status.Error(codes.InvalidArgument, "Volume Capabilities cannot be empty")
	}
	// CSI doesn't provide a capability query for block volumes, so COs will simply pass through
	// requests for block volume creation to CSI plugins, and plugins are allowed to fail with
	// the InvalidArgument GRPC error code if they don't support block volumes.
	if !isValidVolumeCapabilities(req.VolumeCapabilities) {
		return nil, status.Error(codes.InvalidArgument, "Volume Capabilities not fully supported")
	}

	volumeId := req.Name
	subPath := req.Name
	secrets := req.Secrets
	log.Info("Secrets contains keys", "secretKeys", reflect.ValueOf(secrets).MapKeys())

	var snapshotID, sourceVolumeID string
	if source, ok := req.GetVolumeContentSource().GetType().(*csi.VolumeContentSource_Snapshot); ok {
		if source == nil || source.Snapshot == nil {
			return nil, status.Error(codes.NotFound, "Snapshot source is missing")
		}
		var err error
		snapshotID, sourceVolumeID, err = util.ParseSnapshotHandle(source.Snapshot.GetSnapshotId())
		if err != nil {
			return nil, status.Errorf(codes.NotFound, "Could not parse snapshot handle: %v", err)
		}
	}

	// set volume context
	volCtx := make(map[string]string)
	for k, v := range req.Parameters {
		if strings.HasPrefix(v, "$") {
			log.Info("volume parameters uses template pattern, please enable provisioner in CSI Controller, not works in default mode.", "volumeId", volumeId, "parameters", k)
		}
		volCtx[k] = v
	}
	delete(volCtx, common.RestoredSubdirKey)
	var options []string
	// return error if set readonly in dynamic provisioner
	for _, vc := range req.VolumeCapabilities {
		if m := vc.GetMount(); m != nil {
			options = append(options, m.MountFlags...)
		}
		if vc.AccessMode.GetMode() == csi.VolumeCapability_AccessMode_MULTI_NODE_READER_ONLY {
			return nil, status.Errorf(codes.InvalidArgument, "Dynamic mounting uses the sub-path named pv name as data isolation, so read-only mode cannot be used.")
		}
	}

	var restoreCtx map[string]string
	if snapshotID != "" {
		var err error
		restoreCtx, err = restoreVolumeContext(volCtx, options)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
	}

	if !d.volLocks.TryAcquire(volumeId) {
		return nil, status.Errorf(codes.Aborted, "CreateVolume: Volume %q is being used by another operation", volumeId)
	}
	defer d.volLocks.Release(volumeId)
	requiredCap := req.CapacityRange.GetRequiredBytes()
	d.volsLock.RLock()
	capacity, exists := d.vols[volumeId]
	d.volsLock.RUnlock()
	if exists && capacity < requiredCap {
		return nil, status.Errorf(codes.AlreadyExists, "Volume: %q, capacity bytes: %d", volumeId, capacity)
	}

	if restoreCtx != nil {
		log.Info("restoring volume from snapshot", "volumeId", volumeId, "snapshotID", snapshotID)
		if err := d.juicefs.RestoreSnapshot(ctx, snapshotID, sourceVolumeID, volumeId, subPath, secrets, restoreCtx); err != nil {
			log.Error(err, "Failed to restore snapshot", "volumeId", volumeId, "snapshotID", snapshotID)
			return nil, status.Errorf(codes.Internal, "Could not restore snapshot: %v", err)
		}
		volCtx[common.RestoredSubdirKey] = restoreCtx[common.RestoredSubdirKey]
		delete(volCtx, common.ControllerQuotaSetKey)
		log.Info("snapshot restored successfully", "volumeId", volumeId, "snapshotID", snapshotID)
	}

	// check if use pathpattern
	if req.Parameters["pathPattern"] != "" {
		log.Info("volume uses pathPattern, please enable provisioner in CSI Controller, not works in default mode.", "volumeId", volumeId)
	}
	// check if use secretFinalizer
	if req.Parameters["secretFinalizer"] == "true" {
		log.Info("volume uses secretFinalizer, please enable provisioner in CSI Controller, not works in default mode.", "volumeId", volumeId)
	}

	d.volsLock.Lock()
	d.vols[volumeId] = requiredCap
	d.volsLock.Unlock()

	volCtx["subPath"] = subPath
	volCtx["capacity"] = strconv.FormatInt(requiredCap, 10)
	// Only the publishing node or sidecar knows the effective subdir after restore.
	if restoreCtx == nil && (config.GlobalConfig.EnableSetQuota == nil || *config.GlobalConfig.EnableSetQuota) {
		if config.GlobalConfig.EnableControllerSetQuota == nil || *config.GlobalConfig.EnableControllerSetQuota {
			if util.SupportQuotaPathCreate(true, config.BuiltinCeVersion) && util.SupportQuotaPathCreate(false, config.BuiltinEeVersion) {
				volCtx[common.ControllerQuotaSetKey] = "true"
				d.quotaPool.Run(context.Background(), func(ctx context.Context) {
					if err := d.setQuotaInController(ctx, volumeId, req.GetCapacityRange(), options, subPath, secrets, volCtx); err != nil {
						log.Error(err, "set quota in controller error")
					}
				})
			}
		}
	}

	volume := csi.Volume{
		VolumeId:      volumeId,
		CapacityBytes: requiredCap,
		VolumeContext: volCtx,
		ContentSource: req.VolumeContentSource,
	}
	return &csi.CreateVolumeResponse{Volume: &volume}, nil
}

// DeleteVolume moves directory for the volume to trash (TODO)
func (d *controllerService) DeleteVolume(ctx context.Context, req *csi.DeleteVolumeRequest) (*csi.DeleteVolumeResponse, error) {
	log := klog.NewKlogr().WithName("DeleteVolume")
	volumeID := req.GetVolumeId()
	if len(volumeID) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Volume ID not provided")
	}

	// check pv if dynamic
	dynamic, err := util.CheckDynamicPV(volumeID)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "Check Volume ID error: %v", err)
	}
	if !dynamic {
		log.Info("Volume is not dynamic PV, ignore.", "volumeId", volumeID)
		return &csi.DeleteVolumeResponse{}, nil
	}

	secrets := req.Secrets
	log.Info("Secrets contains keys", "secretKeys", reflect.ValueOf(secrets).MapKeys())
	if len(secrets) == 0 {
		log.Info("Secrets is empty, skip.")
		return &csi.DeleteVolumeResponse{}, nil
	}

	if acquired := d.volLocks.TryAcquire(volumeID); !acquired {
		log.Info("Volume is being used by another operation", "volumeId", volumeID)
		return nil, status.Errorf(codes.Aborted, "DeleteVolume: Volume %q is being used by another operation", volumeID)
	}
	defer d.volLocks.Release(volumeID)

	log.Info("Deleting volume", "volumeId", volumeID)
	err = d.juicefs.JfsDeleteVol(ctx, volumeID, volumeID, secrets, nil, nil)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "Could not delVol in juicefs: %v", err)
	}

	d.volsLock.Lock()
	delete(d.vols, volumeID)
	d.volsLock.Unlock()
	return &csi.DeleteVolumeResponse{}, nil
}

// ControllerGetCapabilities gets capabilities
func (d *controllerService) ControllerGetCapabilities(ctx context.Context, req *csi.ControllerGetCapabilitiesRequest) (*csi.ControllerGetCapabilitiesResponse, error) {
	log := klog.NewKlogr().WithName("ControllerGetCapabilities")
	log.V(1).Info("called with args", "args", req)
	var caps []*csi.ControllerServiceCapability
	for _, cap := range controllerCaps {
		c := &csi.ControllerServiceCapability{
			Type: &csi.ControllerServiceCapability_Rpc{
				Rpc: &csi.ControllerServiceCapability_RPC{
					Type: cap,
				},
			},
		}
		caps = append(caps, c)
	}
	return &csi.ControllerGetCapabilitiesResponse{Capabilities: caps}, nil
}

// GetCapacity unimplemented
func (d *controllerService) GetCapacity(ctx context.Context, req *csi.GetCapacityRequest) (*csi.GetCapacityResponse, error) {
	log := klog.NewKlogr().WithName("GetCapacity")
	log.V(1).Info("called with args", "args", req)
	return nil, status.Error(codes.Unimplemented, "")
}

// ListVolumes unimplemented
func (d *controllerService) ListVolumes(ctx context.Context, req *csi.ListVolumesRequest) (*csi.ListVolumesResponse, error) {
	log := klog.NewKlogr().WithName("ListVolumes")
	log.V(1).Info("called with args", "args", req)
	return nil, status.Error(codes.Unimplemented, "")
}

// ValidateVolumeCapabilities validates volume capabilities
func (d *controllerService) ValidateVolumeCapabilities(ctx context.Context, req *csi.ValidateVolumeCapabilitiesRequest) (*csi.ValidateVolumeCapabilitiesResponse, error) {
	log := klog.NewKlogr().WithName("ValidateVolumeCapabilities")
	secrets := req.Secrets
	req.Secrets = nil
	log.V(1).Info("called with args", "args", req, "secrets", util.StripSecret(secrets))
	volumeID := req.GetVolumeId()
	if len(volumeID) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Volume ID not provided")
	}

	volCaps := req.GetVolumeCapabilities()
	if len(volCaps) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Volume capabilities not provided")
	}

	d.volsLock.RLock()
	_, ok := d.vols[volumeID]
	d.volsLock.RUnlock()
	if !ok {
		return nil, status.Errorf(codes.NotFound, "Could not get volume by ID %q", volumeID)
	}

	var confirmed *csi.ValidateVolumeCapabilitiesResponse_Confirmed
	if isValidVolumeCapabilities(volCaps) {
		confirmed = &csi.ValidateVolumeCapabilitiesResponse_Confirmed{VolumeCapabilities: volCaps}
	}

	return &csi.ValidateVolumeCapabilitiesResponse{
		Confirmed: confirmed,
	}, nil
}

func isValidVolumeCapabilities(volCaps []*csi.VolumeCapability) bool {
	hasSupport := func(cap *csi.VolumeCapability) bool {
		switch cap.GetAccessType().(type) {
		case *csi.VolumeCapability_Block:
			return false
		case *csi.VolumeCapability_Mount:
			break
		default:
			return false
		}
		for i := range volumeCaps {
			if volumeCaps[i].GetMode() == cap.AccessMode.GetMode() {
				return true
			}
		}
		return false
	}

	foundAll := true
	for _, c := range volCaps {
		if !hasSupport(c) {
			foundAll = false
		}
	}
	return foundAll
}

// CreateSnapshot creates a snapshot of a volume
func (d *controllerService) CreateSnapshot(ctx context.Context, req *csi.CreateSnapshotRequest) (*csi.CreateSnapshotResponse, error) {
	log := klog.NewKlogr().WithName("CreateSnapshot")
	log.V(1).Info("called with args", "args", req)

	// Validate input
	sourceVolumeID := req.GetSourceVolumeId()
	if len(sourceVolumeID) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Source volume ID cannot be empty")
	}

	// name is uid for volume snapshot content
	snapshotID := req.GetName()
	if len(snapshotID) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Snapshot ID cannot be empty")
	}

	snapshotHandle := util.EnsureSnapshotHandle(snapshotID, sourceVolumeID)
	secrets := req.GetSecrets()
	log.Info("Secrets contains keys", "secretKeys", reflect.ValueOf(secrets).MapKeys())
	if secrets["name"] == "" {
		return nil, status.Error(codes.InvalidArgument, "Secret \"name\" is required, please set csi.storage.k8s.io/snapshotter-secret-name/namespace in the VolumeSnapshotClass")
	}

	// Get volume context - try to retrieve PV if available
	volCtx := make(map[string]string)
	log.V(1).Info("creating snapshot", "sourceVolumeID", sourceVolumeID, "snapshotID", snapshotID)

	// Create the snapshot
	err := d.juicefs.CreateSnapshot(ctx, snapshotID, sourceVolumeID, secrets, volCtx)
	if err != nil {
		if os.IsExist(err) {
			return nil, status.Errorf(codes.AlreadyExists, "Snapshot %q already exists", snapshotID)
		}
		return nil, status.Errorf(codes.Internal, "Could not create snapshot: %v", err)
	}

	creationTime := timestamppb.Now()
	snapshot := &csi.Snapshot{
		SnapshotId:     snapshotHandle,
		SourceVolumeId: sourceVolumeID,
		CreationTime:   creationTime,
		ReadyToUse:     true,
	}

	log.Info("snapshot created successfully", "snapshotID", snapshotID, "sourceVolumeID", sourceVolumeID)
	return &csi.CreateSnapshotResponse{
		Snapshot: snapshot,
	}, nil
}

// DeleteSnapshot deletes a snapshot
func (d *controllerService) DeleteSnapshot(ctx context.Context, req *csi.DeleteSnapshotRequest) (*csi.DeleteSnapshotResponse, error) {
	log := klog.NewKlogr().WithName("DeleteSnapshot")
	log.V(1).Info("called with args", "args", req)

	// Validate input
	if len(req.GetSnapshotId()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Snapshot ID cannot be empty")
	}

	snapshotID, sourceVolumeID, err := util.ParseSnapshotHandle(req.GetSnapshotId())
	if err != nil {
		// invalid snapshot handle, just return success
		return nil, nil
	}

	secrets := req.GetSecrets()
	log.Info("Secrets contains keys", "secretKeys", reflect.ValueOf(secrets).MapKeys())
	if secrets["name"] == "" {
		return nil, status.Error(codes.InvalidArgument, "Secret \"name\" is required, please set csi.storage.k8s.io/snapshotter-secret-name/namespace in the VolumeSnapshotClass")
	}

	log.Info("start delete snapshot", "snapshotID", snapshotID, "sourceVolumeID", sourceVolumeID)
	err = d.juicefs.DeleteSnapshot(ctx, snapshotID, sourceVolumeID, secrets)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "Could not delete snapshot: %v", err)
	}

	log.Info("snapshot deleted successfully", "snapshotID", snapshotID)
	return &csi.DeleteSnapshotResponse{}, nil
}

// ListSnapshots unimplemented
func (d *controllerService) ListSnapshots(ctx context.Context, req *csi.ListSnapshotsRequest) (*csi.ListSnapshotsResponse, error) {
	log := klog.NewKlogr().WithName("ListSnapshots")
	log.V(1).Info("called with args", "args", req)
	return nil, status.Error(codes.Unimplemented, "")
}

// ControllerExpandVolume adjusts quota according to capacity settings
func (d *controllerService) ControllerExpandVolume(ctx context.Context, req *csi.ControllerExpandVolumeRequest) (*csi.ControllerExpandVolumeResponse, error) {
	if config.GlobalConfig.EnableSetQuota != nil && !*config.GlobalConfig.EnableSetQuota {
		return nil, status.Error(codes.InvalidArgument, "EnableSetQuota is false in config, skipping set quota")
	}
	log := klog.NewKlogr().WithName("ControllerExpandVolume")
	secrets := req.Secrets
	req.Secrets = nil
	log.V(1).Info("called with args", "args", req, "secrets", util.StripSecret(secrets))

	volumeID := req.GetVolumeId()
	if len(volumeID) == 0 {
		return nil, status.Error(codes.InvalidArgument, "Volume ID not provided")
	}

	// get cap
	capRange := req.GetCapacityRange()
	if capRange == nil {
		return nil, status.Error(codes.InvalidArgument, "Capacity range not provided")
	}
	newSize := capRange.GetRequiredBytes()
	maxVolSize := capRange.GetLimitBytes()
	if maxVolSize > 0 && maxVolSize < newSize {
		return nil, status.Error(codes.InvalidArgument, "After round-up, volume size exceeds the limit specified")
	}

	// get mount options
	options := []string{}
	volCap := req.GetVolumeCapability()
	if volCap != nil {
		log.Info("volume capability", "volCap", volCap)
		if m := volCap.GetMount(); m != nil {
			// get mountOptions from PV.spec.mountOptions or StorageClass.mountOptions
			options = append(options, m.MountFlags...)
		}
	}

	subPath, err := d.juicefs.GetSubPath(ctx, volumeID)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get subpath error: %v", err)
	}

	if err := d.setQuotaInController(ctx, volumeID, capRange, options, subPath, secrets, nil); err != nil {
		return nil, err
	}

	return &csi.ControllerExpandVolumeResponse{
		CapacityBytes:         newSize,
		NodeExpansionRequired: false,
	}, nil
}

// ControllerPublishVolume unimplemented
func (d *controllerService) ControllerPublishVolume(ctx context.Context, req *csi.ControllerPublishVolumeRequest) (*csi.ControllerPublishVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

// ControllerUnpublishVolume unimplemented
func (d *controllerService) ControllerUnpublishVolume(ctx context.Context, req *csi.ControllerUnpublishVolumeRequest) (*csi.ControllerUnpublishVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

func (d *controllerService) ControllerGetVolume(ctx context.Context, request *csi.ControllerGetVolumeRequest) (*csi.ControllerGetVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}

func (d *Driver) ControllerModifyVolume(ctx context.Context, req *csi.ControllerModifyVolumeRequest) (*csi.ControllerModifyVolumeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "")
}
