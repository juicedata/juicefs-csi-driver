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

package juicefs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/agiledragon/gomonkey/v2"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/juicefs/mount/builder"
	k8s "github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
)

func TestSnapshotAndRestoreDifferentSubdirs(t *testing.T) {
	old := config.GlobalConfig
	t.Cleanup(func() { config.GlobalConfig = old })
	config.GlobalConfig = &config.Config{}
	claim := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "source-claim", Namespace: "test"}}
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "source"}, Spec: corev1.PersistentVolumeSpec{
		ClaimRef:     &corev1.ObjectReference{Name: claim.Name, Namespace: claim.Namespace},
		MountOptions: []string{"subdir=/original"},
		PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{
			Driver: config.DriverName, VolumeHandle: "source", VolumeAttributes: map[string]string{"subPath": "data"},
		}},
	}}
	client := fake.NewSimpleClientset(pv, claim)
	driver := &juicefs{K8sClient: &k8s.K8sClient{Interface: client}}
	client.PrependReactor("create", "secrets", func(action ktesting.Action) (bool, runtime.Object, error) {
		secret := action.(ktesting.CreateAction).GetObject().(*corev1.Secret)
		secret.Data = map[string][]byte{"jfsSettings": []byte(secret.StringData["jfsSettings"])}
		return false, nil, nil
	})
	stop := errors.New("captured Job")
	var jobs []*batchv1.Job
	client.PrependReactor("create", "jobs", func(action ktesting.Action) (bool, runtime.Object, error) {
		jobs = append(jobs, action.(ktesting.CreateAction).GetObject().(*batchv1.Job))
		return true, nil, stop
	})
	secrets := map[string]string{"name": "jfs"}
	require.ErrorIs(t, driver.CreateSnapshot(t.Context(), "snap", "source", secrets, nil), stop)
	target := map[string]string{"mountOptions": "subdir=/restored"}
	require.ErrorIs(t, driver.RestoreSnapshot(t.Context(), "snap", "source", "target", "copy", secrets, target), stop)
	require.Len(t, jobs, 2)
	const archive = "/mnt/jfs/.snapshots/source/snap"
	require.Equal(t, []string{"clone", "-p", "/mnt/jfs/original/data", archive}, snapshotCloneArgs(t, jobs[0]))
	require.Equal(t, []string{"clone", "-p", archive, "/mnt/jfs/restored/copy"}, snapshotCloneArgs(t, jobs[1]))
}

