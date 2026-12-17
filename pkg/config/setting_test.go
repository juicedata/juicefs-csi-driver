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

package config

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/klog/v2"

	"github.com/stretchr/testify/assert"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
)

var (
	podLimit = map[corev1.ResourceName]resource.Quantity{
		corev1.ResourceCPU:    resource.MustParse("1"),
		corev1.ResourceMemory: resource.MustParse("2G"),
	}
	podRequest = map[corev1.ResourceName]resource.Quantity{
		corev1.ResourceCPU:    resource.MustParse("3"),
		corev1.ResourceMemory: resource.MustParse("4G"),
	}
	testResources = corev1.ResourceRequirements{
		Limits:   podLimit,
		Requests: podRequest,
	}
)

func quantityPtr(q resource.Quantity) *resource.Quantity { return &q }
func strPtr(s string) *string                            { return &s }

func TestParseSecret(t *testing.T) {
	s := map[string]string{
		"GOOGLE_APPLICATION_CREDENTIALS": "/root/.config/gcloud/application_default_credentials.json",
		"a":                              "b",
		"c":                              "d",
	}
	defaultResource := corev1.ResourceRequirements{
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(common.DefaultMountPodCpuLimit),
			corev1.ResourceMemory: resource.MustParse(common.DefaultMountPodMemLimit),
		},
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(common.DefaultMountPodCpuRequest),
			corev1.ResourceMemory: resource.MustParse(common.DefaultMountPodMemRequest),
		},
	}

	type args struct {
		secrets  map[string]string
		volCtx   map[string]string
		options  []string
		volumeId string
		uniqueId string
		uuid     string
		patch    *MountPodPatch
	}
	tests := []struct {
		name    string
		args    args
		want    *JfsSetting
		wantErr bool
	}{
		{
			name:    "test-nil",
			args:    args{},
			want:    &JfsSetting{Options: []string{}},
			wantErr: false,
		},
		{
			name:    "test-no-name",
			args:    args{secrets: map[string]string{}},
			want:    nil,
			wantErr: true,
		},
		{
			name: "test-env",
			args: args{
				secrets:  map[string]string{"name": "test", "envs": "{GOOGLE_APPLICATION_CREDENTIALS: \"/root/.config/gcloud/application_default_credentials.json\", a: b, c: d}"},
				uniqueId: "test",
			},
			want: &JfsSetting{
				Name:           "test",
				UsePod:         true,
				Source:         "test",
				UniqueId:       "test",
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				CacheDirs:      []string{"/var/jfsCache"},
				UUID:           "test",
				SecretName:     "juicefs-test-secret",
				Envs:           s,
				Configs:        map[string]string{},
				Options:        []string{},
				Attr: &PodAttr{
					Resources:            defaultResource,
					JFSConfigPath:        JFSConfigPath,
					Image:                DefaultEEMountImage,
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
			},
			wantErr: false,
		},
		{
			name: "test-env-error",
			args: args{
				secrets: map[string]string{"name": "test", "envs": "-"},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "test-storage-nil",
			args: args{
				secrets:  map[string]string{"name": "test"},
				uniqueId: "test",
			},
			want: &JfsSetting{
				Name:           "test",
				Source:         "test",
				UUID:           "test",
				UniqueId:       "test",
				SecretName:     "juicefs-test-secret",
				Configs:        map[string]string{},
				Envs:           map[string]string{},
				Options:        []string{},
				UsePod:         true,
				CacheDirs:      []string{"/var/jfsCache"},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				Attr: &PodAttr{
					Resources:            defaultResource,
					JFSConfigPath:        JFSConfigPath,
					Image:                DefaultEEMountImage,
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
			},
			wantErr: false,
		},
		{
			name: "test-storage",
			args: args{
				secrets:  map[string]string{"name": "test", "storage": "ceph"},
				uniqueId: "test",
			},
			want: &JfsSetting{
				Name:           "test",
				Source:         "test",
				UUID:           "test",
				UniqueId:       "test",
				SecretName:     "juicefs-test-secret",
				Storage:        "ceph",
				Configs:        map[string]string{},
				Envs:           map[string]string{},
				UsePod:         true,
				Options:        []string{},
				CacheDirs:      []string{"/var/jfsCache"},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				Attr: &PodAttr{
					Resources:            defaultResource,
					JFSConfigPath:        JFSConfigPath,
					Image:                DefaultEEMountImage,
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
			},
			wantErr: false,
		},
		{
			name: "test-cpu-limit",
			args: args{
				secrets:  map[string]string{"name": "test", "storage": "s3"},
				volCtx:   map[string]string{common.MountPodCpuLimitKey: "1"},
				uniqueId: "test",
			},
			want: &JfsSetting{
				Name:           "test",
				Source:         "test",
				Storage:        "s3",
				UniqueId:       "test",
				UsePod:         true,
				UUID:           "test",
				SecretName:     "juicefs-test-secret",
				Configs:        map[string]string{},
				Envs:           map[string]string{},
				Options:        []string{},
				CacheDirs:      []string{"/var/jfsCache"},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				Attr: &PodAttr{
					Resources: corev1.ResourceRequirements{
						Limits: map[corev1.ResourceName]resource.Quantity{
							corev1.ResourceCPU:    resource.MustParse("1"),
							corev1.ResourceMemory: resource.MustParse(common.DefaultMountPodMemLimit),
						},
						Requests: defaultResource.Requests,
					},
					JFSConfigPath:        JFSConfigPath,
					Image:                DefaultEEMountImage,
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
			},
			wantErr: false,
		},
		{
			name: "test-mem-limit",
			args: args{
				secrets:  map[string]string{"name": "test", "storage": "s3"},
				volCtx:   map[string]string{common.MountPodMemLimitKey: "1G"},
				uniqueId: "test",
			},
			want: &JfsSetting{
				Name:           "test",
				Source:         "test",
				Storage:        "s3",
				UUID:           "test",
				UniqueId:       "test",
				SecretName:     "juicefs-test-secret",
				UsePod:         true,
				Configs:        map[string]string{},
				Envs:           map[string]string{},
				Options:        []string{},
				CacheDirs:      []string{"/var/jfsCache"},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				Attr: &PodAttr{
					Resources: corev1.ResourceRequirements{
						Limits: map[corev1.ResourceName]resource.Quantity{
							corev1.ResourceMemory: resource.MustParse("1G"),
							corev1.ResourceCPU:    resource.MustParse(common.DefaultMountPodCpuLimit),
						},
						Requests: defaultResource.Requests,
					},
					JFSConfigPath:        JFSConfigPath,
					Image:                DefaultEEMountImage,
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
			},
			wantErr: false,
		},
		{
			name: "test-mem-request",
			args: args{
				secrets:  map[string]string{"name": "test", "storage": "s3"},
				volCtx:   map[string]string{common.MountPodMemRequestKey: "1G"},
				uniqueId: "test",
			},
			want: &JfsSetting{
				Name:           "test",
				Source:         "test",
				Storage:        "s3",
				UniqueId:       "test",
				UUID:           "test",
				SecretName:     "juicefs-test-secret",
				UsePod:         true,
				Configs:        map[string]string{},
				Envs:           map[string]string{},
				Options:        []string{},
				CacheDirs:      []string{"/var/jfsCache"},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				Attr: &PodAttr{
					Resources: corev1.ResourceRequirements{
						Requests: map[corev1.ResourceName]resource.Quantity{
							corev1.ResourceMemory: resource.MustParse("1G"),
							corev1.ResourceCPU:    resource.MustParse(common.DefaultMountPodCpuRequest),
						},
						Limits: defaultResource.Limits,
					},
					JFSConfigPath:        JFSConfigPath,
					Image:                DefaultEEMountImage,
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
			},
			wantErr: false,
		},
		{
			name: "test-cpu-request",
			args: args{
				secrets:  map[string]string{"name": "test"},
				volCtx:   map[string]string{common.MountPodCpuRequestKey: "1"},
				uniqueId: "test",
			},
			want: &JfsSetting{
				Name:           "test",
				Source:         "test",
				UUID:           "test",
				UniqueId:       "test",
				SecretName:     "juicefs-test-secret",
				UsePod:         true,
				Configs:        map[string]string{},
				Envs:           map[string]string{},
				Options:        []string{},
				CacheDirs:      []string{"/var/jfsCache"},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				Attr: &PodAttr{
					Resources: corev1.ResourceRequirements{
						Requests: map[corev1.ResourceName]resource.Quantity{
							corev1.ResourceCPU:    resource.MustParse("1"),
							corev1.ResourceMemory: resource.MustParse(common.DefaultMountPodMemRequest),
						},
						Limits: defaultResource.Limits,
					},
					JFSConfigPath:        JFSConfigPath,
					Image:                DefaultEEMountImage,
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
			},
			wantErr: false,
		},
		{
			name: "test-labels",
			args: args{
				secrets:  map[string]string{"name": "test"},
				volCtx:   map[string]string{common.MountPodLabelKey: "a: b"},
				uniqueId: "test",
			},
			want: &JfsSetting{
				Name:           "test",
				Source:         "test",
				UUID:           "test",
				UniqueId:       "test",
				SecretName:     "juicefs-test-secret",
				UsePod:         true,
				Configs:        map[string]string{},
				Envs:           map[string]string{},
				Options:        []string{},
				CacheDirs:      []string{"/var/jfsCache"},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				Attr: &PodAttr{
					Labels:               map[string]string{"a": "b"},
					Resources:            defaultResource,
					JFSConfigPath:        JFSConfigPath,
					Image:                DefaultEEMountImage,
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
			},
			wantErr: false,
		},
		{
			name: "test-labels-error",
			args: args{
				secrets: map[string]string{"name": "test"},
				volCtx:  map[string]string{common.MountPodLabelKey: "-"},
			},
			wantErr: true,
		},
		{
			name: "test-labels-json",
			args: args{
				secrets:  map[string]string{"name": "test"},
				volCtx:   map[string]string{common.MountPodLabelKey: "{\"a\": \"b\"}"},
				uniqueId: "test",
			},
			want: &JfsSetting{
				Name:           "test",
				Source:         "test",
				UUID:           "test",
				UniqueId:       "test",
				UsePod:         true,
				SecretName:     "juicefs-test-secret",
				Configs:        map[string]string{},
				Envs:           map[string]string{},
				Options:        []string{},
				CacheDirs:      []string{"/var/jfsCache"},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				Attr: &PodAttr{
					Resources:            defaultResource,
					Labels:               map[string]string{"a": "b"},
					JFSConfigPath:        JFSConfigPath,
					Image:                DefaultEEMountImage,
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
			},
			wantErr: false,
		},
		{
			name: "test-annotation",
			args: args{
				secrets:  map[string]string{"name": "test"},
				volCtx:   map[string]string{common.MountPodAnnotationKey: "a: b"},
				uniqueId: "test",
			},
			want: &JfsSetting{
				Name:           "test",
				Source:         "test",
				UUID:           "test",
				UniqueId:       "test",
				SecretName:     "juicefs-test-secret",
				UsePod:         true,
				Configs:        map[string]string{},
				Envs:           map[string]string{},
				Options:        []string{},
				CacheDirs:      []string{"/var/jfsCache"},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				Attr: &PodAttr{
					Annotations:          map[string]string{"a": "b"},
					Resources:            defaultResource,
					JFSConfigPath:        JFSConfigPath,
					Image:                DefaultEEMountImage,
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
			},
			wantErr: false,
		},
		{
			name: "test-annotation-error",
			args: args{
				secrets: map[string]string{"name": "test"},
				volCtx:  map[string]string{common.MountPodAnnotationKey: "-"},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "test-serviceaccount",
			args: args{
				secrets:  map[string]string{"name": "test", "storage": "s3"},
				volCtx:   map[string]string{common.MountPodServiceAccount: "test"},
				uniqueId: "test",
			},
			want: &JfsSetting{
				UsePod:         true,
				Name:           "test",
				Source:         "test",
				UUID:           "test",
				UniqueId:       "test",
				SecretName:     "juicefs-test-secret",
				Storage:        "s3",
				Configs:        map[string]string{},
				Envs:           map[string]string{},
				Options:        []string{},
				CacheDirs:      []string{"/var/jfsCache"},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				Attr: &PodAttr{
					Resources:            defaultResource,
					ServiceAccountName:   "test",
					JFSConfigPath:        JFSConfigPath,
					Image:                DefaultEEMountImage,
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
			},
			wantErr: false,
		},
		{
			name: "test-config",
			args: args{
				secrets:  map[string]string{"configs": "a: b", "name": "test"},
				uniqueId: "test",
			},
			want: &JfsSetting{
				Name:       "test",
				Source:     "test",
				UUID:       "test",
				UniqueId:   "test",
				UsePod:     true,
				SecretName: "juicefs-test-secret",
				Configs:    map[string]string{"a": "b"},
				Envs:       map[string]string{},
				Options:    []string{},
				CacheDirs:  []string{"/var/jfsCache"},
				Attr: &PodAttr{
					Resources:            defaultResource,
					JFSConfigPath:        JFSConfigPath,
					Image:                DefaultEEMountImage,
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
			},
			wantErr: false,
		},
		{
			name:    "test-config-error",
			args:    args{secrets: map[string]string{"configs": "-", "name": "test"}},
			want:    nil,
			wantErr: true,
		},
		{
			name: "test-parse-secret",
			args: args{
				secrets: map[string]string{
					"name":            "abc",
					"token":           "abc",
					"secret-key":      "abc",
					"secret-key2":     "abc",
					"passphrase":      "abc",
					"encrypt_rsa_key": "abc",
					"initconfig":      "abc",
					"format-options":  "xxx",
				},
				uniqueId: "test",
			},
			want: &JfsSetting{
				Name:           "abc",
				Source:         "abc",
				UUID:           "abc",
				UniqueId:       "test",
				SecretName:     "juicefs-test-secret",
				UsePod:         true,
				SecretKey:      "abc",
				SecretKey2:     "abc",
				Token:          "abc",
				Passphrase:     "abc",
				EncryptRsaKey:  "abc",
				InitConfig:     "abc",
				Envs:           map[string]string{},
				Configs:        map[string]string{},
				Options:        []string{},
				FormatCmd:      "/usr/bin/juicefs auth abc --token=${token} --secret-key=${secretkey} --secret-key2=${secretkey2} --passphrase=${passphrase} --xxx --conf-dir=/root/.juicefs",
				FormatOptions:  "xxx",
				CacheDirs:      []string{"/var/jfsCache"},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				Attr: &PodAttr{
					Resources:            defaultResource,
					JFSConfigPath:        JFSConfigPath,
					Image:                DefaultEEMountImage,
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
			},
			wantErr: false,
		},
		{
			name: "cache-pvc1",
			args: args{
				secrets:  map[string]string{"name": "abc"},
				volCtx:   map[string]string{"juicefs/mount-cache-pvc": "abc,def"},
				options:  []string{"cache-dir=/abc"},
				uniqueId: "test",
			},
			want: &JfsSetting{
				IsCe:       false,
				UsePod:     true,
				Name:       "abc",
				UUID:       "abc",
				UniqueId:   "test",
				SecretName: "juicefs-test-secret",
				Source:     "abc",
				CachePVCs: []CachePVC{{
					PVCName: "abc",
					Path:    "/var/jfsCache-0",
				}, {
					PVCName: "def",
					Path:    "/var/jfsCache-1",
				}},
				CacheEphemeral: []*CacheEphemeral{},
				CacheDirs:      []string{"/abc"},
				Options:        []string{"cache-dir=/var/jfsCache-0:/var/jfsCache-1:/abc"},
				Envs:           map[string]string{},
				Configs:        map[string]string{},
				Attr: &PodAttr{
					Resources:            defaultResource,
					JFSConfigPath:        JFSConfigPath,
					Image:                DefaultEEMountImage,
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
			},
			wantErr: false,
		},
		{
			name: "cache-pvc2",
			args: args{
				secrets:  map[string]string{"name": "abc"},
				volCtx:   map[string]string{"juicefs/mount-cache-pvc": "abc"},
				options:  []string{},
				uniqueId: "test",
			},
			want: &JfsSetting{
				IsCe:       false,
				UsePod:     true,
				Name:       "abc",
				UUID:       "abc",
				UniqueId:   "test",
				SecretName: "juicefs-test-secret",
				Source:     "abc",
				CachePVCs: []CachePVC{{
					PVCName: "abc",
					Path:    "/var/jfsCache-0",
				}},
				CacheEphemeral: []*CacheEphemeral{},
				CacheDirs:      []string{},
				Options:        []string{"cache-dir=/var/jfsCache-0"},
				Envs:           map[string]string{},
				Configs:        map[string]string{},
				Attr: &PodAttr{
					Resources:            defaultResource,
					JFSConfigPath:        JFSConfigPath,
					Image:                DefaultEEMountImage,
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
			},
			wantErr: false,
		},
		{
			name: "specify mount image",
			args: args{
				secrets:  map[string]string{"configs": "a: b", "name": "test"},
				volCtx:   map[string]string{common.MountPodImageKey: "abc"},
				uniqueId: "test",
			},
			want: &JfsSetting{
				Name:       "test",
				UUID:       "test",
				Source:     "test",
				UniqueId:   "test",
				SecretName: "juicefs-test-secret",
				UsePod:     true,
				Configs:    map[string]string{"a": "b"},
				Envs:       map[string]string{},
				Options:    []string{},
				CacheDirs:  []string{"/var/jfsCache"},
				Attr: &PodAttr{
					Resources:            defaultResource,
					JFSConfigPath:        JFSConfigPath,
					Image:                "abc",
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
			},
			wantErr: false,
		},
		{
			name: "specify host path",
			args: args{
				secrets:  map[string]string{"name": "test"},
				volCtx:   map[string]string{common.MountPodHostPath: "/abc"},
				uniqueId: "test",
			},
			want: &JfsSetting{
				Name:       "test",
				UUID:       "test",
				UniqueId:   "test",
				SecretName: "juicefs-test-secret",
				Source:     "test",
				UsePod:     true,
				Configs:    map[string]string{},
				Envs:       map[string]string{},
				Options:    []string{},
				CacheDirs:  []string{"/var/jfsCache"},
				Attr: &PodAttr{
					Resources:            defaultResource,
					JFSConfigPath:        JFSConfigPath,
					Image:                "juicedata/mount:ee-nightly",
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				HostPath:       []string{"/abc"},
			},
			wantErr: false,
		},
		{
			name: "overwrite options",
			args: args{
				secrets:  map[string]string{"name": "test"},
				options:  []string{"buffer-size=10G"},
				patch:    &MountPodPatch{MountOptions: []string{"buffer-size=100"}},
				uniqueId: "test",
			},
			want: &JfsSetting{
				Name:       "test",
				UUID:       "test",
				UniqueId:   "test",
				SecretName: "juicefs-test-secret",
				UsePod:     true,
				Source:     "test",
				Configs:    map[string]string{},
				Envs:       map[string]string{},
				Options:    []string{"buffer-size=100"},
				CacheDirs:  []string{"/var/jfsCache"},
				Attr: &PodAttr{
					Resources:            defaultResource,
					JFSConfigPath:        JFSConfigPath,
					Image:                "juicedata/mount:ee-nightly",
					MountPointPath:       MountPointPath,
					JFSMountPriorityName: JFSMountPriorityName,
				},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer GlobalConfig.Reset()
			if tt.args.patch != nil {
				GlobalConfig.MountPodPatch = []MountPodPatch{*tt.args.patch}
			}
			got, err := ParseSetting(context.TODO(), tt.args.secrets, tt.args.volCtx, tt.args.options, tt.args.volumeId, tt.args.uniqueId, tt.args.uuid, nil, nil)
			if (err != nil) != tt.wantErr {
				t.Errorf("ParseSecret() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			gotStr, err := json.Marshal(got)
			if err != nil {
				t.Errorf("Marshal got error = %v", err)
				return
			}
			wantStr, err := json.Marshal(tt.want)
			if err != nil {
				t.Errorf("Marshal want error = %v", err)
				return
			}
			if string(gotStr) != string(wantStr) {
				t.Errorf("ParseSecret() got = \n%s\n, want \n%s\n", gotStr, wantStr)
			}
		})
	}
}

func TestGenSettingAttrWithMountPodRespectsNodeSelector(t *testing.T) {
	saved := *GlobalConfig
	defer func() {
		*GlobalConfig = saved
	}()

	GlobalConfig.MountPodPatch = []MountPodPatch{
		{
			NodeSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{"topology.kubernetes.io/zone": "us-west-1"},
			},
			Labels:       map[string]string{"patch": "matched-node"},
			MountOptions: []string{"subdir=/groups/${VOLUME_ID}"},
		},
	}

	target := "/var/lib/kubelet/pods/app/volumes/kubernetes.io~csi/pv-a/mount"
	mountPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "mount-pod",
			Namespace: "default",
			Labels: map[string]string{
				common.PodUniqueIdLabelKey:  "unique-id",
				common.PodJuiceHashLabelKey: "old-hash",
			},
			Annotations: map[string]string{
				common.UniqueId:              "unique-id",
				common.JuiceFSUUID:           "test-fs",
				common.JuicefsMountShareMode: "fsShareMount",
				util.GetReferenceKey(target): target,
			},
		},
		Spec: corev1.PodSpec{
			NodeName: "node-a",
			Containers: []corev1.Container{
				{
					Name:    "jfs-mount",
					Image:   "juicedata/mount:ee-nightly",
					Command: []string{"sh", "-c", "exec /sbin/mount.juicefs test /jfs/unique-id -o foreground,no-update"},
				},
			},
		},
	}

	client := &k8sclient.K8sClient{
		Interface: fake.NewSimpleClientset(
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "juicefs-unique-id-secret",
					Namespace: "default",
				},
			},
			&corev1.PersistentVolume{
				ObjectMeta: metav1.ObjectMeta{
					Name: "pv-a",
				},
				Spec: corev1.PersistentVolumeSpec{
					PersistentVolumeSource: corev1.PersistentVolumeSource{
						CSI: &corev1.CSIPersistentVolumeSource{
							VolumeHandle:     "handle-a",
							VolumeAttributes: map[string]string{"subPath": "vol-a"},
						},
					},
				},
			},
			&corev1.Node{
				ObjectMeta: metav1.ObjectMeta{
					Name:   "node-a",
					Labels: map[string]string{"topology.kubernetes.io/zone": "us-west-1"},
				},
			},
		),
	}

	setting, err := GenSettingAttrWithMountPod(context.TODO(), client, mountPod)
	if !assert.NoError(t, err) {
		return
	}
	assert.Equal(t, "handle-a", setting.VolumeId)
	assert.Equal(t, "vol-a", setting.SubPath)
	assert.NotNil(t, setting.Node)
	assert.Equal(t, "node-a", setting.Node.Name)
	assert.Equal(t, "matched-node", setting.Attr.Labels["patch"])

	other := strings.Replace(target, "/pv-a/", "/pv-b/", 1)
	mountPod.Annotations["example.com/previous-target"] = other
	assert.NoError(t, setting.ReNew(mountPod, nil, setting.PV, nil))
	mountPod.Annotations[util.GetReferenceKey(other)] = other
	err = setting.ReNew(mountPod, nil, setting.PV, nil)
	assert.ErrorContains(t, err, "references to multiple PVs")
	GlobalConfig.MountPodPatch = []MountPodPatch{{PVCSelector: &PVCSelector{MatchName: "only-a"}, MountOptions: []string{"subdir=/team"}}}
	assert.Empty(t, MountPodPVName(mountPod))
	_, err = GenSettingAttrWithMountPod(t.Context(), client, mountPod)
	assert.ErrorContains(t, err, "references to multiple PVs")
	GlobalConfig.MountPodPatch = nil
	want := "pv-a"
	if util.GetReferenceKey(other) < util.GetReferenceKey(target) {
		want = "pv-b"
	}
	assert.Equal(t, want, MountPodPVName(mountPod))
}

func Test_genCacheDirs(t *testing.T) {
	type args struct {
		JfsSetting JfsSetting
		volCtx     map[string]string
	}
	tests := []struct {
		name    string
		args    args
		want    JfsSetting
		wantErr bool
	}{
		{
			name: "test-default",
			args: args{
				JfsSetting: JfsSetting{},
			},
			want: JfsSetting{
				CacheDirs: []string{
					"/var/jfsCache",
				},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				// default cache-dir is /var/jfsCache
				// Options: []string{"cache-dir=/var/jfsCache"},
			},
			wantErr: false,
		},
		{
			name: "test-cache-pvcs",
			args: args{
				JfsSetting: JfsSetting{
					Attr: &PodAttr{
						CacheDirs: []MountPatchCacheDir{
							{
								Type: "PVC",
								Name: "sss",
							},
						},
					},
				},
				volCtx: map[string]string{"juicefs/mount-cache-pvc": "abc,def"},
			},
			want: JfsSetting{
				CachePVCs: []CachePVC{{PVCName: "abc", Path: "/var/jfsCache-0"}, {PVCName: "def", Path: "/var/jfsCache-1"}, {PVCName: "sss", Path: "/var/jfsCache-2"}},
				Options:   []string{"cache-dir=/var/jfsCache-0:/var/jfsCache-1:/var/jfsCache-2"},
				Attr: &PodAttr{
					CacheDirs: []MountPatchCacheDir{
						{
							Type: "PVC",
							Name: "sss",
						},
					},
				},
				CacheDirs:      []string{},
				CacheEphemeral: []*CacheEphemeral{},
			},
			wantErr: false,
		},
		{
			name: "test-empty-dirs",
			args: args{
				JfsSetting: JfsSetting{},
				volCtx:     map[string]string{"juicefs/mount-cache-emptydir": "Memory:1Gi"},
			},
			want: JfsSetting{
				CacheEmptyDir: &CacheEmptyDir{
					Path:      "/var/jfsCache-emptyDir",
					SizeLimit: resource.MustParse("1Gi"),
					Medium:    "Memory",
				},
				Options:        []string{"cache-dir=/var/jfsCache-emptyDir"},
				CachePVCs:      []CachePVC{},
				CacheDirs:      []string{},
				CacheEphemeral: []*CacheEphemeral{},
			},
			wantErr: false,
		},
		{
			name: "test-options",
			args: args{
				JfsSetting: JfsSetting{
					Options: []string{"cache-dir=/tmp/abc"},
				},
			},
			want: JfsSetting{
				CacheDirs: []string{
					"/tmp/abc",
				},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				Options:        []string{"cache-dir=/tmp/abc"},
			},
			wantErr: false,
		},
		{
			name: "test-hostPath-with-pod-attr",
			args: args{
				JfsSetting: JfsSetting{
					Attr: &PodAttr{
						CacheDirs: []MountPatchCacheDir{
							{
								Type: "HostPath",
								Path: "/abc",
							},
						},
					},
				},
			},
			want: JfsSetting{
				Attr: &PodAttr{
					CacheDirs: []MountPatchCacheDir{
						{
							Type: "HostPath",
							Path: "/abc",
						},
					},
				},
				CacheDirs: []string{
					"/abc",
				},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				Options:        []string{"cache-dir=/abc"},
			},
			wantErr: false,
		},
		{
			name: "test-cache-conflict",
			args: args{
				JfsSetting: JfsSetting{
					Attr: &PodAttr{
						CacheDirs: []MountPatchCacheDir{
							{
								Type: "HostPath",
								Path: "/abc",
							},
						},
					},
					Options: []string{"cache-dir=/abc"},
				},
			},
			want: JfsSetting{
				Attr: &PodAttr{
					CacheDirs: []MountPatchCacheDir{
						{
							Type: "HostPath",
							Path: "/abc",
						},
					},
				},
				CacheDirs:      []string{"/abc"},
				CachePVCs:      []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{},
				Options:        []string{"cache-dir=/abc"},
			},
			wantErr: false,
		},
		{
			name: "test-ephemeral-default-access-mode",
			args: args{
				JfsSetting: JfsSetting{
					Attr: &PodAttr{
						CacheDirs: []MountPatchCacheDir{
							{
								Type:    "Ephemeral",
								Storage: quantityPtr(resource.MustParse("30Gi")),
							},
						},
					},
				},
			},
			want: JfsSetting{
				Attr: &PodAttr{
					CacheDirs: []MountPatchCacheDir{
						{
							Type:    "Ephemeral",
							Storage: quantityPtr(resource.MustParse("30Gi")),
						},
					},
				},
				CacheDirs: []string{},
				CachePVCs: []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{
					{
						Storage:     resource.MustParse("30Gi"),
						AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
						Path:        "/var/jfsCache-ephemeral-0",
					},
				},
				Options: []string{"cache-dir=/var/jfsCache-ephemeral-0"},
			},
			wantErr: false,
		},
		{
			name: "test-ephemeral-explicit-access-mode-and-storage-class",
			args: args{
				JfsSetting: JfsSetting{
					Attr: &PodAttr{
						CacheDirs: []MountPatchCacheDir{
							{
								Type:             "Ephemeral",
								Storage:          quantityPtr(resource.MustParse("100Gi")),
								StorageClassName: strPtr("gp3"),
								AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
							},
						},
					},
				},
			},
			want: JfsSetting{
				Attr: &PodAttr{
					CacheDirs: []MountPatchCacheDir{
						{
							Type:             "Ephemeral",
							Storage:          quantityPtr(resource.MustParse("100Gi")),
							StorageClassName: strPtr("gp3"),
							AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
						},
					},
				},
				CacheDirs: []string{},
				CachePVCs: []CachePVC{},
				CacheEphemeral: []*CacheEphemeral{
					{
						StorageClassName: strPtr("gp3"),
						Storage:          resource.MustParse("100Gi"),
						AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
						Path:             "/var/jfsCache-ephemeral-0",
					},
				},
				Options: []string{"cache-dir=/var/jfsCache-ephemeral-0"},
			},
			wantErr: false,
		},
		{
			name: "test-all-cachedir-types-together",
			args: args{
				JfsSetting: JfsSetting{
					Attr: &PodAttr{
						CacheDirs: []MountPatchCacheDir{
							{
								Type: "PVC",
								Name: "my-cache-pvc",
							},
							{
								Type:      "EmptyDir",
								SizeLimit: quantityPtr(resource.MustParse("1Gi")),
								Medium:    corev1.StorageMediumMemory,
							},
							{
								Type:    "Ephemeral",
								Storage: quantityPtr(resource.MustParse("30Gi")),
							},
							{
								Type: "HostPath",
								Path: "/data/cache",
							},
						},
					},
				},
			},
			want: JfsSetting{
				Attr: &PodAttr{
					CacheDirs: []MountPatchCacheDir{
						{
							Type: "PVC",
							Name: "my-cache-pvc",
						},
						{
							Type:      "EmptyDir",
							SizeLimit: quantityPtr(resource.MustParse("1Gi")),
							Medium:    corev1.StorageMediumMemory,
						},
						{
							Type:    "Ephemeral",
							Storage: quantityPtr(resource.MustParse("30Gi")),
						},
						{
							Type: "HostPath",
							Path: "/data/cache",
						},
					},
				},
				CachePVCs: []CachePVC{
					{PVCName: "my-cache-pvc", Path: "/var/jfsCache-0"},
				},
				CacheEmptyDir: &CacheEmptyDir{
					Medium:    string(corev1.StorageMediumMemory),
					SizeLimit: resource.MustParse("1Gi"),
					Path:      "/var/jfsCache-emptyDir",
				},
				CacheEphemeral: []*CacheEphemeral{
					{
						Storage:     resource.MustParse("30Gi"),
						AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
						Path:        "/var/jfsCache-ephemeral-0",
					},
				},
				CacheDirs: []string{"/data/cache"},
				Options:   []string{"cache-dir=/var/jfsCache-0:/var/jfsCache-emptyDir:/var/jfsCache-ephemeral-0:/data/cache"},
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := GenCacheDirs(&tt.args.JfsSetting, tt.args.volCtx)
			if (err != nil) != tt.wantErr {
				t.Errorf("genCacheDirs() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(tt.args.JfsSetting, tt.want) {
				t.Errorf("genCacheDirs() got = %v,\n want %v", tt.args.JfsSetting, tt.want)
			}
		})
	}
}

func Test_genAndValidOptions(t *testing.T) {
	type args struct {
		JfsSetting *JfsSetting
	}
	tests := []struct {
		name    string
		args    args
		want    []string
		wantErr bool
	}{
		{
			name: "test-normal",
			args: args{
				JfsSetting: &JfsSetting{
					Options: []string{"cache-dir=xxx"},
				},
			},
			want:    []string{"cache-dir=xxx"},
			wantErr: false,
		},
		{
			name: "test-space1",
			args: args{
				JfsSetting: &JfsSetting{
					Options: []string{" cache-dir=xxx "},
				},
			},
			want:    []string{"cache-dir=xxx"},
			wantErr: false,
		},
		{
			name: "test-space2",
			args: args{
				JfsSetting: &JfsSetting{
					Options: []string{" cache-dir = xxx "},
				},
			},
			want:    []string{"cache-dir=xxx"},
			wantErr: false,
		},
		{
			name: "test-error",
			args: args{
				JfsSetting: &JfsSetting{
					Options: []string{"cache-dir=xxx cache-size=1024"},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "test-buffersize",
			args: args{
				JfsSetting: &JfsSetting{
					Attr: &PodAttr{
						Resources: corev1.ResourceRequirements{
							Limits: map[corev1.ResourceName]resource.Quantity{
								corev1.ResourceMemory: resource.MustParse("1Mi"),
							},
						},
					},
					Options: []string{"buffer-size=1024"},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "test-buffersize-with-unit",
			args: args{
				JfsSetting: &JfsSetting{
					Attr: &PodAttr{
						Resources: corev1.ResourceRequirements{
							Limits: map[corev1.ResourceName]resource.Quantity{
								corev1.ResourceMemory: resource.MustParse("1Mi"),
							},
						},
					},
					Options: []string{"buffer-size=1024M"},
				},
			},
			want:    nil,
			wantErr: true,
		},
		{
			name: "test-buffersize-with-unit",
			args: args{
				JfsSetting: &JfsSetting{
					Options: []string{"buffer-size=10M"},
					Attr: &PodAttr{
						Resources: corev1.ResourceRequirements{
							Limits: map[corev1.ResourceName]resource.Quantity{
								corev1.ResourceMemory: resource.MustParse("10Mi"),
							},
						},
					},
				},
			},
			want:    []string{"buffer-size=10M"},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := genAndValidOptions(tt.args.JfsSetting)
			if (err != nil) != tt.wantErr {
				t.Errorf("validOptions() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if err != nil {
				return
			}
			if !reflect.DeepEqual(tt.args.JfsSetting.Options, tt.want) {
				t.Errorf("validOptions() got = %v, want %v", tt.args.JfsSetting.Options, tt.want)
			}
		})
	}
}

func Test_parseYamlOrJson(t *testing.T) {
	jsonDst := make(map[string]string)
	yamlDst := make(map[string]string)
	type args struct {
		source string
		dst    interface{}
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
		wantDst interface{}
	}{
		{
			name: "test-json",
			args: args{
				source: "{\"a\": \"b\", \"c\": \"d\"}",
				dst:    &jsonDst,
			},
			wantErr: false,
			wantDst: map[string]string{
				"a": "b",
				"c": "d",
			},
		},
		{
			name: "test-yaml",
			args: args{
				source: "c: d\ne: f",
				dst:    &yamlDst,
			},
			wantErr: false,
			wantDst: map[string]string{
				"c": "d",
				"e": "f",
			},
		},
		{
			name: "test-wrong",
			args: args{
				source: ":",
				dst:    nil,
			},
			wantErr: true,
			wantDst: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := parseYamlOrJson(tt.args.source, tt.args.dst); (err != nil) != tt.wantErr {
				t.Errorf("parseYamlOrJson() error = %v, wantErr %v", err, tt.wantErr)
			}
			wantString, _ := json.Marshal(tt.wantDst)
			gotString, _ := json.Marshal(tt.args.dst)
			if string(wantString) != string(gotString) {
				t.Errorf("parseYamlOrJson() parse error, wantDst %v, gotDst %v", tt.wantDst, tt.args.dst)
			}
		})
	}
}

func Test_parsePodResources(t *testing.T) {
	podLimit = map[corev1.ResourceName]resource.Quantity{
		corev1.ResourceCPU:    resource.MustParse("1"),
		corev1.ResourceMemory: resource.MustParse("2G"),
	}
	podRequest = map[corev1.ResourceName]resource.Quantity{
		corev1.ResourceCPU:    resource.MustParse("3"),
		corev1.ResourceMemory: resource.MustParse("4G"),
	}
	zeroRequest := map[corev1.ResourceName]resource.Quantity{
		corev1.ResourceCPU:    resource.MustParse("0"),
		corev1.ResourceMemory: resource.MustParse("0"),
	}
	testResources = corev1.ResourceRequirements{
		Limits:   podLimit,
		Requests: podRequest,
	}
	type args struct {
		cpuLimit      string
		memoryLimit   string
		cpuRequest    string
		memoryRequest string
	}
	tests := []struct {
		name    string
		args    args
		want    corev1.ResourceRequirements
		wantErr bool
	}{
		{
			name: "test",
			args: args{
				cpuLimit:      "1",
				memoryLimit:   "2G",
				cpuRequest:    "3",
				memoryRequest: "4G",
			},
			want:    testResources,
			wantErr: false,
		},
		{
			name: "test-zero",
			args: args{
				cpuLimit:      "1",
				memoryLimit:   "2G",
				cpuRequest:    "0",
				memoryRequest: "0",
			},
			want: corev1.ResourceRequirements{
				Limits:   podLimit,
				Requests: zeroRequest,
			},
			wantErr: false,
		},
		{
			name: "test-nil",
			args: args{
				cpuLimit:      "-1",
				memoryLimit:   "-1",
				cpuRequest:    "-1",
				memoryRequest: "-1",
			},
			want: corev1.ResourceRequirements{
				Limits:   map[corev1.ResourceName]resource.Quantity{},
				Requests: map[corev1.ResourceName]resource.Quantity{},
			},
			wantErr: false,
		},
		{
			name: "test-err",
			args: args{
				cpuLimit: "aaa",
			},
			want:    corev1.ResourceRequirements{},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParsePodResources(tt.args.cpuLimit, tt.args.memoryLimit, tt.args.cpuRequest, tt.args.memoryRequest, getDefaultResource())
			if (err != nil) != tt.wantErr {
				t.Errorf("parsePodResources() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parsePodResources() got = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_ParseFormatOptions(t *testing.T) {
	type TestCase struct {
		description, origin, args, stripped string
		stripKeys                           []string
		parseFail                           bool
	}

	testCases := []TestCase{
		{
			description: "test empty",
			origin:      "",
			args:        "",
			stripped:    "",
		},
		{
			description: "test kv",
			origin:      "trash-days=1,block-size=4096",
			args:        "--trash-days=1 --block-size=4096",
			stripped:    "--trash-days=1 --block-size=4096",
		},
		{
			description: "test single key",
			origin:      "format-in-pod,quiet",
			args:        "--format-in-pod --quiet",
			stripped:    "--format-in-pod --quiet",
		},
		{
			description: "test empty item",
			origin:      "format-in-pod,,quiet",
			args:        "--format-in-pod --quiet",
			stripped:    "--format-in-pod --quiet",
		},
		{
			description: "test strip",
			origin:      "trash-days=1,block-size=4096",
			args:        "--trash-days=1 --block-size=4096",
			stripKeys:   []string{"trash-days", "block-size"},
			stripped:    "--trash-days=${trash-days} --block-size=${block-size}",
		},
		{
			description: "test mix",
			origin:      "trash-days=1,block-size=4096,format-in-pod,quiet",
			args:        "--trash-days=1 --block-size=4096 --format-in-pod --quiet",
			stripKeys:   []string{"trash-days", "block-size"},
			stripped:    "--trash-days=${trash-days} --block-size=${block-size} --format-in-pod --quiet",
		},
		{
			description: "test multiple '='",
			origin:      "session-token=xxx=xx=",
			args:        "--session-token=xxx=xx=",
			stripKeys:   []string{"session-token"},
			stripped:    "--session-token=${session-token}",
		},
		{
			description: "test error",
			origin:      "trash-days=",
			parseFail:   true,
		},
	}

	for _, c := range testCases {
		t.Run(c.description, func(t *testing.T) {
			setting := &JfsSetting{FormatOptions: c.origin}
			options, err := setting.ParseFormatOptions()
			if c.parseFail {
				if err == nil {
					t.Errorf("ParseFormatOptions() should fail")
				}
				return
			}

			if err != nil {
				t.Errorf("ParseFormatOptions() should success, but got error: %v", err)
			}

			args := setting.RepresentFormatOptions(options)
			if strings.Join(args, " ") != c.args {
				t.Errorf("RepresentFormatOptions() got %v, want %v", strings.Join(args, " "), c.args)
			}
			stripped := setting.StripFormatOptions(options, c.stripKeys)
			if strings.Join(stripped, " ") != c.stripped {
				t.Errorf("StripFormatOptions() got %v, want %v", strings.Join(stripped, " "), c.stripped)
			}
		})
	}
}

func TestRevertSettingPreservesReadOnlyMountOption(t *testing.T) {
	mountPod := &corev1.Pod{
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Command: []string{"sh", "-c", "/sbin/mount.juicefs test /jfs/pv-readonly -o foreground,no-update,ro"},
			}},
		},
	}
	pv := &corev1.PersistentVolume{
		Spec: corev1.PersistentVolumeSpec{
			AccessModes:  []corev1.PersistentVolumeAccessMode{corev1.ReadOnlyMany},
			MountOptions: []string{"cache-size=1024"},
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				CSI: &corev1.CSIPersistentVolumeSource{VolumeAttributes: map[string]string{}},
			},
		},
	}

	setting, err := RevertSetting(mountPod, nil, pv, nil, nil)

	assert.NoError(t, err)
	assert.Equal(t, []string{"ro", "cache-size=1024"}, setting.Options)
}

func TestReNewPreservesReadOnlyMountOption(t *testing.T) {
	mountPod := &corev1.Pod{
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Command: []string{"sh", "-c", "/sbin/mount.juicefs test /jfs/pv-readonly -o foreground,no-update,ro"},
			}},
		},
	}
	pv := &corev1.PersistentVolume{
		Spec: corev1.PersistentVolumeSpec{
			AccessModes:  []corev1.PersistentVolumeAccessMode{corev1.ReadOnlyMany},
			MountOptions: []string{"cache-size=1024"},
		},
	}
	setting := &JfsSetting{Attr: &PodAttr{}}

	err := setting.ReNew(mountPod, nil, pv, nil)

	assert.NoError(t, err)
	assert.Contains(t, setting.Options, "ro")
	assert.Equal(t, 1, countOption(setting.Options, "ro"))
}

func countOption(options []string, opt string) int {
	n := 0
	for _, o := range options {
		if o == opt {
			n++
		}
	}
	return n
}

func TestPreserveReadOnlyMountOption(t *testing.T) {
	tests := []struct {
		name        string
		accessModes []corev1.PersistentVolumeAccessMode
		options     []string
		want        []string
	}{
		{
			name:        "add ro for readonly many",
			accessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadOnlyMany},
			options:     []string{"cache-size=1024"},
			want:        []string{"ro", "cache-size=1024"},
		},
		{
			name:        "keep existing ro",
			accessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadOnlyMany},
			options:     []string{"ro", "cache-size=1024"},
			want:        []string{"ro", "cache-size=1024"},
		},
		{
			name:        "keep existing read-only",
			accessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadOnlyMany},
			options:     []string{"read-only", "cache-size=1024"},
			want:        []string{"read-only", "cache-size=1024"},
		},
		{
			name:        "do not change multiple access modes",
			accessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadOnlyMany, corev1.ReadWriteMany},
			options:     []string{"cache-size=1024"},
			want:        []string{"cache-size=1024"},
		},
		{
			name:        "do not change readwrite many",
			accessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany},
			options:     []string{"cache-size=1024"},
			want:        []string{"cache-size=1024"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pv := &corev1.PersistentVolume{Spec: corev1.PersistentVolumeSpec{AccessModes: tt.accessModes}}
			assert.Equal(t, tt.want, preserveReadOnlyMountOption(pv, tt.options))
		})
	}
}

func Test_GetPVNameFromTarget(t *testing.T) {
	tests := []struct {
		name   string
		target string
		want   string
	}{
		{
			name:   "valid target",
			target: "/var/lib/kubelet/pods/abc/volumes/kubernetes.io~csi/pv-name/mount",
			want:   "pv-name",
		},
		{
			name:   "invalid target - no csi",
			target: "/var/lib/kubelet/pods/abc/volumes/kubernetes.io~other/pv-name/mount",
			want:   "",
		},
		{
			name:   "invalid target - no pv name",
			target: "/var/lib/kubelet/pods/abc/volumes/kubernetes.io~csi//mount",
			want:   "",
		},
		{
			name:   "invalid target",
			target: "xxxxxx",
			want:   "",
		},
		{
			name:   "empty string",
			target: "",
			want:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := GetPVNameFromTarget(tt.target); got != tt.want {
				t.Errorf("GetPVNameFromTarget() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_applyConfigPatch(t *testing.T) {
	type args struct {
		setting *JfsSetting
		patch   MountPodPatch
	}
	tests := []struct {
		name string
		args args
		want *JfsSetting
	}{
		{
			name: "test-merge-options",
			args: args{
				setting: &JfsSetting{
					Attr: &PodAttr{},
					Options: []string{
						"a=c",
						"b=d",
						"c=e",
					},
				},
				patch: MountPodPatch{
					MountOptions: []string{"a=b", "c=d"},
				},
			},
			want: &JfsSetting{
				Attr: &PodAttr{},
				Options: []string{
					"a=b",
					"c=d",
					"b=d",
				},
			},
		},
		{
			name: "test-large-buff-size",
			args: args{
				setting: &JfsSetting{
					Attr: &PodAttr{
						Resources: corev1.ResourceRequirements{
							Limits: map[corev1.ResourceName]resource.Quantity{
								corev1.ResourceMemory: resource.MustParse("10Mi"),
							},
						},
					},
				},
				patch: MountPodPatch{
					MountOptions: []string{"buffer-size=1G"},
				},
			},
			want: &JfsSetting{
				Attr: &PodAttr{
					Resources: corev1.ResourceRequirements{
						Limits: map[corev1.ResourceName]resource.Quantity{
							corev1.ResourceMemory: resource.MustParse("10Mi"),
						},
					},
				},
				Options: []string{
					"buffer-size=10",
				},
			},
		},
		{
			name: "test-percentage-buff-size",
			args: args{
				setting: &JfsSetting{
					Attr: &PodAttr{
						Resources: corev1.ResourceRequirements{
							Limits: map[corev1.ResourceName]resource.Quantity{
								corev1.ResourceMemory: resource.MustParse("100Mi"),
							},
						},
					},
				},
				patch: MountPodPatch{
					MountOptions: []string{"buffer-size=30%"},
				},
			},
			want: &JfsSetting{
				Attr: &PodAttr{
					Resources: corev1.ResourceRequirements{
						Limits: map[corev1.ResourceName]resource.Quantity{
							corev1.ResourceMemory: resource.MustParse("100Mi"),
						},
					},
				},
				Options: []string{
					"buffer-size=30",
				},
			},
		},
		{
			name: "test-large-percentage-buff-size",
			args: args{
				setting: &JfsSetting{
					Attr: &PodAttr{
						Resources: corev1.ResourceRequirements{
							Limits: map[corev1.ResourceName]resource.Quantity{
								corev1.ResourceMemory: resource.MustParse("100Mi"),
							},
						},
					},
				},
				patch: MountPodPatch{
					MountOptions: []string{"buffer-size=150%"},
				},
			},
			want: &JfsSetting{
				Attr: &PodAttr{
					Resources: corev1.ResourceRequirements{
						Limits: map[corev1.ResourceName]resource.Quantity{
							corev1.ResourceMemory: resource.MustParse("100Mi"),
						},
					},
				},
				Options: []string{
					"buffer-size=100",
				},
			},
		},
		{
			name: "test-large-buff-size-in-pv",
			args: args{
				setting: &JfsSetting{
					Attr: &PodAttr{
						Resources: corev1.ResourceRequirements{
							Limits: map[corev1.ResourceName]resource.Quantity{
								corev1.ResourceMemory: resource.MustParse("10Mi"),
							},
						},
					},
					Options: []string{"buffer-size=1G"},
				},
			},
			want: &JfsSetting{
				Attr: &PodAttr{
					Resources: corev1.ResourceRequirements{
						Limits: map[corev1.ResourceName]resource.Quantity{
							corev1.ResourceMemory: resource.MustParse("10Mi"),
						},
					},
				}, Options: []string{
					"buffer-size=10",
				},
			},
		},
		{
			name: "test-empty-limit-resources-buff-size",
			args: args{
				setting: &JfsSetting{
					Attr: &PodAttr{},
				},
				patch: MountPodPatch{
					MountOptions: []string{"buffer-size=1G"},
				},
			},
			want: &JfsSetting{
				Attr: &PodAttr{},
				Options: []string{
					"buffer-size=1G",
				},
			},
		},
		{
			name: "test-init-containers",
			args: args{
				setting: &JfsSetting{
					Attr: &PodAttr{},
				},
				patch: MountPodPatch{
					InitContainers: []corev1.Container{
						{
							Name:    "init-setup",
							Image:   "busybox:latest",
							Command: []string{"sh", "-c"},
							Args:    []string{"echo 'Initializing...'"},
						},
					},
				},
			},
			want: &JfsSetting{
				Attr: &PodAttr{
					InitContainers: []corev1.Container{
						{
							Name:    "init-setup",
							Image:   "busybox:latest",
							Command: []string{"sh", "-c"},
							Args:    []string{"echo 'Initializing...'"},
						},
					},
				},
				Options: []string{},
			},
		},
		{
			name: "test-dns-policy",
			args: args{
				setting: &JfsSetting{
					Attr: &PodAttr{},
				},
				patch: MountPodPatch{
					DNSPolicy: corev1.DNSNone,
				},
			},
			want: &JfsSetting{
				Attr: &PodAttr{
					DNSPolicy: corev1.DNSNone,
				},
				Options: []string{},
			},
		},
		{
			name: "test-dns-config",
			args: args{
				setting: &JfsSetting{
					Attr: &PodAttr{},
				},
				patch: MountPodPatch{
					DNSPolicy: corev1.DNSNone,
					DNSConfig: &corev1.PodDNSConfig{
						Nameservers: []string{"8.8.8.8", "8.8.4.4"},
						Searches:    []string{"my.dns.search.suffix"},
						Options: []corev1.PodDNSConfigOption{
							{Name: "ndots", Value: toPtr("5")},
						},
					},
				},
			},
			want: &JfsSetting{
				Attr: &PodAttr{
					DNSPolicy: corev1.DNSNone,
					DNSConfig: &corev1.PodDNSConfig{
						Nameservers: []string{"8.8.8.8", "8.8.4.4"},
						Searches:    []string{"my.dns.search.suffix"},
						Options: []corev1.PodDNSConfigOption{
							{Name: "ndots", Value: toPtr("5")},
						},
					},
				},
				Options: []string{},
			},
		},
	}

	defer GlobalConfig.Reset()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			GlobalConfig.MountPodPatch = []MountPodPatch{tt.args.patch}
			applyConfigPatch(tt.args.setting, true)
			assert.Equal(t, tt.want, tt.args.setting)
		})
	}
}

func TestApplyConfigPatchResourcePercentages(t *testing.T) {
	GlobalConfig.Reset()
	defer GlobalConfig.Reset()

	GlobalConfig.MountPodPatch = []MountPodPatch{
		{
			ResourcePercentages: &ResourcePercentages{
				Limits: ResourcePercentageList{
					corev1.ResourceCPU:    "30%",
					corev1.ResourceMemory: "30%",
				},
				Requests: ResourcePercentageList{
					corev1.ResourceCPU:    "30%",
					corev1.ResourceMemory: "30%",
				},
			},
			MountOptions: []string{"buffer-size=50%"},
		},
		{
			NodeSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{"juicefs-test-node": "true"},
			},
			ResourcePercentages: &ResourcePercentages{
				Limits: ResourcePercentageList{
					corev1.ResourceCPU:    "10%",
					corev1.ResourceMemory: "10%",
				},
				Requests: ResourcePercentageList{
					corev1.ResourceCPU:    "10%",
					corev1.ResourceMemory: "10%",
				},
				MinLimits: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("800m"),
					corev1.ResourceMemory: resource.MustParse("300Mi"),
				},
			},
		},
	}

	tests := []struct {
		name              string
		setting           *JfsSetting
		wantRequestCPU    int64
		wantRequestMemory string
		wantLimitCPU      int64
		wantLimitMemory   string
		wantOptions       []string
	}{
		{
			name: "default patch",
			setting: &JfsSetting{
				PVC: &corev1.PersistentVolumeClaim{
					ObjectMeta: metav1.ObjectMeta{Name: "jfs-pvc"},
				},
				AppPod: &corev1.Pod{
					Spec: corev1.PodSpec{
						Volumes: []corev1.Volume{
							{
								Name: "data",
								VolumeSource: corev1.VolumeSource{
									PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "jfs-pvc"},
								},
							},
						},
						Containers: []corev1.Container{
							{
								Name: "app-1",
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU:    resource.MustParse("50m"),
										corev1.ResourceMemory: resource.MustParse("50Mi"),
									},
									Limits: corev1.ResourceList{
										corev1.ResourceCPU:    resource.MustParse("200m"),
										corev1.ResourceMemory: resource.MustParse("200Mi"),
									},
								},
								VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/data"}},
							},
							{
								Name: "app-2",
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU:    resource.MustParse("50m"),
										corev1.ResourceMemory: resource.MustParse("51Mi"),
									},
									Limits: corev1.ResourceList{
										corev1.ResourceCPU:    resource.MustParse("300m"),
										corev1.ResourceMemory: resource.MustParse("300Mi"),
									},
								},
								VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/data"}},
							},
							{
								Name: "unrelated",
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU:    resource.MustParse("10"),
										corev1.ResourceMemory: resource.MustParse("10Gi"),
									},
								},
							},
						},
					},
				},
				Attr: &PodAttr{
					Resources: corev1.ResourceRequirements{},
				},
			},
			wantRequestCPU:    30,
			wantRequestMemory: "31Mi",
			wantLimitCPU:      150,
			wantLimitMemory:   "300Mi",
			wantOptions:       []string{"buffer-size=150"},
		},
		{
			name: "node selector min limits",
			setting: &JfsSetting{
				PVC: &corev1.PersistentVolumeClaim{
					ObjectMeta: metav1.ObjectMeta{Name: "jfs-pvc"},
				},
				Node: &corev1.Node{
					ObjectMeta: metav1.ObjectMeta{
						Labels: map[string]string{"juicefs-test-node": "true"},
					},
				},
				AppPod: &corev1.Pod{
					Spec: corev1.PodSpec{
						NodeSelector: map[string]string{"juicefs-test-node": "true"},
						Volumes: []corev1.Volume{
							{
								Name: "data",
								VolumeSource: corev1.VolumeSource{
									PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "jfs-pvc"},
								},
							},
						},
						Containers: []corev1.Container{
							{
								Name: "app",
								Resources: corev1.ResourceRequirements{
									Requests: corev1.ResourceList{
										corev1.ResourceCPU:    resource.MustParse("2"),
										corev1.ResourceMemory: resource.MustParse("1Gi"),
									},
									Limits: corev1.ResourceList{
										corev1.ResourceCPU:    resource.MustParse("4"),
										corev1.ResourceMemory: resource.MustParse("2Gi"),
									},
								},
								VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/data"}},
							},
						},
					},
				},
				Attr: &PodAttr{
					Resources: corev1.ResourceRequirements{},
				},
			},
			wantRequestCPU:    200,
			wantRequestMemory: "103Mi",
			wantLimitCPU:      800,
			wantLimitMemory:   "300Mi",
			wantOptions:       []string{"buffer-size=150"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			applyConfigPatch(tt.setting, true)

			assert.Equal(t, tt.wantRequestCPU, tt.setting.Attr.Resources.Requests.Cpu().MilliValue())
			assert.Equal(t, tt.wantRequestMemory, tt.setting.Attr.Resources.Requests.Memory().String())
			assert.Equal(t, tt.wantLimitCPU, tt.setting.Attr.Resources.Limits.Cpu().MilliValue())
			assert.Equal(t, tt.wantLimitMemory, tt.setting.Attr.Resources.Limits.Memory().String())
			assert.Equal(t, tt.wantOptions, tt.setting.Options)
		})
	}
}

func TestBufferSizePercentageWithoutMemoryLimit(t *testing.T) {
	GlobalConfig.Reset()
	defer GlobalConfig.Reset()

	setting := &JfsSetting{
		Options: []string{"buffer-size=50%"},
		Attr:    &PodAttr{Resources: corev1.ResourceRequirements{}},
	}
	applyConfigPatch(setting, false)
	assert.Empty(t, setting.Options)
}

func TestBufferSizePercentageWithSpacesNotDuplicated(t *testing.T) {
	GlobalConfig.Reset()
	defer GlobalConfig.Reset()
	GlobalConfig.MountPodPatch = []MountPodPatch{{
		MountOptions: []string{" buffer-size = 50%"},
	}}

	setting := &JfsSetting{
		Attr: &PodAttr{Resources: corev1.ResourceRequirements{
			Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")},
		}},
	}
	// the patch is applied on every pass, so a key that is normalized on one side only would
	// stop matching the option carried over from the previous pass and append a duplicate
	applyConfigPatch(setting, false)
	assert.Equal(t, []string{"buffer-size=1024"}, setting.Options)
	applyConfigPatch(setting, true)
	assert.Equal(t, []string{"buffer-size=1024"}, setting.Options)
}

func TestBufferSizePercentageAcrossSidecarPasses(t *testing.T) {
	GlobalConfig.Reset()
	defer GlobalConfig.Reset()

	GlobalConfig.MountPodPatch = []MountPodPatch{{
		ResourcePercentages: &ResourcePercentages{
			Limits: ResourcePercentageList{corev1.ResourceMemory: "50%"},
		},
		MountOptions: []string{"buffer-size=50%"},
	}}

	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "jfs-pvc", Namespace: "default"},
	}
	appPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"},
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{{
				Name: "data",
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "jfs-pvc"},
				},
			}},
			Containers: []corev1.Container{{
				Name: "app",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("4Gi")},
				},
				VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/data"}},
			}},
		},
	}

	secrets := map[string]string{"name": "test", "metaurl": "redis://127.0.0.1:6379/0"}
	volCtx := map[string]string{common.MountPodMemLimitKey: "0"}

	// sidecar resources are only settled once the app pod is known, so the first pass has no
	// limit to size the percentage with and drops it
	setting, err := ParseSetting(context.TODO(), secrets, volCtx, nil, "vol", "uniq", "uuid", nil, pvc)
	if err != nil {
		t.Fatalf("first pass failed: %v", err)
	}
	assert.Empty(t, setting.Options)

	// the patch still holds the original percentage, so the final pass sizes it from the limit it just derived
	setting.AppPod = appPod
	if err := GenPodAttrWithCfg(setting, nil, true); err != nil {
		t.Fatalf("final pass failed: %v", err)
	}
	assert.Equal(t, "2Gi", setting.Attr.Resources.Limits.Memory().String())
	assert.Equal(t, []string{"buffer-size=1024"}, setting.Options)
}

