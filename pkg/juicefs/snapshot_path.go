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

	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/juicefs/mount/builder"
	"github.com/juicedata/juicefs-csi-driver/pkg/sidecar"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
	"github.com/juicedata/juicefs-csi-driver/pkg/util/resource"
)

func snapshotVolumePath(volume config.JfsSetting, options []string, unknownPVC bool) (root, absolute string, err error) {
	if slices.Contains(strings.Split(volume.SubPath, "/"), "..") {
		return "", "", fmt.Errorf("invalid volume subPath %q", volume.SubPath)
	}
	root, err = config.GlobalConfig.SnapshotSubdir(volume, options, unknownPVC)
	if err != nil {
		return "", "", err
	}
	return root, path.Join(root, volume.SubPath), nil
}

func (j *juicefs) snapshotSourcePath(ctx context.Context, job *config.JfsSetting) (string, error) {
	if j.K8sClient == nil {
		return "", errors.New("Kubernetes client is required to resolve the snapshot source")
	}
	source := *job
	pvs, err := j.K8sClient.ListPersistentVolumesByVolumeHandle(ctx, job.VolumeId)
	if err != nil {
		return "", err
	}
	pvs = slices.DeleteFunc(pvs, func(pv corev1.PersistentVolume) bool {
		return pv.Spec.CSI.Driver != config.DriverName
	})
	if len(pvs) != 1 {
		return "", fmt.Errorf("expected one JuiceFS PV for volume handle %q, found %d", job.VolumeId, len(pvs))
	}
	source.PV, source.PVC = &pvs[0], nil
	if claim := source.PV.Spec.ClaimRef; claim != nil {
		source.PVC, err = j.K8sClient.GetPersistentVolumeClaim(ctx, claim.Name, claim.Namespace)
		if err != nil {
			return "", err
		}
		if claim.UID != "" && source.PVC.UID != claim.UID {
			return "", fmt.Errorf("claim UID changed for PV %s", source.PV.Name)
		}
	}

	if err := config.GlobalConfig.CheckSnapshotEndpoint(source, false); err != nil {
		return "", err
	}
	attrs := source.PV.Spec.CSI.VolumeAttributes
	source.SubPath = attrs["subPath"]
	if slices.Contains(strings.Split(source.SubPath, "/"), "..") {
		return "", fmt.Errorf("invalid volume subPath %q", source.SubPath)
	}
	consumers := make(map[string]string)
	published, err := j.publishedSnapshotPath(ctx, source, consumers)
	if err != nil {
		return "", err
	}
	if published == "" {
		_, published, err = snapshotVolumePath(source, config.VolumeMountOptions(attrs, source.PV.Spec.MountOptions), false)
		if err != nil {
			return "", err
		}
	}
	if saved := attrs[common.RestoredSubdirKey]; saved != "" && path.Join(saved, source.SubPath) != published {
		return "", errors.New("snapshot path differs from the restored volume directory")
	}
	if source.PVC != nil {
		if err := j.checkSnapshotConsumers(ctx, source.PVC, published, consumers); err != nil {
			return "", err
		}
	}
	return published, nil
}

func (j *juicefs) publishedSnapshotPath(ctx context.Context, source config.JfsSetting, consumers map[string]string) (string, error) {
	pods, err := j.K8sClient.ListPod(ctx, config.Namespace, &metav1.LabelSelector{MatchLabels: map[string]string{common.PodTypeKey: common.PodTypeValue}}, nil)
	if err != nil {
		return "", err
	}
	var published string
	needSecret := false
	for i := range pods {
		pod := &pods[i]
		if pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded {
			continue
		}
		for _, ref := range resource.GetAllRefKeys(*pod) {
			if config.GetPVNameFromTarget(ref) != source.PV.Name {
				continue
			}
			if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning || !resource.IsPodReady(pod) {
				return "", fmt.Errorf("mount Pod %s is not ready for snapshot", pod.Name)
			}
			if uuid := pod.Annotations[common.JuiceFSUUID]; uuid == "" {
				needSecret = true
			} else if uuid != source.UUID {
				return "", fmt.Errorf("mount Pod %s uses a different JuiceFS filesystem", pod.Name)
			}
			if !source.IsCe {
				if err := j.checkMountConsole(ctx, pod, source.Envs["BASE_URL"]); err != nil {
					return "", err
				}
			}
			if source.PVC != nil {
				prefix, _, _ := strings.Cut(ref, "/volumes/kubernetes.io~csi/")
				uid := path.Base(prefix)
				if old, ok := consumers[uid]; ok && old != pod.Spec.NodeName {
					return "", fmt.Errorf("conflicting nodes for volume publication of %s", uid)
				}
				consumers[uid] = pod.Spec.NodeName
			}
			root, err := publishedMountRoot(util.GetMountOptionsOfPod(pod))
			if err != nil {
				return "", fmt.Errorf("mount root for pod %s: %w", pod.Name, err)
			}
			if pod.Annotations[common.JuicefsMountShareMode] != "" {
				root = path.Join(root, source.SubPath)
			} else if pod.Labels[common.PodUniqueIdLabelKey] != source.VolumeId {
				return "", fmt.Errorf("cannot determine sharing mode of Mount Pod %s", pod.Name)
			}
			if published != "" && published != root {
				return "", fmt.Errorf("published directories disagree for PV %s", source.PV.Name)
			}
			published = root
		}
	}
	if published == "" || needSecret {
		if err := j.checkSnapshotFilesystem(ctx, source, needSecret); err != nil {
			return "", err
		}
	}
	return published, nil
}