func TestRestoreSnapshotReusesLegacyJob(t *testing.T) {
	old := config.GlobalConfig
	t.Cleanup(func() { config.GlobalConfig = old })
	config.GlobalConfig = &config.Config{}
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "juicefs-snapshot-snap-secret", Namespace: config.Namespace}, Data: map[string][]byte{"jfsSettings": []byte(`{"VolumeId":"source"}`)}}
	c := corev1.Container{
		Command: []string{"sh", "-c", `set -ex
echo "Target Volume: target"
` + config.JfsMountPath + ` fs /mnt/jfs -o background
juicefs clone -p /mnt/jfs/.snapshots/source/snap /mnt/jfs/destination
`},
		Env: []corev1.EnvVar{{Name: "token", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: s.Name}, Key: "token"}}}},
	}
	legacy := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "juicefs-restore-snap", Namespace: config.Namespace, Labels: map[string]string{"app": "juicefs-restore", "snapshot": "snap"}}, Status: batchv1.JobStatus{Succeeded: 1}}
	legacy.Spec.Template.Spec.Containers = []corev1.Container{c}
	sourcePVC := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "source-claim", Namespace: "app"}}
	sourcePV := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "source"}, Spec: corev1.PersistentVolumeSpec{
		ClaimRef: &corev1.ObjectReference{Name: sourcePVC.Name, Namespace: sourcePVC.Namespace},
	}}
	tests := []struct {
		name, volume, destination, options string
		reuse                              bool
	}{
		{"same request", "target", "destination", "", true},
		{"source PVC options", "target", "destination", "", true},
		{"source PVC options with pair name", "target", "destination", "", true},
		{"legacy Job mounted another root", "target", "destination", "", false},
		{"old cache option", "target", "destination", "", true},
		{"Unicode", "target", "каталог", "", true},
		{"literal path", "target", "team@v1+build", "", true},
		{"colon in path", "target", "team:one", "", true},
		{"old mount order", "target", "destination", "", true},
		{"absolute", "target", "/group/one", "", true},
		{"other PVC", "other", "destination", "", false},
		{"other path", "target", "different", "", false},
		{"other mount root", "target", "destination", "subdir=/other", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			historical := legacy.DeepCopy()
			secret := s.DeepCopy()
			config.GlobalConfig = &config.Config{}
			oldCmd := &historical.Spec.Template.Spec.Containers[0].Command[2]
			switch tc.name {
			case "source PVC options", "source PVC options with pair name", "legacy Job mounted another root":
				config.GlobalConfig.MountPodPatch = []config.MountPodPatch{{
					PVCSelector:  &config.PVCSelector{MatchName: sourcePVC.Name},
					MountOptions: []string{"cache-dir=/source-cache", "debug"},
				}}
				if tc.name == "source PVC options with pair name" {
					historical.Name = builder.GenRestoreJobName("snap", tc.volume)
				}
				if tc.name == "legacy Job mounted another root" {
					*oldCmd = strings.ReplaceAll(*oldCmd, "-o background", "-o subdir=/other,background")
				}
			case "old cache option":
				*oldCmd = strings.ReplaceAll(*oldCmd, "-o background", "-o buffer-size=100,background")
			case "old mount order":
				secret.Data["jfsSettings"] = []byte(`{"VolumeId":"source","Options":["subdir=/archive","debug"]}`)
				config.GlobalConfig.MountPodPatch = []config.MountPodPatch{{MountOptions: []string{"subdir=/archive", "debug"}}}
				*oldCmd = strings.ReplaceAll(*oldCmd, "-o background", "-o subdir=/archive,debug,background")
			case "Unicode", "absolute", "literal path", "colon in path":
				*oldCmd = strings.ReplaceAll(*oldCmd, "/mnt/jfs/destination", "/mnt/jfs/"+tc.destination)
			}
			client := fake.NewSimpleClientset(secret, historical, sourcePV, sourcePVC)
			driver := &juicefs{K8sClient: &k8s.K8sClient{Interface: client}}
			stop := errors.New("new restore job")
			client.PrependReactor("create", "jobs", func(action ktesting.Action) (bool, runtime.Object, error) {
				if action.(ktesting.CreateAction).GetObject().(*batchv1.Job).Name == historical.Name {
					return false, nil, nil
				}
				return true, nil, stop
			})
			err := driver.RestoreSnapshot(t.Context(), "snap", "source", tc.volume, tc.destination, map[string]string{"name": "fs", "token": "test-token", "bucket": "test-bucket"}, map[string]string{"mountOptions": tc.options})
			if tc.name == "other PVC" || tc.name == "other path" {
				for _, action := range client.Actions() {
					if action.Matches("get", "persistentvolumes") {
						require.NotEqual(t, tc.volume, action.(ktesting.GetAction).GetName())
					}
				}
			}
			if tc.reuse {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, stop)
			}
		})
	}
}

