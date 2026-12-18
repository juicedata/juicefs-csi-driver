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

package juicefs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/juicefs/mount/builder"
	k8s "github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
)

const (
	testSnapshotID = "snapshot-f939e0ca-7a7e-49dc-aebf-5567ca9aa7f5"
	testSourceVol  = "pvc-source"
)

func fastSnapshotPoll(t *testing.T) {
	t.Helper()
	orig := snapshotJobPollInterval
	snapshotJobPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { snapshotJobPollInterval = orig })
}

func newTestJuicefsForRestore(t *testing.T) (*juicefs, *fake.Clientset) {
	t.Helper()

	fastSnapshotPoll(t)
	origNamespace := config.Namespace
	origMountImage := config.DefaultEEMountImage
	origNodeName := config.NodeName

	config.Namespace = "kube-system"
	config.DefaultEEMountImage = "juicedata/mount:ee-5.1.0"
	config.NodeName = ""

	t.Cleanup(func() {
		config.Namespace = origNamespace
		config.DefaultEEMountImage = origMountImage
		config.NodeName = origNodeName
	})

	t.Setenv("JFS_NO_UPDATE_CONFIG", "")

	fakeClient := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "juicefs-snapshot-" + testSnapshotID + "-secret", Namespace: config.Namespace},
		Data:       map[string][]byte{"jfsSettings": []byte(`{"VolumeId":"` + testSourceVol + `"}`)},
	})
	j := &juicefs{
		K8sClient: &k8s.K8sClient{Interface: fakeClient},
	}
	return j, fakeClient
}

// restoreTo bounds each call well below RestoreSnapshot's own 120s wait,
// so a regression fails quickly instead of hanging the test.
func restoreTo(ctx context.Context, j *juicefs, targetVol string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	secrets := map[string]string{
		"name":   "test-fs",
		"token":  "test-token",
		"bucket": "http://127.0.0.1:9000/test",
	}
	return j.RestoreSnapshot(ctx, testSnapshotID, testSourceVol, targetVol, targetVol, secrets, nil)
}

func completeJob(job *batchv1.Job) {
	job.Status.Succeeded = 1
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
}

func failJob(job *batchv1.Job) {
	job.Status.Failed = 4
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}
}

func terminateJob(job *batchv1.Job) {
	now := metav1.Now()
	job.DeletionTimestamp = &now
}

// seedRestoreJob creates the restore Job for targetVol before RestoreSnapshot runs,
// as if left over from an earlier attempt.
func seedRestoreJob(t *testing.T, client *fake.Clientset, targetVol string, mutators ...func(*batchv1.Job)) *batchv1.Job {
	t.Helper()
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name:      builder.GenRestoreJobName(testSnapshotID, targetVol),
		Namespace: config.Namespace,
	}}
	job.Labels = map[string]string{"app": "juicefs-restore", "snapshot": testSnapshotID}
	job.Spec.Template.Spec.Containers = []corev1.Container{{
		Command: []string{"sh", "-c", fmt.Sprintf(`echo "Target Volume: %s"
%s test-fs /mnt/jfs -o background
juicefs clone -p /mnt/jfs/.snapshots/%s/%s /mnt/jfs/%s`, targetVol, config.JfsMountPath, testSourceVol, testSnapshotID, targetVol)},
		Env: []corev1.EnvVar{{Name: "token", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "juicefs-snapshot-" + testSnapshotID + "-secret"}, Key: "token",
		}}}},
	}}
	for _, m := range mutators {
		m(job)
	}
	if _, err := client.BatchV1().Jobs(config.Namespace).Create(context.Background(), job, metav1.CreateOptions{}); err != nil {
		t.Fatalf("failed to seed job: %v", err)
	}
	return job
}