func TestReNewWithMountPathUsesExplicitSidecarPath(t *testing.T) {
	setting := &JfsSetting{
		Attr:      &PodAttr{},
		MountPath: "/wrong/path",
	}
	mountPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Labels: map[string]string{common.PodJuiceHashLabelKey: "old-hash"},
		},
	}

	if err := setting.ReNewWithMountPath(mountPod, nil, nil, nil, "/jfs/sidecar-volume"); err != nil {
		t.Fatalf("ReNewWithMountPath() error = %v", err)
	}
	assert.Equal(t, "/jfs/sidecar-volume", setting.MountPath)
	assert.Equal(t, "old-hash", setting.UpgradeUUID)
}

func TestGenHashOfSetting(t *testing.T) {
	type args struct {
		setting JfsSetting
	}
	tests := []struct {
		name    string
		args    args
		want    string
		wantErr bool
	}{
		{
			name: "test",
			args: args{
				setting: JfsSetting{
					Name: "test",
				},
			},
			want:    "c70d286a1be115d37a47468a651136ede3cef0a40a22709026a9dfda2591caf",
			wantErr: false,
		},
		{
			name: "test-list1",
			args: args{
				setting: JfsSetting{
					Name:    "test",
					Options: []string{"f", "a=b", "c=d"},
				},
			},
			want:    "ce5172f75fcdc9938c35f60f1066b832bb19c1f545fa6dcd0ac24b6484ad6ec",
			wantErr: false,
		},
		{
			name: "test-list2",
			args: args{
				setting: JfsSetting{
					Name:    "test",
					Options: []string{"c=d", "f", "a=b"},
				},
			},
			want:    "ce5172f75fcdc9938c35f60f1066b832bb19c1f545fa6dcd0ac24b6484ad6ec",
			wantErr: false,
		},
		{
			name: "test-hook",
			args: args{
				setting: JfsSetting{
					Name:    "test",
					Options: []string{"c=d", "f", "a=b"},
					Attr: &PodAttr{
						Lifecycle: &corev1.Lifecycle{
							PreStop: &corev1.LifecycleHandler{
								Exec: &corev1.ExecAction{
									Command: []string{"sh", "-c", "echo hello", "ddd", "Asdasd", "3w34"},
								},
							},
						},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler: corev1.ProbeHandler{
								Exec: &corev1.ExecAction{
									Command: []string{"sh", "-c", "echo hello", "ddd", "Asdasd", "3w34"},
								},
							},
							InitialDelaySeconds: 10,
						},
					},
				},
			},
			want:    "e8e95769bde5d118247c0431b51acc9aaee0e0ca3ff2d56aafd066349c4e734",
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := GenHashOfSetting(klog.NewKlogr(), tt.args.setting)
			if got != tt.want {
				t.Errorf("GenHashOfSetting() got = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMountPodHashKeepsCallerOrder(t *testing.T) {
	options := []string{"subdir=/z", "subdir=/a"}
	attr := &PodAttr{Env: []corev1.EnvVar{{Name: "Z"}, {Name: "A"}}}
	s := JfsSetting{Options: options, Attr: attr, VolumeId: "volume"}
	hash := GenHashOfSetting(klog.NewKlogr(), s)
	assert.Equal(t, []string{"subdir=/z", "subdir=/a"}, s.Options)
	assert.Equal(t, "Z", s.Attr.Env[0].Name)
	s.SetMountPodHash()
	assert.Equal(t, hash, s.HashVal)
	assert.Equal(t, "volume", s.VolumeId)
	assert.Equal(t, []string{"subdir=/a", "subdir=/z"}, s.Options)
	assert.Equal(t, "A", s.Attr.Env[0].Name)
	assert.Equal(t, []string{"subdir=/z", "subdir=/a"}, options)
	assert.Equal(t, "Z", attr.Env[0].Name)
}

func TestSharedMountHashForVolumeSubdir(t *testing.T) {
	for _, opt := range []string{"subdir=/groups/${VOLUME_ID}", "subdir=/groups/${SUB_PATH}", "subdir=/groups/shared"} {
		a := JfsSetting{MountShareMode: "fsShareMount", UniqueId: "fs", VolumeId: "pv-a", SubPath: "vol-a", Options: []string{opt}}
		b := a
		b.VolumeId, b.SubPath = "pv-b", "vol-b"
		first, second := GenHashOfSetting(klog.NewKlogr(), a), GenHashOfSetting(klog.NewKlogr(), b)
		if opt == "subdir=/groups/shared" {
			assert.Equal(t, first, second)
		} else {
			assert.NotEqual(t, first, second)
		}
	}
}

func TestSharedPodRenewVolumeAttributeSubdir(t *testing.T) {
	oldFS, oldSC, old := FSShareMount, StorageClassShareMount, GlobalConfig
	t.Cleanup(func() { FSShareMount, StorageClassShareMount, GlobalConfig = oldFS, oldSC, old })
	FSShareMount, StorageClassShareMount, GlobalConfig = false, false, &Config{}
	target := "/var/lib/kubelet/pods/app/volumes/kubernetes.io~csi/pv-a/mount"
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Namespace: "system", Name: "shared",
		Labels:      map[string]string{common.PodUniqueIdLabelKey: "fs"},
		Annotations: map[string]string{common.UniqueId: "fs", common.JuicefsMountShareMode: "fsShareMount", util.GetReferenceKey(target): target},
	}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Command: []string{"sh", "-c", "exec /sbin/mount.juicefs fs /jfs/fs -o subdir=/team"}}}}}
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-a"}}
	pv.Spec.CSI = &corev1.CSIPersistentVolumeSource{VolumeHandle: "vol", VolumeAttributes: map[string]string{"mountOptions": "debug,subdir=/team", "subPath": "vol"}}
	pv.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadOnlyMany}
	pv.Spec.MountOptions = []string{"cache-size=1024"}
	saved := JfsSetting{Options: []string{"subdir=/team"}, Attr: &PodAttr{}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: pod.Namespace, Name: "juicefs-fs-secret"}, Data: map[string][]byte{"jfsSettings": []byte(saved.String())}}
	for _, objects := range [][]runtime.Object{{pv}, {pv, secret}} {
		client := &k8sclient.K8sClient{Interface: fake.NewSimpleClientset(objects...)}
		got, err := GenSettingAttrWithMountPod(t.Context(), client, pod)
		if assert.NoError(t, err) {
			assert.ElementsMatch(t, []string{"ro", "debug", "subdir=/team", "cache-size=1024"}, got.Options)
		}
	}
	delete(pod.Annotations, util.GetReferenceKey(target))
	pod.Annotations["example.com/previous-target"] = target
	assert.Empty(t, MountPodPVName(pod))
}

