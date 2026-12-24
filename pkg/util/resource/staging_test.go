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

package resource

import (
	"context"
	"os"
	"path"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/agiledragon/gomonkey/v2"
	corev1 "k8s.io/api/core/v1"

	"github.com/juicedata/juicefs-csi-driver/pkg/util"
)

func TestStagingUploaded(t *testing.T) {
	tests := []struct {
		name    string
		stats   *string
		wantErr string
	}{
		{name: "all uploaded", stats: ptr("juicefs_fuse_ops_total 42\njuicefs_staging_blocks 0\njuicefs_staging_block_bytes 0\n")},
		{name: "not uploaded", stats: ptr("juicefs_staging_blocks 3\njuicefs_staging_block_bytes 12582912\n"), wantErr: "3 staging blocks are not uploaded yet"},
		{name: "no count of staging blocks", stats: ptr("juicefs_fuse_ops_total 42\n"), wantErr: "no juicefs_staging_blocks"},
		{name: "count can't be parsed", stats: ptr("juicefs_staging_blocks NaN\n"), wantErr: "can't parse"},
		{name: "empty stats", stats: ptr(""), wantErr: "no juicefs_staging_blocks"},
		{name: "no stats", wantErr: "can't read"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mntPath := t.TempDir()
			patch := gomonkey.ApplyFunc(util.GetMountPathOfPod, func(pod corev1.Pod) (string, string, error) {
				return mntPath, "", nil
			})
			defer patch.Reset()
			if tt.stats != nil {
				if err := os.WriteFile(path.Join(mntPath, ".stats"), []byte(*tt.stats), 0444); err != nil {
					t.Fatal(err)
				}
			}

			err := StagingUploaded(context.TODO(), &corev1.Pod{})

			if tt.wantErr == "" && err != nil {
				t.Errorf("StagingUploaded() error = %v, want nil", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Errorf("StagingUploaded() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestStagingUploadedWithoutMountPath(t *testing.T) {
	err := StagingUploaded(context.TODO(), &corev1.Pod{})

	if err == nil {
		t.Errorf("StagingUploaded() of a pod with no mount command = nil, want an error")
	}
}

func TestStagingUploadedGivesUpOnAMountThatDoesNotAnswer(t *testing.T) {
	mntPath := t.TempDir()
	patch := gomonkey.ApplyFunc(util.GetMountPathOfPod, func(pod corev1.Pod) (string, string, error) {
		return mntPath, "", nil
	})
	defer patch.Reset()
	// opening a FIFO with no writer blocks, as a request to a hung mount does
	stats := path.Join(mntPath, ".stats")
	if err := syscall.Mkfifo(stats, 0644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// let the blocked reader go
		if f, err := os.OpenFile(stats, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
	})

	err := StagingUploaded(context.TODO(), &corev1.Pod{})

	if err == nil || !strings.Contains(err.Error(), "can't read") {
		t.Errorf("StagingUploaded() error = %v, want it can't read the stats", err)
	}
}

func TestStagingUploadedKeepsOneReadOfAMountThatDoesNotAnswer(t *testing.T) {
	patches := gomonkey.ApplyFunc(util.GetMountPathOfPod, func(pod corev1.Pod) (string, string, error) {
		return "/jfs/hung", "", nil
	})
	defer patches.Reset()
	var reads atomic.Int32
	answer := make(chan struct{})
	// the mount doesn't answer a read of its stats until answer is closed
	patches.ApplyFunc(os.ReadFile, func(string) ([]byte, error) {
		reads.Add(1)
		<-answer
		return []byte("juicefs_staging_blocks 0\n"), nil
	})
	defer func() {
		select {
		case <-answer:
		default:
			close(answer)
		}
	}()

	for i := 0; i < 5; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		err := StagingUploaded(ctx, &corev1.Pod{})
		cancel()
		if err == nil {
			t.Fatalf("StagingUploaded() = nil while the mount doesn't answer, want an error")
		}
	}
	if n := reads.Load(); n != 1 {
		t.Errorf("%d reads of the stats of the mount, want 1", n)
	}

	close(answer)
	// once the mount answers the read in flight, a check reads the stats again
	deadline := time.Now().Add(time.Second)
	for StagingUploaded(context.Background(), &corev1.Pod{}) != nil {
		if time.Now().After(deadline) {
			t.Fatalf("StagingUploaded() still fails after the mount answered")
		}
		time.Sleep(time.Millisecond)
	}
	if n := reads.Load(); n != 2 {
		t.Errorf("%d reads of the stats of the mount, want 2", n)
	}
}

func ptr(s string) *string {
	return &s
}
