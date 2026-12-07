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

func newTestJuicefsForRestore(t *testing.T) (*juicefs, *fake.Clientset) {
	t.Helper()

	origPoll := restoreJobPollInterval
	origNamespace := config.Namespace
	origMountImage := config.DefaultEEMountImage
	origNodeName := config.NodeName

	restoreJobPollInterval = 10 * time.Millisecond
	config.Namespace = "kube-system"
	config.DefaultEEMountImage = "juicedata/mount:ee-5.1.0"
	config.NodeName = ""

	t.Cleanup(func() {
		restoreJobPollInterval = origPoll
		config.Namespace = origNamespace
		config.DefaultEEMountImage = origMountImage
		config.NodeName = origNodeName
	})

	t.Setenv("JFS_NO_UPDATE_CONFIG", "")

	fakeClient := fake.NewSimpleClientset()
	j := &juicefs{
		K8sClient: &k8s.K8sClient{Interface: fakeClient},
	}
	return j, fakeClient
}

func restoreTestSecrets() map[string]string {
	return map[string]string{
		"name":   "test-fs",
		"token":  "test-token",
		"bucket": "http://127.0.0.1:9000/test",
	}
}

func markJobStatusEventually(t *testing.T, client *fake.Clientset, namespace, jobName string, update func(*batchv1.Job)) {
	t.Helper()
	go func() {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			job, err := client.BatchV1().Jobs(namespace).Get(context.Background(), jobName, metav1.GetOptions{})
			if err == nil {
				update(job)
				_, _ = client.BatchV1().Jobs(namespace).Update(context.Background(), job, metav1.UpdateOptions{})
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
}

func TestRestoreSnapshot_SecondRestoreCreatesSeparateJob(t *testing.T) {
	j, fakeClient := newTestJuicefsForRestore(t)
	ctx := context.Background()

	snapshotID := "snapshot-f939e0ca-7a7e-49dc-aebf-5567ca9aa7f5"
	sourceVol := "pvc-5c021b71-7a7e-49dc-aebf-5567ca9aa7f5"
	targetVol1 := "pvc-04bfc12c-1111-49dc-aebf-5567ca9aa7f5"
	targetVol2 := "pvc-04bfc12c-2222-49dc-aebf-5567ca9aa7f5"

	jobName1 := builder.GenRestoreJobName(snapshotID, targetVol1)
	jobName2 := builder.GenRestoreJobName(snapshotID, targetVol2)
	if jobName1 == jobName2 {
		t.Fatalf("expected different job names for different target volumes, got %q", jobName1)
	}

	// First restore succeeds and its Job stays in the cluster (simulating 300s TTL).
	markJobStatusEventually(t, fakeClient, config.Namespace, jobName1, func(job *batchv1.Job) {
		job.Status.Succeeded = 1
		job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	})
	if err := j.RestoreSnapshot(ctx, snapshotID, sourceVol, targetVol1, targetVol1, restoreTestSecrets(), nil); err != nil {
		t.Fatalf("first RestoreSnapshot failed: %v", err)
	}

	// Second restore from the SAME snapshot into a different volume while Job 1 still exists.
	// It must create Job 2 and wait for Job 2 rather than succeeding immediately on Job 1.
	restore2Done := make(chan error, 1)
	go func() {
		restore2Done <- j.RestoreSnapshot(ctx, snapshotID, sourceVol, targetVol2, targetVol2, restoreTestSecrets(), nil)
	}()

	// Wait until Job 2 is created, verify RestoreSnapshot has not prematurely succeeded.
	var job2 *batchv1.Job
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var err error
		job2, err = fakeClient.BatchV1().Jobs(config.Namespace).Get(ctx, jobName2, metav1.GetOptions{})
		if err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if job2 == nil {
		t.Fatalf("expected second restore to create its own Job %q", jobName2)
	}
	select {
	case err := <-restore2Done:
		t.Fatalf("second RestoreSnapshot returned prematurely before Job 2 completed: %v", err)
	case <-time.After(30 * time.Millisecond):
	}

	cmd2 := strings.Join(job2.Spec.Template.Spec.Containers[0].Command, " ")
	if !strings.Contains(cmd2, "/mnt/jfs/"+targetVol2) {
		t.Fatalf("Job 2 command does not target %q:\n%s", targetVol2, cmd2)
	}

	// Complete Job 2 and verify second restore succeeds.
	job2.Status.Succeeded = 1
	job2.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	if _, err := fakeClient.BatchV1().Jobs(config.Namespace).Update(ctx, job2, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("failed to update Job 2 status: %v", err)
	}

	select {
	case err := <-restore2Done:
		if err != nil {
			t.Fatalf("second RestoreSnapshot failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for second RestoreSnapshot to complete")
	}
}

func TestRestoreSnapshot_IdempotentRetrySameTargetVolume(t *testing.T) {
	j, fakeClient := newTestJuicefsForRestore(t)
	ctx := context.Background()

	snapshotID := "snapshot-f939e0ca-7a7e-49dc-aebf-5567ca9aa7f5"
	sourceVol := "pvc-source"
	targetVol := "pvc-target-1"
	jobName := builder.GenRestoreJobName(snapshotID, targetVol)

	existingJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: config.Namespace,
		},
		Status: batchv1.JobStatus{
			Succeeded: 1,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
			},
		},
	}
	if _, err := fakeClient.BatchV1().Jobs(config.Namespace).Create(ctx, existingJob, metav1.CreateOptions{}); err != nil {
		t.Fatalf("failed to seed existing job: %v", err)
	}

	if err := j.RestoreSnapshot(ctx, snapshotID, sourceVol, targetVol, targetVol, restoreTestSecrets(), nil); err != nil {
		t.Fatalf("expected idempotent retry to succeed, got error: %v", err)
	}
}

