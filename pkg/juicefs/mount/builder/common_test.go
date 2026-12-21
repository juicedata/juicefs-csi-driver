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

package builder

import (
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
)

func TestGenMetadata(t *testing.T) {
	tests := []struct {
		name            string
		jfsSetting      *config.JfsSetting
		wantLabels      map[string]string
		wantAnnotations map[string]string
	}{
		{
			name: "test-delete-delay",
			jfsSetting: &config.JfsSetting{
				DeletedDelay: "10s",
				CleanCache:   true,
				Attr: &config.PodAttr{
					Labels: map[string]string{
						"label1": "value1",
					},
					Annotations: map[string]string{
						"annotation1": "value1",
					},
				},
				UUID:        "uuid1",
				UniqueId:    "unique1",
				HashVal:     "hash1",
				UpgradeUUID: "hash1",
			},
			wantLabels: map[string]string{
				"label1":                      "value1",
				common.PodTypeKey:             common.PodTypeValue,
				common.PodUniqueIdLabelKey:    "unique1",
				common.PodJuiceHashLabelKey:   "hash1",
				common.PodUpgradeUUIDLabelKey: "hash1",
			},
			wantAnnotations: map[string]string{
				"annotation1":             "value1",
				common.DeleteDelayTimeKey: "10s",
				common.CleanCache:         "true",
				common.JuiceFSUUID:        "uuid1",
				common.UniqueId:           "unique1",
			},
		},
		{
			name: "test-overwrite-inter-should-not-overwrite",
			jfsSetting: &config.JfsSetting{
				Attr: &config.PodAttr{
					Annotations: map[string]string{
						common.JuiceFSUUID: "uuid4",
					},
				},
				UUID:        "uuid3",
				UniqueId:    "unique3",
				HashVal:     "hash1",
				UpgradeUUID: "hash1",
			},
			wantLabels: map[string]string{
				common.PodTypeKey:             common.PodTypeValue,
				common.PodUniqueIdLabelKey:    "unique3",
				common.PodJuiceHashLabelKey:   "hash1",
				common.PodUpgradeUUIDLabelKey: "hash1",
			},
			wantAnnotations: map[string]string{
				common.JuiceFSUUID: "uuid3",
				common.UniqueId:    "unique3",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotLabels, gotAnnotations := GenMetadata(tt.jfsSetting)
			if !reflect.DeepEqual(gotLabels, tt.wantLabels) {
				t.Errorf("GenMetadata() gotLabels = %v, want %v", gotLabels, tt.wantLabels)
			}
			if !reflect.DeepEqual(gotAnnotations, tt.wantAnnotations) {
				t.Errorf("GenMetadata() gotAnnotations = %v, want %v", gotAnnotations, tt.wantAnnotations)
			}
		})
	}
}

