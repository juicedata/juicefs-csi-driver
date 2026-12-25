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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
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

func runDeleteDirectory(t *testing.T, root, target, cli string) error {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sh", "-ec", deleteDirectory, "delete", target, "", cli)
	cmd.Dir = root
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Logf("%s", output)
	}
	return err
}

func TestDeleteDirectory(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "team data", "dir *")
	outside := filepath.Join(root, "outside")
	require.NoError(t, os.WriteFile(outside, []byte("keep"), 0600))

	require.NoError(t, runDeleteDirectory(t, root, target, "false"))
	for _, cli := range []string{"false", "true"} {
		require.NoError(t, os.MkdirAll(target, 0700))
		require.NoError(t, os.Symlink(outside, filepath.Join(target, "link")))
		require.NoError(t, os.WriteFile(filepath.Join(target, "file"), nil, 0600))
		require.NoError(t, runDeleteDirectory(t, root, target, cli))
		require.NoDirExists(t, target)
		require.FileExists(t, outside)
		require.NoError(t, runDeleteDirectory(t, root, target, cli))
	}
}

func TestDeleteDirectoryRejectsUnexpectedPaths(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "actual")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "child"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "file"), nil, 0600))
	for name, dest := range map[string]string{"link": "actual", "broken": "missing", "loop": "loop", "filelink": "file"} {
		require.NoError(t, os.Symlink(dest, filepath.Join(root, name)))
	}
	for _, name := range []string{"file", "filelink", "broken", "link", "link/child", "loop/child", "file/child", "."} {
		t.Run(name, func(t *testing.T) {
			require.Error(t, runDeleteDirectory(t, root, filepath.Join(root, name), "false"))
			_, err := os.Lstat(filepath.Join(root, strings.Split(name, "/")[0]))
			require.NoError(t, err)
			require.DirExists(t, filepath.Join(dir, "child"))
		})
	}
}

func TestDeleteDirectoryLookupFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can traverse directories without search permission")
	}
	root := t.TempDir()
	parent := filepath.Join(root, "private")
	target := filepath.Join(parent, "snapshot")
	require.NoError(t, os.MkdirAll(target, 0700))
	require.NoError(t, os.Chmod(parent, 0000))
	t.Cleanup(func() { require.NoError(t, os.Chmod(parent, 0700)) })
	require.Error(t, runDeleteDirectory(t, root, target, "false"))
	require.NoError(t, os.Chmod(parent, 0700))
	require.DirExists(t, target)
	require.NoError(t, runDeleteDirectory(t, root, target, "false"))
	require.NoDirExists(t, target)
}
