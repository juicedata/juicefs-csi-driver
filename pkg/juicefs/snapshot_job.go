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

package juicefs

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/pkg/errors"
	batchv1 "k8s.io/api/batch/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/juicefs/mount/builder"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
	"github.com/juicedata/juicefs-csi-driver/pkg/util/resource"
)

const restoreIdentityKey = "juicefs.com/restore-operation"

var snapshotJobPollInterval = 2 * time.Second

type jobMatcher func(context.Context, *batchv1.Job) (bool, error)

type restoreJobSpec struct {
	snapshotID  string
	sourceID    string
	targetID    string
	archiveRoot string
	destination string
	identity    string
}

func operationID(fields ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(fields, "\x00"))))
}

func (j *juicefs) runSnapshotJob(ctx context.Context, job *batchv1.Job, identity string, legacy func(*batchv1.Job) bool) error {
	const key = "juicefs.com/snapshot-operation"
	job.Annotations = map[string]string{key: identity}
	if _, err := j.K8sClient.CreateJob(ctx, job); err != nil && !k8serrors.IsAlreadyExists(err) {
		return errors.Wrap(err, "failed to create snapshot job")
	}
	return j.waitForSnapshotJob(ctx, job.Namespace, job.Name, job.Labels["app"], func(_ context.Context, current *batchv1.Job) (bool, error) {
		if id, ok := current.Annotations[key]; ok {
			return id == identity, nil
		}
		return legacy != nil && legacy(current), nil
	})
}

func (j *juicefs) runRestoreJob(ctx context.Context, spec restoreJobSpec, setting *config.JfsSetting, secrets map[string]string) error {
	jobName := builder.GenRestoreJobName(spec.snapshotID, spec.targetID)
	jobBuilder := builder.NewSnapshotJobBuilder(setting, spec.archiveRoot)
	job := jobBuilder.NewJobForRestore(jobName, spec.snapshotID, spec.sourceID, spec.targetID, spec.destination)
	job.Annotations = map[string]string{restoreIdentityKey: spec.identity}
	matches := j.restoreMatcher(spec, jobBuilder, setting.UUID, secrets)

	legacy, err := j.K8sClient.GetJob(ctx, "juicefs-restore-"+spec.snapshotID, job.Namespace)
	if err != nil && !k8serrors.IsNotFound(err) {
		return err
	}
	var reuse bool
	if err == nil {
		reuse, err = matches(ctx, legacy)
		if err != nil {
			return err
		}
	}
	if reuse {
		if legacy.Status.Succeeded > 0 {
			return nil
		}
		jobName = legacy.Name
	} else if _, err := j.K8sClient.CreateJob(ctx, job); err != nil && !k8serrors.IsAlreadyExists(err) {
		return errors.Wrap(err, "failed to create restore job")
	}
	return j.waitForSnapshotJob(ctx, job.Namespace, jobName, "restore", matches)
}

func (j *juicefs) waitForSnapshotJob(ctx context.Context, namespace, jobName, operation string, matchesJob jobMatcher) error {
	log := util.GenLog(ctx, jfsLog, operation)
	waitCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	ticker := time.NewTicker(snapshotJobPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-waitCtx.Done():
			return errors.Wrapf(waitCtx.Err(), "waiting for %s job to complete", operation)
		case <-ticker.C:
		}
		jobStatus, err := j.K8sClient.GetJob(waitCtx, jobName, namespace)
		if err != nil {
			if k8serrors.IsNotFound(err) {
				return errors.Errorf("%s job %s not found", operation, jobName)
			}
			log.Error(err, "failed to get job, retrying", "jobName", jobName)
			continue
		}

		matches, err := matchesJob(waitCtx, jobStatus)
		if err != nil {
			return err
		}
		if !matches {
			return errors.Errorf("existing %s Job has a different source or destination", operation)
		}
		if resource.IsJobCompleted(jobStatus) || jobStatus.Status.Succeeded > 0 {
			log.Info("job completed successfully", "jobName", jobName)
			return nil
		}

		if jobStatus.DeletionTimestamp != nil {
			return errors.Errorf("%s job %s is being deleted", operation, jobName)
		}

		if resource.IsJobFailed(jobStatus) {
			return j.handleSnapshotFailure(waitCtx, jobStatus, operation)
		}

		log.Info("job still running", "jobName", jobName)
	}
}