func TestMergeMountOptionsIsolation(t *testing.T) {
	patch := make([]string, 1, 3)
	patch[0] = "subdir=/team"
	merged := mergeMountOptions([]string{"subdir=/old", "debug"}, patch)
	assert.Equal(t, []string{"subdir=/team", "debug"}, merged)
	merged[0] = "changed"
	assert.Equal(t, []string{"subdir=/team", "", ""}, patch[:3])
	assert.Equal(t, []string{}, mergeMountOptions(nil, nil))
}

func TestRestoredVolumeQuotaPath(t *testing.T) {
	for _, tc := range []struct {
		opts []string
		want string
	}{
		{nil, "data"},
		{[]string{"subdir=/team data", "debug"}, "/team data/data"},
		{[]string{"debug,subdir=/team"}, "/team/data"},
		{[]string{"subdir=/first", "subdir=/team/${VOLUME_ID}"}, "/team/pv/data"},
	} {
		setting := JfsSetting{VolumeId: "pv", Options: tc.opts, SubPath: "data"}
		if got := setting.QuotaPath(); got != tc.want {
			t.Errorf("QuotaPath() = %q, want %q", got, tc.want)
		}
	}
}

func TestCheckRestoredSubdir(t *testing.T) {
	const conflict = "conflicting subdir"
	for _, tc := range []struct {
		name, saved string
		options     []string
		shared      bool
		wantErr     string
	}{
		{"matching option last", "/a", []string{"subdir=/z", "subdir=/a"}, false, conflict},
		{"matching option first", "/a", []string{"subdir=/a", "subdir=/z"}, false, conflict},
		{"conflict in middle", "/a", []string{"subdir=/a", "subdir=/z", "subdir=/a"}, false, conflict},
		{"equivalent paths", "/a", []string{"subdir=/a/", "subdir=/a"}, false, ""},
		{"equivalent template", "/a", []string{"subdir=/${VOLUME_ID}", "subdir=/a/"}, false, ""},
		{"template conflict", "/a", []string{"subdir=/${SUB_PATH}", "subdir=/a"}, false, conflict},
		{"root", "/", nil, false, ""},
		{"missing option", "/a", nil, false, "restored volume directory"},
		{"ordinary volume", "", []string{"subdir=/z", "subdir=/a"}, false, ""},
		{"shared grouped option", "/a", []string{"debug,subdir=/a"}, true, ""},
		{"shared conflict", "/a", []string{"debug,subdir=/z", "subdir=/a"}, true, conflict},
		{"non-shared grouped option", "/a", []string{"debug,subdir=/a"}, false, "separate mountOptions entry"},
		{"unrelated template", "/a", []string{"cache-dir=${MOUNT_POINT}", "subdir=/a"}, false, ""},
		{"unresolved mount point", "/", []string{"subdir=${MOUNT_POINT}"}, false, "MOUNT_POINT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := JfsSetting{VolumeId: "a", SubPath: "data", Options: tc.options, PV: &corev1.PersistentVolume{}, Attr: &PodAttr{}}
			if tc.shared {
				s.MountShareMode = "fsShareMount"
			}
			attrs := map[string]string{common.RestoredSubdirKey: tc.saved}
			check := func() {
				t.Helper()
				err := s.CheckRestoredSubdir(attrs)
				if tc.wantErr != "" {
					assert.ErrorContains(t, err, tc.wantErr)
				} else {
					assert.NoError(t, err)
				}
			}
			check()
			s.SetMountPodHash()
			check()
		})
	}
}
