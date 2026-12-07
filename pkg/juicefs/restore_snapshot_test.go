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
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	k8s "github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
)

func restoreCloneArgs(t *testing.T, job *batchv1.Job) []string {
	t.Helper()
	cmd := job.Spec.Template.Spec.Containers[0].Command
	for _, line := range strings.Split(cmd[2], "\n") {
		if strings.HasPrefix(line, "juicefs clone ") {
			probe := `juicefs() { printf '%s\n' "$@"; }; ` + line
			out, err := exec.Command("sh", append([]string{"-c", probe}, cmd[3:]...)...).Output()
			require.NoError(t, err)
			return strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		}
	}
	t.Fatal("snapshot Job has no clone command")
	return nil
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
	tests := []struct {
		name, volume, destination, options string
		reuse                              bool
	}{
		{"same request", "target", "destination", "", true},
		{"old cache option", "target", "destination", "", true},
		{"Unicode", "target", "каталог", "", true},
		{"absolute", "target", "/group/one", "", true},
		{"other PVC", "other", "destination", "", false},
		{"other path", "target", "different", "", false},
		{"other mount root", "target", "destination", "subdir=/other", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			historical := legacy.DeepCopy()
			oldCmd := &historical.Spec.Template.Spec.Containers[0].Command[2]
			switch tc.name {
			case "old cache option":
				*oldCmd = strings.ReplaceAll(*oldCmd, "-o background", "-o buffer-size=100,background")
			case "Unicode", "absolute":
				*oldCmd = strings.ReplaceAll(*oldCmd, "/mnt/jfs/destination", "/mnt/jfs/"+tc.destination)
			}
			client := fake.NewSimpleClientset(s.DeepCopy(), historical)
			driver := &juicefs{K8sClient: &k8s.K8sClient{Interface: client}}
			stop := errors.New("new restore job")
			client.PrependReactor("create", "jobs", func(ktesting.Action) (bool, runtime.Object, error) { return true, nil, stop })
			err := driver.RestoreSnapshot(t.Context(), "snap", "source", tc.volume, tc.destination, map[string]string{"name": "fs", "token": "test-token", "bucket": "test-bucket"}, map[string]string{"mountOptions": tc.options})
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
	names := make(map[string]string)
	for _, tc := range []struct{ volume, options, dest string }{
		{"plain", "", "nested/target"},
		{"scoped", "ro,subdir=/my data", "my data/nested/target"},
		{"plain", "", "nested/target"},
	} {
		err := driver.RestoreSnapshot(t.Context(), "snap", "source", tc.volume, "nested/target", map[string]string{"name": "jfs"}, map[string]string{"mountOptions": tc.options})
		require.ErrorIs(t, err, stop)
		require.Equal(t, []string{"clone", "-p", "/mnt/jfs/.snapshots/source/snap", "/mnt/jfs/" + tc.dest}, restoreCloneArgs(t, job))
		if prev, ok := names[tc.volume]; ok {
			require.Equal(t, prev, job.Name)
		}
		names[tc.volume] = job.Name
	}
	require.NotEqual(t, names["plain"], names["scoped"])

	config.GlobalConfig.MountPodPatch = []config.MountPodPatch{{
		PVCSelector: &config.PVCSelector{MatchName: claim.Name}, MountOptions: []string{"subdir=/by-claim"},
	}}
	err := driver.RestoreSnapshot(t.Context(), "snap", "source", "new", "vol", map[string]string{"name": "jfs"}, map[string]string{
		"csi.storage.k8s.io/pvc/name": claim.Name, "csi.storage.k8s.io/pvc/namespace": claim.Namespace,
	})
	require.ErrorIs(t, err, stop)
	require.Equal(t, "/mnt/jfs/by-claim/vol", restoreCloneArgs(t, job)[3])
	job = nil
	err = driver.RestoreSnapshot(t.Context(), "snap", "source", "new", "vol", map[string]string{"name": "jfs"}, nil)
	require.ErrorContains(t, err, "--extra-create-metadata")
	require.Nil(t, job)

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
