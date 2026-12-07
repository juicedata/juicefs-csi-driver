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

package builder

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/juicedata/juicefs-csi-driver/pkg/config"
)

func TestGenRestoreJobName(t *testing.T) {
	snapshotID := "snapshot-f939e0ca-7a7e-49dc-aebf-5567ca9aa7f5"
	vol1 := "pvc-04bfc12c-7a7e-49dc-aebf-5567ca9aa7f5"
	vol2 := "pvc-99999999-7a7e-49dc-aebf-5567ca9aa7f5"

	name1 := GenRestoreJobName(snapshotID, vol1)
	name1Again := GenRestoreJobName(snapshotID, vol1)
	name2 := GenRestoreJobName(snapshotID, vol2)
	nameOtherSnap := GenRestoreJobName("snapshot-00000000-0000-0000-0000-000000000000", vol1)

	if name1 != name1Again {
		t.Fatalf("GenRestoreJobName is not deterministic: %q != %q", name1, name1Again)
	}
	if name1 == name2 {
		t.Fatalf("expected distinct Job names for different target volumes, got %q", name1)
	}
	if name1 == nameOtherSnap {
		t.Fatalf("expected distinct Job names for different snapshots, got %q", name1)
	}
	if GenRestoreJobName("snap-a", "vol") == GenRestoreJobName("snap", "a-vol") {
		t.Fatalf("expected distinct Job names across separator boundary")
	}

	cases := []struct {
		snapshotID     string
		targetVolumeID string
	}{
		{snapshotID, vol1},
		{strings.Repeat("s", 120), strings.Repeat("v", 120)},
		{"UPPER.Case_Snap/1", "UPPER.Case_Vol/2"},
	}
	for _, tc := range cases {
		got := GenRestoreJobName(tc.snapshotID, tc.targetVolumeID)
		if !strings.HasPrefix(got, "juicefs-restore-") {
			t.Errorf("GenRestoreJobName(%q, %q) = %q, missing prefix", tc.snapshotID, tc.targetVolumeID, got)
		}
		if errs := validation.IsDNS1123Label(got); len(errs) > 0 {
			t.Errorf("GenRestoreJobName(%q, %q) = %q is not a valid DNS-1123 label: %v", tc.snapshotID, tc.targetVolumeID, got, errs)
		}
		if errs := validation.IsValidLabelValue(got); len(errs) > 0 {
			t.Errorf("GenRestoreJobName(%q, %q) = %q is not a valid label value: %v", tc.snapshotID, tc.targetVolumeID, got, errs)
		}
	}
}

func TestNewJobForRestore(t *testing.T) {
	snapshotID := "snapshot-f939e0ca-7a7e-49dc-aebf-5567ca9aa7f5"
	sourceVol := "pvc-5c021b71-7a7e-49dc-aebf-5567ca9aa7f5"
	targetVol := "pvc-04bfc12c-7a7e-49dc-aebf-5567ca9aa7f5"
	targetPath := "pvc-04bfc12c-7a7e-49dc-aebf-5567ca9aa7f5"

	setting := &config.JfsSetting{
		IsCe:       true,
		Name:       "test-fs",
		Source:     "redis://127.0.0.1:6379/1",
		SecretName: "juicefs-snapshot-" + snapshotID + "-secret",
		Attr: &config.PodAttr{
			Namespace: "kube-system",
			Image:     "juicedata/mount:ce-v1.4.1",
		},
	}

	jobName := GenRestoreJobName(snapshotID, targetVol)
	job := NewJobBuilder(setting, 0).NewJobForRestore(jobName, snapshotID, sourceVol, targetVol, targetPath)

	if job.Name != jobName {
		t.Fatalf("job.Name = %q, want %q", job.Name, jobName)
	}
	if got := job.Labels["app"]; got != "juicefs-restore" {
		t.Errorf("label app = %q, want juicefs-restore", got)
	}
	if got := job.Labels["snapshot"]; got != snapshotID {
		t.Errorf("label snapshot = %q, want %q", got, snapshotID)
	}
	if got := job.Spec.Template.Labels["job"]; got != jobName {
		t.Errorf("pod template label job = %q, want %q", got, jobName)
	}
	cmd := strings.Join(job.Spec.Template.Spec.Containers[0].Command, " ")
	wantClone := "juicefs clone -p /mnt/jfs/.snapshots/" + sourceVol + "/" + snapshotID + " /mnt/jfs/" + targetPath
	if !strings.Contains(cmd, wantClone) {
		t.Errorf("job command does not contain %q:\n%s", wantClone, cmd)
	}
}