func TestRestoreSnapshot_DeletesFailedJobAndAllowsRetry(t *testing.T) {
	j, fakeClient := newTestJuicefsForRestore(t)
	ctx := context.Background()

	snapshotID := "snapshot-f939e0ca-7a7e-49dc-aebf-5567ca9aa7f5"
	sourceVol := "pvc-source"
	targetVol := "pvc-target-retry"
	jobName := builder.GenRestoreJobName(snapshotID, targetVol)

	// Attempt 1: Job terminally fails.
	markJobStatusEventually(t, fakeClient, config.Namespace, jobName, func(job *batchv1.Job) {
		job.Status.Failed = 4
		job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}
	})
	err := j.RestoreSnapshot(ctx, snapshotID, sourceVol, targetVol, targetVol, restoreTestSecrets(), nil)
	if err == nil {
		t.Fatalf("expected first RestoreSnapshot attempt to fail")
	}

	// Failed Job must have been deleted so subsequent retries are not stuck on it.
	if _, getErr := fakeClient.BatchV1().Jobs(config.Namespace).Get(ctx, jobName, metav1.GetOptions{}); !k8serrors.IsNotFound(getErr) {
		t.Fatalf("expected failed Job %q to be deleted, got err=%v", jobName, getErr)
	}

	// Attempt 2: creates a new Job and succeeds.
	markJobStatusEventually(t, fakeClient, config.Namespace, jobName, func(job *batchv1.Job) {
		job.Status.Succeeded = 1
		job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	})
	if err := j.RestoreSnapshot(ctx, snapshotID, sourceVol, targetVol, targetVol, restoreTestSecrets(), nil); err != nil {
		t.Fatalf("expected second RestoreSnapshot attempt to succeed, got: %v", err)
	}
}

