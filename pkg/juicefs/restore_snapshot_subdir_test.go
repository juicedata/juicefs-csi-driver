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
	"cmp"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/agiledragon/gomonkey/v2"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/juicefs/mount/builder"
	k8s "github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
)

func TestSnapshotAndRestoreDifferentSubdirs(t *testing.T) {
	old := config.GlobalConfig
	t.Cleanup(func() { config.GlobalConfig = old })
	for _, tc := range []struct {
		name, source, dest string
		patch              []config.MountPodPatch
	}{
		{"PV options", "original/data", "restored/copy", nil},
		{"per-volume patch", "groups/source/data", "groups/target/copy",
			[]config.MountPodPatch{{MountOptions: []string{"subdir=/groups/${VOLUME_ID}"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config.GlobalConfig = &config.Config{MountPodPatch: tc.patch}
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
				secret.Data = map[string][]byte{"jfsSettings": []byte(secret.StringData["jfsSettings"]), "token": []byte(secret.StringData["token"])}
				return false, nil, nil
			})
			capture := captureSnapshotJobs(client)
			secrets := map[string]string{"name": "jfs", "token": "snapshot-token", "bucket": "test-bucket"}
			create := capture.take(t, driver.CreateSnapshot(t.Context(), "snap", "source", secrets, nil))
			target := map[string]string{"mountOptions": "subdir=/restored"}
			volume := map[string]string{"name": "jfs", "initconfig": "cached"}
			restore := capture.take(t, driver.RestoreSnapshot(t.Context(), "snap", "source", "target", "copy", volume, target))
			require.Equal(t, corev1.RestartPolicyNever, create.Spec.Template.Spec.RestartPolicy)
			require.Equal(t, corev1.RestartPolicyNever, restore.Spec.Template.Spec.RestartPolicy)
			for _, vol := range restore.Spec.Template.Spec.Volumes {
				require.NotEqual(t, "init-config", vol.Name)
			}
			require.Contains(t, restore.Spec.Template.Spec.Containers[0].Command[2], "--token=${token}")
			require.NotContains(t, target, common.RestoredSubdirKey)
			const archive = "/mnt/jfs/.snapshots/source/snap"
			require.Equal(t, []string{"clone", "-p", "/mnt/jfs/" + tc.source, archive}, snapshotCloneArgs(t, create))
			require.Equal(t, []string{"clone", "-p", archive, "/mnt/jfs/" + tc.dest}, snapshotCloneArgs(t, restore))
			require.Equal(t, "background", create.Spec.Template.Spec.Containers[0].Command[5])
			require.Equal(t, "background", restore.Spec.Template.Spec.Containers[0].Command[6])
			saved, err := client.CoreV1().Secrets(config.Namespace).Get(t.Context(), "juicefs-snapshot-snap-secret", metav1.GetOptions{})
			require.NoError(t, err)
			var setting config.JfsSetting
			require.NoError(t, setting.Load(string(saved.Data["jfsSettings"])))
			require.Empty(t, setting.Options)
		})
	}
}

