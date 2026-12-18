/*
 Copyright 2025 Juicedata Inc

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

package pods

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/dashboard/utils"
	"github.com/juicedata/juicefs-csi-driver/pkg/fuse/grace"
	"github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
	"github.com/juicedata/juicefs-csi-driver/pkg/sidecar"
	"github.com/juicedata/juicefs-csi-driver/pkg/util/resource"
)

type podService struct {
	client     client.Client
	k8sClient  *k8sclient.K8sClient
	kubeconfig *rest.Config

	sysNamespace string
}

func (s *podService) listPVCsOfPod(ctx context.Context, pod *corev1.Pod) ([]corev1.PersistentVolumeClaim, error) {
	pvcs := make([]corev1.PersistentVolumeClaim, 0)
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim == nil {
			continue
		}
		pvc := corev1.PersistentVolumeClaim{}
		if err := s.client.Get(ctx, types.NamespacedName{Name: v.PersistentVolumeClaim.ClaimName, Namespace: pod.Namespace}, &pvc); err != nil {
			return nil, err
		}
		pvcs = append(pvcs, pvc)
	}
	return pvcs, nil
}

func (s *podService) listPVsOfPVC(ctx context.Context, pvcs []corev1.PersistentVolumeClaim) ([]corev1.PersistentVolume, error) {
	pvs := make([]corev1.PersistentVolume, 0)
	for _, pvc := range pvcs {
		if pvc.Spec.VolumeName == "" {
			continue
		}
		pv := corev1.PersistentVolume{}
		if err := s.client.Get(ctx, types.NamespacedName{Name: pvc.Spec.VolumeName}, &pv); err != nil {
			return nil, err
		}
		pvs = append(pvs, pv)
	}
	return pvs, nil
}

func (s *podService) listMountPodsOfAppPod(ctx context.Context, pod *corev1.Pod) ([]corev1.Pod, error) {
	mountPods := make([]corev1.Pod, 0)
	if pod.Spec.NodeName == "" {
		return mountPods, nil
	}
	labelSelector := labels.SelectorFromSet(map[string]string{
		"app.kubernetes.io/name": "juicefs-mount",
	})
	fieldSelector := fields.SelectorFromSet(fields.Set{"spec.nodeName": pod.Spec.NodeName})

	var pods corev1.PodList
	err := s.client.List(ctx, &pods, &client.ListOptions{
		LabelSelector: labelSelector,
		FieldSelector: fieldSelector,
	})
	if err != nil {
		return nil, err
	}
	for i, item := range pods.Items {
		for _, v := range item.Annotations {
			if utils.GetTargetUID(v) == string(pod.UID) {
				mountPods = append(mountPods, pods.Items[i])
				break
			}
		}
	}
	return mountPods, nil
}

func (s *podService) getCSINode(ctx context.Context, nodeName string) (*corev1.Pod, error) {
	pods, err := s.ListCSINodePod(ctx, nodeName)
	if err != nil {
		return nil, err
	}
	if len(pods) == 0 {
		return nil, fmt.Errorf("csi node not found")
	}
	return &pods[0], nil
}

func (s *podService) getPodNode(ctx context.Context, pod *corev1.Pod) (*corev1.Node, error) {
	node := corev1.Node{}
	if err := s.client.Get(ctx, types.NamespacedName{Name: pod.Spec.NodeName}, &node); err != nil {
		return nil, err
	}
	return &node, nil
}

func (s *podService) ListAppPods(c *gin.Context) (*ListAppPodResult, error) {
	pageSize, err := strconv.ParseInt(c.Query("pageSize"), 10, 64)
	if err != nil || pageSize == 0 {
		pageSize = 10
	}
	namespaceFilter := c.Query("namespace")
	continueToken := c.Query("continue")

	labelSelector := labels.SelectorFromSet(map[string]string{common.UniqueId: ""})
	podLists := corev1.PodList{}
	if err := s.client.List(c, &podLists, &client.ListOptions{
		LabelSelector: labelSelector,
		Limit:         pageSize,
		Continue:      continueToken,
		Namespace:     namespaceFilter,
	}); err != nil {
		c.String(500, "list pods error %v", err)
		return nil, err
	}
	if len(podLists.Items) == 0 {
		// try to list app pods that have been injected sidecar
		labelSelector = labels.SelectorFromSet(map[string]string{
			common.InjectSidecarDone: "true",
		})
		if err := s.client.List(c, &podLists, &client.ListOptions{
			LabelSelector: labelSelector,
			Limit:         pageSize,
			Continue:      continueToken,
			Namespace:     namespaceFilter,
		}); err != nil {
			c.String(500, "list pods error %v", err)
			return nil, err
		}
	}
	pods := make([]PodExtra, 0, len(podLists.Items))
	for _, pod := range podLists.Items {
		pods = append(pods, PodExtra{Pod: &pod})
	}
	result := &ListAppPodResult{
		Pods:     pods,
		Continue: podLists.Continue,
	}
	return result, nil
}

func matchesSysPodType(pod *corev1.Pod, typeFilter string) bool {
	podType := utils.SysPodType(pod)
	if podType == "" {
		return false
	}
	switch typeFilter {
	case "mount", "csi", "operator":
		return podType == typeFilter
	default:
		return true
	}
}

func parseSysPodContinue(token string, selectorCount int) (int, string) {
	if token == "" || selectorCount <= 1 {
		return 0, token
	}
	idxStr, rest, ok := strings.Cut(token, ":")
	if !ok {
		return 0, token
	}
	idx, err := strconv.Atoi(idxStr)
	if err != nil || idx < 0 || idx >= selectorCount {
		return 0, token
	}
	return idx, rest
}

func encodeSysPodContinue(selectorCount, idx int, token string) string {
	if selectorCount <= 1 {
		return token
	}
	return fmt.Sprintf("%d:%s", idx, token)
}

func (s *podService) ListSysPods(c *gin.Context) (*ListSysPodResult, error) {
	pageSize, err := strconv.ParseInt(c.Query("pageSize"), 10, 64)
	if err != nil || pageSize <= 0 {
		pageSize = 10
	}
	continueToken := c.Query("continue")
	nameFilter := c.Query("name")
	typeFilter := c.Query("type")
	namespaceFilter := c.Query("namespace")

	listNamespace := s.sysNamespace
	if namespaceFilter != "" {
		listNamespace = namespaceFilter
	} else if typeFilter != "mount" && typeFilter != "csi" {
		// operator and operator-managed pods may run outside sysNamespace
		listNamespace = ""
	}

	if nameFilter != "" {
		if listNamespace != "" {
			pod := corev1.Pod{}
			if err := s.client.Get(c, types.NamespacedName{Name: nameFilter, Namespace: listNamespace}, &pod); err != nil {
				return nil, client.IgnoreNotFound(err)
			}
			if !matchesSysPodType(&pod, typeFilter) {
				return &ListSysPodResult{Pods: []PodExtra{}}, nil
			}
			return &ListSysPodResult{
				Pods: []PodExtra{{Pod: &pod}},
			}, nil
		}
		podLists := corev1.PodList{}
		if err := s.client.List(c, &podLists, &client.ListOptions{
			FieldSelector: fields.OneTermEqualSelector("metadata.name", nameFilter),
		}); err != nil {
			c.String(500, "list sys pods error %v", err)
			return nil, err
		}
		pods := make([]PodExtra, 0, len(podLists.Items))
		for idx := range podLists.Items {
			pod := podLists.Items[idx]
			if matchesSysPodType(&pod, typeFilter) {
				pods = append(pods, PodExtra{Pod: &pod})
			}
		}
		return &ListSysPodResult{Pods: pods}, nil
	}

	allSysPodNames := []string{
		common.PodTypeValue,
		"juicefs-cache-group-worker",
		"juicefs-csi-driver",
		"juicefs-operator",
		"juicefs-cache-group-operator",
	}
	managedByOnlySelector := metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{
			{
				Key:      "app.kubernetes.io/managed-by",
				Operator: metav1.LabelSelectorOpIn,
				Values:   []string{"juicefs-operator", "juicefs-cache-group-operator"},
			},
			{
				Key:      common.PodTypeKey,
				Operator: metav1.LabelSelectorOpNotIn,
				Values:   allSysPodNames,
			},
		},
	}

	var selectors []metav1.LabelSelector
	switch typeFilter {
	case "mount":
		selectors = []metav1.LabelSelector{{
			MatchExpressions: []metav1.LabelSelectorRequirement{{
				Key:      common.PodTypeKey,
				Operator: metav1.LabelSelectorOpIn,
				Values:   []string{common.PodTypeValue},
			}},
		}}
	case "csi":
		selectors = []metav1.LabelSelector{{
			MatchExpressions: []metav1.LabelSelectorRequirement{{
				Key:      common.PodTypeKey,
				Operator: metav1.LabelSelectorOpIn,
				Values:   []string{"juicefs-csi-driver"},
			}},
		}}
	case "operator":
		selectors = []metav1.LabelSelector{
			{
				MatchExpressions: []metav1.LabelSelectorRequirement{{
					Key:      common.PodTypeKey,
					Operator: metav1.LabelSelectorOpIn,
					Values:   []string{"juicefs-operator", "juicefs-cache-group-operator", "juicefs-cache-group-worker"},
				}},
			},
			managedByOnlySelector,
		}
	default:
		selectors = []metav1.LabelSelector{
			{
				MatchExpressions: []metav1.LabelSelectorRequirement{{
					Key:      common.PodTypeKey,
					Operator: metav1.LabelSelectorOpIn,
					Values:   allSysPodNames,
				}},
			},
			managedByOnlySelector,
		}
	}

	selIdx, k8sContinue := parseSysPodContinue(continueToken, len(selectors))
	seen := map[types.NamespacedName]bool{}
	pods := make([]PodExtra, 0)
	nextContinue := ""
	for selIdx < len(selectors) {
		remaining := pageSize - int64(len(pods))
		if remaining <= 0 {
			nextContinue = encodeSysPodContinue(len(selectors), selIdx, k8sContinue)
			break
		}
		selector, err := metav1.LabelSelectorAsSelector(&selectors[selIdx])
		if err != nil {
			c.String(500, "convert label selector error %v", err)
			return nil, err
		}
		opts := &client.ListOptions{
			LabelSelector: selector,
			Namespace:     listNamespace,
			Limit:         remaining,
			Continue:      k8sContinue,
		}
		podLists := corev1.PodList{}
		if err := s.client.List(c, &podLists, opts); err != nil {
			c.String(500, "list sys pods error %v", err)
			return nil, err
		}
		for idx := range podLists.Items {
			pod := podLists.Items[idx]
			key := types.NamespacedName{Namespace: pod.Namespace, Name: pod.Name}
			if seen[key] {
				continue
			}
			seen[key] = true
			pods = append(pods, PodExtra{Pod: &pod})
		}
		if podLists.Continue != "" {
			nextContinue = encodeSysPodContinue(len(selectors), selIdx, podLists.Continue)
			break
		}
		selIdx++
		k8sContinue = ""
	}
	result := &ListSysPodResult{
		Pods:     pods,
		Continue: nextContinue,
	}
	return result, nil
}

func (s *podService) ListCSINodePod(ctx context.Context, nodeName string) ([]corev1.Pod, error) {
	labelSelector := labels.SelectorFromSet(map[string]string{
		"app.kubernetes.io/name": "juicefs-csi-driver",
		"app":                    "juicefs-csi-node",
	})
	listOptions := &client.ListOptions{
		LabelSelector: labelSelector,
	}
	if nodeName != "" {
		listOptions.FieldSelector = fields.SelectorFromSet(fields.Set{"spec.nodeName": nodeName})
	}

	pods := corev1.PodList{}
	if err := s.client.List(ctx, &pods, listOptions); err != nil {
		return nil, err
	}
	return pods.Items, nil
}

func (s *podService) ListPodPVs(ctx context.Context, pod *corev1.Pod) ([]corev1.PersistentVolume, error) {
	pvcs, err := s.listPVCsOfPod(ctx, pod)
	if err != nil {
		return nil, err
	}
	pvs, err := s.listPVsOfPVC(ctx, pvcs)
	if err != nil {
		return nil, err
	}
	return pvs, nil
}

func (s *podService) ListPodPVCs(ctx context.Context, pod *corev1.Pod) ([]corev1.PersistentVolumeClaim, error) {
	pvcs, err := s.listPVCsOfPod(ctx, pod)
	if err != nil {
		return nil, err
	}
	return pvcs, nil
}

func (s *podService) ListAppPodMountPods(ctx context.Context, pod *corev1.Pod) ([]corev1.Pod, error) {
	mountPods, err := s.listMountPodsOfAppPod(ctx, pod)
	if err != nil {
		return nil, err
	}
	return mountPods, nil
}

func (s *podService) ListNodeMountPods(ctx context.Context, nodeName string) ([]corev1.Pod, error) {
	labelSelector := labels.SelectorFromSet(map[string]string{
		"app.kubernetes.io/name": "juicefs-mount",
	})
	fieldSelector := fields.SelectorFromSet(fields.Set{"spec.nodeName": nodeName})

	mountpods := corev1.PodList{}
	if err := s.client.List(ctx, &mountpods, &client.ListOptions{
		LabelSelector: labelSelector,
		FieldSelector: fieldSelector,
	}); err != nil {
		return nil, err
	}
	return mountpods.Items, nil
}

func (s *podService) ListMountPods(ctx context.Context) ([]corev1.Pod, error) {
	labelSelector := labels.SelectorFromSet(map[string]string{
		"app.kubernetes.io/name": "juicefs-mount",
	})

	mountpods := corev1.PodList{}
	if err := s.client.List(ctx, &mountpods, &client.ListOptions{
		LabelSelector: labelSelector,
	}); err != nil {
		return nil, err
	}
	return mountpods.Items, nil
}

func (s *podService) ListMountPodAppPods(ctx context.Context, mountPod *corev1.Pod) ([]corev1.Pod, error) {
	labelSelector := labels.SelectorFromSet(map[string]string{
		common.UniqueId: "",
	})
	fieldSelector := fields.SelectorFromSet(fields.Set{"spec.nodeName": mountPod.Spec.NodeName})
	nodeAppPods := corev1.PodList{}
	if err := s.client.List(ctx, &nodeAppPods, &client.ListOptions{
		LabelSelector: labelSelector,
		FieldSelector: fieldSelector,
	}); err != nil {
		return nil, err
	}
	podsUIDMap := make(map[string]corev1.Pod)
	for _, pod := range nodeAppPods.Items {
		podsUIDMap[string(pod.UID)] = pod
	}
	appPods := make([]corev1.Pod, 0)
	for _, v := range mountPod.Annotations {
		if uid := utils.GetTargetUID(v); uid != "" {
			if pod, ok := podsUIDMap[uid]; ok {
				appPods = append(appPods, pod)
			}
		}
	}
	return appPods, nil
}

func (s *podService) ListBatchPods(c *gin.Context, conf *config.BatchConfig) ([]corev1.Pod, error) {
	var pods corev1.PodList
	ls := &metav1.LabelSelector{
		MatchLabels: map[string]string{
			"app.kubernetes.io/name": "juicefs-mount",
		},
	}
	if conf.UniqueId != "" {
		ls.MatchLabels[common.PodUniqueIdLabelKey] = conf.UniqueId
	}
	sls, err := metav1.LabelSelectorAsSelector(ls)
	if err != nil {
		return []corev1.Pod{}, nil
	}
	listOptions := client.ListOptions{
		LabelSelector: sls,
	}
	if conf.Node != "" {
		fieldSelector := fields.Set{"spec.nodeName": conf.Node}.AsSelector()
		listOptions.FieldSelector = fieldSelector
	}
	err = s.client.List(c, &pods, &listOptions)
	if err != nil {
		return nil, err
	}

	podsMap := make(map[string]corev1.Pod)
	for _, pod := range pods.Items {
		podsMap[pod.Name] = pod
	}

	results := make([]corev1.Pod, 0)
	for _, batch := range conf.Batches {
		for _, p := range batch {
			if po, ok := podsMap[p.Name]; ok {
				results = append(results, po)
			}
		}
	}

	return results, nil
}

func (s *podService) ListUpgradePods(c *gin.Context, uniqueId string, nodeName string, recreate bool) ([]corev1.Pod, error) {
	var pods corev1.PodList
	ls := &metav1.LabelSelector{
		MatchLabels: map[string]string{
			"app.kubernetes.io/name": "juicefs-mount",
		},
	}
	if uniqueId != "" {
		ls.MatchLabels[common.PodUniqueIdLabelKey] = uniqueId
	}
	sls, err := metav1.LabelSelectorAsSelector(ls)
	if err != nil {
		// Invalid label selector value cannot match any valid mount pod.
		return []corev1.Pod{}, nil
	}

	listOptions := client.ListOptions{
		LabelSelector: sls,
	}
	if nodeName != "" {
		listOptions.FieldSelector = fields.SelectorFromSet(fields.Set{"spec.nodeName": nodeName})
	}
	err = s.client.List(c, &pods, &listOptions)
	if err != nil {
		return nil, err
	}
	podsToUpgrade := resource.FilterPodsToUpgrade(pods, recreate)

	return podsToUpgrade, nil
}

// listSidecarResources lists all objects needed to resolve current and desired
// sidecar state without per-target API requests.
func (s *podService) listSidecarResources(ctx context.Context, namespace string) ([]corev1.Pod, sidecar.TargetResources, error) {
	resources := sidecar.TargetResources{
		PVCs:    make(map[string]corev1.PersistentVolumeClaim),
		PVs:     make(map[string]corev1.PersistentVolume),
		Secrets: make(map[types.NamespacedName]corev1.Secret),
		Nodes:   make(map[string]corev1.Node),
	}
	if namespace == "" {
		return nil, resources, fmt.Errorf("namespace is required")
	}
	var pods corev1.PodList
	if err := s.client.List(ctx, &pods, &client.ListOptions{
		LabelSelector: labels.SelectorFromSet(map[string]string{common.InjectSidecarDone: common.True}),
		Namespace:     namespace,
	}); err != nil {
		return nil, resources, err
	}
	var pvcs corev1.PersistentVolumeClaimList
	if err := s.client.List(ctx, &pvcs, &client.ListOptions{Namespace: namespace}); err != nil {
		return nil, resources, err
	}
	for _, pvc := range pvcs.Items {
		resources.PVCs[pvc.Name] = pvc
	}
	var pvs corev1.PersistentVolumeList
	if err := s.client.List(ctx, &pvs); err != nil {
		return nil, resources, err
	}
	for _, pv := range pvs.Items {
		resources.PVs[pv.Name] = pv
	}
	var secrets corev1.SecretList
	if err := s.client.List(ctx, &secrets); err != nil {
		return nil, resources, err
	}
	for _, secret := range secrets.Items {
		resources.Secrets[types.NamespacedName{Name: secret.Name, Namespace: secret.Namespace}] = secret
	}
	var nodes corev1.NodeList
	if err := s.client.List(ctx, &nodes); err != nil {
		return nil, resources, err
	}
	for _, node := range nodes.Items {
		resources.Nodes[node.Name] = node
	}
	return pods.Items, resources, nil
}

// ListSidecarUpgradeTargets discovers sidecars that currently need an upgrade.
// The runtime recalculates the desired image and command before executing.
func (s *podService) ListSidecarUpgradeTargets(ctx context.Context, namespace string) ([]config.UpgradeTarget, []config.UpgradeTarget, error) {
	pods, resources, err := s.listSidecarResources(ctx, namespace)
	if err != nil {
		return nil, nil, err
	}
	var eligible, skipped []config.UpgradeTarget
	for i := range pods {
		pod := &pods[i]
		if pod.DeletionTimestamp != nil || !resource.IsPodReady(pod) {
			continue
		}
		containerNames := sidecarContainerNames(pod)
		podEligible, podSkipped, err := sidecar.ResolveUpgradeTargets(pod, containerNames, resources)
		if err != nil {
			return nil, nil, err
		}
		eligible = append(eligible, podEligible...)
		skipped = append(skipped, podSkipped...)
	}
	return eligible, skipped, nil
}

func sidecarContainerNames(pod *corev1.Pod) []string {
	var names []string
	for _, c := range pod.Spec.Containers {
		if config.IsSidecarContainerName(c.Name) {
			names = append(names, c.Name)
		}
	}
	for _, c := range pod.Spec.InitContainers {
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways && config.IsSidecarContainerName(c.Name) {
			names = append(names, c.Name)
		}
	}
	return names
}

// ListSidecarUpgradeDiffs returns the current and target image and mount args
// of every sidecar container in the namespace, keyed by UpgradeTarget.Key().
func (s *podService) ListSidecarUpgradeDiffs(ctx context.Context, namespace string) (map[string]config.SidecarUpgradeDiff, error) {
	pods, resources, err := s.listSidecarResources(ctx, namespace)
	if err != nil {
		return nil, err
	}
	diffs := make(map[string]config.SidecarUpgradeDiff)
	for i := range pods {
		pod := &pods[i]
		for _, name := range sidecarContainerNames(pod) {
			container, err := findSidecarContainer(pod, name)
			if err != nil {
				continue
			}
			currentImage, currentCmd, _, err := sidecar.EffectiveSidecarState(pod, *container)
			if err != nil {
				podLog.Error(err, "failed to resolve current sidecar state", "namespace", pod.Namespace, "pod", pod.Name, "container", name)
				currentImage, currentCmd = container.Image, nil
			}
			target, err := sidecar.ResolveTargetStateFromObjects(pod, name, resources)
			if err != nil {
				podLog.Error(err, "failed to resolve target sidecar state", "namespace", pod.Namespace, "pod", pod.Name, "container", name)
				target = sidecar.TargetState{}
			}
			diff := newSidecarUpgradeDiff(currentImage, currentCmd, target)
			key := (&config.UpgradeTarget{Namespace: pod.Namespace, Name: pod.Name, ContainerName: name}).Key()
			diffs[key] = diff
		}
	}
	return diffs, nil
}

func newSidecarUpgradeDiff(currentImage string, currentCmd []string, target sidecar.TargetState) config.SidecarUpgradeDiff {
	diff := config.SidecarUpgradeDiff{CurrentImage: currentImage, TargetImage: target.Image}
	if len(currentCmd) > 1 {
		diff.CurrentMountArgs = append([]string(nil), currentCmd[1:]...)
	}
	if len(target.Cmd) > 1 {
		diff.TargetMountArgs = append([]string(nil), target.Cmd[1:]...)
		if len(currentCmd) > 1 && sidecar.EqualMountCommands(currentCmd, target.Cmd) {
			// Commands differ at most in mount option order; show them as
			// unchanged instead of flagging an argument difference.
			diff.TargetMountArgs = append([]string(nil), currentCmd[1:]...)
		}
	}
	return diff
}

func findSidecarContainer(pod *corev1.Pod, name string) (*corev1.Container, error) {
	for i := range pod.Spec.Containers {
		if pod.Spec.Containers[i].Name == name {
			return &pod.Spec.Containers[i], nil
		}
	}
	for i := range pod.Spec.InitContainers {
		if pod.Spec.InitContainers[i].Name == name {
			return &pod.Spec.InitContainers[i], nil
		}
	}
	return nil, fmt.Errorf("container %s not found", name)
}

// ListAllAppPods lists app pods by the labels the CSI driver sets (mount pod
// mode) or the webhook sets (sidecar mode). Pods that only mount a JuiceFS PVC
// are not found this way; listing every pod in the cluster from the API
// server to find them would be too expensive without the manager cache.
func (s *podService) ListAllAppPods(ctx context.Context) ([]corev1.Pod, error) {
	seen := map[types.NamespacedName]bool{}
	var pods []corev1.Pod
	for _, key := range []string{common.UniqueId, common.InjectSidecarDone} {
		req, err := labels.NewRequirement(key, selection.Exists, nil)
		if err != nil {
			return nil, err
		}
		list := corev1.PodList{}
		if err := s.client.List(ctx, &list, &client.ListOptions{LabelSelector: labels.NewSelector().Add(*req)}); err != nil {
			return nil, err
		}
		for _, pod := range list.Items {
			name := types.NamespacedName{Namespace: pod.Namespace, Name: pod.Name}
			if seen[name] || utils.IsSysPod(&pod) {
				continue
			}
			seen[name] = true
			pods = append(pods, pod)
		}
	}
	return pods, nil
}

func (s *podService) GetMountOptions(ctx context.Context, pod *corev1.Pod, container string) (*grace.MountOptionsState, error) {
	return grace.NewMountOptionsTuner(s.k8sClient).InspectMountOptions(ctx, pod, container)
}

func (s *podService) ApplyMountOptions(ctx context.Context, pod *corev1.Pod, container string, req grace.ApplyMountOptionsRequest) (*grace.ApplyMountOptionsResult, error) {
	return grace.NewMountOptionsTuner(s.k8sClient).ApplyMountOptions(ctx, pod, container, req)
}