func TestRestoreSnapshot_CleansUpPreexistingFailedJob(t *testing.T) {
	j, fakeClient := newTestJuicefsForRestore(t)
	ctx := context.Background()

	snapshotID := "snapshot-f939e0ca-7a7e-49dc-aebf-5567ca9aa7f5"
	sourceVol := "pvc-source"
	targetVol := "pvc-target-stale-fail"
	jobName := builder.GenRestoreJobName(snapshotID, targetVol)

	// Seed a terminally failed Job left over from a previous crash/timeout.
	staleFailedJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: config.Namespace,
		},
		Status: batchv1.JobStatus{
			Failed: 4,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue},
			},
		},
	}
	if _, err := fakeClient.BatchV1().Jobs(config.Namespace).Create(ctx, staleFailedJob, metav1.CreateOptions{}); err != nil {
		t.Fatalf("failed to seed stale failed job: %v", err)
	}

	if err := j.RestoreSnapshot(ctx, snapshotID, sourceVol, targetVol, targetVol, restoreTestSecrets(), nil); err == nil {
		t.Fatalf("expected RestoreSnapshot to return error for preexisting failed job")
	}
	if _, err := fakeClient.BatchV1().Jobs(config.Namespace).Get(ctx, jobName, metav1.GetOptions{}); !k8serrors.IsNotFound(err) {
		t.Fatalf("expected preexisting failed job to be deleted, got err=%v", err)
	}

	markJobStatusEventually(t, fakeClient, config.Namespace, jobName, func(job *batchv1.Job) {
		job.Status.Succeeded = 1
		job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	})
	if err := j.RestoreSnapshot(ctx, snapshotID, sourceVol, targetVol, targetVol, restoreTestSecrets(), nil); err != nil {
		t.Fatalf("expected retry after deleting stale failed job to succeed, got: %v", err)
	}
}

func TestRestoreSnapshot_DoesNotFailPrematurelyDuringBackoffRetry(t *testing.T) {
	j, fakeClient := newTestJuicefsForRestore(t)
	ctx := context.Background()

	snapshotID := "snapshot-f939e0ca-7a7e-49dc-aebf-5567ca9aa7f5"
	sourceVol := "pvc-source"
	targetVol := "pvc-target-transient"
	jobName := builder.GenRestoreJobName(snapshotID, targetVol)

	// Simulate transient pod failure (Failed=1, Active=1, no JobFailed condition), then success.
	go func() {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			job, err := fakeClient.BatchV1().Jobs(config.Namespace).Get(ctx, jobName, metav1.GetOptions{})
			if err == nil {
				job.Status.Failed = 1
				job.Status.Active = 1
				_, _ = fakeClient.BatchV1().Jobs(config.Namespace).Update(ctx, job, metav1.UpdateOptions{})
				time.Sleep(40 * time.Millisecond)
				job.Status.Active = 0
				job.Status.Succeeded = 1
				job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
				_, _ = fakeClient.BatchV1().Jobs(config.Namespace).Update(ctx, job, metav1.UpdateOptions{})
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	if err := j.RestoreSnapshot(ctx, snapshotID, sourceVol, targetVol, targetVol, restoreTestSecrets(), nil); err != nil {
		t.Fatalf("expected RestoreSnapshot to wait through transient pod retry and succeed, got: %v", err)
	}
}

func TestRestoreSnapshot_TerminatingExistingJobReturnsError(t *testing.T) {
	j, fakeClient := newTestJuicefsForRestore(t)
	ctx := context.Background()

	snapshotID := "snapshot-f939e0ca-7a7e-49dc-aebf-5567ca9aa7f5"
	sourceVol := "pvc-source"
	targetVol := "pvc-target-terminating"
	jobName := builder.GenRestoreJobName(snapshotID, targetVol)

	now := metav1.Now()
	terminatingJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:              jobName,
			Namespace:         config.Namespace,
			DeletionTimestamp: &now,
		},
	}
	if _, err := fakeClient.BatchV1().Jobs(config.Namespace).Create(ctx, terminatingJob, metav1.CreateOptions{}); err != nil {
		t.Fatalf("failed to seed terminating job: %v", err)
	}

	err := j.RestoreSnapshot(ctx, snapshotID, sourceVol, targetVol, targetVol, restoreTestSecrets(), nil)
	if err == nil || !strings.Contains(err.Error(), "being deleted") {
		t.Fatalf("expected retryable deleting error, got: %v", err)
	}
}