func TestRestoreSnapshotReusesLegacyJob(t *testing.T) {
	fastSnapshotPoll(t)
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
	sourcePatch := []config.MountPodPatch{{
		PVCSelector:  &config.PVCSelector{MatchName: sourcePVC.Name},
		MountOptions: []string{"cache-dir=/source-cache", "debug"},
	}}
	debugPatch := []config.MountPodPatch{{MountOptions: []string{"debug"}}}
	archivePatch := []config.MountPodPatch{{MountOptions: []string{"subdir=/archive", "cache-dir=/cache"}}}
	for _, tc := range []struct {
		name                                     string
		volume, destination, options             string
		patch                                    []config.MountPodPatch
		legacyOptions, legacyPath, savedSettings string
		pairName                                 bool
		wantNewJob                               bool
	}{
		{name: "same request"},
		{name: "explicit filesystem root", legacyOptions: "subdir=/,background"},
		{name: "explicit filesystem root with pair name", legacyOptions: "subdir=/,background", pairName: true},
		{name: "conflicting roots", legacyOptions: "subdir=/other,subdir=/,background", wantNewJob: true},
		{name: "source PVC options", patch: sourcePatch},
		{name: "source PVC options with pair name", patch: sourcePatch, pairName: true},
		{name: "legacy Job mounted another root", patch: sourcePatch, legacyOptions: "subdir=/other,background", wantNewJob: true},
		{name: "old cache option", legacyOptions: "buffer-size=100,background"},
		{name: "global debug", patch: debugPatch},
		{name: "global debug with pair name", patch: debugPatch, pairName: true},
		{name: "Unicode", destination: "каталог"},
		{name: "literal path", destination: "team@v1+build"},
		{name: "colon in path", destination: "team:one"},
		{name: "old mount order", patch: archivePatch, legacyOptions: "subdir=/archive,cache-dir=/cache,background",
			savedSettings: `{"VolumeId":"source","Options":["subdir=/archive","cache-dir=/cache"]}`},
		{name: "absolute", destination: "/group/one"},
		{name: "other PVC", volume: "other", wantNewJob: true},
		{name: "other path", destination: "different", legacyPath: "destination", wantNewJob: true},
		{name: "other mount root", options: "subdir=/other", wantNewJob: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			volume := cmp.Or(tc.volume, "target")
			destination := cmp.Or(tc.destination, "destination")
			historical := legacy.DeepCopy()
			secret := s.DeepCopy()
			config.GlobalConfig = &config.Config{MountPodPatch: tc.patch}
			if tc.pairName {
				historical.Name = builder.GenRestoreJobName("snap", volume)
			}
			if tc.savedSettings != "" {
				secret.Data["jfsSettings"] = []byte(tc.savedSettings)
			}
			cmd := historical.Spec.Template.Spec.Containers[0].Command
			cmd[2] = strings.NewReplacer(
				"-o background", "-o "+cmp.Or(tc.legacyOptions, "background"),
				"/mnt/jfs/destination", "/mnt/jfs/"+cmp.Or(tc.legacyPath, destination),
			).Replace(cmd[2])
			client := fake.NewSimpleClientset(secret, historical, sourcePV, sourcePVC)
			driver := &juicefs{K8sClient: &k8s.K8sClient{Interface: client}}
			stop := errors.New("new restore job")
			client.PrependReactor("create", "jobs", func(action ktesting.Action) (bool, runtime.Object, error) {
				if action.(ktesting.CreateAction).GetObject().(*batchv1.Job).Name == historical.Name {
					return false, nil, nil
				}
				return true, nil, stop
			})
			attrs := map[string]string{"mountOptions": tc.options}
			err := driver.RestoreSnapshot(t.Context(), "snap", "source", volume, destination, map[string]string{"name": "fs", "token": "test-token", "bucket": "test-bucket"}, attrs)
			if volume != "target" || (tc.legacyPath != "" && tc.legacyPath != destination) {
				for _, action := range client.Actions() {
					if action.Matches("get", "persistentvolumes") {
						require.NotEqual(t, volume, action.(ktesting.GetAction).GetName())
					}
				}
			}
			if tc.wantNewJob {
				require.ErrorIs(t, err, stop)
				require.NotContains(t, attrs, common.RestoredSubdirKey)
				return
			}
			require.NoError(t, err)
			require.Contains(t, attrs, common.RestoredSubdirKey)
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
	capture := captureSnapshotJobs(client)
	driver := &juicefs{K8sClient: &k8s.K8sClient{Interface: client}}
	for _, dir := range []string{"/.snapshots/other", "/team/../other", "/groups/${VOLUME_ID}"} {
		err := driver.RestoreSnapshot(t.Context(), "snap", "source", "bad", "copy", map[string]string{"name": "jfs"}, map[string]string{"mountOptions": "subdir=" + dir})
		require.Error(t, err)
		require.Empty(t, capture.jobs)
	}
	for _, tc := range []struct{ volume, options, dest string }{
		{"plain", "", "nested/target"},
		{"scoped", "ro,subdir=/my data", "my data/nested/target"},
		{"equivalent", "subdir=/z,subdir=/z/", "z/nested/target"},
		{"conflict", "subdir=/a,subdir=/z", ""},
		{"reverse-conflict", "subdir=/z,subdir=/a", ""},
	} {
		err := driver.RestoreSnapshot(t.Context(), "snap", "source", tc.volume, "nested/target", map[string]string{"name": "jfs"}, map[string]string{"mountOptions": tc.options})
		if tc.dest == "" {
			require.ErrorContains(t, err, "conflicting subdir")
			require.Empty(t, capture.jobs)
			continue
		}
		job := capture.take(t, err)
		require.Equal(t, []string{"clone", "-p", "/mnt/jfs/.snapshots/source/snap", "/mnt/jfs/" + tc.dest}, snapshotCloneArgs(t, job))
	}

	config.GlobalConfig.MountPodPatch = []config.MountPodPatch{{
		PVCSelector: &config.PVCSelector{MatchName: claim.Name}, MountOptions: []string{"subdir=/by-claim"},
	}}
	targetCtx := map[string]string{"csi.storage.k8s.io/pvc/name": claim.Name, "csi.storage.k8s.io/pvc/namespace": claim.Namespace}
	err := driver.RestoreSnapshot(t.Context(), "snap", "source", "new", "vol", map[string]string{"name": "jfs"}, targetCtx)
	job := capture.take(t, err)
	require.NotContains(t, targetCtx, common.RestoredSubdirKey)
	require.Equal(t, "/mnt/jfs/by-claim/vol", snapshotCloneArgs(t, job)[3])
	err = driver.RestoreSnapshot(t.Context(), "snap", "source", "new", "vol", map[string]string{"name": "jfs"}, nil)
	require.ErrorContains(t, err, "--extra-create-metadata")
	require.Empty(t, capture.jobs)

	config.GlobalConfig.MountPodPatch[0].Env = []corev1.EnvVar{{Name: "BASE_URL", Value: "https://other"}}
	err = driver.RestoreSnapshot(t.Context(), "snap", "source", "new", "vol", map[string]string{"name": "jfs"}, targetCtx)
	require.ErrorContains(t, err, "BASE_URL")
	require.Empty(t, capture.jobs)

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
		job := capture.take(t, err)
		require.Contains(t, job.Spec.Template.Spec.Containers[0].Command[2], `-o "$3"`)
		require.Equal(t, tc.dest, snapshotCloneArgs(t, job)[3])
		require.Equal(t, tc.mount, job.Spec.Template.Spec.Containers[0].Command[6])
	}
}

func TestRestoreSnapshotCEFilesystem(t *testing.T) {
	patch := gomonkey.ApplyFunc(config.GetJfsVolUUID, func(_ context.Context, s *config.JfsSetting) (string, error) {
		return map[string]string{"redis://target": "target-uuid", "redis://alias": "target-uuid", "redis://source": "source-uuid"}[s.Source], nil
	})
	t.Cleanup(patch.Reset)
	for _, tc := range []struct {
		name, savedID, sourceURL string
		allow                    bool
	}{
		{"same filesystem", "target-uuid", "redis://alias", true},
		{"different filesystem", "source-uuid", "redis://source", false},
		{"old address now belongs to another filesystem", "target-uuid", "redis://source", false},
		{"old address unavailable", "target-uuid", "redis://missing", false},
		{"historical UUID missing", "", "redis://source", false},
		{"historical same filesystem", "", "redis://target", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := config.JfsSetting{VolumeId: "source", IsCe: true, UUID: tc.savedID, Name: "fs", Source: tc.sourceURL}
			secret := &corev1.Secret{Data: map[string][]byte{"jfsSettings": []byte(saved.String()), "metaurl": []byte(tc.sourceURL)}}
			target := &config.JfsSetting{VolumeId: "source", IsCe: true, UUID: "target-uuid"}
			_, err := loadSnapshotSettings(t.Context(), secret, target)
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
	driver, client := newTestJuicefsForRestore(t)
	client.PrependReactor("create", "jobs", func(action ktesting.Action) (bool, runtime.Object, error) {
		obj := action.(ktesting.CreateAction).GetObject().(*batchv1.Job)
		obj.Status.Succeeded = 1
		return false, nil, nil
	})
	restore := func(target string) error {
		return driver.RestoreSnapshot(t.Context(), testSnapshotID, testSourceVol, "target", target, map[string]string{"name": "fs"}, nil)
	}
	require.NoError(t, restore("data"))
	require.NoError(t, restore("data"))
	require.ErrorContains(t, restore("updated"), "different source or destination")
}

func TestSnapshotSourceNodeSecret(t *testing.T) {
	patch := gomonkey.ApplyFunc(config.GetJfsVolUUID, func(_ context.Context, s *config.JfsSetting) (string, error) { return s.Source, nil })
	t.Cleanup(patch.Reset)
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv"}}
	pv.Spec.CSI = &corev1.CSIPersistentVolumeSource{Driver: config.DriverName, VolumeHandle: "volume", VolumeAttributes: map[string]string{"subPath": "data"}, NodePublishSecretRef: &corev1.SecretReference{Name: "node", Namespace: "app"}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "node", Namespace: "app"}, Data: map[string][]byte{"name": []byte("fs"), "metaurl": []byte("source")}}
	driver := &juicefs{K8sClient: &k8s.K8sClient{Interface: fake.NewSimpleClientset(pv, secret)}}
	job := &config.JfsSetting{IsCe: true, VolumeId: "volume", UUID: "redis://other"}
	_, err := driver.snapshotSourcePath(t.Context(), job)
	require.ErrorContains(t, err, "filesystem")
	job.UUID = "redis://source"
	root, err := driver.snapshotSourcePath(t.Context(), job)
	require.NoError(t, err)
	require.Equal(t, "/data", root)
}

func TestCreateSnapshotReusesLegacyJob(t *testing.T) {
	driver, client := newTestJuicefsForRestore(t)
	ctx := t.Context()
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: testSourceVol}}
	pv.Spec.CSI = &corev1.CSIPersistentVolumeSource{Driver: config.DriverName, VolumeHandle: testSourceVol, VolumeAttributes: map[string]string{"subPath": testSourceVol}}
	_, err := client.CoreV1().PersistentVolumes().Create(ctx, pv, metav1.CreateOptions{})
	require.NoError(t, err)
	name := "juicefs-snapshot-" + testSnapshotID
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: config.Namespace, Labels: map[string]string{"app": "juicefs-snapshot", "snapshot": testSnapshotID}}}
	completeJob(job)
	job.Spec.Template.Spec.Containers = []corev1.Container{{
		Command: []string{"sh", "-c", config.JfsMountPath + " fs /mnt/jfs -o background\njuicefs clone -p /mnt/jfs/" + testSourceVol + " /mnt/jfs/.snapshots/" + testSourceVol + "/" + testSnapshotID},
		Env:     []corev1.EnvVar{{Name: "token", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: name + "-secret"}, Key: "token"}}}},
	}}
	jobs := client.BatchV1().Jobs(config.Namespace)
	_, err = jobs.Create(ctx, job, metav1.CreateOptions{})
	require.NoError(t, err)
	retry := func() error {
		return driver.CreateSnapshot(ctx, testSnapshotID, testSourceVol, map[string]string{"name": "fs"}, nil)
	}
	require.NoError(t, retry())
	cmd := job.Spec.Template.Spec.Containers[0].Command
	cmd[2] = strings.Replace(cmd[2], "-o background", "-o subdir=/other,background", 1)
	_, err = jobs.Update(ctx, job, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.ErrorContains(t, retry(), "different source")
}

