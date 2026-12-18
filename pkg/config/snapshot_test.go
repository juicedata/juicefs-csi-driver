/*
 Copyright 2024 Juicedata Inc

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
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPVCDeterminesMountSubdir(t *testing.T) {
	selector := &PVCSelector{MatchName: "target"}
	global := MountPodPatch{MountOptions: []string{"subdir=/shared"}}
	scoped := MountPodPatch{PVCSelector: selector, MountOptions: []string{"subdir=/custom"}}
	scopedRO := MountPodPatch{PVCSelector: selector, MountOptions: []string{"ro"}}
	for _, tc := range []struct {
		name    string
		patches []MountPodPatch
		want    bool
	}{
		{"only readonly", []MountPodPatch{scopedRO}, false},
		{"PVC-specific subdir", []MountPodPatch{scoped}, true},
		{"PVC rule clears global subdir", []MountPodPatch{global, scopedRO}, true},
		{"empty patch keeps global subdir", []MountPodPatch{global, {PVCSelector: selector, MountOptions: []string{}}}, false},
		{"overridden by global rule", []MountPodPatch{scoped, global}, false},
		{"explicit empty subdir", []MountPodPatch{{PVCSelector: selector, MountOptions: []string{"subdir="}}}, false},
		{"target node is unknown", []MountPodPatch{{PVCSelector: selector, NodeSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"pool": "other"}}, MountOptions: []string{"subdir=/other"}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{MountPodPatch: tc.patches}
			_, err := cfg.SnapshotSubdir(JfsSetting{}, nil, true)
			if got := err != nil; got != tc.want {
				t.Fatalf("ambiguous subdir = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSnapshotSubdirBeforePublication(t *testing.T) {
	node := &metav1.LabelSelector{MatchLabels: map[string]string{"pool": "worker"}}
	conditional := MountPodPatch{NodeSelector: node, MountOptions: []string{"subdir=/workers"}}
	global := MountPodPatch{MountOptions: []string{"subdir=/fixed"}}
	for _, tc := range []struct {
		name            string
		patches         []MountPodPatch
		want, errorText string
	}{
		{"different nodes", []MountPodPatch{conditional}, "", "publishing node"},
		{"broader worker rule replaces zone", []MountPodPatch{global, {NodeSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"pool": "worker", "zone": "a"}}, MountOptions: []string{"subdir=/old"}}, {NodeSelector: node, MountOptions: global.MountOptions}}, "/fixed", ""},
		{"same selector replaced", []MountPodPatch{global, conditional, {NodeSelector: node, MountOptions: global.MountOptions}}, "/fixed", ""},
		{"fixed for every node", []MountPodPatch{conditional, global}, "/fixed", ""},
		{"mount template", []MountPodPatch{{MountOptions: []string{"subdir=/x${MOUNT_POINT}"}}}, "", "MOUNT_POINT"},
		{"compound target subdir", []MountPodPatch{{MountOptions: []string{"debug,subdir=/data"}}}, "", "separate mountOptions entry"},
		{"unrelated template", []MountPodPatch{{MountOptions: []string{"cache-dir=${MOUNT_POINT}"}}}, "/", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{MountPodPatch: tc.patches}
			root, err := cfg.SnapshotSubdir(JfsSetting{}, nil, false)
			if tc.errorText != "" {
				assert.ErrorContains(t, err, tc.errorText)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, tc.want, root)
		})
	}
}

func TestSnapshotSubdirWithEmptyNodeSelector(t *testing.T) {
	cfg := Config{MountPodPatch: []MountPodPatch{{NodeSelector: &metav1.LabelSelector{}, MountOptions: []string{"subdir=/data"}}}}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"pool": "worker"}}}
	assert.Equal(t, []string{"subdir=/data"}, cfg.GenMountPodPatch(JfsSetting{}, false, node).MountOptions)
	assert.Empty(t, cfg.GenMountPodPatch(JfsSetting{}, false, nil).MountOptions)
	_, err := cfg.SnapshotSubdir(JfsSetting{}, nil, true)
	assert.ErrorContains(t, err, "omit nodeSelector")

	cfg.MountPodPatch[0].NodeSelector = nil
	assert.Equal(t, []string{"subdir=/data"}, cfg.GenMountPodPatch(JfsSetting{}, false, nil).MountOptions)
	root, err := cfg.SnapshotSubdir(JfsSetting{}, nil, true)
	assert.NoError(t, err)
	assert.Equal(t, "/data", root)
}