// updateJobWhenCreated applies update to the Job once RestoreSnapshot has created it.
func updateJobWhenCreated(client *fake.Clientset, targetVol string, update func(*batchv1.Job)) {
	jobName := builder.GenRestoreJobName(testSnapshotID, targetVol)
	go func() {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			job, err := client.BatchV1().Jobs(config.Namespace).Get(context.Background(), jobName, metav1.GetOptions{})
			if err == nil {
				update(job)
				_, _ = client.BatchV1().Jobs(config.Namespace).Update(context.Background(), job, metav1.UpdateOptions{})
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
}

// Restoring the same snapshot into a second volume must not reuse the first volume's Job.
func TestRestoreSnapshot_SeparateJobPerTargetVolume(t *testing.T) {
	j, client := newTestJuicefsForRestore(t)
	ctx := context.Background()

	seedRestoreJob(t, client, "pvc-target-1", completeJob) // still kept by TTL
	updateJobWhenCreated(client, "pvc-target-2", completeJob)

	if err := restoreTo(ctx, j, "pvc-target-2"); err != nil {
		t.Fatalf("RestoreSnapshot failed: %v", err)
	}
	job, err := client.BatchV1().Jobs(config.Namespace).Get(ctx, builder.GenRestoreJobName(testSnapshotID, "pvc-target-2"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("expected a separate Job for the second target: %v", err)
	}
	containers := job.Spec.Template.Spec.Containers
	if len(containers) == 0 || !strings.Contains(strings.Join(containers[0].Command, " "), "/mnt/jfs/pvc-target-2") {
		t.Fatalf("Job does not restore into pvc-target-2: %+v", containers)
	}
}

func TestRestoreSnapshot_ExistingJob(t *testing.T) {
	cases := []struct {
		name     string
		mutators []func(*batchv1.Job)
		wantErr  string
	}{
		{"completed", []func(*batchv1.Job){completeJob}, ""},
		{"completed and terminating", []func(*batchv1.Job){completeJob, terminateJob}, ""},
		{"completed for another directory", []func(*batchv1.Job){completeJob, func(job *batchv1.Job) {
			job.Spec.Template.Spec.Containers[0].Command[2] += "/previous"
		}}, "different source or destination"},
		{"terminating before completion", []func(*batchv1.Job){terminateJob}, "being deleted"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			j, client := newTestJuicefsForRestore(t)
			seedRestoreJob(t, client, "pvc-target", tc.mutators...)

			err := restoreTo(context.Background(), j, "pvc-target")
			if tc.wantErr == "" && err != nil {
				t.Fatalf("expected success, got: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("expected error containing %q, got: %v", tc.wantErr, err)
			}
		})
	}
}

func TestRestoreSnapshot_FailedJobIsDeletedAndRetrySucceeds(t *testing.T) {
	j, client := newTestJuicefsForRestore(t)
	ctx := context.Background()
	const failedUID types.UID = "uid-failed"

	seedRestoreJob(t, client, "pvc-target", failJob, func(job *batchv1.Job) { job.UID = failedUID })

	// The delete must be pinned to the observed Job's UID so it cannot remove a replacement.
	var deleteUID types.UID
	client.PrependReactor("delete", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if p := action.(k8stesting.DeleteAction).GetDeleteOptions().Preconditions; p != nil && p.UID != nil {
			deleteUID = *p.UID
		}
		return false, nil, nil
	})

	if err := restoreTo(ctx, j, "pvc-target"); err == nil {
		t.Fatalf("expected error for failed Job")
	}
	if deleteUID != failedUID {
		t.Fatalf("expected delete precondition UID %q, got %q", failedUID, deleteUID)
	}
	if _, err := client.BatchV1().Jobs(config.Namespace).Get(ctx, builder.GenRestoreJobName(testSnapshotID, "pvc-target"), metav1.GetOptions{}); !k8serrors.IsNotFound(err) {
		t.Fatalf("expected failed Job to be deleted, got err=%v", err)
	}

	updateJobWhenCreated(client, "pvc-target", completeJob)
	if err := restoreTo(ctx, j, "pvc-target"); err != nil {
		t.Fatalf("expected retry to succeed, got: %v", err)
	}
}

// A failed pod while the Job is still retrying (no JobFailed condition) is not a terminal failure.
func TestRestoreSnapshot_WaitsThroughPodRetry(t *testing.T) {
	j, client := newTestJuicefsForRestore(t)
	ctx := context.Background()
	jobName := builder.GenRestoreJobName(testSnapshotID, "pvc-target")

	go func() {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			job, err := client.BatchV1().Jobs(config.Namespace).Get(ctx, jobName, metav1.GetOptions{})
			if err == nil {
				job.Status.Failed = 1
				job.Status.Active = 1
				_, _ = client.BatchV1().Jobs(config.Namespace).Update(ctx, job, metav1.UpdateOptions{})
				time.Sleep(40 * time.Millisecond)
				job.Status.Active = 0
				completeJob(job)
				_, _ = client.BatchV1().Jobs(config.Namespace).Update(ctx, job, metav1.UpdateOptions{})
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	if err := restoreTo(ctx, j, "pvc-target"); err != nil {
		t.Fatalf("expected success after pod retry, got: %v", err)
	}
}

// AlreadyExists on create followed by NotFound on get must fail fast instead of polling until timeout.
func TestRestoreSnapshot_VanishedJobFailsFast(t *testing.T) {
	j, client := newTestJuicefsForRestore(t)
	ctx := context.Background()

	client.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, k8serrors.NewAlreadyExists(batchv1.Resource("jobs"), "")
	})

	if err := restoreTo(ctx, j, "pvc-target"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected fast-fail not found error, got: %v", err)
	}
}

// Logs in the error must come only from pods controlled by the failed Job,
// not from leftover pods of an earlier Job with the same name.
func TestRestoreSnapshot_FailureLogsFromOwnedPodsOnly(t *testing.T) {
	cases := []struct {
		name     string
		podOwner types.UID
		wantLogs bool
	}{
		{"pod owned by failed Job", "uid-failed", true},
		{"pod owned by earlier Job", "uid-earlier", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			j, client := newTestJuicefsForRestore(t)
			ctx := context.Background()

			job := seedRestoreJob(t, client, "pvc-target", failJob, func(job *batchv1.Job) { job.UID = "uid-failed" })
			owner := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: job.Name, UID: tc.podOwner}}
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:            "restore-pod",
					Namespace:       config.Namespace,
					Labels:          map[string]string{"job": job.Name},
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(owner, batchv1.SchemeGroupVersion.WithKind("Job"))},
				},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "restore"}}},
			}
			if _, err := client.CoreV1().Pods(config.Namespace).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
				t.Fatalf("failed to seed pod: %v", err)
			}

			err := restoreTo(ctx, j, "pvc-target")
			if err == nil {
				t.Fatalf("expected error for failed Job")
			}
			// The fake clientset returns "fake logs" for any pod log request.
			if gotLogs := strings.Contains(err.Error(), "fake logs"); gotLogs != tc.wantLogs {
				t.Fatalf("logs in error = %v, want %v: %v", gotLogs, tc.wantLogs, err)
			}
		})
	}
}
