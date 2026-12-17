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
	"context"

	"github.com/pkg/errors"
	batchv1 "k8s.io/api/batch/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/juicefs/mount/builder"
)

func (j *juicefs) findLegacyRestoreJob(ctx context.Context, snapshotID, namespace string, matches jobMatcher) (*batchv1.Job, error) {
	legacy, err := j.K8sClient.GetJob(ctx, "juicefs-restore-"+snapshotID, namespace)
	if k8serrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ok, err := matches(ctx, legacy)
	if err != nil || !ok {
		return nil, err
	}
	return legacy, nil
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
			legacyBuilder = builder.NewRestoreJobBuilder(setting, spec.archiveRoot)
		}
		return legacyBuilder.MatchesLegacyMount(script), nil
	}
}
