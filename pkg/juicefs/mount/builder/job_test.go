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
)

func TestGenRestoreJobName(t *testing.T) {
	snap := "snapshot-f939e0ca-7a7e-49dc-aebf-5567ca9aa7f5"
	vol := "pvc-04bfc12c-7a7e-49dc-aebf-5567ca9aa7f5"
	name := GenRestoreJobName(snap, vol)

	if got := GenRestoreJobName(snap, vol); got != name {
		t.Fatalf("not deterministic: %q != %q", got, name)
	}
	for _, other := range []string{
		GenRestoreJobName(snap, "pvc-other"),
		GenRestoreJobName("snapshot-other", vol),
	} {
		if other == name {
			t.Fatalf("expected distinct names, both got %q", name)
		}
	}
	if GenRestoreJobName("snap-a", "vol") == GenRestoreJobName("snap", "a-vol") {
		t.Fatalf("expected distinct names across separator boundary")
	}

	if !strings.HasPrefix(name, "juicefs-restore-") {
		t.Errorf("%q: missing juicefs-restore- prefix", name)
	}
	// Used as both the Job name and the pod "job" label value.
	if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
		t.Errorf("%q is not a valid DNS-1123 label: %v", name, errs)
	}
	if errs := validation.IsValidLabelValue(name); len(errs) > 0 {
		t.Errorf("%q is not a valid label value: %v", name, errs)
	}
}
