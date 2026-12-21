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
	"fmt"
	"strings"

	"github.com/pkg/errors"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/juicefs/mount/builder"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
)

func validateSnapshotIDs(snapshotID, sourceVolumeID string) error {
	parts := strings.FieldsFunc(sourceVolumeID, func(r rune) bool { return r == '/' })
	if len(parts) == 0 {
		return errors.New("invalid snapshot source volume ID")
	}
	for _, id := range append(parts, snapshotID) {
		if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\x00") {
			return fmt.Errorf("invalid snapshot path component %q", id)
		}
	}
	return nil
}

// CreateSnapshot creates a snapshot using JuiceFS CLI clone command via a Job
func (j *juicefs) CreateSnapshot(ctx context.Context, snapshotID, sourceVolumeID string, secrets map[string]string, volCtx map[string]string) error {
	if err := validateSnapshotIDs(snapshotID, sourceVolumeID); err != nil {
		return err
	}
	log := util.GenLog(ctx, jfsLog, "CreateSnapshot")
	if j.K8sClient == nil || len(secrets) == 0 {
		return errors.New("snapshot requires Kubernetes and volume credentials")
	}
	jfsSetting, err := j.Settings(ctx, sourceVolumeID, sourceVolumeID, "", secrets, volCtx, nil)
	if err != nil {
		return errors.Wrap(err, "failed to get settings")
	}
	absolute, err := j.snapshotSourcePath(ctx, jfsSetting)
	if err != nil {
		return errors.Wrap(err, "failed to resolve snapshot source")
	}
	source, err := builder.RelativeSnapshotPath("/", absolute)
	if err != nil {
		return err
	}
	jobName := fmt.Sprintf("juicefs-snapshot-%s", snapshotID)
	jfsSetting.SecretName = jobName + "-secret"
	jobBuilder := builder.NewSnapshotJobBuilder(jfsSetting, "/")
	job := jobBuilder.NewJobForSnapshot(jobName, snapshotID, sourceVolumeID, source)
	secret := jobBuilder.NewSnapshotSecret()
	sourceID := operationID(jfsSetting.UUID, snapshotID, sourceVolumeID, "/", absolute)
	const sourceKey = "juicefs.com/snapshot-source"
	secret.Annotations = map[string]string{sourceKey: sourceID}
	var legacy func(*batchv1.Job) bool
	saved, err := j.K8sClient.CreateSecret(ctx, &secret)
	if k8serrors.IsAlreadyExists(err) {
		saved, err = j.K8sClient.GetSecret(ctx, secret.Name, secret.Namespace)
		if err != nil {
			return err
		}
		root, err := loadSnapshotSettings(ctx, saved, jfsSetting)
		if err != nil {
			return err
		}
		previous, known := saved.Annotations[sourceKey]
		if !known && root != builder.SnapshotMountRoot(jfsSetting.Options) {
			return fmt.Errorf("mount root differs from snapshot secret %s", secret.Name)
		}
		sourceID = operationID(jfsSetting.UUID, snapshotID, sourceVolumeID, root, absolute)
		if known && previous != sourceID {
			return errors.New("snapshot secret has a different source directory")
		}
		source, err = builder.RelativeSnapshotPath(root, absolute)
		if err != nil {
			return err
		}
		jobBuilder = builder.NewSnapshotJobBuilder(jfsSetting, root)
		job = jobBuilder.NewJobForSnapshot(jobName, snapshotID, sourceVolumeID, source)
		if !known {
			legacy = func(existing *batchv1.Job) bool {
				return jobBuilder.MatchesLegacySnapshot(existing, snapshotID, sourceVolumeID, source)
			}
		}
	} else if err != nil {
		return errors.Wrap(err, "failed to create snapshot secret")
	}
	log.Info("creating snapshot job", "jobName", jobName, "sourceVolume", sourceVolumeID, "snapshot", snapshotID)
	return j.runSnapshotJob(ctx, job, operationID(string(saved.UID), sourceID), legacy)
}

// RestoreSnapshot restores a volume from a snapshot.
// It waits for the restore Job to finish cloning the directory.
func (j *juicefs) RestoreSnapshot(ctx context.Context, snapshotID, sourceVolumeID, targetVolumeID string, targetPath string, secrets map[string]string, volCtx map[string]string) error {
	if err := validateSnapshotIDs(snapshotID, sourceVolumeID); err != nil {
		return err
	}
	log := util.GenLog(ctx, jfsLog, "RestoreSnapshot")
	log.Info("restoring volume from snapshot", "snapshotID", snapshotID, "sourceVolumeID", sourceVolumeID, "targetVolumeID", targetVolumeID)

	if j.K8sClient == nil || len(secrets) == 0 {
		return errors.New("restore requires Kubernetes and volume credentials")
	}
	jfsSetting, err := j.Settings(ctx, sourceVolumeID, sourceVolumeID, "", secrets, nil, nil)
	if err != nil {
		return errors.Wrap(err, "failed to get settings")
	}

	targetRoot, absolute, err := j.resolveRestoreTarget(ctx, jfsSetting, targetVolumeID, targetPath, volCtx)
	if err != nil {
		return err
	}
	jfsSetting.SecretName = fmt.Sprintf("juicefs-snapshot-%s-secret", snapshotID)
	secret, err := j.K8sClient.GetSecret(ctx, jfsSetting.SecretName, jfsSetting.Attr.Namespace)
	if err != nil {
		return errors.Wrap(err, "failed to read snapshot secret")
	}
	archiveRoot, err := loadSnapshotSettings(ctx, secret, jfsSetting)
	if err != nil {
		return err
	}
	destination, err := builder.RelativeSnapshotPath(archiveRoot, absolute)
	if err != nil {
		return errors.Wrap(err, "invalid restore target")
	}
	spec := restoreJobSpec{
		snapshotID: snapshotID, sourceID: sourceVolumeID, targetID: targetVolumeID,
		archiveRoot: archiveRoot, destination: destination,
		identity: operationID(string(secret.UID), jfsSetting.UUID, snapshotID, sourceVolumeID, targetVolumeID, archiveRoot, absolute),
	}
	if err := j.runRestoreJob(ctx, spec, jfsSetting, secrets); err != nil {
		return err
	}
	if volCtx != nil {
		volCtx[common.RestoredSubdirKey] = targetRoot
	}
	return nil
}

