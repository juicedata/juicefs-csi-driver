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

package grace

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	operatorcommon "github.com/juicedata/juicefs-operator/pkg/common"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
)

func TestValidateAndBuildMountOptions(t *testing.T) {
	base := []string{
		"foreground",
		"no-update",
		"subdir=pvc-123",
		"cache-dir=/var/jfsCache",
		"enable-acl",
		"cache-size=1024",
		"buffer-size=300",
	}

	tests := []struct {
		name        string
		current     []string
		requested   []string
		want        []string
		wantErrPart string
	}{
		{
			name:    "add modify and remove tunable options",
			current: base,
			requested: []string{
				"foreground",
				"no-update",
				"subdir=pvc-123",
				"cache-dir=/var/jfsCache",
				"enable-acl",
				"buffer-size=512",
				"verbose",
				"prefetch=4",
			},
			want: []string{
				"foreground",
				"no-update",
				"subdir=pvc-123",
				"cache-dir=/var/jfsCache",
				"enable-acl",
				"buffer-size=512",
				"verbose",
				"prefetch=4",
			},
		},
		{
			name:    "reinsert omitted CSI lifecycle locked options",
			current: base,
			requested: []string{
				"enable-acl",
				"buffer-size=512",
			},
			want: []string{
				"foreground",
				"no-update",
				"subdir=pvc-123",
				"cache-dir=/var/jfsCache",
				"enable-acl",
				"buffer-size=512",
			},
		},
		{
			name:    "reject removal of FUSE_INIT session option",
			current: base,
			requested: []string{
				"foreground",
				"no-update",
				"subdir=pvc-123",
				"cache-dir=/var/jfsCache",
				"buffer-size=512",
			},
			wantErrPart: `mount option "enable-acl" is bound to the active FUSE session`,
		},
		{
			name:    "reject modifying locked CSI option",
			current: base,
			requested: []string{
				"foreground",
				"no-update",
				"subdir=pvc-123",
				"cache-dir=/tmp/other",
				"enable-acl",
			},
			wantErrPart: `mount option "cache-dir" cannot be modified`,
		},
		{
			name:    "reject dynamically adding locked option",
			current: base,
			requested: []string{
				"foreground",
				"no-update",
				"subdir=pvc-123",
				"cache-dir=/var/jfsCache",
				"enable-acl",
				"enable-xattr",
			},
			wantErrPart: `mount option "enable-xattr" cannot be added dynamically`,
		},
		{
			name:    "allow active draining cache group worker with decommission",
			current: append(append([]string(nil), base...), "cache-group=cg1", "decommission"),
			requested: []string{
				"foreground",
				"no-update",
				"subdir=pvc-123",
				"cache-dir=/var/jfsCache",
				"enable-acl",
				"cache-group=cg1",
				"decommission",
				"verbose",
			},
			want: []string{
				"foreground",
				"no-update",
				"subdir=pvc-123",
				"cache-dir=/var/jfsCache",
				"enable-acl",
				"cache-group=cg1",
				"decommission",
				"verbose",
			},
		},
		{
			name:    "deduplicate tunable keys keeping last occurrence",
			current: base,
			requested: []string{
				"foreground",
				"no-update",
				"subdir=pvc-123",
				"cache-dir=/var/jfsCache",
				"enable-acl",
				"buffer-size=300",
				"buffer-size=600",
			},
			want: []string{
				"foreground",
				"no-update",
				"subdir=pvc-123",
				"cache-dir=/var/jfsCache",
				"enable-acl",
				"buffer-size=600",
			},
		},
		{
			name:    "reject conflicting duplicate locked option",
			current: base,
			requested: []string{
				"foreground",
				"no-update",
				"subdir=pvc-123",
				"cache-dir=/var/jfsCache",
				"cache-dir=/tmp/evil",
				"enable-acl",
			},
			wantErrPart: `mount option "cache-dir" cannot be modified`,
		},
		{
			name:    "reject comma inside option",
			current: base,
			requested: []string{
				"enable-acl",
				"buffer-size=300,cache-dir=/evil",
			},
			wantErrPart: "commas and control characters are not allowed",
		},
		{
			name:    "reject newline inside option",
			current: base,
			requested: []string{
				"enable-acl",
				"verbose\nfoo",
			},
			wantErrPart: "commas and control characters are not allowed",
		},
		{
			name:    "reject empty key",
			current: base,
			requested: []string{
				"enable-acl",
				"=123",
			},
			wantErrPart: "invalid mount option key",
		},
		{
			name:    "reject shell metacharacters in key",
			current: base,
			requested: []string{
				"enable-acl",
				"foo;bar=1",
			},
			wantErrPart: "invalid mount option key",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ValidateAndBuildMountOptions(tt.current, tt.requested)
			if tt.wantErrPart != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil (result=%v)", tt.wantErrPart, got)
				}
				var valErr *MountOptionsValidationError
				if !errors.As(err, &valErr) {
					t.Fatalf("expected *MountOptionsValidationError, got %T: %v", err, err)
				}
				if !strings.Contains(err.Error(), tt.wantErrPart) {
					t.Fatalf("error = %q, want substring %q", err.Error(), tt.wantErrPart)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !equalNormalizedOptions(got, tt.want) {
				t.Fatalf("ValidateAndBuildMountOptions() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildResetMountOptionsPreservesCurrentLockedOptions(t *testing.T) {
	baseline := []string{
		"foreground",
		"no-update",
		"cache-group=cg1",
		"cache-dir=/var/jfsCache",
		"enable-acl",
		"buffer-size=300",
		"prefetch=1",
	}
	// Active worker has operator-added decommission plus temporary tunable edits.
	current := []string{
		"foreground",
		"no-update",
		"cache-group=cg1",
		"cache-dir=/var/jfsCache",
		"enable-acl",
		"decommission",
		"buffer-size=1024",
		"verbose",
	}

	got, err := BuildResetMountOptions(current, baseline)
	if err != nil {
		t.Fatalf("BuildResetMountOptions() error = %v", err)
	}
	want := []string{
		"foreground",
		"no-update",
		"cache-group=cg1",
		"cache-dir=/var/jfsCache",
		"enable-acl",
		"decommission",
		"buffer-size=300",
		"prefetch=1",
	}
	if !equalNormalizedOptions(got, want) {
		t.Fatalf("BuildResetMountOptions() = %v, want %v", got, want)
	}
}

func TestParseBaselineMountSpec(t *testing.T) {
	t.Run("ee mount pod", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "kube-system",
				Name:      "juicefs-node-pvc-1",
				Labels:    map[string]string{common.PodTypeKey: common.PodTypeValue},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{
					Name:    common.MountContainerName,
					Image:   "juicedata/mount:ee-5.4.3-abcdef",
					Command: []string{"sh", "-c", "juicefs auth vol\nexec /sbin/mount.juicefs vol /jfs/pvc-1 -o foreground,no-update,cache-size=1024"},
				}},
			},
		}
		spec, err := parseBaselineMountSpec(pod, common.MountContainerName)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if spec.isCe || spec.binary != "/sbin/mount.juicefs" || spec.source != "vol" || spec.mountPath != "/jfs/pvc-1" {
			t.Fatalf("unexpected spec: %+v", spec)
		}
		wantOpts := []string{"foreground", "no-update", "cache-size=1024"}
		if !reflect.DeepEqual(spec.options, wantOpts) {
			t.Fatalf("options = %v, want %v", spec.options, wantOpts)
		}
	})

	t.Run("ce mount pod detected by image tag", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "kube-system",
				Name:      "juicefs-ce-pod",
				Labels:    map[string]string{common.PodTypeKey: common.PodTypeValue},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{
					Name:    common.MountContainerName,
					Image:   "juicedata/mount:ce-v1.2.1",
					Command: []string{"sh", "-c", "exec /bin/mount.juicefs redis://127.0.0.1 /jfs/pvc-1 -o foreground"},
				}},
			},
		}
		spec, err := parseBaselineMountSpec(pod, common.MountContainerName)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !spec.isCe {
			t.Fatal("expected isCe = true")
		}
	})

	t.Run("cache group worker v2 with legacy operator label", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: "cache",
				Name:      "cg-worker-0",
				Labels: map[string]string{
					common.PodTypeKey:             operatorcommon.LabelWorkerValue,
					operatorcommon.LabelManagedBy: "juicefs-cache-group-operator",
				},
				Annotations: map[string]string{
					operatorcommon.AnnoWorkerTemplate:  operatorcommon.WorkerTemplateV2,
					operatorcommon.AnnoWorkerMountOpts: "foreground,no-update,cache-group=cg1,buffer-size=300",
				},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{
					Name:    "juicefs-cg-worker",
					Image:   "juicedata/mount:ee-5.4.3",
					Command: []string{"sh", "-c", "exec /sbin/mount.juicefs myvol /mnt/jfs -o $(cat /etc/jfs/opts)"},
				}},
			},
		}
		spec, err := parseBaselineMountSpec(pod, "juicefs-cg-worker")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if spec.source != "myvol" || spec.mountPath != "/mnt/jfs" {
			t.Fatalf("unexpected spec: %+v", spec)
		}
		wantOpts := []string{"foreground", "no-update", "cache-group=cg1", "buffer-size=300"}
		if !reflect.DeepEqual(spec.options, wantOpts) {
			t.Fatalf("options = %v, want %v", spec.options, wantOpts)
		}
	})

	t.Run("non-mount pod rejected", func(t *testing.T) {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "app"},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
		}
		_, err := parseBaselineMountSpec(pod, "app")
		var valErr *MountOptionsValidationError
		if !errors.As(err, &valErr) {
			t.Fatalf("err = %T (%v), want *MountOptionsValidationError", err, err)
		}
	})
}