func TestSnapshotRetryAndDelete(t *testing.T) {
	old := config.GlobalConfig
	t.Cleanup(func() { config.GlobalConfig = old })
	config.GlobalConfig = &config.Config{MountPodPatch: []config.MountPodPatch{{MountOptions: []string{"subdir=/team data"}}}}
	driver, client := newTestJuicefsForRestore(t)
	ctx := t.Context()
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "source"}}
	pv.Spec.CSI = &corev1.CSIPersistentVolumeSource{Driver: config.DriverName, VolumeHandle: "source", VolumeAttributes: map[string]string{"subPath": "data"}}
	_, err := client.CoreV1().PersistentVolumes().Create(ctx, pv, metav1.CreateOptions{})
	require.NoError(t, err)
	client.PrependReactor("create", "secrets", func(a ktesting.Action) (bool, runtime.Object, error) {
		obj := a.(ktesting.CreateAction).GetObject().(*corev1.Secret)
		obj.UID = "snapshot-secret"
		obj.Data = map[string][]byte{"jfsSettings": []byte(obj.StringData["jfsSettings"])}
		return false, nil, nil
	})
	client.PrependReactor("create", "jobs", func(a ktesting.Action) (bool, runtime.Object, error) {
		completeJob(a.(ktesting.CreateAction).GetObject().(*batchv1.Job))
		return false, nil, nil
	})
	creds := map[string]string{"name": "jfs"}
	create := func() error { return driver.CreateSnapshot(ctx, "retry", "source", creds, nil) }
	require.NoError(t, create())
	require.NoError(t, create())
	pv.Spec.CSI.VolumeAttributes["subPath"] = "changed"
	_, err = client.CoreV1().PersistentVolumes().Update(ctx, pv, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.ErrorContains(t, create(), "snapshot secret has a different source directory")
	jobs := client.BatchV1().Jobs(config.Namespace)
	existing, err := jobs.Get(ctx, "juicefs-snapshot-retry", metav1.GetOptions{})
	require.NoError(t, err)
	pv.Spec.CSI.VolumeAttributes["subPath"] = "data"
	_, err = client.CoreV1().PersistentVolumes().Update(ctx, pv, metav1.UpdateOptions{})
	require.NoError(t, err)
	existing.Annotations = nil
	existing.Spec.Template.Spec.Containers[0].Command = []string{"sh", "-c", "juicefs clone -p /mnt/jfs/old /mnt/jfs/.snapshots/source/retry"}
	_, err = jobs.Update(ctx, existing, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.ErrorContains(t, create(), "different source")
	config.GlobalConfig = &config.Config{MountPodPatch: []config.MountPodPatch{{MountOptions: []string{"subdir=/other"}}}}
	require.ErrorContains(t, driver.DeleteSnapshot(ctx, "retry", "source", map[string]string{"name": "other"}), "filesystem")
	stale := existing.DeepCopy()
	stale.Name = "juicefs-delete-retry"
	previous := operationID("delete", "snapshot-secret", "jfs", "retry", "source", "/")
	for _, annotations := range []map[string]string{nil, {"juicefs.com/snapshot-operation": previous}} {
		stale.Annotations = annotations
		_, err = jobs.Create(ctx, stale, metav1.CreateOptions{})
		require.NoError(t, err)
		require.ErrorContains(t, driver.DeleteSnapshot(ctx, "retry", "source", creds), "different source or destination")
		_, err = client.CoreV1().Secrets(config.Namespace).Get(ctx, "juicefs-snapshot-retry-secret", metav1.GetOptions{})
		require.NoError(t, err)
		require.NoError(t, jobs.Delete(ctx, stale.Name, metav1.DeleteOptions{}))
	}
	require.NoError(t, driver.DeleteSnapshot(ctx, "retry", "source", creds))
	job, err := jobs.Get(ctx, "juicefs-delete-retry", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, corev1.RestartPolicyNever, job.Spec.Template.Spec.RestartPolicy)
	cmd := job.Spec.Template.Spec.Containers[0].Command
	require.Equal(t, "background", cmd[5])
	require.NotContains(t, cmd[2], "/other")
	require.Equal(t, "/mnt/jfs/.snapshots/source/retry", cmd[4])
	require.NoError(t, driver.DeleteSnapshot(ctx, "retry", "source", nil))
}

func TestRestoredVolumeLabelChange(t *testing.T) {
	old := config.GlobalConfig
	t.Cleanup(func() { config.GlobalConfig = old })
	config.GlobalConfig = &config.Config{MountPodPatch: []config.MountPodPatch{{PVCSelector: &config.PVCSelector{LabelSelector: metav1.LabelSelector{MatchLabels: map[string]string{"team": "one"}}}, MountOptions: []string{"subdir=/team"}}}}
	driver, c := newTestJuicefsForRestore(t)
	ctx := t.Context()
	claim := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "new", Namespace: "test", Labels: map[string]string{"team": "one"}}}
	_, err := c.CoreV1().PersistentVolumeClaims("test").Create(ctx, claim, metav1.CreateOptions{})
	require.NoError(t, err)
	c.PrependReactor("create", "jobs", func(a ktesting.Action) (bool, runtime.Object, error) {
		completeJob(a.(ktesting.CreateAction).GetObject().(*batchv1.Job))
		return false, nil, nil
	})
	attrs := map[string]string{common.PVCNameKey: "new", common.PVCNamespaceKey: "test", "subPath": "data"}
	require.NoError(t, driver.RestoreSnapshot(ctx, testSnapshotID, testSourceVol, "target", "data", map[string]string{"name": "fs"}, attrs))
	require.Equal(t, "/team", attrs[common.RestoredSubdirKey])
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "target"}}
	pv.Spec.CSI = &corev1.CSIPersistentVolumeSource{VolumeHandle: "target", VolumeAttributes: attrs}
	pv.Spec.ClaimRef = &corev1.ObjectReference{Name: claim.Name, Namespace: claim.Namespace}
	_, err = c.CoreV1().PersistentVolumes().Create(ctx, pv, metav1.CreateOptions{})
	require.NoError(t, err)
	parse := func() *config.JfsSetting {
		setting, err := driver.Settings(ctx, "target", "target", "", map[string]string{"name": "fs"}, attrs, nil)
		require.NoError(t, err)
		return setting
	}
	require.NoError(t, parse().CheckRestoredSubdir(attrs))
	pod := snapshotMountPod("target", "target", "/team/data")
	cust := &corev1.Secret{Data: map[string][]byte{"name": []byte("fs")}}
	recovered, err := config.RevertSettingWithNode(pod, claim, pv, nil, cust, nil)
	require.NoError(t, err)
	require.NoError(t, recovered.ReNewWithMountPath(pod, claim, pv, cust, "/mnt"))
	renewed, _, err := builder.BuildMountPodUpgrade(pod, recovered, "")
	require.NoError(t, err)
	require.Contains(t, util.GetMountOptionsOfPod(renewed), "subdir=/team/data")
	claim.Annotations = map[string]string{common.RestoredSubdirKey: ""}
	oldUnsafe := config.AllowUnsafePVCMountPodAnnotations
	config.AllowUnsafePVCMountPodAnnotations = true
	t.Cleanup(func() { config.AllowUnsafePVCMountPodAnnotations = oldUnsafe })
	require.False(t, strings.HasPrefix(common.RestoredSubdirKey, "juicefs"))
	claim.Labels = nil
	_, err = c.CoreV1().PersistentVolumeClaims("test").Update(ctx, claim, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.ErrorContains(t, parse().CheckRestoredSubdir(attrs), "restored volume directory")
	require.NoError(t, c.CoreV1().PersistentVolumeClaims("test").Delete(ctx, claim.Name, metav1.DeleteOptions{}))
	setting := parse()
	require.ErrorContains(t, setting.ReNewWithMountPath(&corev1.Pod{}, setting.PVC, pv, nil, "/mnt"), "restored volume directory")
	job := builder.NewJobBuilder(setting, 0).NewJobForDeleteVolume()
	require.Equal(t, corev1.RestartPolicyOnFailure, job.Spec.Template.Spec.RestartPolicy)
	cmd := job.Spec.Template.Spec.Containers[0].Command
	require.Equal(t, "/mnt/jfs/data", cmd[4])
	require.Equal(t, "subdir=/team,background", cmd[5])
}