func TestGenInitCommand(t *testing.T) {
	tests := []struct {
		name        string
		baseBuilder *BaseBuilder
		want        string
	}{
		{
			name: "test-format-cmd-only",
			baseBuilder: &BaseBuilder{
				jfsSetting: &config.JfsSetting{
					FormatCmd: "juicefs format",
					IsCe:      true,
				},
			},
			want: "juicefs format",
		},
		{
			name: "test-format-cmd-with-rsa-key-ce",
			baseBuilder: &BaseBuilder{
				jfsSetting: &config.JfsSetting{
					FormatCmd:     "juicefs format",
					EncryptRsaKey: "key-data",
					IsCe:          true,
				},
			},
			want: "juicefs format --encrypt-rsa-key=/root/.rsa/rsa-key.pem",
		},
		{
			name: "test-format-cmd-with-rsa-key-ee-ignored",
			baseBuilder: &BaseBuilder{
				jfsSetting: &config.JfsSetting{
					FormatCmd:     "juicefs format",
					EncryptRsaKey: "key-data",
					IsCe:          false,
				},
			},
			want: "juicefs format",
		},
		{
			name: "test-init-config",
			baseBuilder: &BaseBuilder{
				jfsSetting: &config.JfsSetting{
					FormatCmd:      "juicefs format",
					InitConfig:     "config-data",
					Name:           "test-vol",
					ClientConfPath: "/etc/juicefs/test-vol.conf",
					IsCe:           false,
				},
			},
			want: "cp /etc/juicefs/test-vol.conf /etc/juicefs/test-vol.conf",
		},
		{
			name: "test-acl-config-ee",
			baseBuilder: &BaseBuilder{
				jfsSetting: &config.JfsSetting{
					IsCe: false,
					Configs: map[string]string{
						"acl-secret": "/root/.acl",
					},
					Name:           "test-vol",
					InitConfig:     "asd",
					ClientConfPath: "/root/.juicefs/test-vol.conf",
				},
			},
			want: "cp /etc/juicefs/test-vol.conf /root/.juicefs/test-vol.conf && ln -sf /root/.acl/group /etc/group && ln -sf /root/.acl/passwd /etc/passwd",
		},
		{
			name: "test-acl-config-ignored-ce",
			baseBuilder: &BaseBuilder{
				jfsSetting: &config.JfsSetting{
					FormatCmd: "juicefs format",
					IsCe:      true,
					Configs: map[string]string{
						"acl-secret": "/root/.acl",
					},
				},
			},
			want: "juicefs format",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.baseBuilder.genInitCommand()
			if got != tt.want {
				t.Errorf("genInitCommand() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMountOptionArgument(t *testing.T) {
	for _, ce := range []bool{false, true} {
		r := BaseBuilder{jfsSetting: &config.JfsSetting{IsCe: ce, Source: "fs", MountPath: "/mnt", Attr: &config.PodAttr{}, Options: []string{"subdir=/team data"}, SubPath: "my volume"}}
		require.Equal(t, "/team data/my volume", r.jfsSetting.QuotaPath())
		cmd := r.genMountCommand()
		_, args, ok := strings.Cut(cmd, " -o ")
		require.True(t, ok)
		raw, err := exec.Command("sh", "-c", "printf '%s\\n' "+args).Output()
		require.NoError(t, err)
		require.Equal(t, 1, strings.Count(string(raw), "\n"))
		parsed := util.GetMountOptionsOfContainer(&corev1.Container{Command: []string{"sh", "-c", cmd}})
		require.Contains(t, parsed, "subdir=/team data/my volume")
		require.Equal(t, strings.TrimSuffix(string(raw), "\n"), strings.Join(parsed, ","))
	}
}

func TestDeleteVolumeArguments(t *testing.T) {
	for _, ce := range []bool{false, true} {
		setting := &config.JfsSetting{IsCe: ce, VolumeId: "v", UniqueId: "v", Name: "fs", Source: "fs", Attr: &config.PodAttr{}, Options: []string{"subdir=/team $one"}, SubPath: "my volume"}
		job := NewJobBuilder(setting, 0).NewJobForDeleteVolume()
		cmd := job.Spec.Template.Spec.Containers[0].Command
		require.Len(t, cmd, 7)
		require.Contains(t, cmd[2], `-o "$2"`)
		require.Contains(t, cmd[2], `rmr "$1"`)
		opts, cli := "subdir=/team $$one", config.CeCliPath
		if !ce {
			opts, cli = opts+",background", config.CliPath
		}
		require.Equal(t, []string{"delete", "/mnt/jfs/my volume", opts, cli}, cmd[3:])
	}
}

func TestMountPostStartArguments(t *testing.T) {
	for _, tc := range []struct {
		edition      string
		capacity     int64
		wantCapacity string
	}{{"ce", 0, ""}, {"ee", 128, "128"}} {
		t.Run(tc.edition, func(t *testing.T) {
			setting := &config.JfsSetting{IsCe: tc.edition == "ce", Name: "fs", MountPath: "/mnt", Options: []string{"subdir=/team data"}, SubPath: "a user's volume"}
			r := BaseBuilder{jfsSetting: setting, capacity: tc.capacity}
			stop := &corev1.LifecycleHandler{}
			c := corev1.Container{Lifecycle: &corev1.Lifecycle{PreStop: stop}}
			r.setMountPostStart(&c)
			require.Same(t, stop, c.Lifecycle.PreStop)
			cmd := c.Lifecycle.PostStart.Exec.Command
			require.Equal(t, []string{"bash", "-c"}, cmd[:2])
			env, _, ok := strings.Cut(cmd[2], checkMountScriptPath)
			require.True(t, ok)
			out, err := exec.Command("bash", "-c", env+"printenv subpath name capacity community quotaPath").Output()
			require.NoError(t, err)
			require.Equal(t, []string{setting.SubPath, "fs", tc.wantCapacity, tc.edition, "/team data/a user's volume"}, strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"))
		})
	}
}

func TestJobMountCommandOptions(t *testing.T) {
	for _, tc := range []struct {
		ce   bool
		want string
	}{
		{true, ""},
		{false, "rsa-key=/root/.rsa/rsa-key.pem,background"},
	} {
		setting := &config.JfsSetting{IsCe: tc.ce, EncryptRsaKey: "key", Options: []string{"ro,subdir=/a", "subdir=/", "idmapped"}}
		b := NewSnapshotJobBuilder(setting, "/")
		cmd, opts := b.jobMountCommand(b.snapshotOptions(), 2)
		require.Equal(t, tc.want, opts)
		require.Equal(t, tc.want != "", strings.Contains(cmd, " -o "))
		_, args, ok := strings.Cut(cmd, " ")
		require.True(t, ok)
		termination := t.TempDir() + "/termination"
		args = strings.ReplaceAll(args, corev1.TerminationMessagePathDefault, termination)
		out, err := exec.CommandContext(t.Context(), "sh", "-c", "false "+args+"\necho continued").CombinedOutput()
		require.Error(t, err)
		require.Equal(t, "Failed to mount the JuiceFS filesystem root\n", string(out))
		message, err := os.ReadFile(termination)
		require.NoError(t, err)
		require.Equal(t, out, message)
	}
}
