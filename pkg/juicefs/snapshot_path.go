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
	"fmt"
	"path"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/juicefs/mount/builder"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
)

func snapshotVolumePath(volume config.JfsSetting, options []string, unknownPVC bool) (string, error) {
	root, err := config.GlobalConfig.SnapshotSubdir(volume, options, unknownPVC)
	if err != nil {
		return "", err
	}
	if slices.Contains(strings.Split(volume.SubPath, "/"), "..") {
		return "", fmt.Errorf("invalid volume subPath %q", volume.SubPath)
	}
	return path.Join(root, volume.SubPath), nil
}

func publishedMountRoot(options []string) (string, error) {
	if len(options) == 0 || strings.ContainsAny(strings.Join(options, ","), "'\"\\$`") {
		return "", fmt.Errorf("cannot determine mounted directory")
	}
	root := "/"
	for _, opt := range options {
		if v, ok := config.SubdirOption(opt); ok {
			root = path.Join("/", v)
		}
	}
	return root, nil
}

func (j *juicefs) checkSidecarSnapshotPath(ctx context.Context, pvc *corev1.PersistentVolumeClaim, expected string) error {
	options := metav1.ListOptions{
		Limit: 250,
		FieldSelector: fields.AndSelectors(
			fields.OneTermNotEqualSelector("status.phase", string(corev1.PodSucceeded)),
			fields.OneTermNotEqualSelector("status.phase", string(corev1.PodFailed)),
		).String(),
	}
	for {
		page, err := j.CoreV1().Pods(pvc.Namespace).List(ctx, options)
		if err != nil {
			return err
		}
		for i := range page.Items {
			if err := checkSnapshotPod(&page.Items[i], pvc.Name, expected); err != nil {
				return err
			}
		}
		if page.Continue == "" {
			return nil
		}
		options.Continue = page.Continue
	}
}

func checkSnapshotPod(pod *corev1.Pod, claim, expected string) error {
	if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
		return nil
	}
	for _, group := range [][]corev1.Container{pod.Spec.Containers, pod.Spec.InitContainers} {
		for k := range group {
			c := &group[k]
			if c.Name != common.MountContainerName && !strings.HasPrefix(c.Name, common.MountContainerName+"-") {
				continue
			}
			if !builder.UsesSidecarScript(c, pod.Spec.Volumes, claim) {
				continue
			}
			_, argv, known, err := config.EffectiveSidecarState(pod, *c)
			if err != nil {
				return fmt.Errorf("sidecar %s/%s: %w", pod.Name, c.Name, err)
			}
			if known {
				if len(argv) < 3 || argv[len(argv)-2] != "-o" {
					return fmt.Errorf("cannot determine upgraded sidecar directory for %s/%s", pod.Name, c.Name)
				}
				root, err := publishedMountRoot(strings.Split(argv[len(argv)-1], ","))
				if err != nil || root != expected {
					return fmt.Errorf("upgraded sidecar %s/%s and snapshot source disagree for PVC %s", pod.Name, c.Name, claim)
				}
				continue
			}
			root, err := publishedMountRoot(util.GetMountOptionsOfContainer(c))
			if err != nil {
				return fmt.Errorf("sidecar %s/%s: %w", pod.Name, c.Name, err)
			}
			if root != expected {
				return fmt.Errorf("sidecar %s/%s and snapshot source disagree for PVC %s", pod.Name, c.Name, claim)
			}
		}
	}
	return nil
}