func TestSnapshotEEConsole(t *testing.T) {
	setting := &config.JfsSetting{VolumeId: "v", UUID: "fs", Name: "fs", Envs: map[string]string{"BASE_URL": "https://a"}}
	secret := &corev1.Secret{Data: map[string][]byte{"jfsSettings": []byte(setting.String()), "BASE_URL": []byte("https://a")}}
	_, err := loadSnapshotSettings(t.Context(), secret, setting)
	require.NoError(t, err)
	setting.Envs["BASE_URL"] = "https://b"
	_, err = loadSnapshotSettings(t.Context(), secret, setting)
	require.ErrorContains(t, err, "filesystem")
}

func TestRestoreOutsideSnapshotMount(t *testing.T) {
	old := config.GlobalConfig
	t.Cleanup(func() { config.GlobalConfig = old })
	config.GlobalConfig = &config.Config{MountPodPatch: []config.MountPodPatch{{MountOptions: []string{"subdir=/groups/${VOLUME_ID}"}}}}
	driver, c := newTestJuicefsForRestore(t)
	ctx := t.Context()
	ss := c.CoreV1().Secrets(config.Namespace)
	secret, err := ss.Get(ctx, "juicefs-snapshot-"+testSnapshotID+"-secret", metav1.GetOptions{})
	require.NoError(t, err)
	source := &config.JfsSetting{VolumeId: testSourceVol, Options: config.GlobalConfig.MountPodPatch[0].MountOptions}
	secret.Data["jfsSettings"] = []byte(source.String())
	_, err = ss.Update(ctx, secret, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.ErrorContains(t, restoreTo(ctx, driver, "target"), "outside the snapshot Job mount")
	for _, act := range c.Actions() {
		require.False(t, act.Matches("create", "jobs"))
	}
	config.GlobalConfig = &config.Config{}
	capture := captureSnapshotJobs(c)
	job := capture.take(t, driver.DeleteSnapshot(ctx, testSnapshotID, testSourceVol, map[string]string{"name": "test-fs"}))
	require.Equal(t, "subdir=/groups/"+testSourceVol+",background", job.Spec.Template.Spec.Containers[0].Command[5])
}

func TestSnapshotArchiveIDs(t *testing.T) {
	driver, client := newTestJuicefsForRestore(t)
	capture := captureSnapshotJobs(client)
	ctx := t.Context()
	secrets := map[string]string{"name": "jfs"}
	for _, id := range []string{"", "/", ".", "..", "a/../b"} {
		require.ErrorContains(t, driver.CreateSnapshot(ctx, id, "source", secrets, nil), "invalid snapshot")
		require.ErrorContains(t, driver.RestoreSnapshot(ctx, testSnapshotID, id, "target", "copy", secrets, nil), "invalid snapshot")
		require.ErrorContains(t, driver.DeleteSnapshot(ctx, testSnapshotID, id, secrets), "invalid snapshot")
	}
	require.Empty(t, capture.jobs)
	const source = "team/data"
	old := config.GlobalConfig
	t.Cleanup(func() { config.GlobalConfig = old })
	config.GlobalConfig = &config.Config{MountPodPatch: []config.MountPodPatch{{HostnameKey: "podname"}}}
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "static-pv"}}
	pv.Spec.CSI = &corev1.CSIPersistentVolumeSource{Driver: config.DriverName, VolumeHandle: source, VolumeAttributes: map[string]string{"subPath": source}}
	_, err := client.CoreV1().PersistentVolumes().Create(ctx, pv, metav1.CreateOptions{})
	require.NoError(t, err)
	create := capture.take(t, driver.CreateSnapshot(ctx, "snap", source, secrets, nil))
	require.Equal(t, []string{"clone", "-p", "/mnt/jfs/team/data", "/mnt/jfs/.snapshots/team/data/snap"}, snapshotCloneArgs(t, create))
	require.ErrorContains(t, driver.DeleteSnapshot(ctx, testSnapshotID, source, secrets), "different source")
	require.ErrorContains(t, driver.CreateSnapshot(ctx, "a/b", "source", secrets, nil), "invalid snapshot")
	ss := client.CoreV1().Secrets(config.Namespace)
	saved, err := ss.Get(ctx, "juicefs-snapshot-"+testSnapshotID+"-secret", metav1.GetOptions{})
	require.NoError(t, err)
	const legacy = "/" + source
	saved.Data["jfsSettings"] = []byte((&config.JfsSetting{VolumeId: legacy}).String())
	_, err = ss.Update(ctx, saved, metav1.UpdateOptions{})
	require.NoError(t, err)
	archive := "/mnt/jfs/.snapshots/" + source + "/" + testSnapshotID
	restore := capture.take(t, driver.RestoreSnapshot(ctx, testSnapshotID, legacy, "target", "copy", secrets, nil))
	require.Equal(t, archive, snapshotCloneArgs(t, restore)[2])
	remove := capture.take(t, driver.DeleteSnapshot(ctx, testSnapshotID, legacy, secrets))
	require.Equal(t, archive, remove.Spec.Template.Spec.Containers[0].Command[4])
}