func TestMountRestartLogWatcher(t *testing.T) {
	t.Run("detects rollback after large verbose output with bounded buffer", func(t *testing.T) {
		pr, pw := io.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		watcher := newMountRestartLogWatcher(ctx, cancel, pr)
		defer watcher.Close()

		go func() {
			// Emit > 128 KiB of verbose logs before triggering rollback.
			noise := strings.Repeat("2026/12/20 verbose debug line for busy mount\n", 3000)
			_, _ = io.WriteString(pw, noise)
			_, _ = io.WriteString(pw, "2026/12/20 received signal hangup\n")
			_, _ = io.WriteString(pw, "2026/12/20 invalid option foo\n")
			_, _ = io.WriteString(pw, "2026/12/20 mount process with new args exited in 100ms, rollback to previous args\n")
			_ = pw.Close()
		}()

		select {
		case err := <-watcher.ErrCh():
			var valErr *MountOptionsValidationError
			if !errors.As(err, &valErr) {
				t.Fatalf("err = %T (%v), want *MountOptionsValidationError", err, err)
			}
			if !strings.Contains(err.Error(), "invalid option foo") {
				t.Fatalf("expected error to include preceding diagnostic line, got %q", err.Error())
			}
			if len(err.Error()) > maxRestartLogBufferBytes+512 {
				t.Fatalf("error message not bounded: len=%d", len(err.Error()))
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for rollback error from log watcher")
		}
	})

	t.Run("detects busy fuse session immediately", func(t *testing.T) {
		pr, pw := io.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		watcher := newMountRestartLogWatcher(ctx, cancel, pr)
		defer watcher.Close()

		go func() {
			_, _ = io.WriteString(pw, "received signal hangup\nFUSE session is busy, don't restart\n")
			_ = pw.Close()
		}()

		select {
		case err := <-watcher.ErrCh():
			var conflictErr *MountOptionsConflictError
			if !errors.As(err, &conflictErr) {
				t.Fatalf("err = %T (%v), want *MountOptionsConflictError", err, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for busy error from log watcher")
		}
	})

	t.Run("closes cleanly on cancel without leaking goroutine", func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pw.Close()
		ctx, cancel := context.WithCancel(context.Background())
		watcher := newMountRestartLogWatcher(ctx, cancel, pr)

		done := make(chan struct{})
		go func() {
			watcher.Close()
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("watcher.Close() blocked")
		}
		if err := watcher.Err(); err != nil {
			t.Fatalf("unexpected watcher.Err(): %v", err)
		}
	})
}
