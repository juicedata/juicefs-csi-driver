//go:build !darwin
// +build !darwin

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

package driver

import (
	"context"
	"errors"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/golang/mock/gomock"
	snapv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"
	snapfake "github.com/kubernetes-csi/external-snapshotter/client/v8/clientset/versioned/fake"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apiresource "k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	provisioncontroller "sigs.k8s.io/sig-storage-lib-external-provisioner/v10/controller"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/juicefs/mocks"
	k8s "github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
)

func restoreRequest() *csi.CreateVolumeRequest {
	return &csi.CreateVolumeRequest{
		Name: "restored", CapacityRange: &csi.CapacityRange{RequiredBytes: 1 << 30},
		Parameters: map[string]string{"mountOptions": "debug"},
		VolumeCapabilities: []*csi.VolumeCapability{{
			AccessType: &csi.VolumeCapability_Mount{Mount: &csi.VolumeCapability_MountVolume{MountFlags: []string{"subdir=/target"}}},
			AccessMode: &csi.VolumeCapability_AccessMode{Mode: csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER},
		}},
		VolumeContentSource: &csi.VolumeContentSource{Type: &csi.VolumeContentSource_Snapshot{
			Snapshot: &csi.VolumeContentSource_SnapshotSource{SnapshotId: util.EnsureSnapshotHandle("snap", "source")},
		}},
	}
}

func TestCreateVolumeRestoreMountOptions(t *testing.T) {
	old := config.GlobalConfig
	t.Cleanup(func() { config.GlobalConfig = old })
	config.GlobalConfig = &config.Config{}
	enableRestoreQuotaTest(t)

	provider := mocks.NewMockInterface(gomock.NewController(t))
	driver := controllerService{juicefs: provider, vols: make(map[string]int64)}
	req := restoreRequest()
	provider.EXPECT().RestoreSnapshot(gomock.Any(), "snap", "source", "restored", "restored", gomock.Nil(),
		map[string]string{"mountOptions": "subdir=/target,debug"}).DoAndReturn(mockRestoredRoot("/target"))
	result, err := driver.CreateVolume(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, "debug", result.Volume.VolumeContext["mountOptions"])
	require.Equal(t, "/target", result.Volume.VolumeContext[common.RestoredSubdirKey])
	require.NotContains(t, result.Volume.VolumeContext, common.ControllerQuotaSetKey)
	require.Equal(t, "1073741824", result.Volume.VolumeContext["capacity"])

	req.VolumeCapabilities[0].GetMount().MountFlags = []string{"debug,subdir=/target"}
	_, err = driver.CreateVolume(t.Context(), req)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
}

func mockRestoredRoot(root string) func(context.Context, string, string, string, string, map[string]string, map[string]string) error {
	return func(_ context.Context, _, _, _, _ string, _ map[string]string, attrs map[string]string) error {
		attrs[common.RestoredSubdirKey] = root
		return nil
	}
}

