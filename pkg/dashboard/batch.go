/*
 Copyright 2024 Juicedata Inc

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
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/net/websocket"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/dashboard/utils"
	"github.com/juicedata/juicefs-csi-driver/pkg/juicefs/mount/builder"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
)

var (
	batchLog       = klog.NewKlogr().WithName("batch")
	globalConfigMu sync.Mutex
)

const batchUpgradeTimeoutEnv = "BATCH_UPGRADE_TIMEOUT_SECONDS"

type ListJobResult struct {
	Total    int           `json:"total"`
	Continue string        `json:"continue"`
	Jobs     []*UpgradeJob `json:"jobs"`
}

type UpgradeJob struct {
	Job    *batchv1.Job         `json:"job"`
	Config *config.BatchConfig  `json:"config"`
	Status config.UpgradeStatus `json:"status"`
	Reason string               `json:"reason,omitempty"`
}

func (api *API) getNodes() gin.HandlerFunc {
	return func(c *gin.Context) {
		var nodeList corev1.NodeList
		err := api.cachedReader.List(c, &nodeList, &client.ListOptions{})
		if err != nil {
			c.String(500, "list nodes error %v", err)
			return
		}
		c.IndentedJSON(200, nodeList.Items)
	}
}

func (api *API) createUpgradeJob() gin.HandlerFunc {
	return func(c *gin.Context) {
		if config.DisableGraceUpgrade {
			c.String(400, "smooth upgrade is disabled")
			return
		}
		if err := validateBatchUpgradeTimeoutEnv(); err != nil {
			c.String(500, err.Error())
			return
		}

		req := createJobReq{}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}

		// Set default targetKind to mountPod
		if req.TargetKind == "" {
			req.TargetKind = "mountPod"
		}

		// Validate Sidecar requirements
		if req.TargetKind == "sidecar" {
			if req.Namespace == "" {
				c.String(400, "namespace is required for sidecar upgrades")
				return
			}
			if req.UpgradeMethod == "" {
				req.UpgradeMethod = "binary"
			}
			if req.UpgradeMethod != "binary" {
				c.String(400, "sidecar upgrades only support binary upgrade method, not %s", req.UpgradeMethod)
				return
			}
		}

		// Validate worker count
		if req.Worker <= 0 {
			req.Worker = 1
		}
		if req.Worker > 50 {
			c.String(400, "worker count cannot exceed 50")
			return
		}

		jobName := req.JobName
		if jobName == "" {
			jobName = GenUpgradeJobName()
		}

		cmName := GenUpgradeConfig(jobName)

		if req.TargetKind == "sidecar" {
			api.createSidecarUpgradeJob(c, req, jobName, cmName)
		} else {
			api.createMountPodUpgradeJob(c, req, jobName, cmName)
		}
	}
}

type createJobReq struct {
	JobName       string
	TargetKind    string
	UpgradeMethod string
	Namespace     string
	NodeName      string
	Recreate      bool
	Worker        int
	IgnoreError   bool
	UniqueId      string
}

func (api *API) createMountPodUpgradeJob(c *gin.Context, req createJobReq, jobName string, cmName string) {
	pods, err := api.podSvc.ListUpgradePods(c, req.UniqueId, req.NodeName, req.Recreate)
	if err != nil {
		c.String(500, "get upgrade pods error %v", err)
		return
	}
	pods, skippedPods, err := config.FilterPodsNotInOngoingUpgrade(c, api.client, pods)
	if err != nil {
		c.String(500, "filter running upgrade pods error %v", err)
		return
	}
	if len(skippedPods) > 0 {
		batchLog.Info("Skip pods already in ongoing upgrade jobs", "pods", skippedPods)
	}
	pods, err = api.listPodsNeedingUpgrade(c, pods)
	if err != nil {
		c.String(500, "get pods diff configs error %v", err)
		return
	}
	if len(pods) == 0 {
		c.String(400, "no mount pods can be smoothly upgraded")
		return
	}
	csiNodes, err := api.podSvc.ListCSINodePod(c, req.NodeName)
	if err != nil {
		c.String(500, "get csi node pods error %v", err)
		return
	}

	batchConfig := config.NewBatchConfig(pods, req.Worker, req.IgnoreError, req.Recreate, req.NodeName, req.UniqueId, csiNodes)
	cfg, err := config.CreateUpgradeConfig(c, api.client, cmName, batchConfig)
	if err != nil {
		c.String(500, "save upgrade config error %v", err)
		return
	}

	newJob := NewUpgradeJob(jobName)
	job, err := api.client.BatchV1().Jobs(newJob.Namespace).Create(c, newJob, metav1.CreateOptions{})
	if err != nil {
		batchLog.Error(err, "create job error")
		c.String(500, "create job error %v", err)
		return
	}
	if cfg, err = api.client.CoreV1().ConfigMaps(cfg.Namespace).Get(c, cfg.Name, metav1.GetOptions{}); err != nil {
		c.String(500, "get configmap error %v", err)
		return
	}
	SetJobAsConfigMapOwner(cfg, job)
	if _, err := api.client.CoreV1().ConfigMaps(cfg.Namespace).Update(c, cfg, metav1.UpdateOptions{}); err != nil {
		batchLog.Error(err, "update configmap error")
		c.String(500, "update configmap error %v", err)
		return
	}
	c.IndentedJSON(200, map[string]string{
		"jobName": jobName,
	})
}

func (api *API) createSidecarUpgradeJob(c *gin.Context, req createJobReq, jobName string, cmName string) {
	globalConfigMu.Lock()
	if err := config.LoadFromConfigMap(c, api.client); err != nil {
		if !k8serrors.IsNotFound(err) {
			globalConfigMu.Unlock()
			c.String(500, "load configmap error: %v", err)
			return
		}
		batchLog.Info("global configmap not found, fallback to current in-memory config")
	}

	eligibleTargets, skippedTargets, err := api.podSvc.ListSidecarUpgradeTargets(c, req.Namespace)
	globalConfigMu.Unlock()
	if err != nil {
		c.String(500, "get sidecar upgrade targets error: %v", err)
		return
	}

	// Filter out already running targets
	eligibleTargets, conflictingTargets, err := config.FilterTargetsNotInOngoingUpgrade(c, api.client, eligibleTargets)
	if err != nil {
		c.String(500, "filter running sidecar targets error: %v", err)
		return
	}

	if len(conflictingTargets) > 0 {
		batchLog.Info("Skip sidecar targets already in ongoing upgrade jobs", "count", len(conflictingTargets))
	}

	// Combine skipped targets
	skippedTargets = append(skippedTargets, conflictingTargets...)

	if len(eligibleTargets) == 0 {
		resp := map[string]interface{}{
			"error": "no eligible sidecar targets found",
		}
		if len(skippedTargets) > 0 {
			resp["skipped"] = skippedTargets
		}
		c.JSON(400, resp)
		return
	}

	// Create batch config from sidecar targets
	batchConfig := config.NewBatchConfigForSidecars(eligibleTargets, req.Worker, req.IgnoreError, req.Namespace)
	cfg, err := config.CreateUpgradeConfig(c, api.client, cmName, batchConfig)
	if err != nil {
		c.String(500, "save upgrade config error: %v", err)
		return
	}

	newJob := NewUpgradeJob(jobName)
	job, err := api.client.BatchV1().Jobs(newJob.Namespace).Create(c, newJob, metav1.CreateOptions{})
	if err != nil {
		batchLog.Error(err, "create job error")
		c.String(500, "create job error: %v", err)
		return
	}

	if cfg, err = api.client.CoreV1().ConfigMaps(cfg.Namespace).Get(c, cfg.Name, metav1.GetOptions{}); err != nil {
		c.String(500, "get configmap error: %v", err)
		return
	}
	SetJobAsConfigMapOwner(cfg, job)
	if _, err := api.client.CoreV1().ConfigMaps(cfg.Namespace).Update(c, cfg, metav1.UpdateOptions{}); err != nil {
		batchLog.Error(err, "update configmap error")
		c.String(500, "update configmap error: %v", err)
		return
	}

	c.IndentedJSON(200, map[string]string{
		"jobName": jobName,
	})
}

func (api *API) listSidecarUpgradeTargets() gin.HandlerFunc {
	return func(c *gin.Context) {
		namespace := c.Query("namespace")
		if namespace == "" {
			c.String(400, "namespace is required")
			return
		}
		globalConfigMu.Lock()
		if err := config.LoadFromConfigMap(c, api.client); err != nil {
			if !k8serrors.IsNotFound(err) {
				globalConfigMu.Unlock()
				c.String(500, "load configmap error: %v", err)
				return
			}
			batchLog.Info("global configmap not found, fallback to current in-memory config")
		}

		targets, _, err := api.podSvc.ListSidecarUpgradeTargets(c, namespace)
		globalConfigMu.Unlock()
		if err != nil {
			c.String(500, "get sidecar upgrade targets error: %v", err)
			return
		}
		targets, _, err = config.FilterTargetsNotInOngoingUpgrade(c, api.client, targets)
		if err != nil {
			c.String(500, "filter running sidecar targets error: %v", err)
			return
		}

		c.IndentedJSON(200, gin.H{
			"targets": targets,
			"total":   len(targets),
		})
	}
}

func (api *API) listUpgradeJobs() gin.HandlerFunc {
	return func(c *gin.Context) {
		jobs, err := api.jobSvc.ListAllBatchJobs(c)
		if err != nil {
			c.String(500, "list jobs error %v", err)
			return
		}

		configs, err := config.GetAllUpgradeConfigs(c, api.client)
		if err != nil {
			c.String(500, "get all upgrade config error %v", err)
			return
		}

		result := &ListJobResult{
			jobs.Total,
			jobs.Continue,
			make([]*UpgradeJob, 0),
		}

		for i := range jobs.Jobs {
			job := &jobs.Jobs[i]
			conf := configs[job.Labels[common.JfsUpgradeConfig]]
			status, reason, err := api.getUpgradeJobStatus(c, job, conf)
			if err != nil {
				c.String(500, "get upgrade job status error %v", err)
				return
			}
			result.Jobs = append(result.Jobs, &UpgradeJob{
				Job:    job,
				Config: conf,
				Status: status,
				Reason: reason,
			})
		}
		c.IndentedJSON(200, result)
	}
}

func (api *API) getUpgradeJob() gin.HandlerFunc {
	return func(c *gin.Context) {
		jobName := c.Param("jobName")
		job, err := api.client.BatchV1().Jobs(config.Namespace).Get(c, jobName, metav1.GetOptions{})
		if err != nil {
			if k8serrors.IsNotFound(err) {
				c.IndentedJSON(200, batchv1.Job{})
				return
			}
			c.String(500, "get job error %v", err)
			return
		}
		conf, err := config.LoadUpgradeConfig(c, api.client, job.Labels[common.JfsUpgradeConfig])
		if err != nil {
			c.String(500, "get job error %v", err)
			return
		}
		status, reason, err := api.getUpgradeJobStatus(c, job, conf)
		if err != nil {
			c.String(500, "get upgrade job status error %v", err)
			return
		}
		total := 0
		for _, batch := range conf.Batches {
			total += len(batch)
		}
		hasSidecarTargets := conf.Kind == config.UpgradeKindSidecar

		if hasSidecarTargets {
			c.IndentedJSON(200, map[string]interface{}{
				"job":    job,
				"config": conf,
				"status": status,
				"reason": reason,
				"diffs":  []PodDiff{},
				"total":  total,
			})
			return
		}

		pods, err := api.podSvc.ListBatchPods(c, conf)
		if err != nil {
			c.String(500, "list pods error %v", err)
			return
		}
		pageSize, err := strconv.ParseUint(c.Query("pageSize"), 10, 64)
		if err != nil || pageSize == 0 {
			pageSize = uint64(len(pods))
		}
		current, err := strconv.ParseUint(c.Query("current"), 10, 64)
		if err != nil || current == 0 {
			current = 1
		}
		pagedPods := paginateSlice(pods, pageSize, current)
		diffPods := make([]PodDiff, 0, len(pagedPods))
		for _, po := range pagedPods {
			diffPods = append(diffPods, PodDiff{
				Pod: trimPodForDiffList(po),
			})
		}
		c.JSON(200, map[string]interface{}{
			"job":    job,
			"config": conf,
			"status": status,
			"reason": reason,
			"diffs":  diffPods,
			"total":  total,
		})
	}
}

// getUpgradeJobDiff returns the diff of each sidecar container of a sidecar
// upgrade job, keyed by "<podName>/<containerName>".
func (api *API) getUpgradeJobDiff() gin.HandlerFunc {
	return func(c *gin.Context) {
		jobName := c.Param("jobName")
		job, err := api.client.BatchV1().Jobs(config.Namespace).Get(c, jobName, metav1.GetOptions{})
		if err != nil {
			if k8serrors.IsNotFound(err) {
				c.IndentedJSON(200, gin.H{"diffs": map[string]config.SidecarUpgradeDiff{}})
				return
			}
			c.String(500, "get job error %v", err)
			return
		}
		conf, err := config.LoadUpgradeConfig(c, api.client, job.Labels[common.JfsUpgradeConfig])
		if err != nil {
			c.String(500, "get upgrade config error %v", err)
			return
		}
		if conf.Kind != config.UpgradeKindSidecar {
			c.IndentedJSON(200, gin.H{"diffs": map[string]config.SidecarUpgradeDiff{}})
			return
		}
		globalConfigMu.Lock()
		if err := config.LoadFromConfigMap(c, api.client); err != nil {
			if !k8serrors.IsNotFound(err) {
				globalConfigMu.Unlock()
				c.String(500, "load configmap error: %v", err)
				return
			}
			batchLog.Info("global configmap not found, fallback to current in-memory config")
		}

		diffs, err := api.podSvc.ListSidecarUpgradeDiffs(c, conf.Namespace)
		globalConfigMu.Unlock()
		if err != nil {
			c.String(500, "get sidecar upgrade diffs error %v", err)
			return
		}
		c.IndentedJSON(200, gin.H{"diffs": diffs})
	}
}

func (api *API) updateUpgradeJob() gin.HandlerFunc {
	return func(c *gin.Context) {
		jobName := c.Param("jobName")
		job, err := api.client.BatchV1().Jobs(config.Namespace).Get(c, jobName, metav1.GetOptions{})
		if err != nil {
			c.String(500, "get job error %v", err)
			return
		}
		type body struct {
			Action string `json:"action"`
		}
		action := &body{}
		if err := c.ShouldBindJSON(action); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		conf, err := config.LoadUpgradeConfig(c, api.client, job.Labels[common.JfsUpgradeConfig])
		if err != nil {
			c.String(500, "get job error %v", err)
			return
		}
		status, _, err := api.getUpgradeJobStatus(c, job, conf)
		if err != nil {
			c.String(500, "get upgrade job status error %v", err)
			return
		}
		if !CanDoAction(status, action.Action) {
			c.String(400, "can not %s job", action.Action)
			return
		}
		pod, err := api.getPodOfUpgradeJob(c, job)
		if err != nil {
			c.String(500, "get pod of job error %v", err)
			return
		}

		err = api.doActionInUpgradeJob(c, pod, action.Action)
		if err != nil {
			c.String(500, "do action in job error %v", err)
			return
		}

		// The upgrade process applies the signal asynchronously. Wait until the
		// status is actually flushed so the caller does not refetch a stale
		// status and render a button that looks like it did nothing.
		status = api.waitUpgradeJobStatus(c, job.Labels[common.JfsUpgradeConfig], conf.Status)

		c.IndentedJSON(200, map[string]string{
			"jobName": jobName,
			"status":  string(status),
		})
	}
}

// waitUpgradeJobStatus polls the upgrade config until its status changes from
// oldStatus, and returns the observed status. It gives up after a short timeout
// and returns the last seen status.
func (api *API) waitUpgradeJobStatus(ctx context.Context, configName string, oldStatus config.UpgradeStatus) config.UpgradeStatus {
	status := oldStatus
	timeout := time.After(3 * time.Second)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return status
		case <-timeout:
			return status
		case <-ticker.C:
			conf, err := config.LoadUpgradeConfig(ctx, api.client, configName)
			if err != nil {
				batchLog.Error(err, "load upgrade config while waiting for status", "config", configName)
				return status
			}
			if conf.Status != oldStatus {
				return conf.Status
			}
			status = conf.Status
		}
	}
}

func (api *API) deleteUpgradeJob() gin.HandlerFunc {
	return func(c *gin.Context) {
		jobName := c.Param("jobName")
		job, err := api.client.BatchV1().Jobs(config.Namespace).Get(c, jobName, metav1.GetOptions{})
		if err != nil {
			c.String(500, "get job error %v", err)
			return
		}
		conf, err := config.LoadUpgradeConfig(c, api.client, job.Labels[common.JfsUpgradeConfig])
		if err != nil {
			c.String(500, "get job error %v", err)
			return
		}
		status, _, err := api.getUpgradeJobStatus(c, job, conf)
		if err != nil {
			c.String(500, "get upgrade job status error %v", err)
			return
		}
		if !CanDoAction(status, "delete") {
			c.String(400, "can not delete job")
			return
		}
		err = api.client.BatchV1().Jobs(config.Namespace).Delete(c, jobName, metav1.DeleteOptions{
			PropagationPolicy: util.ToPtr(metav1.DeletePropagationBackground),
		})
		if err != nil && !k8serrors.IsNotFound(err) {
			c.String(500, "delete job error %v", err)
			return
		}
	}
}

func (api *API) getUpgradeJobLog() gin.HandlerFunc {
	return func(c *gin.Context) {
		jobName := c.Param("jobName")
		job, err := api.client.BatchV1().Jobs(config.Namespace).Get(c, jobName, metav1.GetOptions{})
		if err != nil {
			if k8serrors.IsNotFound(err) {
				c.String(400, "not found")
				return
			}
			c.String(500, "get job error %v", err)
			return
		}
		s, _ := metav1.LabelSelectorAsSelector(&metav1.LabelSelector{
			MatchLabels: map[string]string{
				common.PodTypeKey:        common.JobTypeValue,
				common.JfsJobKind:        common.KindOfUpgrade,
				common.JfsUpgradeJobName: jobName,
			},
		})
		podList, err := api.client.CoreV1().Pods(job.Namespace).List(c, metav1.ListOptions{LabelSelector: s.String()})
		if err != nil {
			c.String(500, "list pods error %v", err)
			return
		}
		if len(podList.Items) == 0 {
			c.String(404, "pod of job not found")
			return
		}
		pod := podList.Items[0]
		download := c.Query("download")
		if download == "true" {
			c.Header("Content-Disposition", "attachment; filename="+job.Name+".log")
		}
		logs, err := api.client.CoreV1().Pods(job.Namespace).GetLogs(jobName, &corev1.PodLogOptions{
			Container: pod.Spec.Containers[0].Name,
		}).DoRaw(c)
		if err != nil {
			c.String(500, "get pod logs error %v", err)
			return
		}
		c.String(200, string(logs))
	}
}

func (api *API) watchUpgradeJobLog() gin.HandlerFunc {
	return func(c *gin.Context) {
		websocket.Handler(func(ws *websocket.Conn) {
			jobName := c.Param("jobName")
			var (
				job     *batchv1.Job
				jobPod  *corev1.Pod
				podList *corev1.PodList
				err     error
				t       = time.NewTicker(2 * time.Second)
			)
			ctx, cancel := context.WithTimeout(c, 2*time.Minute)
			defer cancel()
			for {
				job, err = api.client.BatchV1().Jobs(config.Namespace).Get(c, jobName, metav1.GetOptions{})
				if err == nil && job.DeletionTimestamp == nil {
					s, _ := metav1.LabelSelectorAsSelector(&metav1.LabelSelector{
						MatchLabels: map[string]string{
							common.PodTypeKey:        common.JobTypeValue,
							common.JfsJobKind:        common.KindOfUpgrade,
							common.JfsUpgradeJobName: jobName,
						},
					})
					podList, err = api.client.CoreV1().Pods(job.Namespace).List(c, metav1.ListOptions{LabelSelector: s.String()})
					if err == nil && len(podList.Items) != 0 {
						batchLog.V(1).Info("get pod status", "pod", podList.Items[0].Name, "status", podList.Items[0].Status.Phase)
						if podList.Items[0].Status.Phase != corev1.PodPending {
							jobPod = &podList.Items[0]
							t.Stop()
							break
						}
					}
				}
				select {
				case <-ctx.Done():
					c.String(500, "get job or list pod timeout")
					batchLog.Info("get job or list pod timeout", "job", jobName)
					_, _ = ws.Write([]byte(fmt.Sprintf("Upgrade timeout, job for upgrade is not ready, please check job [%s] in [%s] and try again later.", jobName, config.Namespace)))
					t.Stop()
					return
				case <-t.C:
					break
				}
			}
			defer ws.Close()
			req := api.client.CoreV1().Pods(jobPod.Namespace).GetLogs(jobPod.Name, &corev1.PodLogOptions{
				Container: jobPod.Spec.Containers[0].Name,
				Follow:    true,
			})
			stream, err := req.Stream(c)
			if err != nil {
				fmt.Printf("err in stream: %s", err)
				return
			}
			wr := utils.NewLogPipe(c.Request.Context(), ws, stream)
			_, err = io.Copy(wr, wr)
			if err != nil {
				fmt.Printf("err in copy: %s", err)
				return
			}
		}).ServeHTTP(c.Writer, c.Request)
	}
}

func NewUpgradeJob(jobName string) *batchv1.Job {
	sysNamespace := config.Namespace
	cmds := []string{"juicefs-csi-dashboard", "upgrade"}
	sa := common.UpgradeJobServiceAccountName()
	configName := GenUpgradeConfig(jobName)
	envs := []corev1.EnvVar{
		{Name: "SYS_NAMESPACE", Value: sysNamespace},
		{Name: common.JfsUpgradeConfig, Value: configName},
		{Name: common.JfsUpgradeJobName, Value: jobName},
	}
	if timeout, ok := os.LookupEnv(batchUpgradeTimeoutEnv); ok {
		envs = append(envs, corev1.EnvVar{Name: batchUpgradeTimeoutEnv, Value: timeout})
	}
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: sysNamespace,
			Labels: map[string]string{
				common.PodTypeKey:       common.JobTypeValue,
				common.JfsJobKind:       common.KindOfUpgrade,
				common.JfsUpgradeConfig: configName,
			},
		},
		Spec: batchv1.JobSpec{
			Parallelism:             util.ToPtr(int32(1)),
			Completions:             util.ToPtr(int32(1)),
			BackoffLimit:            util.ToPtr(int32(0)),
			TTLSecondsAfterFinished: util.ToPtr(int32(3600 * 24 * 7)), // automatically deleted after 7 day
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						common.PodTypeKey:        common.JobTypeValue,
						common.JfsJobKind:        common.KindOfUpgrade,
						common.JfsUpgradeJobName: jobName,
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{
						Name:    "juicefs-upgrade",
						Image:   strings.TrimSpace(os.Getenv("DASHBOARD_IMAGE")),
						Command: cmds,
						Env:     envs,
					}},
					RestartPolicy:      corev1.RestartPolicyNever,
					ServiceAccountName: sa,
				},
			},
		},
	}
}

func validateBatchUpgradeTimeoutEnv() error {
	timeout, ok := os.LookupEnv(batchUpgradeTimeoutEnv)
	if !ok || timeout == "" {
		return nil
	}
	if _, err := strconv.ParseInt(timeout, 10, 64); err != nil {
		return fmt.Errorf("%s must be an integer number of seconds", batchUpgradeTimeoutEnv)
	}
	return nil
}

type PodDiff struct {
	Pod        corev1.Pod         `json:"pod"`
	OldSetting *config.JfsSetting `json:"oldSetting,omitempty"`
	NewSetting *config.JfsSetting `json:"newSetting,omitempty"`
}

type ListDiffPodResult struct {
	Total int       `json:"total"`
	Pods  []PodDiff `json:"pods"`
}

func trimPodForDiffList(po corev1.Pod) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      po.Name,
			Namespace: po.Namespace,
			UID:       po.UID,
		},
		Spec: corev1.PodSpec{
			NodeName: po.Spec.NodeName,
		},
	}
}

func paginateSlice[T any](items []T, pageSize, current uint64) []T {
	total := uint64(len(items))
	if total == 0 {
		return []T{}
	}
	if pageSize == 0 {
		pageSize = total
	}
	if current == 0 {
		current = 1
	}
	offset := current - 1
	if offset > total/pageSize {
		return []T{}
	}
	start := offset * pageSize
	if start >= total {
		return []T{}
	}
	end := total
	if pageSize < total-start {
		end = start + pageSize
	}
	out := make([]T, end-start)
	copy(out, items[start:end])
	return out
}

func safeReNew(setting *config.JfsSetting, pod *corev1.Pod, pvc *corev1.PersistentVolumeClaim, pv *corev1.PersistentVolume, custSecret *corev1.Secret) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("renew setting panicked: %v", r)
		}
	}()
	return setting.ReNew(pod, pvc, pv, custSecret)
}

func safeNewMountPod(setting *config.JfsSetting) (pod *corev1.Pod, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("build target mount pod panicked: %v", r)
		}
	}()
	return builder.NewPodBuilder(setting, 0).NewMountPod("")
}

func (api *API) fetchDiffResources(ctx context.Context, mountPods []corev1.Pod) ([]corev1.PersistentVolume, []corev1.PersistentVolumeClaim, []corev1.Secret, map[string]*corev1.Node, error) {
	pvs, err := api.pvSvc.ListAllPVs(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	pvcs, err := api.pvcSvc.ListAllPVCs(ctx, pvs)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	secrets, err := api.secretSvc.ListAllSecrets(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	nodeMap := make(map[string]*corev1.Node)
	for _, pod := range mountPods {
		if pod.Spec.NodeName == "" {
			continue
		}
		if _, ok := nodeMap[pod.Spec.NodeName]; ok {
			continue
		}
		node, err := api.client.GetNodeByCache(ctx, pod.Spec.NodeName)
		if err != nil {
			if k8serrors.IsNotFound(err) {
				nodeMap[pod.Spec.NodeName] = nil
				continue
			}
			return nil, nil, nil, nil, err
		}
		nodeMap[pod.Spec.NodeName] = node
	}
	return pvs, pvcs, secrets, nodeMap, nil
}

// listPodsNeedingUpgrade filters mountPods down to those whose renewed config
// hash differs from the running pod's juicefs-hash label.
func (api *API) listPodsNeedingUpgrade(ctx context.Context, mountPods []corev1.Pod) ([]corev1.Pod, error) {
	if len(mountPods) == 0 {
		return []corev1.Pod{}, nil
	}
	pvs, pvcs, secrets, nodeMap, err := api.fetchDiffResources(ctx, mountPods)
	if err != nil {
		return nil, err
	}

	pvMap := make(map[string]*corev1.PersistentVolume, len(pvs))
	pvcMap := make(map[string]*corev1.PersistentVolumeClaim, len(pvcs))
	secretMap := make(map[string]*corev1.Secret)
	custSecretByNSName := make(map[string]*corev1.Secret, len(secrets))
	custSecretByName := make(map[string]*corev1.Secret, len(secrets))
	for i := range pvs {
		pvMap[pvs[i].Name] = &pvs[i]
	}
	for i := range pvcs {
		pvcMap[pvcs[i].Spec.VolumeName] = &pvcs[i]
	}
	for i := range secrets {
		s := &secrets[i]
		if uid := getUniqueIdFromSecretName(s.Name); uid != "" {
			secretMap[uid] = s
		}
		custSecretByNSName[s.Namespace+"/"+s.Name] = s
		custSecretByName[s.Name] = s
	}

	globalConfigMu.Lock()
	defer globalConfigMu.Unlock()

	if err := config.LoadFromConfigMap(ctx, api.client); err != nil {
		pvLog.Error(err, "load config error")
		return []corev1.Pod{}, nil
	}

	needUpdatePods := make([]corev1.Pod, 0)
	for _, pod := range mountPods {
		po := pod
		uniqueId := po.Annotations[common.UniqueId]
		pv := pvMap[uniqueId]
		pvc := pvcMap[uniqueId]
		pvcSecret := secretMap[uniqueId]
		var custSecret *corev1.Secret
		if pv != nil && pv.Spec.CSI != nil && pv.Spec.CSI.NodePublishSecretRef != nil {
			ref := pv.Spec.CSI.NodePublishSecretRef
			if ref.Namespace != "" {
				custSecret = custSecretByNSName[ref.Namespace+"/"+ref.Name]
			}
			if custSecret == nil {
				custSecret = custSecretByName[ref.Name]
			}
		}
		node := nodeMap[po.Spec.NodeName]

		newSetting, err := config.RevertSettingWithNode(&po, pvc, pv, pvcSecret, custSecret, node)
		if err != nil {
			batchLog.Error(err, "revert setting for pod failed, skip", "pod", po.Name)
			continue
		}
		if err = safeReNew(newSetting, &po, pvc, pv, custSecret); err != nil {
			batchLog.Error(err, "renew setting for pod failed, skip", "pod", po.Name)
			continue
		}
		if newSetting.HashVal != po.Labels[common.PodJuiceHashLabelKey] {
			needUpdatePods = append(needUpdatePods, po)
		}
	}
	return needUpdatePods, nil
}

// getMountPodDiff computes the normalized diff between a single running mount
// pod and the target mount pod that would be created under the latest config.
func (api *API) getMountPodDiff() gin.HandlerFunc {
	return func(c *gin.Context) {
		rawPod, ok := podFromContext(c)
		if !ok {
			return
		}
		if rawPod.Labels[common.PodTypeKey] != common.PodTypeValue {
			c.String(400, "pod %s is not a mount pod", rawPod.Name)
			return
		}
		pod := rawPod.DeepCopy()
		uniqueId := pod.Annotations[common.UniqueId]
		if uniqueId == "" {
			uniqueId = pod.Labels[common.PodUniqueIdLabelKey]
		}

		var pv *corev1.PersistentVolume
		var pvc *corev1.PersistentVolumeClaim
		var pvcSecret *corev1.Secret
		var custSecret *corev1.Secret
		var node *corev1.Node

		if uniqueId != "" {
			var pvObj corev1.PersistentVolume
			if err := api.cachedReader.Get(c, types.NamespacedName{Name: uniqueId}, &pvObj); err == nil {
				pv = &pvObj
			} else if !k8serrors.IsNotFound(err) {
				batchLog.Error(err, "get pv for pod diff failed", "pod", pod.Name, "pv", uniqueId)
			}

			if pv != nil && pv.Spec.ClaimRef != nil && pv.Spec.ClaimRef.Name != "" {
				var pvcObj corev1.PersistentVolumeClaim
				if err := api.cachedReader.Get(c, types.NamespacedName{
					Namespace: pv.Spec.ClaimRef.Namespace,
					Name:      pv.Spec.ClaimRef.Name,
				}, &pvcObj); err == nil {
					pvc = &pvcObj
				} else if !k8serrors.IsNotFound(err) {
					batchLog.Error(err, "get pvc for pod diff failed", "pod", pod.Name, "pvc", pv.Spec.ClaimRef.Name)
				}
			}

			var secObj corev1.Secret
			secName := fmt.Sprintf("juicefs-%s-secret", uniqueId)
			if err := api.cachedReader.Get(c, types.NamespacedName{
				Namespace: pod.Namespace,
				Name:      secName,
			}, &secObj); err == nil {
				pvcSecret = &secObj
			} else if !k8serrors.IsNotFound(err) {
				batchLog.Error(err, "get mount secret for pod diff failed", "pod", pod.Name, "secret", secName)
			}

			if pv != nil && pv.Spec.CSI != nil && pv.Spec.CSI.NodePublishSecretRef != nil {
				ref := pv.Spec.CSI.NodePublishSecretRef
				refNS := ref.Namespace
				if refNS == "" {
					refNS = pod.Namespace
				}
				var custObj corev1.Secret
				if err := api.cachedReader.Get(c, types.NamespacedName{
					Namespace: refNS,
					Name:      ref.Name,
				}, &custObj); err == nil {
					custSecret = &custObj
				} else if !k8serrors.IsNotFound(err) {
					batchLog.Error(err, "get customer secret for pod diff failed", "pod", pod.Name, "secret", refNS+"/"+ref.Name)
				}
			}
		}

		if pod.Spec.NodeName != "" {
			if n, err := api.client.GetNodeByCache(c, pod.Spec.NodeName); err == nil {
				node = n
			} else if !k8serrors.IsNotFound(err) {
				batchLog.Error(err, "get node for pod diff failed", "pod", pod.Name, "node", pod.Spec.NodeName)
			}
		}

		globalConfigMu.Lock()
		if err := config.LoadFromConfigMap(c, api.client); err != nil && !k8serrors.IsNotFound(err) {
			globalConfigMu.Unlock()
			c.String(500, "load config error: %v", err)
			return
		}

		var oldSetting *config.JfsSetting
		if pvcSecret != nil {
			if s, err := config.RevertSettingWithNode(pod, pvc, pv, pvcSecret, custSecret, node); err == nil {
				oldSetting = s
			}
		}

		newSetting, err := config.RevertSettingWithNode(pod, pvc, pv, pvcSecret, custSecret, node)
		if err != nil {
			globalConfigMu.Unlock()
			c.String(500, "revert setting for pod %s failed: %v", pod.Name, err)
			return
		}
		if err := safeReNew(newSetting, pod, pvc, pv, custSecret); err != nil {
			globalConfigMu.Unlock()
			c.String(500, "renew setting for pod %s failed: %v", pod.Name, err)
			return
		}
		needUpgrade := newSetting.HashVal != pod.Labels[common.PodJuiceHashLabelKey]

		// Preserve subPath for targetPod command generation when PV specifies one.
		if newSetting.MountShareMode == "" && newSetting.SubPath == "" && pv != nil && pv.Spec.CSI != nil {
			if sp := pv.Spec.CSI.VolumeAttributes["subPath"]; sp != "" {
				newSetting.SubPath = sp
			}
		}
		targetPod, err := safeNewMountPod(newSetting)
		globalConfigMu.Unlock()
		if err != nil {
			c.String(500, "build target mount pod for %s failed: %v", pod.Name, err)
			return
		}

		resp := buildMountPodDiff(pod, targetPod, oldSetting, newSetting, needUpgrade)
		c.JSON(200, resp)
	}
}

// used in kubectl plugin
func GenPodDiffs(mountPods []corev1.Pod, shouldDiff bool, pvs []corev1.PersistentVolume, pvcs []corev1.PersistentVolumeClaim, secrets []corev1.Secret, nodeMap map[string]*corev1.Node) ([]corev1.Pod, []PodDiff, error) {
	pvMap := make(map[string]*corev1.PersistentVolume)
	pvcMap := make(map[string]*corev1.PersistentVolumeClaim)
	secretMap := make(map[string]*corev1.Secret)
	custSecretByNSName := make(map[string]*corev1.Secret)
	custSecretByName := make(map[string]*corev1.Secret)
	for i := range pvs {
		pvMap[pvs[i].Name] = &pvs[i]
	}
	for i := range pvcs {
		pvcMap[pvcs[i].Spec.VolumeName] = &pvcs[i]
	}
	for i := range secrets {
		s := &secrets[i]
		uniqueId := getUniqueIdFromSecretName(s.Name)
		if uniqueId != "" {
			secretMap[uniqueId] = s
		}
		custSecretByNSName[s.Namespace+"/"+s.Name] = s
		custSecretByName[s.Name] = s
	}

	var needUpdatePods []corev1.Pod
	var podDiffs []PodDiff
	for _, pod := range mountPods {
		po := pod
		uniqueId := po.Annotations[common.UniqueId]
		pv := pvMap[uniqueId]
		pvc := pvcMap[uniqueId]
		pvcSecret := secretMap[uniqueId]
		var custSecret *corev1.Secret
		if pv != nil && pv.Spec.CSI != nil && pv.Spec.CSI.NodePublishSecretRef != nil {
			ref := pv.Spec.CSI.NodePublishSecretRef
			if ref.Namespace != "" {
				custSecret = custSecretByNSName[ref.Namespace+"/"+ref.Name]
			}
			if custSecret == nil {
				custSecret = custSecretByName[ref.Name]
			}
		}
		node := nodeMap[po.Spec.NodeName]

		newSetting, err := config.RevertSettingWithNode(&po, pvc, pv, pvcSecret, custSecret, node)
		if err != nil {
			batchLog.Error(err, "revert setting for pod failed, skip", "pod", po.Name)
			continue
		}
		if err = safeReNew(newSetting, &po, pvc, pv, custSecret); err != nil {
			batchLog.Error(err, "renew setting for pod failed, skip", "pod", po.Name)
			continue
		}
		diff := newSetting.HashVal != po.Labels[common.PodJuiceHashLabelKey]
		if !diff && shouldDiff {
			// no diff config and should diff, skip
			continue
		}

		oldSetting, err := config.RevertSettingWithNode(&po, pvc, pv, pvcSecret, custSecret, node)
		if err != nil {
			batchLog.Error(err, "revert old setting for pod failed, skip", "pod", po.Name)
			continue
		}
		secretOutdated := pvcSecret == nil ||
			config.GenHashOfSetting(batchLog, *oldSetting) != po.Labels[common.PodJuiceHashLabelKey]
		if secretOutdated {
			syncOldSettingFromMountPod(oldSetting, newSetting, &po)
		}

		newSetting = newSetting.Safe(oldSetting)
		oldSetting = oldSetting.Safe(nil)
		normalizeSettingForDiff(oldSetting)
		normalizeSettingForDiff(newSetting)

		needUpdatePods = append(needUpdatePods, po)
		pd := PodDiff{
			Pod:        po,
			OldSetting: oldSetting,
			NewSetting: newSetting,
		}
		podDiffs = append(podDiffs, pd)
	}
	return needUpdatePods, podDiffs, nil
}

func GenUpgradeJobName() string {
	return fmt.Sprintf("jfs-upgrade-job-%s", util.RandStringRunes(6))
}

func GenUpgradeConfig(jobName string) string {
	return fmt.Sprintf("%s-config", jobName)
}

func (api *API) getUpgradeJobStatus(ctx context.Context, job *batchv1.Job, conf *config.BatchConfig) (config.UpgradeStatus, string, error) {
	for _, condition := range job.Status.Conditions {
		if condition.Status == corev1.ConditionTrue &&
			(condition.Type == batchv1.JobFailed || condition.Type == batchv1.JobFailureTarget) {
			return config.Fail, strings.Trim(condition.Reason+": "+condition.Message, ": "), nil
		}
	}
	if conf != nil && conf.Status != "" {
		return conf.Status, "", nil
	}

	pod, err := api.getPodOfUpgradeJob(ctx, job)
	if err != nil {
		return "", "", err
	}
	if pod == nil {
		return config.Pending, "Waiting for upgrade pod to be created", nil
	}
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionFalse {
			return config.Pending, strings.Trim(condition.Reason+": "+condition.Message, ": "), nil
		}
	}
	for _, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for _, status := range statuses {
			if waiting := status.State.Waiting; waiting != nil {
				return config.Pending, strings.Trim(waiting.Reason+": "+waiting.Message, ": "), nil
			}
		}
	}
	if pod.Status.Reason != "" || pod.Status.Message != "" {
		return config.Pending, strings.Trim(pod.Status.Reason+": "+pod.Status.Message, ": "), nil
	}
	return config.Pending, "Waiting for upgrade process to start", nil
}

func (api *API) getPodOfUpgradeJob(c context.Context, job *batchv1.Job) (*corev1.Pod, error) {
	if job == nil {
		return nil, nil
	}
	s, _ := metav1.LabelSelectorAsSelector(&metav1.LabelSelector{
		MatchLabels: map[string]string{
			common.PodTypeKey:        common.JobTypeValue,
			common.JfsJobKind:        common.KindOfUpgrade,
			common.JfsUpgradeJobName: job.Name,
		},
	})
	podList, err := api.client.CoreV1().Pods(job.Namespace).List(c, metav1.ListOptions{LabelSelector: s.String()})
	if err != nil {
		return nil, err
	}
	if len(podList.Items) != 0 {
		return &podList.Items[0], nil
	}
	return nil, nil
}

func CanDoAction(status config.UpgradeStatus, action string) bool {
	switch action {
	case "stop":
		return status == config.Running || status == config.Pause
	case "resume":
		return status == config.Pause
	case "pause":
		return status == config.Running
	case "delete":
		return status == config.Pending || status == config.Fail || status == config.Success || status == config.Stop || status == config.Pause
	}
	return false
}

func (api *API) doActionInUpgradeJob(ctx context.Context, pod *corev1.Pod, action string) error {
	sig := "-SIGUSR1"
	if action == "stop" {
		sig = "-SIGTERM"
	}
	req := api.client.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(pod.Name).
		Namespace(pod.Namespace).
		SubResource("exec")
	req.VersionedParams(&corev1.PodExecOptions{
		Command:   []string{"kill", sig, "1"},
		Container: "juicefs-upgrade",
		Stdin:     false,
		Stdout:    true,
		Stderr:    true,
		TTY:       false,
	}, scheme.ParameterCodec)
	exec, err := remotecommand.NewSPDYExecutor(api.kubeconfig, "POST", req.URL())
	if err != nil {
		return err
	}
	var sout, serr bytes.Buffer
	err = exec.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdin:  nil,
		Stdout: &sout,
		Stderr: &serr,
		Tty:    false,
	})
	if err != nil {
		batchLog.Info("kill -SIGUSR1", "pod", pod.Name, "stdout", strings.TrimSpace(sout.String()), "stderr", strings.TrimSpace(serr.String()), "error", err)
		return err
	}

	return err
}