func TestRestoreSnapshotTarget(t *testing.T) {
	old := config.GlobalConfig
	t.Cleanup(func() { config.GlobalConfig = old })
	config.GlobalConfig = &config.Config{}
	claim := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "new-claim", Namespace: "test"}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "juicefs-snapshot-snap-secret", Namespace: config.Namespace}, Data: map[string][]byte{"jfsSettings": []byte(`{"VolumeId":"source"}`)}}
	client := fake.NewSimpleClientset(claim, secret)
	var job *batchv1.Job
	stop := errors.New("captured restore Job")
	client.PrependReactor("create", "jobs", func(action ktesting.Action) (bool, runtime.Object, error) {
		job = action.(ktesting.CreateAction).GetObject().(*batchv1.Job)
		return true, nil, stop
	})
	driver := &juicefs{K8sClient: &k8s.K8sClient{Interface: client}}
	for _, tc := range []struct{ volume, options, dest string }{
		{"plain", "", "nested/target"},
		{"scoped", "ro,subdir=/my data", "my data/nested/target"},
		{"equivalent", "subdir=/z,subdir=/z/", "z/nested/target"},
		{"conflict", "subdir=/a,subdir=/z", ""},
		{"reverse-conflict", "subdir=/z,subdir=/a", ""},
	} {
		job = nil
		err := driver.RestoreSnapshot(t.Context(), "snap", "source", tc.volume, "nested/target", map[string]string{"name": "jfs"}, map[string]string{"mountOptions": tc.options})
		if tc.dest == "" {
			require.ErrorContains(t, err, "conflicting subdir")
			require.Nil(t, job)
			continue
		}
		require.ErrorIs(t, err, stop)
		require.Equal(t, []string{"clone", "-p", "/mnt/jfs/.snapshots/source/snap", "/mnt/jfs/" + tc.dest}, snapshotCloneArgs(t, job))
	}

	config.GlobalConfig.MountPodPatch = []config.MountPodPatch{{
		PVCSelector: &config.PVCSelector{MatchName: claim.Name}, MountOptions: []string{"subdir=/by-claim"},
	}}
	targetCtx := map[string]string{"csi.storage.k8s.io/pvc/name": claim.Name, "csi.storage.k8s.io/pvc/namespace": claim.Namespace}
	err := driver.RestoreSnapshot(t.Context(), "snap", "source", "new", "vol", map[string]string{"name": "jfs"}, targetCtx)
	require.ErrorIs(t, err, stop)
	require.Equal(t, "/mnt/jfs/by-claim/vol", snapshotCloneArgs(t, job)[3])
	job = nil
	err = driver.RestoreSnapshot(t.Context(), "snap", "source", "new", "vol", map[string]string{"name": "jfs"}, nil)
	require.ErrorContains(t, err, "--extra-create-metadata")
	require.Nil(t, job)

	config.GlobalConfig.MountPodPatch = []config.MountPodPatch{
		{MountOptions: []string{"debug,subdir=/archive"}},
		{PVCSelector: &config.PVCSelector{MatchName: claim.Name}, MountOptions: []string{"subdir=/archive"}},
	}
	for _, tc := range []struct{ saved, mount, dest string }{
		{`["debug,subdir=/archive"]`, "debug,subdir=/archive,background", "/mnt/jfs/vol"},
		{`[]`, "debug,background", "/mnt/jfs/archive/vol"},
	} {
		secret.Data["jfsSettings"] = []byte(`{"VolumeId":"source","Options":` + tc.saved + "}")
		_, err = client.CoreV1().Secrets(config.Namespace).Update(t.Context(), secret, metav1.UpdateOptions{})
		require.NoError(t, err)
		err = driver.RestoreSnapshot(t.Context(), "snap", "source", "new", "vol", map[string]string{"name": "fs"}, targetCtx)
		require.ErrorIs(t, err, stop)
		require.Equal(t, tc.dest, snapshotCloneArgs(t, job)[3])
		require.Equal(t, tc.mount, job.Spec.Template.Spec.Containers[0].Command[6])
	}
}

func TestRestoreSnapshotCEFilesystem(t *testing.T) {
	patch := gomonkey.ApplyFunc(config.GetJfsVolUUID, func(_ context.Context, s *config.JfsSetting) (string, error) {
		return map[string]string{"redis://target": "target-uuid", "redis://source": "source-uuid"}[s.Source], nil
	})
	t.Cleanup(patch.Reset)
	for _, tc := range []struct {
		name, savedID, sourceURL string
		allow                    bool
	}{
		{"same filesystem", "target-uuid", "redis://alias", true},
		{"different filesystem", "source-uuid", "redis://source", false},
		{"historical UUID missing", "", "redis://source", false},
		{"historical same filesystem", "", "redis://target", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := config.JfsSetting{VolumeId: "source", IsCe: true, UUID: tc.savedID, Name: "fs", Source: tc.sourceURL}
			secret := &corev1.Secret{Data: map[string][]byte{"jfsSettings": []byte(saved.String()), "metaurl": []byte(tc.sourceURL)}}
			target := &config.JfsSetting{VolumeId: "source", IsCe: true, UUID: "target-uuid"}
			_, err := snapshotArchiveRoot(t.Context(), secret, target)
			if tc.allow {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "filesystem")
			}
		})
	}
}

func TestRestoreRetryChecksDestination(t *testing.T) {
	old := config.GlobalConfig
	t.Cleanup(func() { config.GlobalConfig = old })
	config.GlobalConfig = &config.Config{}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "juicefs-snapshot-snap-secret", Namespace: config.Namespace}, Data: map[string][]byte{"jfsSettings": []byte(`{"VolumeId":"source"}`)}}
	client := fake.NewSimpleClientset(secret)
	driver := &juicefs{K8sClient: &k8s.K8sClient{Interface: client}}
	client.PrependReactor("create", "jobs", func(action ktesting.Action) (bool, runtime.Object, error) {
		obj := action.(ktesting.CreateAction).GetObject().(*batchv1.Job)
		obj.Status.Succeeded = 1
		return false, nil, nil
	})
	restore := func(target string) error {
		return driver.RestoreSnapshot(t.Context(), "snap", "source", "target", target, map[string]string{"name": "fs"}, nil)
	}
	require.NoError(t, restore("data"))
	require.NoError(t, restore("data"))
	require.ErrorContains(t, restore("updated"), "different source or destination")
}
