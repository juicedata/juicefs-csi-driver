/*
 Copyright 2026 Juicedata Inc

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

package dashboard

import (
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
)

func TestDefaultPullPolicyForImage(t *testing.T) {
	tests := []struct {
		image string
		want  corev1.PullPolicy
	}{
		{image: "", want: corev1.PullIfNotPresent},
		{image: "juicedata/mount", want: corev1.PullAlways},
		{image: "juicedata/mount:latest", want: corev1.PullAlways},
		{image: "juicedata/mount:ce-v1.2.0", want: corev1.PullIfNotPresent},
		{image: "registry:5000/juicedata/mount", want: corev1.PullAlways},
		{image: "registry:5000/juicedata/mount:latest", want: corev1.PullAlways},
		{image: "registry:5000/juicedata/mount:v1.0", want: corev1.PullIfNotPresent},
		{image: "juicedata/mount@sha256:abcdef", want: corev1.PullIfNotPresent},
		{image: "juicedata/mount:v1.0@sha256:abcdef", want: corev1.PullIfNotPresent},
		{image: "juicedata/mount:latest@sha256:abcdef", want: corev1.PullAlways},
		{image: "registry:5000/juicedata/mount:latest@sha256:abcdef", want: corev1.PullAlways},
	}
	for _, tt := range tests {
		if got := defaultPullPolicyForImage(tt.image); got != tt.want {
			t.Errorf("defaultPullPolicyForImage(%q) = %q, want %q", tt.image, got, tt.want)
		}
	}
}

func TestIsDefaultUmountLifecycle(t *testing.T) {
	defaultLC := &corev1.Lifecycle{
		PreStop: &corev1.LifecycleHandler{
			Exec: &corev1.ExecAction{
				Command: []string{"sh", "-c", "+e", "umount /jfs/pvc-123 -l; rmdir /jfs/pvc-123; exit 0"},
			},
		},
	}
	if !isDefaultUmountLifecycle(defaultLC) {
		t.Fatalf("expected default builder preStop hook to match")
	}

	customLC := &corev1.Lifecycle{
		PreStop: &corev1.LifecycleHandler{
			Exec: &corev1.ExecAction{
				Command: []string{"sh", "-c", "+e", "sleep 5; umount /jfs/pvc-123 -l; rmdir /jfs/pvc-123; exit 0"},
			},
		},
	}
	if isDefaultUmountLifecycle(customLC) {
		t.Fatalf("expected custom preStop hook with sleep not to match default boilerplate")
	}

	mismatchedPathLC := &corev1.Lifecycle{
		PreStop: &corev1.LifecycleHandler{
			Exec: &corev1.ExecAction{
				Command: []string{"sh", "-c", "+e", "umount /jfs/a -l; rmdir /jfs/b; exit 0"},
			},
		},
	}
	if isDefaultUmountLifecycle(mismatchedPathLC) {
		t.Fatalf("expected mismatched umount/rmdir paths not to match")
	}
}

func TestNormalizeVolumeDefaults(t *testing.T) {
	fsMode := corev1.PersistentVolumeFilesystem
	blockMode := corev1.PersistentVolumeBlock

	vol := corev1.Volume{
		Name: "downward",
		VolumeSource: corev1.VolumeSource{
			DownwardAPI: &corev1.DownwardAPIVolumeSource{
				Items: []corev1.DownwardAPIVolumeFile{
					{
						Path:     "labels",
						FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.labels"},
					},
				},
			},
		},
	}
	nv := normalizeVolume(vol, nil)
	if nv.DownwardAPI.Items[0].FieldRef.APIVersion != "" {
		t.Fatalf("expected downwardAPI fieldRef apiVersion to be cleared, got %q", nv.DownwardAPI.Items[0].FieldRef.APIVersion)
	}

	proj := corev1.Volume{
		Name: "projected",
		VolumeSource: corev1.VolumeSource{
			Projected: &corev1.ProjectedVolumeSource{
				Sources: []corev1.VolumeProjection{
					{
						DownwardAPI: &corev1.DownwardAPIProjection{
							Items: []corev1.DownwardAPIVolumeFile{
								{
									Path:     "name",
									FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.name"},
								},
							},
						},
					},
				},
			},
		},
	}
	np := normalizeVolume(proj, nil)
	if np.Projected.Sources[0].DownwardAPI.Items[0].FieldRef.APIVersion != "" {
		t.Fatalf("expected projected downwardAPI fieldRef apiVersion to be cleared")
	}

	ephFS := corev1.Volume{
		Name: "cachedir-0",
		VolumeSource: corev1.VolumeSource{
			Ephemeral: &corev1.EphemeralVolumeSource{
				VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
					Spec: corev1.PersistentVolumeClaimSpec{VolumeMode: &fsMode},
				},
			},
		},
	}
	if normalizeVolume(ephFS, nil).Ephemeral.VolumeClaimTemplate.Spec.VolumeMode != nil {
		t.Fatalf("expected default Filesystem volumeMode to be normalized to nil")
	}

	ephBlock := corev1.Volume{
		Name: "cachedir-1",
		VolumeSource: corev1.VolumeSource{
			Ephemeral: &corev1.EphemeralVolumeSource{
				VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{
					Spec: corev1.PersistentVolumeClaimSpec{VolumeMode: &blockMode},
				},
			},
		},
	}
	gotMode := normalizeVolume(ephBlock, nil).Ephemeral.VolumeClaimTemplate.Spec.VolumeMode
	if gotMode == nil || *gotMode != corev1.PersistentVolumeBlock {
		t.Fatalf("expected explicit Block volumeMode to be preserved")
	}
}

func TestNormalizeContainerPreservesMountSecretEnvRefsDeterministically(t *testing.T) {
	makeContainer := func(envs []corev1.EnvVar) corev1.Container {
		return corev1.Container{
			Name: common.MountContainerName,
			Env:  envs,
		}
	}
	secretEnv := func(secName, key string) corev1.EnvVar {
		return corev1.EnvVar{
			Name: key,
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: secName},
					Key:                  key,
				},
			},
		}
	}

	c1 := normalizeContainer(makeContainer([]corev1.EnvVar{
		secretEnv("juicefs-uid1-secret", "B_KEY"),
		secretEnv("juicefs-uid1-secret", "A_KEY"),
		{Name: "Z_USER", Value: "1"},
		{Name: "A_USER", Value: "2"},
	}), nil, true, "juicefs-uid1-secret", "uid1", nil)

	c2 := normalizeContainer(makeContainer([]corev1.EnvVar{
		secretEnv("juicefs-uid1-secret", "A_KEY"),
		secretEnv("juicefs-uid1-secret", "B_KEY"),
		{Name: "Z_USER", Value: "1"},
		{Name: "A_USER", Value: "2"},
	}), nil, true, "juicefs-uid1-secret", "uid1", nil)

	if !reflect.DeepEqual(c1.Env, c2.Env) {
		t.Fatalf("expected secret-backed env order to be deterministic, got %#v vs %#v", c1.Env, c2.Env)
	}
	// User env order must be preserved (Z_USER before A_USER).
	if len(c1.Env) != 4 || c1.Env[2].Name != "Z_USER" || c1.Env[3].Name != "A_USER" {
		t.Fatalf("expected user envs preserved in order after sorted secret envs, got %#v", c1.Env)
	}
	if c1.Env[0].ValueFrom.SecretKeyRef.Name != "<mount-secret>" {
		t.Fatalf("expected normalized secret ref name, got %q", c1.Env[0].ValueFrom.SecretKeyRef.Name)
	}
}

func TestBuildMountPodDiffRedactsCommandCredentials(t *testing.T) {
	makePod := func(cmd string) *corev1.Pod {
		return &corev1.Pod{
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{
					{
						Name:    common.MountContainerName,
						Image:   "juicedata/mount:ce-v1.2.0",
						Command: []string{"sh", "-c", cmd},
					},
				},
			},
		}
	}

	running := makePod("/usr/bin/juicefs auth myfs --token=${token} --secret-key2=old-secret-val\nexec /bin/mount.juicefs myfs /jfs/pvc -o cache-size=100")
	targetSame := makePod("/usr/bin/juicefs auth myfs --token=${token} --secret-key2=old-secret-val\nexec /bin/mount.juicefs myfs /jfs/pvc -o cache-size=100")
	targetChanged := makePod("/usr/bin/juicefs auth myfs --token=${token} --secret-key2=new-secret-val\nexec /bin/mount.juicefs myfs /jfs/pvc -o cache-size=100")

	respSame := buildMountPodDiff(running, targetSame, nil, nil, nil, false)
	curCmd := respSame.Current.Spec.Containers[0].Command[2]
	tgtCmd := respSame.Target.Spec.Containers[0].Command[2]
	if strings.Contains(curCmd, "old-secret-val") || strings.Contains(tgtCmd, "old-secret-val") {
		t.Fatalf("plaintext secret leaked in command: cur=%q tgt=%q", curCmd, tgtCmd)
	}
	if !strings.Contains(curCmd, "--token=${token}") {
		t.Fatalf("expected env placeholder to remain intact, got %q", curCmd)
	}
	if curCmd != tgtCmd {
		t.Fatalf("expected identical masked commands when secret unchanged, got cur=%q tgt=%q", curCmd, tgtCmd)
	}

	respChanged := buildMountPodDiff(running, targetChanged, nil, nil, nil, true)
	curCmd2 := respChanged.Current.Spec.Containers[0].Command[2]
	tgtCmd2 := respChanged.Target.Spec.Containers[0].Command[2]
	if strings.Contains(curCmd2, "old-secret-val") || strings.Contains(tgtCmd2, "new-secret-val") {
		t.Fatalf("plaintext secret leaked in changed command: cur=%q tgt=%q", curCmd2, tgtCmd2)
	}
	if curCmd2 == tgtCmd2 {
		t.Fatalf("expected masked commands to differ when credential value changed, got %q", curCmd2)
	}
}