func TestRestoreSnapshot_CompletedTerminatingJobSucceeds(t *testing.T) {
	j, fakeClient := newTestJuicefsForRestore(t)
	ctx := context.Background()

	snapshotID := "snapshot-f939e0ca-7a7e-49dc-aebf-5567ca9aa7f5"
	sourceVol := "pvc-source"
	targetVol := "pvc-target-completed-terminating"
	jobName := builder.GenRestoreJobName(snapshotID, targetVol)

	now := metav1.Now()
	completedTerminatingJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:              jobName,
			Namespace:         config.Namespace,
			DeletionTimestamp: &now,
		},
		Status: batchv1.JobStatus{
			Succeeded: 1,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
			},
		},
	}
	if _, err := fakeClient.BatchV1().Jobs(config.Namespace).Create(ctx, completedTerminatingJob, metav1.CreateOptions{}); err != nil {
		t.Fatalf("failed to seed completed terminating job: %v", err)
	}

	if err := j.RestoreSnapshot(ctx, snapshotID, sourceVol, targetVol, targetVol, restoreTestSecrets(), nil); err != nil {
		t.Fatalf("expected completed terminating job to succeed, got: %v", err)
	}
}

func TestRestoreSnapshot_DoesNotDeleteReplacedJobOnUIDMismatch(t *testing.T) {
	j, fakeClient := newTestJuicefsForRestore(t)
	ctx := context.Background()

	snapshotID := "snapshot-f939e0ca-7a7e-49dc-aebf-5567ca9aa7f5"
	sourceVol := "pvc-source"
	targetVol := "pvc-target-race"
	jobName := builder.GenRestoreJobName(snapshotID, targetVol)

	const (
		failedUID      types.UID = "uid-failed-1"
		replacementUID types.UID = "uid-replacement-2"
	)

	// Seed a terminally failed Job with failedUID.
	failedJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: config.Namespace,
			UID:       failedUID,
		},
		Status: batchv1.JobStatus{
			Failed: 4,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue},
			},
		},
	}
	if _, err := fakeClient.BatchV1().Jobs(config.Namespace).Create(ctx, failedJob, metav1.CreateOptions{}); err != nil {
		t.Fatalf("failed to seed failed job: %v", err)
	}

	// Simulate an overlapping restore deleting the failed Job and creating a new
	// running replacement Job while this call is collecting pod logs.
	replaced := false
	fakeClient.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if !replaced {
			replaced = true
			if err := fakeClient.Tracker().Delete(batchv1.SchemeGroupVersion.WithResource("jobs"), config.Namespace, jobName); err != nil {
				t.Errorf("failed to delete failed job in race simulation: %v", err)
			}
			replacementJob := &batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{
					Name:      jobName,
					Namespace: config.Namespace,
					UID:       replacementUID,
				},
				Status: batchv1.JobStatus{
					Active: 1,
				},
			}
			if err := fakeClient.Tracker().Add(replacementJob); err != nil {
				t.Errorf("failed to add replacement job in race simulation: %v", err)
			}
		}
		return false, nil, nil
	})

	// Enforce Kubernetes DeleteOptions.Preconditions.UID semantics on job deletion.
	var deletePreconditionUID types.UID
	conflictReturned := false
	fakeClient.PrependReactor("delete", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		delAction := action.(k8stesting.DeleteAction)
		opts := delAction.GetDeleteOptions()
		if opts.Preconditions != nil && opts.Preconditions.UID != nil {
			deletePreconditionUID = *opts.Preconditions.UID
			obj, err := fakeClient.Tracker().Get(batchv1.SchemeGroupVersion.WithResource("jobs"), delAction.GetNamespace(), delAction.GetName())
			if err != nil {
				return true, nil, err
			}
			currentJob := obj.(*batchv1.Job)
			if currentJob.UID != *opts.Preconditions.UID {
				conflictReturned = true
				return true, nil, k8serrors.NewConflict(
					batchv1.Resource("jobs"),
					delAction.GetName(),
					fmt.Errorf("Precondition failed: UID in precondition: %s, UID in object meta: %s", *opts.Preconditions.UID, currentJob.UID),
				)
			}
		}
		return false, nil, nil
	})

	if err := j.RestoreSnapshot(ctx, snapshotID, sourceVol, targetVol, targetVol, restoreTestSecrets(), nil); err == nil {
		t.Fatalf("expected RestoreSnapshot to return error for failed job")
	}

	if deletePreconditionUID != failedUID {
		t.Fatalf("expected delete precondition UID %q, got %q", failedUID, deletePreconditionUID)
	}
	if !conflictReturned {
		t.Fatalf("expected UID precondition conflict when deleting replaced job")
	}

	// Verify the replacement running Job was NOT deleted.
	survivingJob, err := fakeClient.BatchV1().Jobs(config.Namespace).Get(ctx, jobName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("expected replacement job to survive cleanup, got error: %v", err)
	}
	if survivingJob.UID != replacementUID {
		t.Fatalf("expected surviving job UID %q, got %q", replacementUID, survivingJob.UID)
	}
}