func TestRestoredVolumeExpansion(t *testing.T) {
	old := config.GlobalConfig
	config.GlobalConfig = &config.Config{}
	t.Cleanup(func() { config.GlobalConfig = old })
	provider := mocks.NewMockInterface(gomock.NewController(t))
	svc := controllerService{juicefs: provider}
	pv := &corev1.PersistentVolume{}
	pv.Spec.CSI = &corev1.CSIPersistentVolumeSource{VolumeAttributes: map[string]string{common.RestoredSubdirKey: "/team"}}
	provider.EXPECT().GetSubPath(gomock.Any(), "v").Return("data", nil)
	provider.EXPECT().Settings(gomock.Any(), "v", "v", gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(&config.JfsSetting{UsePod: true, PV: pv}, nil)
	provider.EXPECT().SetQuota(gomock.Any(), gomock.Any(), gomock.Any(), "/team/data", int64(2<<30)).Return(nil)
	_, err := svc.ControllerExpandVolume(t.Context(), &csi.ControllerExpandVolumeRequest{VolumeId: "v", CapacityRange: &csi.CapacityRange{RequiredBytes: 2 << 30}})
	require.NoError(t, err)
	provider.EXPECT().GetSubPath(gomock.Any(), "v").Return("data", nil)
	provider.EXPECT().Settings(gomock.Any(), "v", "v", gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(&config.JfsSetting{UsePod: true}, nil)
	_, err = svc.ControllerExpandVolume(t.Context(), &csi.ControllerExpandVolumeRequest{VolumeId: "v", CapacityRange: &csi.CapacityRange{RequiredBytes: 2 << 30}})
	require.ErrorContains(t, err, "cannot resolve settings for quota")

	provider.EXPECT().GetSubPath(gomock.Any(), "v").Return("data", nil)
	provider.EXPECT().Settings(gomock.Any(), "v", "v", gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(&config.JfsSetting{UsePod: false}, nil)
	provider.EXPECT().SetQuota(gomock.Any(), gomock.Any(), gomock.Any(), "/data", int64(2<<30)).Return(nil)
	_, err = svc.ControllerExpandVolume(t.Context(), &csi.ControllerExpandVolumeRequest{VolumeId: "v", CapacityRange: &csi.CapacityRange{RequiredBytes: 2 << 30}})
	require.NoError(t, err)
}

func enableRestoreQuotaTest(t *testing.T) {
	t.Helper()
	ce, ee := config.BuiltinCeVersion, config.BuiltinEeVersion
	t.Cleanup(func() { config.BuiltinCeVersion, config.BuiltinEeVersion = ce, ee })
	config.BuiltinCeVersion, config.BuiltinEeVersion = "nightly", "nightly"
}

func TestProvisionRestoreQuota(t *testing.T) {
	enableRestoreQuotaTest(t)
	old := config.GlobalConfig
	t.Cleanup(func() { config.GlobalConfig = old })
	config.GlobalConfig = &config.Config{}
	policy := corev1.PersistentVolumeReclaimDelete
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "claim", Namespace: "app"}}
	pvc.Spec.DataSource = &corev1.TypedLocalObjectReference{Kind: "VolumeSnapshot", Name: "snap"}
	pvc.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceStorage: apiresource.MustParse("1Gi")}
	sc := &storagev1.StorageClass{ReclaimPolicy: &policy, MountOptions: []string{"subdir=/team"}, Parameters: map[string]string{
		common.ControllerExpandSecretName: "fs", common.ControllerExpandSecretNamespace: "app", common.PublishSecretName: "fs", common.PublishSecretNamespace: "app",
		"mountOptions": "debug", "pathPattern": "${.PVC.namespace}/${.PVC.name}",
	}}
	content, ready, handle := "content", true, util.EnsureSnapshotHandle("snap", "source")
	snapshot := &snapv1.VolumeSnapshot{ObjectMeta: metav1.ObjectMeta{Name: "snap", Namespace: "app"}, Status: &snapv1.VolumeSnapshotStatus{ReadyToUse: &ready, BoundVolumeSnapshotContentName: &content}}
	data := &snapv1.VolumeSnapshotContent{ObjectMeta: metav1.ObjectMeta{Name: content}, Status: &snapv1.VolumeSnapshotContentStatus{SnapshotHandle: &handle}}
	data.Spec.VolumeSnapshotRef = corev1.ObjectReference{Name: "snap", Namespace: "app"}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "fs", Namespace: "app"}, Data: map[string][]byte{"name": []byte("fs")}}
	provider := mocks.NewMockInterface(gomock.NewController(t))
	provider.EXPECT().RestoreSnapshot(gomock.Any(), "snap", "source", "target", "app/claim", gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, _, _, _, _ string, _, attrs map[string]string) error {
			require.Equal(t, "claim", attrs[common.PVCNameKey])
			require.Equal(t, "app", attrs[common.PVCNamespaceKey])
			require.Equal(t, "subdir=/team,debug", attrs["mountOptions"])
			attrs[common.RestoredSubdirKey] = "/team"
			return nil
		})
	admin := secret.DeepCopy()
	admin.Name, admin.Data["name"] = "admin", []byte("other")
	svc := provisionerService{metrics: newProvisionerMetrics(prometheus.NewRegistry()), juicefs: provider, K8sClient: &k8s.K8sClient{Interface: fake.NewSimpleClientset(secret, admin)}, snapClient: snapfake.NewSimpleClientset(snapshot, data)}
	options := provisioncontroller.ProvisionOptions{PVC: pvc, PVName: "target", StorageClass: sc}
	for _, client := range []*k8s.K8sClient{nil, {RestConfig: &rest.Config{QPS: 1, Burst: 0}}} {
		withoutSnapshot := svc
		withoutSnapshot.snapClient = newSnapshotClient(client)
		empty, _, err := withoutSnapshot.Provision(t.Context(), options)
		require.ErrorContains(t, err, "snapshot client")
		require.Nil(t, empty)
	}
	sc.Parameters[common.ProvisionerSecretName] = "admin"
	sc.Parameters[common.ProvisionerSecretNamespace] = "app"
	_, _, err := svc.Provision(t.Context(), options)
	require.ErrorContains(t, err, "same filesystem")
	admin.Data["name"] = []byte("fs")
	_, err = svc.CoreV1().Secrets("app").Update(t.Context(), admin, metav1.UpdateOptions{})
	require.NoError(t, err)
	pv, _, err := svc.Provision(t.Context(), options)
	require.NoError(t, err)
	require.NotContains(t, pv.Spec.CSI.VolumeAttributes, common.ControllerQuotaSetKey)
	require.Equal(t, "/team", pv.Spec.CSI.VolumeAttributes[common.RestoredSubdirKey])
	require.Equal(t, "debug", pv.Spec.CSI.VolumeAttributes["mountOptions"])
	require.Equal(t, "1073741824", pv.Spec.CSI.VolumeAttributes["capacity"])
}