func publishedMountRoot(options []string) (string, error) {
	if len(options) == 0 || strings.ContainsAny(strings.Join(options, ","), "'\"\\$`") {
		return "", fmt.Errorf("cannot determine mounted directory")
	}
	return builder.SnapshotMountRoot(options), nil
}

func (j *juicefs) checkSnapshotFilesystem(ctx context.Context, source config.JfsSetting, needSecret bool) error {
	ref := source.PV.Spec.CSI.NodePublishSecretRef
	if ref == nil {
		if source.IsCe || needSecret {
			return fmt.Errorf("cannot verify source filesystem for PV %s without a node publish secret", source.PV.Name)
		}
		return nil
	}
	secret, err := j.K8sClient.GetSecret(ctx, ref.Name, ref.Namespace)
	if err != nil {
		return fmt.Errorf("cannot read source filesystem secret for PV %s: %w", source.PV.Name, err)
	}
	data := make(map[string]string, len(secret.Data))
	for k, v := range secret.Data {
		data[k] = string(v)
	}
	config.KeysCompatible(data)
	node, err := config.ParseSetting(ctx, data, nil, nil, source.VolumeId, source.VolumeId, "", source.PV, source.PVC)
	if err != nil {
		return fmt.Errorf("cannot determine source filesystem for PV %s", source.PV.Name)
	}
	if !node.SameFilesystem(&source) {
		return fmt.Errorf("snapshot and PV %s must use the same JuiceFS filesystem", source.PV.Name)
	}
	return nil
}

func (j *juicefs) checkSnapshotConsumers(ctx context.Context, pvc *corev1.PersistentVolumeClaim, expected string, consumers map[string]string) error {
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
			pod := &page.Items[i]
			// Mount references are created before NodePublishVolume has bound the target.
			uid := string(pod.UID)
			if node, ok := consumers[uid]; ok && node != "" && node == pod.Spec.NodeName && pod.Status.Phase == corev1.PodRunning && pod.DeletionTimestamp == nil {
				for _, v := range pod.Spec.Volumes {
					direct := v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == pvc.Name
					ephemeral := v.Ephemeral != nil && pvc.Name == pod.Name+"-"+v.Name && metav1.IsControlledBy(pvc, pod)
					if direct || ephemeral {
						delete(consumers, uid)
						break
					}
				}
			}
			if err := checkSnapshotPod(pod, pvc.Name, expected); err != nil {
				return err
			}
		}
		if page.Continue == "" {
			if len(consumers) > 0 {
				return fmt.Errorf("cannot confirm volume publication for PVC %s/%s", pvc.Namespace, pvc.Name)
			}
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
			_, argv, known, err := sidecar.EffectiveSidecarState(pod, *c)
			if err != nil {
				return fmt.Errorf("sidecar %s/%s: %w", pod.Name, c.Name, err)
			}
			var opts []string
			if known {
				if len(argv) < 3 || argv[len(argv)-2] != "-o" {
					return fmt.Errorf("cannot determine sidecar directory for %s/%s", pod.Name, c.Name)
				}
				opts = strings.Split(argv[len(argv)-1], ",")
			} else {
				opts = util.GetMountOptionsOfContainer(c)
			}
			root, err := publishedMountRoot(opts)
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

func (j *juicefs) checkMountConsole(ctx context.Context, pod *corev1.Pod, expected string) error {
	actual := ""
	if len(pod.Spec.Containers) == 0 {
		return fmt.Errorf("no mount container in Pod %s", pod.Name)
	}
	for _, env := range pod.Spec.Containers[0].Env {
		if env.Name != "BASE_URL" {
			continue
		}
		actual = env.Value
		if env.ValueFrom != nil {
			ref := env.ValueFrom.SecretKeyRef
			if ref == nil {
				return fmt.Errorf("cannot verify filesystem console of Pod %s", pod.Name)
			}
			secret, err := j.K8sClient.GetSecret(ctx, ref.Name, pod.Namespace)
			if err != nil {
				return err
			}
			actual = string(secret.Data[ref.Key])
		}
	}
	if actual != expected {
		return fmt.Errorf("different filesystem console for Pod %s", pod.Name)
	}
	return nil
}

type restoreTarget struct {
	root     string
	absolute string
}

func (j *juicefs) resolveRestoreTarget(ctx context.Context, source *config.JfsSetting, volumeID, subPath string, volCtx map[string]string) (restoreTarget, error) {
	target := *source
	target.VolumeId, target.UniqueId, target.SubPath = volumeID, volumeID, subPath
	target.PV, target.PVC = nil, nil
	if name, ns := volCtx[common.PVCNameKey], volCtx[common.PVCNamespaceKey]; name != "" && ns != "" {
		claim, err := j.K8sClient.GetPersistentVolumeClaim(ctx, name, ns)
		if err != nil {
			return restoreTarget{}, errors.Wrap(err, "failed to get restore target PVC")
		}
		target.PVC = claim
	}
	if err := config.GlobalConfig.CheckSnapshotEndpoint(target, target.PVC == nil); err != nil {
		return restoreTarget{}, err
	}
	root, absolute, err := snapshotVolumePath(target, strings.Split(volCtx["mountOptions"], ","), target.PVC == nil)
	if err != nil {
		return restoreTarget{}, errors.Wrap(err, "failed to resolve snapshot restore target")
	}
	return restoreTarget{root: root, absolute: absolute}, nil
}

func (t restoreTarget) relativeTo(archiveRoot string) (string, error) {
	dest, err := builder.RelativeSnapshotPath(archiveRoot, t.absolute)
	if err != nil {
		return "", errors.Wrap(err, "invalid restore target")
	}
	if slices.Contains(strings.Split(dest, "/"), ".snapshots") {
		return "", errors.New("restore target is inside a snapshot archive directory")
	}
	return dest, nil
}
