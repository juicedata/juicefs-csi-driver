/*
 Copyright 2023 Juicedata Inc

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

package dashboard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"
	"golang.org/x/net/websocket"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/dashboard/services/pods"
	"github.com/juicedata/juicefs-csi-driver/pkg/dashboard/utils"
	"github.com/juicedata/juicefs-csi-driver/pkg/fuse/grace"
	"github.com/juicedata/juicefs-csi-driver/pkg/juicefs/mount/builder"
	"github.com/juicedata/juicefs-csi-driver/pkg/util/resource"
)

var podLog = klog.NewKlogr().WithName("pod")

func (api *API) listAppPod() gin.HandlerFunc {
	return func(c *gin.Context) {
		result, err := api.podSvc.ListAppPods(c)
		if err != nil {
			if !c.Writer.Written() {
				c.String(500, "list app pods error %v", err)
			}
			return
		}
		c.IndentedJSON(200, result)
	}
}

func (api *API) listSysPod() gin.HandlerFunc {
	return func(c *gin.Context) {
		result, err := api.podSvc.ListSysPods(c)
		if err != nil {
			if !c.Writer.Written() {
				c.String(500, "list sys pods error %v", err)
			}
			return
		}
		if result == nil {
			result = &pods.ListSysPodResult{Pods: []pods.PodExtra{}}
		}
		c.IndentedJSON(200, result)
	}
}

func (api *API) listCSINodePod() gin.HandlerFunc {
	return func(c *gin.Context) {
		var targetPod *corev1.Pod
		if v, ok := c.Get("pod"); ok {
			targetPod = v.(*corev1.Pod)
		}
		if targetPod.Labels["app.kubernetes.io/name"] == "juicefs-csi-driver" {
			c.IndentedJSON(200, []corev1.Pod{})
			return
		}
		pods, err := api.podSvc.ListCSINodePod(c, targetPod.Spec.NodeName)
		if err != nil {
			c.String(500, "list pods error %v", err)
			return
		}
		c.IndentedJSON(200, pods)
	}
}

func (api *API) getCSINode(ctx context.Context, nodeName string) (*corev1.Pod, error) {
	pods, err := api.podSvc.ListCSINodePod(ctx, nodeName)
	if err != nil {
		return nil, err
	}
	if len(pods) == 0 {
		return nil, fmt.Errorf("csi node not found on node %s", nodeName)
	}
	return &pods[0], nil
}

func (api *API) getPVCByPV(ctx context.Context, pv *corev1.PersistentVolume) (*corev1.PersistentVolumeClaim, error) {
	if pv == nil || pv.Spec.ClaimRef == nil {
		return nil, nil
	}

	return api.client.GetPersistentVolumeClaim(ctx, pv.Spec.ClaimRef.Name, pv.Spec.ClaimRef.Namespace)
}

func (api *API) getPodMiddileware() gin.HandlerFunc {
	return func(c *gin.Context) {
		namespace := c.Param("namespace")
		name := c.Param("name")
		var pod corev1.Pod
		err := api.cachedReader.Get(c, types.NamespacedName{
			Namespace: namespace,
			Name:      name,
		}, &pod)
		if k8serrors.IsNotFound(err) {
			c.AbortWithStatus(404)
			return
		} else if err != nil {
			c.String(500, "get pod error %v", err)
			c.Abort()
			return
		}

		if utils.IsAppPod(&pod) || utils.IsSysPod(&pod) || api.isDashboardPod(&pod) || api.isWarmUpPod(c, &pod) || api.isSyncPod(c, &pod) || utils.IsAppPodShouldList(c, api.mgrClient, &pod) {
			c.Set("pod", &pod)
			return
		}

		c.String(404, "not found")
		c.Abort()
	}
}

func (api *API) isDashboardPod(pod *corev1.Pod) bool {
	return pod != nil && pod.Namespace == api.sysNamespace && pod.Labels["app"] == "juicefs-csi-dashboard"
}

// podFromContext returns the pod set by getPodMiddileware.
func podFromContext(c *gin.Context) (*corev1.Pod, bool) {
	obj, ok := c.Get("pod")
	if !ok {
		c.String(404, "not found")
		return nil, false
	}
	return obj.(*corev1.Pod), true
}

// podContainerFromContext returns the pod set by getPodMiddileware and the container in the URL.
func podContainerFromContext(c *gin.Context) (*corev1.Pod, string, bool) {
	pod, ok := podFromContext(c)
	if !ok {
		return nil, "", false
	}
	container := c.Param("container")
	for _, containers := range [][]corev1.Container{pod.Spec.InitContainers, pod.Spec.Containers} {
		for _, ctr := range containers {
			if ctr.Name == container {
				return pod, container, true
			}
		}
	}
	c.String(404, "container %s not found", container)
	return nil, "", false
}

func (api *API) getPodHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		pod, ok := c.Get("pod")
		if !ok {
			c.String(404, "not found")
			return
		}
		// desensitize pod
		if !utils.IsSysPod(pod.(*corev1.Pod)) {
			c.IndentedJSON(200, utils.DesensitizeAppPod(pod.(*corev1.Pod)))
			return
		}
		c.IndentedJSON(200, pod)
	}
}

func (api *API) getPodLatestImage() gin.HandlerFunc {
	return func(c *gin.Context) {
		po, ok := c.Get("pod")
		if !ok {
			c.String(404, "not found")
			return
		}
		rawPod := po.(*corev1.Pod)
		if rawPod.Labels[common.PodTypeKey] != common.PodTypeValue {
			c.String(400, "pod %s is not a mount pod", rawPod.Name)
			return
		}
		setting, err := func() (*config.JfsSetting, error) {
			globalConfigMu.Lock()
			defer globalConfigMu.Unlock()
			if err := config.LoadFromConfigMap(c, api.client); err != nil {
				return nil, fmt.Errorf("load config from configmap error: %w", err)
			}
			setting, err := config.GenSettingAttrWithMountPod(c, api.client, rawPod)
			if err != nil {
				return nil, fmt.Errorf("generate pod attribute error: %w", err)
			}
			return setting, nil
		}()
		if err != nil {
			c.String(500, "%v", err)
			return
		}
		c.IndentedJSON(200, setting.Attr.Image)
	}
}

func (api *API) getPodEvents() gin.HandlerFunc {
	return func(c *gin.Context) {
		p, ok := c.Get("pod")
		if !ok {
			c.String(404, "not found")
			return
		}
		pod := p.(*corev1.Pod)
		result, err := api.eventSvc.ListEvents(c, pod.Namespace, "Pod", string(pod.UID))
		if err != nil {
			c.String(500, "list events error %v", err)
			return
		}
		c.IndentedJSON(200, result)
	}
}

func (api *API) getPodNode() gin.HandlerFunc {
	return func(c *gin.Context) {
		pod, ok := c.Get("pod")
		if !ok {
			c.String(404, "not found")
			return
		}
		rawPod := pod.(*corev1.Pod)
		nodeName := rawPod.Spec.NodeName
		var node corev1.Node
		err := api.cachedReader.Get(c, types.NamespacedName{Name: nodeName}, &node)
		if err != nil {
			if k8serrors.IsNotFound(err) {
				c.String(404, "not found")
				return
			}
			c.String(500, "Get node %s error %v", nodeName, err)
			return
		}
		c.IndentedJSON(200, node)
	}
}

func (api *API) getPodLogs() gin.HandlerFunc {
	return func(c *gin.Context) {
		obj, ok := c.Get("pod")
		if !ok {
			c.String(404, "not found")
			return
		}
		pod := obj.(*corev1.Pod)
		container := c.Param("container")
		var existContainer bool
		for _, c := range append(pod.Spec.InitContainers, pod.Spec.Containers...) {
			if c.Name == container {
				existContainer = true
				break
			}
		}
		if !existContainer {
			c.String(404, "container %s not found", container)
			return
		}
		download := c.Query("download")
		if download == "true" {
			c.Header("Content-Disposition", "attachment; filename="+pod.Name+"_"+container+".log")
		}

		logs, err := api.client.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, &corev1.PodLogOptions{
			Container: container,
		}).DoRaw(c)
		if err != nil {
			c.String(500, "get pod logs of container %s: %v", container, err)
			return
		}
		c.String(200, string(logs))
	}
}

func (api *API) listMountPodsOfAppPod() gin.HandlerFunc {
	return func(c *gin.Context) {
		obj, ok := c.Get("pod")
		if !ok {
			c.String(404, "not found")
			return
		}
		pod := obj.(*corev1.Pod)
		if utils.IsCsiNode(pod) {
			mountPods, err := api.podSvc.ListNodeMountPods(c, pod.Spec.NodeName)
			if err != nil {
				c.String(500, "list mount pods error %v", err)
				return
			}
			c.IndentedJSON(200, mountPods)
			return
		}
		pods, err := api.podSvc.ListAppPodMountPods(c, pod)
		if err != nil {
			c.String(500, "list mount pods error %v", err)
			return
		}
		c.IndentedJSON(200, pods)
	}
}

func (api *API) listAppPodsOfMountPod() gin.HandlerFunc {
	return func(c *gin.Context) {
		obj, ok := c.Get("pod")
		if !ok {
			c.String(404, "not found")
			return
		}
		pod := obj.(*corev1.Pod)
		result, err := api.podSvc.ListMountPodAppPods(c, pod)
		if err != nil {
			c.String(500, "list app pods error %v", err)
			return
		}
		c.IndentedJSON(200, result)
	}
}

func (api *API) watchPodLogs() gin.HandlerFunc {
	return func(c *gin.Context) {
		pod, container, ok := podContainerFromContext(c)
		if !ok {
			return
		}
		if err := api.podSvc.WatchPodLogs(c, pod.Namespace, pod.Name, container); err != nil {
			podLog.Error(err, "Failed to watch pod logs")
			return
		}
	}
}

func (api *API) execPod() gin.HandlerFunc {
	return func(c *gin.Context) {
		namespace := c.Param("namespace")
		name := c.Param("name")
		container := c.Param("container")
		pod, err := api.client.GetPod(c, name, namespace)
		if err == nil && !execAllowed(pod, container, api.sysNamespace) {
			err = fmt.Errorf("exec is only allowed in JuiceFS mount pods, CSI node and controller pods, pods managed by juicefs-operator and JuiceFS sidecar containers")
		}
		if err != nil {
			podLog.Info("refuse to exec in pod", "namespace", namespace, "name", name, "container", container, "reason", err.Error())
			websocket.Handler(func(ws *websocket.Conn) {
				defer ws.Close()
				_, _ = ws.Write([]byte(err.Error()))
			}).ServeHTTP(c.Writer, c.Request)
			return
		}
		api.podSvc.ExecPod(c, namespace, name, container)
	}
}

// execAllowed reports whether the dashboard may open a shell in the container. The dashboard
// can exec into any pod in the cluster, so the terminal is limited to containers that run the
// JuiceFS client or the CSI driver; other pods, the dashboard itself included, are refused.
func execAllowed(pod *corev1.Pod, container, sysNamespace string) bool {
	if !runningContainer(pod, container) {
		return false
	}
	switch {
	case pod.Labels[common.PodTypeKey] == common.PodTypeValue:
		return pod.Namespace == sysNamespace
	case pod.Labels[common.CSINodeLabelKey] == common.CSINodeLabelValue,
		pod.Labels[common.CSINodeLabelKey] == "juicefs-csi-controller":
		return pod.Namespace == sysNamespace
	case pod.Labels["app.kubernetes.io/managed-by"] == "juicefs-operator" ||
		grace.IsCacheGroupWorkerPod(pod):
		// cache group workers, warmup, sync and clean cache pods of juicefs-operator
		return true
	case pod.Labels[common.InjectSidecarDone] == common.True:
		if config.IsSidecarContainerName(container) {
			return true
		}
		// the VCI serverless sidecar is named jfs-mount-<pvc name>
		return pod.Annotations[builder.VCIANNOKey] == builder.VCIANNOValue &&
			strings.HasPrefix(container, common.MountContainerName+"-")
	}
	return false
}

// debugFileDownloadAllowed reports whether the dashboard may download /debug/*.zip
// from the given container. Unlike execAllowed, it excludes CSI/dashboard system
// containers and limits downloads to JuiceFS mount, CacheGroup worker, and sidecar containers.
func debugFileDownloadAllowed(pod *corev1.Pod, container, sysNamespace string) bool {
	if !runningContainer(pod, container) {
		return false
	}
	switch {
	case pod.Labels[common.PodTypeKey] == common.PodTypeValue:
		return sysNamespace == "" || pod.Namespace == sysNamespace
	case grace.IsCacheGroupWorkerPod(pod):
		return true
	case pod.Labels[common.InjectSidecarDone] == common.True:
		if config.IsSidecarContainerName(container) {
			return true
		}
		return pod.Annotations[builder.VCIANNOKey] == builder.VCIANNOValue &&
			strings.HasPrefix(container, common.MountContainerName+"-")
	}
	return false
}

// runningContainer reports whether name is a container of the pod that keeps running: a regular
// container or a restartable init container, which is how native sidecars are injected.
func runningContainer(pod *corev1.Pod, name string) bool {
	for _, c := range pod.Spec.Containers {
		if c.Name == name {
			return true
		}
	}
	for _, c := range pod.Spec.InitContainers {
		if c.Name == name {
			return c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways
		}
	}
	return false
}

func (api *API) watchMountPodAccessLog() gin.HandlerFunc {
	return func(c *gin.Context) {
		pod, container, ok := podContainerFromContext(c)
		if !ok {
			return
		}
		api.podSvc.WatchMountPodAccessLog(c, pod.Namespace, pod.Name, container)
	}
}

func (api *API) debugPod() gin.HandlerFunc {
	return func(c *gin.Context) {
		pod, container, ok := podContainerFromContext(c)
		if !ok {
			return
		}
		api.podSvc.DebugPod(c, pod.Namespace, pod.Name, container)
	}
}

func (api *API) warmupPod() gin.HandlerFunc {
	return func(c *gin.Context) {
		pod, container, ok := podContainerFromContext(c)
		if !ok {
			return
		}
		api.podSvc.WarmupPod(c, pod.Namespace, pod.Name, container)
	}
}

func (api *API) statsPod() gin.HandlerFunc {
	return func(c *gin.Context) {
		pod, container, ok := podContainerFromContext(c)
		if !ok {
			return
		}
		api.podSvc.StatsPod(c, pod.Namespace, pod.Name, container)
	}
}

func (api *API) downloadDebugFile() gin.HandlerFunc {
	return func(c *gin.Context) {
		pod, ok := podFromContext(c)
		if !ok {
			return
		}
		namespace := c.Param("namespace")
		name := c.Param("name")
		container := c.Query("container")
		if container == "" {
			container = common.MountContainerName
		}
		if !runningContainer(pod, container) {
			c.String(404, "container %s not found", container)
			return
		}
		if !debugFileDownloadAllowed(pod, container, api.sysNamespace) {
			c.String(403, "debug file download is only allowed on JuiceFS mount containers")
			return
		}
		c.Header("Content-Disposition", "attachment; filename="+namespace+"_"+name+"_"+"debug.zip")
		if err := api.podSvc.DownloadDebugFile(c, namespace, name, container); err != nil {
			podLog.Error(err, "Failed to download debug file")
			return
		}
	}
}

func (api *API) downloadDebugInfo() gin.HandlerFunc {
	return func(c *gin.Context) {
		namespace := c.Param("namespace")
		name := c.Param("name")
		pod, err := api.client.GetPod(c, name, namespace)
		if err != nil || pod == nil {
			podLog.Error(err, "Failed to get pod")
			c.JSON(500, gin.H{"error": fmt.Sprintf("Failed to get pod: %v", err)})
			return
		}
		if !utils.IsMountPod(pod) {
			podLog.Error(nil, "not a mount pod", "pod", name)
			c.JSON(400, gin.H{"error": "not a mount pod"})
			return
		}
		// create tmp dir
		podTmpDir := fmt.Sprintf("/tmp/%s/%s", StripDir(namespace), StripDir(name))
		dir := filepath.Join(podTmpDir, "info")
		err = os.MkdirAll(dir, 0777)
		if err != nil {
			podLog.Error(err, "Failed to create tmp dir")
			c.JSON(500, gin.H{"error": fmt.Sprintf("Failed to create tmp dir: %v", err)})
			return
		}

		defer os.RemoveAll(dir)

		// download csi node log
		csiNodeLog := filepath.Join(dir, "csi-node.log")
		csiNode, err := api.getCSINode(c, pod.Spec.NodeName)
		if err != nil {
			c.JSON(500, gin.H{"error": fmt.Sprintf("Failed to fetch csi node: %s", err.Error())})
			return
		}
		if err := resource.DownloadPodLog(c, api.client, csiNode.Namespace, csiNode.Name, "juicefs-plugin", csiNodeLog); err != nil {
			c.JSON(500, gin.H{"error": fmt.Sprintf("Failed to download pod log: %s", err.Error())})
			return
		}
		// download csi node yaml
		csiNodeYaml := filepath.Join(dir, "csi-node.yaml")
		if err := DownloadYaml(csiNode, csiNodeYaml); err != nil {
			c.JSON(500, gin.H{"error": fmt.Sprintf("Failed to download pod yaml: %s", err.Error())})
			return
		}
		// download mount pod log
		mountPodLog := filepath.Join(dir, "mount-pod.log")
		if err := resource.DownloadPodLog(c, api.client, namespace, name, common.MountContainerName, mountPodLog); err != nil {
			c.JSON(500, gin.H{"error": fmt.Sprintf("Failed to download pod log: %s", err.Error())})
			return
		}
		// download mount pod yaml
		mountPodYaml := filepath.Join(dir, "mount-pod.yaml")
		if err := DownloadYaml(pod, mountPodYaml); err != nil {
			c.JSON(500, gin.H{"error": fmt.Sprintf("Failed to download pod yaml: %s", err.Error())})
			return
		}
		// download pv/pvc yaml
		pvYaml := filepath.Join(dir, "pv.yaml")
		uniqueId := pod.Annotations[common.UniqueId]
		pv, err := api.pvSvc.GetPVByUniqueId(c, uniqueId)
		if err != nil {
			podLog.Error(err, "Failed to get pv by uniqueId: %s", uniqueId)
		}
		if pv != nil {
			if err := DownloadYaml(pv, pvYaml); err != nil {
				c.JSON(500, gin.H{"error": fmt.Sprintf("Failed to download pv yaml: %s", err.Error())})
				return
			}
			pvcYaml := filepath.Join(dir, "pvc.yaml")
			pvc, err := api.getPVCByPV(c, pv)
			if err != nil {
				podLog.Error(err, "Failed to get pvc by pv: %s", pv.Name)
			}
			if pvc != nil {
				if err := DownloadYaml(pvc, pvcYaml); err != nil {
					c.JSON(500, gin.H{"error": fmt.Sprintf("Failed to download pvc yaml: %s", err.Error())})
					return
				}
			}
		}
		// download global config
		cmYaml := filepath.Join(dir, "global_config.yaml")
		cm, err := api.client.CoreV1().ConfigMaps(api.sysNamespace).Get(c, config.GetGlobalConfigName(), metav1.GetOptions{})
		if err != nil {
			c.JSON(500, gin.H{"error": fmt.Sprintf("Failed to fetch cm: %s", err.Error())})
			return
		}
		if err = DownloadYaml(cm, cmYaml); err != nil {
			c.JSON(500, gin.H{"error": fmt.Sprintf("Failed to download cm yaml: %s", err.Error())})
			return
		}

		zipName := fmt.Sprintf("%s-%s-debug-all.zip", StripDir(pod.Namespace), StripDir(pod.Name))
		zipPath := fmt.Sprintf("%s/%s", podTmpDir, zipName)
		if err := ZipDir(dir, zipPath); err != nil {
			c.JSON(500, gin.H{"error": fmt.Sprintf("Failed to zip dir: %s", err.Error())})
			return
		}

		c.FileAttachment(zipPath, zipName)
	}
}

func (api *API) smoothUpgrade() gin.HandlerFunc {
	return func(c *gin.Context) {
		pod, ok := podFromContext(c)
		if !ok {
			return
		}
		if !utils.IsMountPod(pod) {
			c.String(400, "pod %s is not a mount pod", pod.Name)
			return
		}
		websocket.Handler(func(ws *websocket.Conn) {
			defer ws.Close()
			if config.DisableGraceUpgrade {
				_, _ = ws.Write([]byte("smooth upgrade is disabled"))
				return
			}
			ctx, cancel := context.WithCancel(c.Request.Context())
			defer cancel()
			terminal := resource.NewTerminalSession(ctx, ws, resource.EndOfText)

			namespace := c.Param("namespace")
			name := c.Param("name")

			mountpod, err := api.client.CoreV1().Pods(namespace).Get(c, name, metav1.GetOptions{})
			if err != nil {
				klog.Error("Failed to get mount pod: ", err)
				_, _ = ws.Write([]byte("Failed to get mount pod: " + err.Error()))
				return
			}
			recreate := c.Query("recreate")
			podLog.Info("upgrade juicefs-csi-driver", "pod", mountpod.Name, "recreate", recreate)

			csiNode, err := api.getCSINode(c, mountpod.Spec.NodeName)
			if err != nil {
				podLog.Error(err, "get csi node error", "node", mountpod.Spec.NodeName)
				_, _ = ws.Write([]byte("get csi node error: " + err.Error()))
				c.String(500, "get csi node error %v", err)
				return
			}
			if csiNode == nil {
				_, _ = ws.Write([]byte("csi node not found"))
				c.String(404, "csi node not found")
				return
			}

			podLog.Info("Start to upgrade juicefs-csi-driver", "pod", mountpod.Name, "recreate", recreate)
			cmds := []string{"juicefs-csi-driver", "upgrade", mountpod.Name}
			if recreate == "true" {
				cmds = append(cmds, "--recreate")
			}
			podLog.Info("cmds", "cmds", cmds)

			if err := resource.ExecInPod(
				ctx,
				api.client, api.kubeconfig, terminal, csiNode.Namespace, csiNode.Name, "juicefs-plugin", cmds); err != nil {
				podLog.Error(err, "Failed to start process")
				return
			}
		}).ServeHTTP(c.Writer, c.Request)
	}
}

func (api *API) validateDebugMountPod(c *gin.Context) (*corev1.Pod, string, bool) {
	pod, container, ok := podContainerFromContext(c)
	if !ok {
		return nil, "", false
	}
	isMountPod := pod.Labels[common.PodTypeKey] == common.PodTypeValue &&
		(api.sysNamespace == "" || pod.Namespace == api.sysNamespace)
	isCgWorker := grace.IsCacheGroupWorkerPod(pod)
	if !isMountPod && !isCgWorker {
		c.String(400, "debug mount options are only allowed on JuiceFS mount pods and CacheGroup worker pods")
		return nil, "", false
	}
	if !runningContainer(pod, container) {
		c.String(400, "container %s is not a running mount container", container)
		return nil, "", false
	}
	if api.client != nil {
		livePod, err := api.client.GetPod(c.Request.Context(), pod.Name, pod.Namespace)
		if err != nil {
			if k8serrors.IsNotFound(err) {
				c.String(404, "not found")
			} else {
				c.String(500, "get pod error %v", err)
			}
			return nil, "", false
		}
		pod = livePod
	}
	return pod, container, true
}

func writeMountOptionsError(c *gin.Context, err error) {
	var valErr *grace.MountOptionsValidationError
	if errors.As(err, &valErr) {
		c.String(400, "%s", valErr.Error())
		return
	}
	var conflictErr *grace.MountOptionsConflictError
	if errors.As(err, &conflictErr) {
		c.String(409, "%s", conflictErr.Error())
		return
	}
	c.String(500, "%v", err)
}

func (api *API) getPodMountOptions() gin.HandlerFunc {
	return func(c *gin.Context) {
		pod, container, ok := api.validateDebugMountPod(c)
		if !ok {
			return
		}
		state, err := api.podSvc.GetMountOptions(c.Request.Context(), pod, container)
		if err != nil {
			writeMountOptionsError(c, err)
			return
		}
		c.IndentedJSON(200, state)
	}
}

func (api *API) applyPodMountOptions() gin.HandlerFunc {
	return func(c *gin.Context) {
		pod, container, ok := api.validateDebugMountPod(c)
		if !ok {
			return
		}
		var req grace.ApplyMountOptionsRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.String(400, "invalid request body: %v", err)
			return
		}
		result, err := api.podSvc.ApplyMountOptions(c.Request.Context(), pod, container, req)
		if err != nil {
			writeMountOptionsError(c, err)
			return
		}
		c.IndentedJSON(200, result)
	}
}