func TestCreateVolumeRejectsIncompleteSnapshot(t *testing.T) {
	old := config.GlobalConfig
	t.Cleanup(func() { config.GlobalConfig = old })
	off := false
	config.GlobalConfig = &config.Config{EnableSetQuota: &off}
	for _, tc := range []struct {
		name     string
		snapshot *csi.VolumeContentSource_SnapshotSource
	}{
		{"missing snapshot", nil},
		{"empty handle", &csi.VolumeContentSource_SnapshotSource{}},
		{"missing volume ID", &csi.VolumeContentSource_SnapshotSource{SnapshotId: "snap|"}},
		{"missing snapshot ID", &csi.VolumeContentSource_SnapshotSource{SnapshotId: "|source"}},
		{"delimiter only", &csi.VolumeContentSource_SnapshotSource{SnapshotId: "|"}},
		{"no delimiter", &csi.VolumeContentSource_SnapshotSource{SnapshotId: "invalid"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := controllerService{juicefs: mocks.NewMockInterface(gomock.NewController(t)), vols: make(map[string]int64)}
			req := restoreRequest()
			req.VolumeContentSource.Type = &csi.VolumeContentSource_Snapshot{Snapshot: tc.snapshot}
			result, err := svc.CreateVolume(t.Context(), req)
			require.Equal(t, codes.NotFound, status.Code(err))
			require.Nil(t, result)
			require.Empty(t, svc.vols)
		})
	}
}

func TestCreateVolumeFailedRestoreRetry(t *testing.T) {
	provider := mocks.NewMockInterface(gomock.NewController(t))
	svc := controllerService{juicefs: provider, vols: make(map[string]int64)}
	req := restoreRequest()
	check := &csi.ValidateVolumeCapabilitiesRequest{VolumeId: req.Name, VolumeCapabilities: req.VolumeCapabilities}
	restore := func() *gomock.Call {
		return provider.EXPECT().RestoreSnapshot(gomock.Any(), "snap", "source", "restored", "restored", gomock.Any(), gomock.Any())
	}
	failed := func(code codes.Code) {
		t.Helper()
		result, err := svc.CreateVolume(t.Context(), req)
		require.Nil(t, result)
		require.Equal(t, code, status.Code(err))
		_, err = svc.ValidateVolumeCapabilities(t.Context(), check)
		require.Equal(t, codes.NotFound, status.Code(err))
	}
	flags := req.VolumeCapabilities[0].GetMount().MountFlags
	flags[0] = "debug,subdir=/target"
	failed(codes.InvalidArgument)
	flags[0] = "subdir=/target"
	restore().Return(errors.New("clone failed"))
	failed(codes.Internal)

	req.CapacityRange.RequiredBytes = 2 << 30
	restore().DoAndReturn(mockRestoredRoot("/target"))
	result, err := svc.CreateVolume(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, int64(2<<30), result.Volume.CapacityBytes)
	_, err = svc.ValidateVolumeCapabilities(t.Context(), check)
	require.NoError(t, err)
	restore().Return(errors.New("failed retry"))
	_, err = svc.CreateVolume(t.Context(), req)
	require.Equal(t, codes.Internal, status.Code(err))
	_, err = svc.ValidateVolumeCapabilities(t.Context(), check)
	require.NoError(t, err)

	req.CapacityRange.RequiredBytes = 3 << 30
	_, err = svc.CreateVolume(t.Context(), req)
	require.Equal(t, codes.AlreadyExists, status.Code(err))
}

func TestCreateVolumeInFlight(t *testing.T) {
	provider := mocks.NewMockInterface(gomock.NewController(t))
	svc := controllerService{juicefs: provider, vols: make(map[string]int64)}
	req := restoreRequest()
	req.Name = "pvc-12345678-1234-1234-1234-123456789012"
	req.Secrets = map[string]string{"name": "fs"}
	provider.EXPECT().RestoreSnapshot(gomock.Any(), "snap", "source", req.Name, req.Name, gomock.Any(), gomock.Any()).DoAndReturn(
		func(ctx context.Context, _, _, _, _ string, _, attrs map[string]string) error {
			_, err := svc.ValidateVolumeCapabilities(ctx, &csi.ValidateVolumeCapabilitiesRequest{VolumeId: req.Name, VolumeCapabilities: req.VolumeCapabilities})
			require.Equal(t, codes.NotFound, status.Code(err))
			_, err = svc.CreateVolume(ctx, req)
			require.Equal(t, codes.Aborted, status.Code(err))
			_, err = svc.DeleteVolume(ctx, &csi.DeleteVolumeRequest{VolumeId: req.Name, Secrets: req.Secrets})
			require.Equal(t, codes.Aborted, status.Code(err))
			attrs[common.RestoredSubdirKey] = "/target"
			return nil
		})
	_, err := svc.CreateVolume(t.Context(), req)
	require.NoError(t, err)
	provider.EXPECT().JfsDeleteVol(gomock.Any(), req.Name, req.Name, req.Secrets, gomock.Nil(), gomock.Nil()).Return(nil)
	_, err = svc.DeleteVolume(t.Context(), &csi.DeleteVolumeRequest{VolumeId: req.Name, Secrets: req.Secrets})
	require.NoError(t, err)
}