func (j *juicefs) DeleteSnapshot(ctx context.Context, snapshotID, sourceVolumeID string, secrets map[string]string) error {
	if err := validateSnapshotIDs(snapshotID, sourceVolumeID); err != nil {
		return err
	}
	if j.K8sClient == nil {
		return errors.New("snapshot deletion requires Kubernetes")
	}
	name := fmt.Sprintf("juicefs-snapshot-%s-secret", snapshotID)
	secret, err := j.K8sClient.GetSecret(ctx, name, config.Namespace)
	if err != nil {
		return client.IgnoreNotFound(err)
	}
	if len(secrets) == 0 {
		return errors.New("snapshot deletion requires volume credentials")
	}
	setting, err := j.Settings(ctx, sourceVolumeID, sourceVolumeID, "", secrets, nil, nil)
	if err != nil {
		return errors.Wrap(err, "failed to get settings")
	}
	setting.SecretName = secret.Name
	root, err := loadSnapshotSettings(ctx, secret, setting)
	if err != nil {
		return err
	}
	job := builder.NewSnapshotJobBuilder(setting, root).NewJobForDeleteSnapshot("juicefs-delete-"+snapshotID, snapshotID, sourceVolumeID)
	// Older delete Jobs could succeed without checking whether the archive was removed.
	id := operationID("delete-v2", string(secret.UID), setting.UUID, snapshotID, sourceVolumeID, root)
	if err := j.runSnapshotJob(ctx, job, id, nil); err != nil {
		return err
	}
	opts := metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &secret.UID, ResourceVersion: &secret.ResourceVersion}}
	return client.IgnoreNotFound(j.CoreV1().Secrets(secret.Namespace).Delete(ctx, secret.Name, opts))
}

func loadSnapshotSettings(ctx context.Context, secret *corev1.Secret, target *config.JfsSetting) (string, error) {
	var saved config.JfsSetting
	if err := config.GlobalConfig.CheckSnapshotEndpoint(*target, false); err != nil {
		return "", err
	}
	if err := saved.Load(string(secret.Data["jfsSettings"])); err != nil {
		return "", fmt.Errorf("invalid settings in snapshot secret %s: %w", secret.Name, err)
	}
	if saved.VolumeId != target.VolumeId {
		return "", fmt.Errorf("snapshot secret %s belongs to a different source volume", secret.Name)
	}
	if saved.IsCe != target.IsCe {
		return "", errors.New("snapshot and target use different filesystem editions")
	}
	if saved.IsCe {
		saved.Source = string(secret.Data["metaurl"])
		if saved.Source == "" {
			return "", errors.New("snapshot filesystem metadata URL is missing")
		}
		if !strings.Contains(saved.Source, "://") {
			saved.Source = "redis://" + saved.Source
		}
		actual, err := config.GetJfsVolUUID(ctx, &saved)
		if err != nil || actual == "" || (saved.UUID != "" && saved.UUID != actual) {
			return "", errors.New("cannot verify the snapshot filesystem at the saved metadata URL")
		}
		saved.UUID = actual
	} else {
		saved.UUID = cmp.Or(saved.UUID, saved.Name, target.UUID)
		if string(secret.Data["BASE_URL"]) != saved.Envs["BASE_URL"] {
			return "", errors.New("snapshot filesystem console changed")
		}
	}
	if !saved.SameFilesystem(target) {
		return "", errors.New("snapshot and target must use the same JuiceFS filesystem")
	}
	// The Job references the snapshot Secret, which may have different keys than the volume Secret.
	target.FormatCmd, target.FormatOptions = saved.FormatCmd, saved.FormatOptions
	target.SecretKey, target.SecretKey2 = saved.SecretKey, saved.SecretKey2
	target.Token, target.Passphrase = saved.Token, saved.Passphrase
	target.InitConfig, target.EncryptRsaKey = saved.InitConfig, saved.EncryptRsaKey
	target.Envs, target.Configs = saved.Envs, saved.Configs

	// Older secrets stored the pre-expansion Job options. Snapshot Jobs had an empty MountPath.
	saved.MountPath = ""
	options := config.ReplaceMountPodTemplate(strings.Join(saved.Options, ","), saved)
	return builder.SnapshotMountRoot(strings.Split(options, ",")), nil
}