func TestRestoreSnapshot_DeletedJobFailsFast(t *testing.T) {
	j, fakeClient := newTestJuicefsForRestore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	snapshotID := "snapshot-f939e0ca-7a7e-49dc-aebf-5567ca9aa7f5"
	sourceVol := "pvc-source"
	targetVol := "pvc-target-vanished"
	jobName := builder.GenRestoreJobName(snapshotID, targetVol)

	// Simulate CreateJob observing AlreadyExists for a terminating Job that finishes
	// deleting before the first GetJob poll (so GetJob returns 404 NotFound).
	fakeClient.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, k8serrors.NewAlreadyExists(batchv1.Resource("jobs"), jobName)
	})

	err := j.RestoreSnapshot(ctx, snapshotID, sourceVol, targetVol, targetVol, restoreTestSecrets(), nil)
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected fast-fail not found error, got: %v", err)
	}
}

func TestRestoreSnapshot_CollectsLogsOnlyFromObservedFailedJob(t *testing.T) {
	j, fakeClient := newTestJuicefsForRestore(t)
	ctx := context.Background()

	snapshotID := "snapshot-f939e0ca-7a7e-49dc-aebf-5567ca9aa7f5"
	sourceVol := "pvc-source"
	targetVol := "pvc-target-pod-owner"
	jobName := builder.GenRestoreJobName(snapshotID, targetVol)

	failedJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: config.Namespace,
			UID:       "uid-failed-1",
		},
		Status: batchv1.JobStatus{
			Failed: 4,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue},
			},
		},
	}
	otherJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: config.Namespace,
			UID:       "uid-other-2",
		},
	}
	if _, err := fakeClient.BatchV1().Jobs(config.Namespace).Create(ctx, failedJob, metav1.CreateOptions{}); err != nil {
		t.Fatalf("failed to seed failed job: %v", err)
	}

	foreignPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "pod-a-other-job",
			Namespace:       config.Namespace,
			Labels:          map[string]string{"job": jobName},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(otherJob, batchv1.SchemeGroupVersion.WithKind("Job"))},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "other-job-container"}},
		},
	}
	ownedPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "pod-b-failed-job",
			Namespace:       config.Namespace,
			Labels:          map[string]string{"job": jobName},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(failedJob, batchv1.SchemeGroupVersion.WithKind("Job"))},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "failed-job-container"}},
		},
	}
	if _, err := fakeClient.CoreV1().Pods(config.Namespace).Create(ctx, foreignPod, metav1.CreateOptions{}); err != nil {
		t.Fatalf("failed to seed foreign pod: %v", err)
	}
	if _, err := fakeClient.CoreV1().Pods(config.Namespace).Create(ctx, ownedPod, metav1.CreateOptions{}); err != nil {
		t.Fatalf("failed to seed owned pod: %v", err)
	}

	var loggedContainers []string
	fakeClient.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() == "log" {
			if generic, ok := action.(k8stesting.GenericAction); ok {
				if opts, ok := generic.GetValue().(*corev1.PodLogOptions); ok {
					loggedContainers = append(loggedContainers, opts.Container)
				}
			}
		}
		return false, nil, nil
	})

	err := j.RestoreSnapshot(ctx, snapshotID, sourceVol, targetVol, targetVol, restoreTestSecrets(), nil)
	if err == nil || !strings.Contains(err.Error(), "fake logs") {
		t.Fatalf("expected failed restore error with logs, got: %v", err)
	}
	if len(loggedContainers) != 1 || loggedContainers[0] != "failed-job-container" {
		t.Fatalf("expected logs fetched only from failed-job-container, got: %v", loggedContainers)
	}
}