func (j *juicefs) handleSnapshotFailure(ctx context.Context, job *batchv1.Job, operation string) error {
	if operation == "restore" || operation == "juicefs-delete-snapshot" {
		defer j.cleanupFailedSnapshotJob(ctx, job)
	}
	jobName, namespace := job.Name, job.Namespace
	var logs string
	pods, _ := j.K8sClient.ListPod(ctx, namespace, &metav1.LabelSelector{
		MatchLabels: map[string]string{"job": jobName},
	}, nil)
	for i := range pods {
		if len(pods[i].Spec.Containers) == 0 {
			continue
		}
		if job.UID != "" && !metav1.IsControlledBy(&pods[i], job) {
			continue
		}
		container := pods[i].Spec.Containers[0].Name
		for _, status := range pods[i].Status.ContainerStatuses {
			if status.Name != container {
				continue
			}
			terminated := cmp.Or(status.State.Terminated, status.LastTerminationState.Terminated)
			if terminated != nil && strings.TrimSpace(terminated.Message) == builder.SnapshotRootMountError {
				return errors.Errorf("%s job failed: %s", operation, builder.SnapshotRootMountError)
			}
		}
		if operation == "restore" && logs == "" {
			logs, _ = j.K8sClient.GetPodLog(ctx, pods[i].Name, namespace, container)
		}
	}
	if operation == "restore" {
		util.GenLog(ctx, jfsLog, operation).Error(nil, "restore job failed", "jobName", jobName, "logs", logs)
		if logs != "" {
			return errors.Errorf("restore job failed: %s", logs)
		}
	}
	return errors.Errorf("%s job failed", operation)
}

func (j *juicefs) cleanupFailedSnapshotJob(ctx context.Context, job *batchv1.Job) {
	if job.UID == "" {
		return
	}
	jobName, namespace := job.Name, job.Namespace
	log := util.GenLog(ctx, jfsLog, job.Labels["app"])
	delCtx, delCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer delCancel()
	if delErr := j.K8sClient.DeleteJobWithUID(delCtx, jobName, namespace, job.UID); delErr != nil {
		if k8serrors.IsConflict(delErr) {
			log.Info("failed job was already replaced, skipping cleanup", "jobName", jobName, "uid", job.UID)
		} else if !k8serrors.IsNotFound(delErr) {
			log.Error(delErr, "could not clean up failed job", "jobName", jobName)
		}
	}
}

func (j *juicefs) restoreMatcher(spec restoreJobSpec, current *builder.JobBuilder, uuid string, secrets map[string]string) jobMatcher {
	var legacyBuilder *builder.JobBuilder
	return func(ctx context.Context, existing *batchv1.Job) (bool, error) {
		if id, ok := existing.Annotations[restoreIdentityKey]; ok {
			return id == spec.identity, nil
		}
		script := current.LegacyRestoreScript(existing, spec.snapshotID, spec.sourceID, spec.targetID, spec.destination)
		if script == "" {
			return false, nil
		}
		if current.MatchesLegacyMount(script) {
			return true, nil
		}
		if legacyBuilder == nil {
			// Older drivers rendered the restore Job using the target volume's settings.
			setting, err := j.parseVolumeSettings(ctx, spec.targetID, spec.targetID, uuid, secrets, nil, nil)
			if err != nil {
				return false, errors.Wrap(err, "failed to get legacy restore settings")
			}
			if err := config.GenPodAttrWithCfg(setting, nil, true); err != nil {
				return false, err
			}
			legacyBuilder = builder.NewSnapshotJobBuilder(setting, spec.archiveRoot)
		}
		return legacyBuilder.MatchesLegacyMount(script), nil
	}
}