func TestDeleteSnapshotRetriesFailedJob(t *testing.T) {
	driver, client := newTestJuicefsForRestore(t)
	ctx := t.Context()
	secrets := client.CoreV1().Secrets(config.Namespace)
	const name = "juicefs-snapshot-" + testSnapshotID + "-secret"
	attempts := 0
	client.PrependReactor("create", "jobs", func(a ktesting.Action) (bool, runtime.Object, error) {
		job := a.(ktesting.CreateAction).GetObject().(*batchv1.Job)
		attempts++
		if attempts == 1 {
			job.UID = "failed-delete"
			failJob(job)
		} else {
			completeJob(job)
		}
		return false, nil, nil
	})
	client.PrependReactor("delete", "jobs", func(a ktesting.Action) (bool, runtime.Object, error) {
		pre := a.(ktesting.DeleteAction).GetDeleteOptions().Preconditions
		require.NotNil(t, pre)
		require.NotNil(t, pre.UID)
		require.Equal(t, "failed-delete", string(*pre.UID))
		return false, nil, nil
	})
	remove := func() error {
		return driver.DeleteSnapshot(ctx, testSnapshotID, testSourceVol, map[string]string{"name": "jfs"})
	}
	terminated := &corev1.ContainerStateTerminated{Message: builder.SnapshotRootMountError + "\n"}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "juicefs-delete-" + testSnapshotID, UID: "failed-delete"}}
	_, err := client.CoreV1().Pods(config.Namespace).Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "failed", Labels: map[string]string{"job": job.Name},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(job, batchv1.SchemeGroupVersion.WithKind("Job"))}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "jfs"}}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name: "jfs", State: corev1.ContainerState{Terminated: terminated},
		}}},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	require.ErrorContains(t, remove(), builder.SnapshotRootMountError)
	_, err = secrets.Get(ctx, name, metav1.GetOptions{})
	require.NoError(t, err)
	require.NoError(t, remove())
	require.Equal(t, 2, attempts)
	_, err = secrets.Get(ctx, name, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
}
