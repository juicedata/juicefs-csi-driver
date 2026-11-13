/**
 * Copyright 2024 Juicedata Inc
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/juicedata/juicefs-csi-driver/pkg/dashboard/services/events"
	"github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
	juicefsiov1 "github.com/juicedata/juicefs-operator/api/v1"
	operatorcommon "github.com/juicedata/juicefs-operator/pkg/common"
	operatorutils "github.com/juicedata/juicefs-operator/pkg/utils"
	"golang.org/x/sync/errgroup"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func (api *API) listCacheGroups() gin.HandlerFunc {
	return func(c *gin.Context) {
		cgs := juicefsiov1.CacheGroupList{}
		if err := api.cachedReader.List(c, &cgs); err != nil {
			c.JSON(500, gin.H{"error": err.Error()})
			return
		}
		c.JSON(200, cgs.Items)
	}
}

func validateCg(ctx context.Context, client *k8sclient.K8sClient, cg juicefsiov1.CacheGroup) error {
	if cg.Spec.SecretRef == nil {
		return fmt.Errorf("secretRef is required")
	}
	secret := cg.Spec.SecretRef.Name
	if secret == "" {
		return fmt.Errorf("secretRef name is required")
	}
	// Read the Secret through the uncached client: a cache group's Secret is not
	// labelled juicefs/secret, so it is not in the manager's (label-scoped) Secret
	// cache.
	if _, err := client.GetSecret(ctx, secret, cg.Namespace); err != nil {
		if operatorutils.IsNotFound(err) {
			return fmt.Errorf("secret %s not found", secret)
		}
		return err
	}
	if cg.Spec.Worker.Template.NodeSelector == nil {
		return fmt.Errorf("worker node selector is required")
	}

	return nil
}

func (api *API) createCacheGroup() gin.HandlerFunc {
	return func(c *gin.Context) {
		var cg juicefsiov1.CacheGroup
		if err := c.BindJSON(&cg); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		if err := validateCg(c, api.client, cg); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		if err := api.mgrClient.Create(c, &cg); err != nil {
			c.JSON(500, gin.H{"error": err.Error()})
			return
		}
		c.JSON(200, cg)
	}
}

func (api *API) deleteCacheGroup() gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.Param("name")
		namespace := c.Param("namespace")
		cg := juicefsiov1.CacheGroup{}
		if err := api.cachedReader.Get(c, types.NamespacedName{
			Namespace: namespace,
			Name:      name,
		}, &cg); err != nil {
			c.JSON(500, gin.H{"error": err.Error()})
			return
		}
		if err := api.mgrClient.Delete(c, &cg); err != nil {
			c.JSON(500, gin.H{"error": err.Error()})
			return
		}
		c.JSON(200, gin.H{"message": "succeed"})
	}
}

func (api *API) updateCacheGroup() gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.Param("name")
		namespace := c.Param("namespace")
		key := types.NamespacedName{
			Namespace: namespace,
			Name:      name,
		}

		var body juicefsiov1.CacheGroup
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if body.Name != name || body.Namespace != namespace {
			c.JSON(http.StatusBadRequest, gin.H{"error": "name and namespace cannot be changed"})
			return
		}
		if err := validateCg(c, api.client, body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}

		expectedGeneration := body.Generation
		cgResource := schema.GroupResource{
			Group:    juicefsiov1.GroupVersion.Group,
			Resource: "cachegroups",
		}
		var updated juicefsiov1.CacheGroup
		var nonRetriableErr error

		err := retry.OnError(retry.DefaultRetry, func(err error) bool {
			return nonRetriableErr == nil && apierrors.IsConflict(err)
		}, func() error {
			latest := juicefsiov1.CacheGroup{}
			if err := api.mgrClient.Get(c, key, &latest); err != nil {
				return err
			}
			if !latest.DeletionTimestamp.IsZero() {
				nonRetriableErr = apierrors.NewConflict(cgResource, name, fmt.Errorf("the object is being deleted"))
				return nonRetriableErr
			}
			if expectedGeneration > 0 && latest.Generation != expectedGeneration {
				nonRetriableErr = apierrors.NewConflict(
					cgResource,
					name,
					fmt.Errorf("the object spec has been modified; please reload and apply your changes to the latest version"),
				)
				return nonRetriableErr
			}

			latest.Spec = body.Spec
			latest.Labels = body.Labels
			latest.Annotations = body.Annotations

			if err := api.mgrClient.Update(c, &latest); err != nil {
				return err
			}
			updated = latest
			return nil
		})
		if err != nil {
			storageError(c, err)
			return
		}
		c.JSON(http.StatusOK, updated)
	}
}

func (api *API) getCacheGroup() gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.Param("name")
		namespace := c.Param("namespace")
		cg := juicefsiov1.CacheGroup{}
		if err := api.cachedReader.Get(c, types.NamespacedName{
			Namespace: namespace,
			Name:      name,
		}, &cg); err != nil {
			c.JSON(500, gin.H{"error": err.Error()})
			return
		}
		c.JSON(200, cg)
	}
}

func (api *API) getCacheGroupEvents() gin.HandlerFunc {
	return func(c *gin.Context) {
		cg := juicefsiov1.CacheGroup{}
		if err := api.cachedReader.Get(c, types.NamespacedName{
			Namespace: c.Param("namespace"),
			Name:      c.Param("name"),
		}, &cg); err != nil {
			c.JSON(500, gin.H{"error": err.Error()})
			return
		}
		result, err := api.eventSvc.ListEvents(c, cg.Namespace, events.EventResourceCacheGroup, string(cg.UID))
		if err != nil {
			c.String(500, "list events error %v", err)
			return
		}
		c.IndentedJSON(200, result)
	}
}

func (api *API) listCacheGroupWorkers() gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.Param("name")
		namespace := c.Param("namespace")
		pageSize, err := strconv.ParseUint(c.Query("pageSize"), 10, 64)
		if err != nil || pageSize == 0 {
			c.String(400, "invalid page size")
			return
		}
		current, err := strconv.ParseUint(c.Query("current"), 10, 64)
		if err != nil || current == 0 {
			c.String(400, "invalid current page")
			return
		}
		nameFilter := c.Query("name")
		nodeFilter := c.Query("node")
		unreadyOnly := c.Query("unready") == "1"
		sortBy := c.Query("sortBy")
		order := c.Query("order")
		cg := juicefsiov1.CacheGroup{}
		if err := api.cachedReader.Get(c, types.NamespacedName{
			Namespace: namespace,
			Name:      name,
		}, &cg); err != nil {
			c.JSON(500, gin.H{"error": err.Error()})
			return
		}
		s, err := metav1.LabelSelectorAsSelector(&metav1.LabelSelector{
			MatchLabels: map[string]string{
				operatorcommon.LabelCacheGroup: cg.Name,
				operatorcommon.LabelAppType:    operatorcommon.LabelWorkerValue,
			},
		})
		if err != nil {
			c.String(500, "parse label selector error %v", err)
			return
		}

		listOptions := client.ListOptions{
			Namespace:     namespace,
			LabelSelector: s,
		}
		workers := corev1.PodList{}
		if err := api.cachedReader.List(c, &workers, &listOptions); err != nil {
			c.JSON(500, gin.H{"error": err.Error()})
			return
		}

		statusFilter := c.QueryArray("status")
		statuses := make([]string, 0)
		filteredWorkers := make([]corev1.Pod, 0, len(workers.Items))
		for _, worker := range workers.Items {
			status := cacheGroupWorkerStatus(&worker)
			if !slices.Contains(statuses, status) {
				statuses = append(statuses, status)
			}
			if len(statusFilter) == 0 || slices.Contains(statusFilter, status) {
				filteredWorkers = append(filteredWorkers, worker)
			}
		}
		sort.Strings(statuses)
		items, total := filterSortAndPaginateCacheGroupWorkers(
			filteredWorkers, nameFilter, nodeFilter, unreadyOnly, sortBy, order, current, pageSize,
		)
		c.JSON(200, gin.H{"items": items, "total": total, "statuses": statuses})
	}
}

func cacheGroupWorkerStatus(pod *corev1.Pod) string {
	if pod.Annotations[operatorcommon.AnnoWaitingDeleteWorker] != "" {
		return "DataMigration"
	}
	if pod.Annotations[operatorcommon.AnnoBackupWorker] != "" {
		return "Joining"
	}

	reason := string(pod.Status.Phase)
	if pod.Status.Reason != "" {
		reason = pod.Status.Reason
	}
	initializing := false
	for i, container := range pod.Status.InitContainerStatuses {
		restartable := false
		for _, initContainer := range pod.Spec.InitContainers {
			if initContainer.Name == container.Name && initContainer.RestartPolicy != nil && *initContainer.RestartPolicy == corev1.ContainerRestartPolicyAlways {
				restartable = true
				break
			}
		}
		switch {
		case container.State.Terminated != nil && container.State.Terminated.ExitCode == 0:
			continue
		case restartable && container.Started != nil && *container.Started:
			continue
		case container.State.Terminated != nil:
			terminated := container.State.Terminated
			if terminated.Reason != "" {
				reason = "Init:" + terminated.Reason
			} else if terminated.Signal != 0 {
				reason = fmt.Sprintf("Init:Signal:%d", terminated.Signal)
			} else {
				reason = fmt.Sprintf("Init:ExitCode:%d", terminated.ExitCode)
			}
		case container.State.Waiting != nil && container.State.Waiting.Reason != "" && container.State.Waiting.Reason != "PodInitializing":
			reason = "Init:" + container.State.Waiting.Reason
		default:
			reason = fmt.Sprintf("Init:%d/%d", i, len(pod.Spec.InitContainers))
		}
		initializing = true
		break
	}
	if !initializing {
		hasRunning := false
		for i := len(pod.Status.ContainerStatuses) - 1; i >= 0; i-- {
			container := pod.Status.ContainerStatuses[i]
			switch {
			case container.State.Waiting != nil && container.State.Waiting.Reason != "":
				reason = container.State.Waiting.Reason
			case container.State.Terminated != nil:
				terminated := container.State.Terminated
				if terminated.Reason != "" {
					reason = terminated.Reason
				} else if terminated.Signal != 0 {
					reason = fmt.Sprintf("Signal:%d", terminated.Signal)
				} else {
					reason = fmt.Sprintf("ExitCode:%d", terminated.ExitCode)
				}
			case container.Ready && container.State.Running != nil:
				hasRunning = true
			}
		}
		if reason == "Completed" && hasRunning {
			reason = "NotReady"
			for _, condition := range pod.Status.Conditions {
				if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
					reason = "Running"
					break
				}
			}
		}
	}
	if !pod.DeletionTimestamp.IsZero() {
		if pod.Status.Reason == "NodeLost" {
			return "Unknown"
		}
		return "Terminating"
	}
	return reason
}

func isCacheGroupWorkerUnready(pod *corev1.Pod) bool {
	ready := false
	containersReady := false
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
			ready = true
		}
		if condition.Type == corev1.ContainersReady && condition.Status == corev1.ConditionTrue {
			containersReady = true
		}
	}
	return !ready || !containersReady
}

func filterSortAndPaginateCacheGroupWorkers(workers []corev1.Pod, nameFilter, nodeFilter string, unreadyOnly bool, sortBy, order string, current, pageSize uint64) ([]corev1.Pod, int) {
	filtered := make([]corev1.Pod, 0, len(workers))
	for _, worker := range workers {
		if nameFilter != "" && !strings.Contains(worker.Name, nameFilter) {
			continue
		}
		if nodeFilter != "" && !strings.Contains(worker.Spec.NodeName, nodeFilter) {
			continue
		}
		if unreadyOnly && !isCacheGroupWorkerUnready(&worker) {
			continue
		}
		filtered = append(filtered, worker)
	}

	if sortBy != "name" && sortBy != "node" && sortBy != "time" {
		sortBy = "time"
	}
	descending := order == "descend"
	sort.SliceStable(filtered, func(i, j int) bool {
		left, right := filtered[i], filtered[j]
		var comparison int
		switch sortBy {
		case "name":
			comparison = strings.Compare(left.Name, right.Name)
		case "node":
			comparison = strings.Compare(left.Spec.NodeName, right.Spec.NodeName)
		default:
			comparison = left.CreationTimestamp.Time.Compare(right.CreationTimestamp.Time)
		}
		if comparison == 0 {
			return left.Name < right.Name
		}
		if descending {
			return comparison > 0
		}
		return comparison < 0
	})

	total := len(filtered)
	startIndex := (current - 1) * pageSize
	if startIndex >= uint64(total) {
		return []corev1.Pod{}, total
	}
	endIndex := min(startIndex+pageSize, uint64(total))
	return filtered[startIndex:endIndex], total
}

func buildNodeLabelPatch(selector map[string]string, remove bool) ([]byte, error) {
	labels := make(map[string]any, len(selector))
	for key, value := range selector {
		if remove {
			labels[key] = nil
		} else {
			labels[key] = value
		}
	}
	return json.Marshal(map[string]any{
		"metadata": map[string]any{
			"labels": labels,
		},
	})
}

func (api *API) addWorker() gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.Param("name")
		namespace := c.Param("namespace")

		var body struct {
			NodeName string `json:"nodeName"`
		}
		if err := c.BindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}

		cg := juicefsiov1.CacheGroup{}
		if err := api.cachedReader.Get(c, types.NamespacedName{
			Namespace: namespace,
			Name:      name,
		}, &cg); err != nil {
			storageError(c, err)
			return
		}

		if len(cg.Spec.Worker.Template.NodeSelector) == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "cache group node selector is not set"})
			return
		}

		patchData, err := buildNodeLabelPatch(cg.Spec.Worker.Template.NodeSelector, false)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if _, err := api.client.CoreV1().Nodes().Patch(c, body.NodeName, types.MergePatchType, patchData, metav1.PatchOptions{}); err != nil {
			storageError(c, err)
			return
		}

		c.JSON(http.StatusOK, gin.H{"message": "succeed"})
	}
}

func (api *API) removeWorker() gin.HandlerFunc {
	return func(c *gin.Context) {
		name := c.Param("name")
		namespace := c.Param("namespace")

		var body struct {
			NodeName string `json:"nodeName"`
		}
		if err := c.BindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}

		cg := juicefsiov1.CacheGroup{}
		if err := api.cachedReader.Get(c, types.NamespacedName{
			Namespace: namespace,
			Name:      name,
		}, &cg); err != nil {
			storageError(c, err)
			return
		}

		if len(cg.Spec.Worker.Template.NodeSelector) == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "cache group node selector is not set"})
			return
		}

		patchData, err := buildNodeLabelPatch(cg.Spec.Worker.Template.NodeSelector, true)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if _, err := api.client.CoreV1().Nodes().Patch(c, body.NodeName, types.MergePatchType, patchData, metav1.PatchOptions{}); err != nil {
			storageError(c, err)
			return
		}

		c.JSON(http.StatusOK, gin.H{"message": "succeed"})
	}
}

func (api *API) getCacheGroupStats() gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), resourceReadTimeout)
		defer cancel()

		cg := juicefsiov1.CacheGroup{}
		if err := api.cachedReader.Get(ctx, types.NamespacedName{
			Namespace: c.Param("namespace"),
			Name:      c.Param("name"),
		}, &cg); err != nil {
			c.JSON(500, gin.H{"error": err.Error()})
			return
		}
		if len(cg.Status.Stats) > 0 || cg.Status.CacheSize != "" || cg.Status.CacheCapacity != "" {
			c.JSON(200, cg.Status)
			return
		}

		workers := corev1.PodList{}
		if err := api.cachedReader.List(ctx, &workers, client.InNamespace(cg.Namespace), client.MatchingLabels{
			operatorcommon.LabelCacheGroup: operatorutils.TruncateLabelValue(cg.Name),
			operatorcommon.LabelAppType:    operatorcommon.LabelWorkerValue,
		}); err != nil {
			c.JSON(500, gin.H{"error": err.Error()})
			return
		}

		stats := make([]juicefsiov1.CacheGroupWorkerStats, len(workers.Items))
		group, ctx := errgroup.WithContext(ctx)
		group.SetLimit(10)
		for i, worker := range workers.Items {
			if !worker.DeletionTimestamp.IsZero() || !operatorutils.IsPodReady(worker) {
				continue
			}
			group.Go(func() error {
				if err := ctx.Err(); err != nil {
					return err
				}
				stat, err := operatorutils.GetWorkerStats(ctx, worker, "/mnt/jfs")
				if err != nil {
					return fmt.Errorf("read cache stats for worker %s: %w", worker.Name, err)
				}
				now := metav1.Now()
				stat.LastSampleTime = &now
				stats[i] = stat
				return nil
			})
		}
		if err := group.Wait(); err != nil {
			c.JSON(500, gin.H{"error": err.Error()})
			return
		}

		var cacheBytes, capacityBytes int64
		var hasCacheBytes, hasCapacityBytes bool
		for _, stat := range stats {
			if stat.Name == "" {
				continue
			}
			cg.Status.Stats = append(cg.Status.Stats, stat)
			if stat.CacheBytes != nil {
				cacheBytes += *stat.CacheBytes
				hasCacheBytes = true
			}
			if stat.CapacityBytes != nil {
				capacityBytes += *stat.CapacityBytes
				hasCapacityBytes = true
			}
		}
		if hasCacheBytes {
			cg.Status.CacheSize = operatorutils.FormatBytes(cacheBytes)
		}
		if hasCapacityBytes {
			cg.Status.CacheCapacity = operatorutils.FormatBytes(capacityBytes)
		}
		c.JSON(200, cg.Status)
	}
}

func (api *API) getCacheWorkerBytes() gin.HandlerFunc {
	return func(c *gin.Context) {
		namespace := c.Param("namespace")
		workerName := c.Param("workerName")

		worker := corev1.Pod{}
		if err := api.cachedReader.Get(c, types.NamespacedName{
			Namespace: namespace,
			Name:      workerName,
		}, &worker); err != nil {
			c.JSON(500, gin.H{"error": err.Error()})
			return
		}

		result, err := operatorutils.GetWorkerStats(c, worker, "/mnt/jfs")
		if err != nil {
			c.JSON(500, gin.H{"error": err.Error()})
			return
		}
		c.JSON(200, gin.H{"result": result.CacheBytes})
	}
}
