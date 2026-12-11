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

package dashboard

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	juicefsiov1 "github.com/juicedata/juicefs-operator/api/v1"
	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/driver"
)

const (
	overviewPendingThreshold     = 5 * time.Minute
	overviewTerminatingThreshold = 10 * time.Minute
	overviewRestartThreshold     = 3
	overviewEventWindow          = time.Hour
	overviewMaxEvents            = 20
	overviewMaxIssues            = 100
	overviewCacheTTL             = 10 * time.Second
	overviewBuildTimeout         = 30 * time.Second

	IssueCritical = "critical"
	IssueWarning  = "warning"
)

type ImageCount struct {
	Image   string `json:"image"`
	Version string `json:"version"`
	Count   int    `json:"count"`
}

type ComponentStatus struct {
	// controller / node / dashboard / operator / mountpod
	Name      string       `json:"name"`
	Namespace string       `json:"namespace,omitempty"`
	Installed bool         `json:"installed"`
	Total     int          `json:"total"`
	Ready     int          `json:"ready"`
	Images    []ImageCount `json:"images"`
}

type PhaseSummary struct {
	Total   int            `json:"total"`
	ByPhase map[string]int `json:"byPhase"`
}

type MountPodSummary struct {
	Total       int `json:"total"`
	Running     int `json:"running"`
	Pending     int `json:"pending"`
	NotReady    int `json:"notReady"`
	Failed      int `json:"failed"`
	Terminating int `json:"terminating"`
	Restarted   int `json:"restarted"`
	Nodes       int `json:"nodes"`
}

type AppPodSummary struct {
	Total    int `json:"total"`
	Ready    int `json:"ready"`
	Pending  int `json:"pending"`
	NotReady int `json:"notReady"`
	Sidecar  int `json:"sidecar"`
	// pods stuck in ContainerCreating, usually a failed JuiceFS mount
	MountStuck int `json:"mountStuck"`
}

type NodeSummary struct {
	Total      int `json:"total"`
	Ready      int `json:"ready"`
	WithCSI    int `json:"withCSI"`
	WithMounts int `json:"withMounts"`
}

type CRSummary struct {
	Installed bool           `json:"installed"`
	Total     int            `json:"total"`
	ByPhase   map[string]int `json:"byPhase"`
}

type OverviewIssue struct {
	Level     string `json:"level"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	Reason    string `json:"reason"`
	Message   string `json:"message,omitempty"`
}

type OverviewEvent struct {
	Namespace string      `json:"namespace"`
	Kind      string      `json:"kind"`
	Name      string      `json:"name"`
	Reason    string      `json:"reason"`
	Message   string      `json:"message"`
	Count     int32       `json:"count"`
	LastSeen  metav1.Time `json:"lastSeen"`
}

type OverviewResult struct {
	DashboardVersion driver.VersionInfo `json:"dashboardVersion"`
	SysNamespace     string             `json:"sysNamespace"`
	Components       []ComponentStatus  `json:"components"`
	Nodes            NodeSummary        `json:"nodes"`
	PVs              PhaseSummary       `json:"pvs"`
	PVCs             PhaseSummary       `json:"pvcs"`
	StorageClasses   int                `json:"storageClasses"`
	MountPods        MountPodSummary    `json:"mountPods"`
	AppPods          AppPodSummary      `json:"appPods"`
	CacheGroups      CRSummary          `json:"cacheGroups"`
	WarmUps          CRSummary          `json:"warmUps"`
	Syncs            CRSummary          `json:"syncs"`
	Issues           []OverviewIssue    `json:"issues"`
	IssueTotal       int                `json:"issueTotal"`
	Events           []OverviewEvent    `json:"events"`
	// non-fatal errors while collecting, e.g. missing RBAC for one resource
	Errors []string `json:"errors,omitempty"`
}

// overviewCache shares one overview result between all clients for
// overviewCacheTTL, and merges concurrent rebuilds into a single build, so
// the cost does not grow with the number of open browser tabs.
type overviewCache struct {
	mu     sync.Mutex
	result *OverviewResult
	at     time.Time
	group  singleflight.Group
}

func (api *API) getOverview() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.IndentedJSON(200, api.cachedOverview(c))
	}
}

func (api *API) cachedOverview(ctx context.Context) *OverviewResult {
	oc := &api.overview
	oc.mu.Lock()
	if oc.result != nil && time.Since(oc.at) < overviewCacheTTL {
		r := oc.result
		oc.mu.Unlock()
		return r
	}
	oc.mu.Unlock()

	v, _, _ := oc.group.Do("overview", func() (interface{}, error) {
		// detach from the request: other callers wait on this build, and one
		// client going away must not cancel it for them
		bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), overviewBuildTimeout)
		defer cancel()
		r := api.buildOverview(bctx, time.Now())
		oc.mu.Lock()
		oc.result, oc.at = r, time.Now()
		oc.mu.Unlock()
		return r, nil
	})
	// the result is shared between requests and must not be modified
	return v.(*OverviewResult)
}

// readOnly skips the deep copy the manager cache makes for every listed
// object. The overview only reads the objects, never modifies or keeps them,
// which is what makes this safe. Clients without a cache ignore it.
const readOnly = client.UnsafeDisableDeepCopy

type overviewBuilder struct {
	api    *API
	now    time.Time
	result *OverviewResult
}

func (b *overviewBuilder) addErr(what string, err error) {
	b.result.Errors = append(b.result.Errors, fmt.Sprintf("%s: %v", what, err))
}

func (b *overviewBuilder) addIssue(issue OverviewIssue) {
	b.result.IssueTotal++
	b.result.Issues = append(b.result.Issues, issue)
}

func (api *API) buildOverview(ctx context.Context, now time.Time) *OverviewResult {
	b := &overviewBuilder{api: api, now: now, result: &OverviewResult{
		DashboardVersion: driver.GetVersion(),
		SysNamespace:     api.sysNamespace,
		Components:       []ComponentStatus{},
		Issues:           []OverviewIssue{},
		Events:           []OverviewEvent{},
	}}

	csiNodeNames := b.collectComponents(ctx)
	mountNodes := b.collectMountPods(ctx)
	b.collectNodes(ctx, csiNodeNames, mountNodes)
	b.collectStorage(ctx)
	b.collectAppPods(ctx)
	b.collectCRs(ctx)
	b.collectEvents(ctx)

	// critical first, then by kind/name, and cap the list
	sort.SliceStable(b.result.Issues, func(i, j int) bool {
		a, c := b.result.Issues[i], b.result.Issues[j]
		if a.Level != c.Level {
			return a.Level == IssueCritical
		}
		if a.Kind != c.Kind {
			return a.Kind < c.Kind
		}
		return a.Name < c.Name
	})
	if len(b.result.Issues) > overviewMaxIssues {
		b.result.Issues = b.result.Issues[:overviewMaxIssues]
	}
	return b.result
}

// collectComponents reports CSI controller/node/dashboard and the operator.
// It returns the set of node names that run a CSI node pod.
func (b *overviewBuilder) collectComponents(ctx context.Context) map[string]bool {
	csiNodeNames := map[string]bool{}
	type comp struct {
		name     string
		appName  string
		ns       string
		selector labels.Selector
		marker   string
	}
	sel := func(k, v string) labels.Selector { return labels.SelectorFromSet(labels.Set{k: v}) }
	comps := []comp{
		{"controller", "juicefs-csi-controller", b.api.sysNamespace, sel("app", "juicefs-csi-controller"), "juicefs-csi-driver"},
		{"node", common.CSINodeLabelValue, b.api.sysNamespace, sel("app", common.CSINodeLabelValue), "juicefs-csi-driver"},
		{"dashboard", "juicefs-csi-dashboard", b.api.sysNamespace, sel("app", "juicefs-csi-dashboard"), "juicefs-csi-dashboard"},
		// the operator can live in any namespace
		{"operator", "juicefs-operator", "", sel(common.PodTypeKey, "juicefs-operator"), "juicefs-operator"},
	}
	for _, cp := range comps {
		pods := corev1.PodList{}
		if err := b.api.cachedReader.List(ctx, &pods, &client.ListOptions{Namespace: cp.ns, LabelSelector: cp.selector}, readOnly); err != nil {
			b.addErr("list "+cp.name+" pods", err)
			continue
		}
		status := ComponentStatus{Name: cp.name, Namespace: cp.ns, Images: []ImageCount{}}
		images := map[string]int{}
		for i := range pods.Items {
			pod := &pods.Items[i]
			status.Total++
			if status.Namespace == "" {
				status.Namespace = pod.Namespace
			}
			if cp.name == "node" && pod.Spec.NodeName != "" {
				csiNodeNames[pod.Spec.NodeName] = true
			}
			images[mainImage(pod, cp.marker)]++
			if podReady(pod) {
				status.Ready++
				continue
			}
			level := IssueCritical
			if cp.name == "dashboard" {
				level = IssueWarning
			}
			b.addIssue(OverviewIssue{
				Level: level, Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name,
				Reason:  "ComponentNotReady",
				Message: fmt.Sprintf("%s pod is not ready: %s", cp.name, podStateReason(pod)),
			})
		}
		status.Installed = status.Total > 0
		if !status.Installed && (cp.name == "controller" || cp.name == "node") {
			b.addIssue(OverviewIssue{
				Level: IssueCritical, Kind: "Component", Namespace: cp.ns, Name: cp.appName,
				Reason:  "ComponentMissing",
				Message: fmt.Sprintf("no %s pods found in namespace %q; if CSI is installed elsewhere, set SYS_NAMESPACE on the dashboard", cp.appName, cp.ns),
			})
		}
		status.Images = sortImageCounts(images)
		if len(status.Images) > 1 {
			b.addIssue(OverviewIssue{
				Level: IssueWarning, Kind: "Component", Namespace: status.Namespace, Name: cp.appName,
				Reason:  "VersionSkew",
				Message: fmt.Sprintf("%d different images are running", len(status.Images)),
			})
		}
		b.result.Components = append(b.result.Components, status)
	}
	return csiNodeNames
}

func (b *overviewBuilder) collectMountPods(ctx context.Context) map[string]int {
	pods := corev1.PodList{}
	byNode := map[string]int{}
	if err := b.api.cachedReader.List(ctx, &pods, &client.ListOptions{
		LabelSelector: labels.SelectorFromSet(labels.Set{common.PodTypeKey: common.PodTypeValue}),
	}, readOnly); err != nil {
		b.addErr("list mount pods", err)
		return byNode
	}
	s := &b.result.MountPods
	images := map[string]int{}
	mountNS := ""
	multiNS := false
	for i := range pods.Items {
		pod := &pods.Items[i]
		s.Total++
		if pod.Namespace != "" {
			if mountNS == "" {
				mountNS = pod.Namespace
			} else if mountNS != pod.Namespace {
				multiNS = true
			}
		}
		if img := mainImage(pod, ""); img != "" {
			images[img]++
		}
		if pod.Spec.NodeName != "" {
			byNode[pod.Spec.NodeName]++
		}
		if maxRestarts(pod) >= overviewRestartThreshold {
			s.Restarted++
		}
		issue := OverviewIssue{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name}
		switch {
		case pod.DeletionTimestamp != nil:
			s.Terminating++
			if b.now.Sub(pod.DeletionTimestamp.Time) > overviewTerminatingThreshold {
				issue.Level, issue.Reason = IssueWarning, "StuckTerminating"
				issue.Message = fmt.Sprintf("terminating since %s", pod.DeletionTimestamp.Format(time.RFC3339))
				b.addIssue(issue)
			}
		case pod.Status.Phase == corev1.PodFailed:
			s.Failed++
			issue.Level, issue.Reason, issue.Message = IssueCritical, "Failed", podStateReason(pod)
			b.addIssue(issue)
		case pod.Status.Phase == corev1.PodPending || pod.Status.Phase == "":
			s.Pending++
			if b.now.Sub(pod.CreationTimestamp.Time) > overviewPendingThreshold {
				issue.Level, issue.Reason, issue.Message = IssueCritical, "Pending", podStateReason(pod)
				b.addIssue(issue)
			}
		case podReady(pod):
			s.Running++
			if r := maxRestarts(pod); r >= overviewRestartThreshold {
				issue.Level, issue.Reason = IssueWarning, "FrequentRestarts"
				issue.Message = fmt.Sprintf("restarted %d times", r)
				b.addIssue(issue)
			}
		default:
			s.NotReady++
			issue.Level, issue.Reason, issue.Message = IssueCritical, "NotReady", podStateReason(pod)
			b.addIssue(issue)
		}
	}
	s.Nodes = len(byNode)
	if multiNS {
		mountNS = ""
	}
	b.result.Components = append(b.result.Components, ComponentStatus{
		Name:      "mountpod",
		Namespace: mountNS,
		Installed: s.Total > 0,
		Total:     s.Total,
		Ready:     s.Running,
		Images:    sortImageCounts(images),
	})
	return byNode
}

func (b *overviewBuilder) collectNodes(ctx context.Context, csiNodes map[string]bool, mountNodes map[string]int) {
	nodes := corev1.NodeList{}
	if err := b.api.cachedReader.List(ctx, &nodes, readOnly); err != nil {
		b.addErr("list nodes", err)
		return
	}
	s := &b.result.Nodes
	for i := range nodes.Items {
		node := &nodes.Items[i]
		s.Total++
		ready := nodeReady(node)
		if ready {
			s.Ready++
		}
		if csiNodes[node.Name] {
			s.WithCSI++
		}
		if mountNodes[node.Name] > 0 {
			s.WithMounts++
			if !ready {
				b.addIssue(OverviewIssue{
					Level: IssueCritical, Kind: "Node", Name: node.Name, Reason: "NodeNotReady",
					Message: fmt.Sprintf("node is not ready but runs %d mount pods", mountNodes[node.Name]),
				})
			}
			if !csiNodes[node.Name] {
				b.addIssue(OverviewIssue{
					Level: IssueCritical, Kind: "Node", Name: node.Name, Reason: "CSINodeMissing",
					Message: fmt.Sprintf("node runs %d mount pods but no CSI node pod", mountNodes[node.Name]),
				})
			}
		}
	}
}

func (b *overviewBuilder) collectStorage(ctx context.Context) {
	pvs := corev1.PersistentVolumeList{}
	juicePVs := map[string]bool{}
	b.result.PVs.ByPhase = map[string]int{}
	b.result.PVCs.ByPhase = map[string]int{}
	if err := b.api.cachedReader.List(ctx, &pvs, readOnly); err != nil {
		b.addErr("list pvs", err)
	} else {
		for i := range pvs.Items {
			pv := &pvs.Items[i]
			if pv.Spec.CSI == nil || pv.Spec.CSI.Driver != config.DriverName {
				continue
			}
			juicePVs[pv.Name] = true
			b.result.PVs.Total++
			phase := string(pv.Status.Phase)
			b.result.PVs.ByPhase[phase]++
			if pv.Status.Phase == corev1.VolumeFailed || pv.Status.Phase == corev1.VolumeReleased {
				level := IssueWarning
				if pv.Status.Phase == corev1.VolumeFailed {
					level = IssueCritical
				}
				b.addIssue(OverviewIssue{
					Level: level, Kind: "PersistentVolume", Name: pv.Name, Reason: phase,
					Message: strings.TrimSpace(pv.Status.Message + " (reclaimPolicy: " + string(pv.Spec.PersistentVolumeReclaimPolicy) + ")"),
				})
			}
		}
	}

	juiceSCs := map[string]bool{}
	scs := &storagev1.StorageClassList{}
	if err := b.api.cachedReader.List(ctx, scs, readOnly); err != nil {
		b.addErr("list storageclasses", err)
	} else {
		for _, sc := range scs.Items {
			if sc.Provisioner == config.DriverName {
				juiceSCs[sc.Name] = true
			}
		}
		b.result.StorageClasses = len(juiceSCs)
	}

	pvcs := corev1.PersistentVolumeClaimList{}
	if err := b.api.cachedReader.List(ctx, &pvcs, readOnly); err != nil {
		b.addErr("list pvcs", err)
		return
	}
	for i := range pvcs.Items {
		pvc := &pvcs.Items[i]
		isJuice := juicePVs[pvc.Spec.VolumeName]
		if !isJuice && pvc.Spec.StorageClassName != nil {
			isJuice = juiceSCs[*pvc.Spec.StorageClassName]
		}
		if !isJuice {
			continue
		}
		b.result.PVCs.Total++
		phase := string(pvc.Status.Phase)
		if phase == "" {
			phase = string(corev1.ClaimPending)
		}
		b.result.PVCs.ByPhase[phase]++
		switch {
		case pvc.Status.Phase == corev1.ClaimLost:
			b.addIssue(OverviewIssue{Level: IssueCritical, Kind: "PersistentVolumeClaim", Namespace: pvc.Namespace, Name: pvc.Name, Reason: "Lost",
				Message: "bound PV " + pvc.Spec.VolumeName + " no longer exists"})
		case phase == string(corev1.ClaimPending) && b.now.Sub(pvc.CreationTimestamp.Time) > overviewPendingThreshold:
			b.addIssue(OverviewIssue{Level: IssueWarning, Kind: "PersistentVolumeClaim", Namespace: pvc.Namespace, Name: pvc.Name, Reason: "Pending",
				Message: "pending since " + pvc.CreationTimestamp.Format(time.RFC3339)})
		}
	}
}

// collectAppPods counts pods that use JuiceFS. The pod service applies the
// same rules as the app pod list; with the manager cache it reads from the app
// pod index instead of scanning every pod in the cluster.
func (b *overviewBuilder) collectAppPods(ctx context.Context) {
	pods, err := b.api.podSvc.ListAllAppPods(ctx)
	if err != nil {
		b.addErr("list app pods", err)
		return
	}
	s := &b.result.AppPods
	for i := range pods {
		pod := &pods[i]
		s.Total++
		if _, ok := pod.Labels[common.InjectSidecarDone]; ok {
			s.Sidecar++
		}
		switch {
		case podReady(pod):
			s.Ready++
		case pod.Status.Phase == corev1.PodPending || pod.Status.Phase == "":
			s.Pending++
			if containerCreating(pod) && b.now.Sub(pod.CreationTimestamp.Time) > overviewPendingThreshold {
				s.MountStuck++
				b.addIssue(OverviewIssue{
					Level: IssueWarning, Kind: "AppPod", Namespace: pod.Namespace, Name: pod.Name, Reason: "MountStuck",
					Message: "ContainerCreating since " + pod.CreationTimestamp.Format(time.RFC3339) + " on node " + pod.Spec.NodeName,
				})
			}
		case pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning:
			s.NotReady++
		}
	}
}

// containerCreating reports whether a scheduled pod still waits for its
// containers to be created, which is where a failing volume mount blocks.
func containerCreating(pod *corev1.Pod) bool {
	if pod.Spec.NodeName == "" {
		return false
	}
	if len(pod.Status.InitContainerStatuses) == 0 && len(pod.Status.ContainerStatuses) == 0 {
		return true
	}
	for _, cs := range pod.Status.InitContainerStatuses {
		if w := cs.State.Waiting; w != nil && w.Reason == "ContainerCreating" {
			return true
		}
		if cs.State.Running != nil {
			return false
		}
		if w := cs.State.Waiting; w != nil && w.Reason != "PodInitializing" {
			return false
		}
		if t := cs.State.Terminated; t != nil && t.ExitCode != 0 {
			return false
		}
	}
	for _, cs := range pod.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil && w.Reason == "ContainerCreating" {
			return true
		}
	}
	return false
}

func (b *overviewBuilder) collectCRs(ctx context.Context) {
	b.result.CacheGroups = CRSummary{ByPhase: map[string]int{}}
	b.result.WarmUps = CRSummary{ByPhase: map[string]int{}}
	b.result.Syncs = CRSummary{ByPhase: map[string]int{}}

	cgs := juicefsiov1.CacheGroupList{}
	if b.listCR(ctx, &cgs, &b.result.CacheGroups, "cachegroups") {
		for _, cg := range cgs.Items {
			phase := string(cg.Status.Phase)
			b.result.CacheGroups.ByPhase[phase]++
			if cg.Status.Phase != juicefsiov1.CacheGroupPhaseReady {
				b.addIssue(OverviewIssue{Level: IssueWarning, Kind: "CacheGroup", Namespace: cg.Namespace, Name: cg.Name, Reason: "NotReady",
					Message: fmt.Sprintf("phase %q, ready workers %s", phase, cg.Status.ReadyStr)})
			}
		}
		b.result.CacheGroups.Total = len(cgs.Items)
	}
	wus := juicefsiov1.WarmUpList{}
	if b.listCR(ctx, &wus, &b.result.WarmUps, "warmups") {
		for _, wu := range wus.Items {
			b.result.WarmUps.ByPhase[string(wu.Status.Phase)]++
			if wu.Status.Phase == juicefsiov1.WarmUpPhaseFailed {
				b.addIssue(OverviewIssue{Level: IssueWarning, Kind: "WarmUp", Namespace: wu.Namespace, Name: wu.Name, Reason: "Failed"})
			}
		}
		b.result.WarmUps.Total = len(wus.Items)
	}
	syncs := juicefsiov1.SyncList{}
	if b.listCR(ctx, &syncs, &b.result.Syncs, "syncs") {
		for _, s := range syncs.Items {
			b.result.Syncs.ByPhase[string(s.Status.Phase)]++
			if s.Status.Phase == juicefsiov1.SyncPhaseFailed {
				b.addIssue(OverviewIssue{Level: IssueWarning, Kind: "Sync", Namespace: s.Namespace, Name: s.Name, Reason: "Failed", Message: s.Status.Reason})
			}
		}
		b.result.Syncs.Total = len(syncs.Items)
	}
}

// listCR lists an operator CR. A missing CRD means the operator is not
// installed, which is not an error.
func (b *overviewBuilder) listCR(ctx context.Context, list client.ObjectList, s *CRSummary, what string) bool {
	if err := b.api.cachedReader.List(ctx, list, readOnly); err != nil {
		if !meta.IsNoMatchError(err) {
			b.addErr("list "+what, err)
		}
		return false
	}
	s.Installed = true
	return true
}

// collectEvents returns recent warning events in the CSI namespace. They are
// read from the API server directly to avoid caching all cluster events.
func (b *overviewBuilder) collectEvents(ctx context.Context) {
	events, err := b.api.client.CoreV1().Events(b.api.sysNamespace).List(ctx, metav1.ListOptions{
		FieldSelector: "type=" + corev1.EventTypeWarning,
		Limit:         500,
	})
	if err != nil {
		b.addErr("list events", err)
		return
	}
	for _, ev := range events.Items {
		last := ev.LastTimestamp
		if ev.Series != nil && !ev.Series.LastObservedTime.IsZero() && ev.Series.LastObservedTime.After(last.Time) {
			last = metav1.NewTime(ev.Series.LastObservedTime.Time)
		}
		if last.IsZero() {
			last = metav1.NewTime(ev.EventTime.Time)
		}
		if last.IsZero() {
			last = ev.CreationTimestamp
		}
		if b.now.Sub(last.Time) > overviewEventWindow {
			continue
		}
		count := ev.Count
		if ev.Series != nil && ev.Series.Count > count {
			count = ev.Series.Count
		}
		b.result.Events = append(b.result.Events, OverviewEvent{
			Namespace: ev.InvolvedObject.Namespace, Kind: ev.InvolvedObject.Kind, Name: ev.InvolvedObject.Name,
			Reason: ev.Reason, Message: ev.Message, Count: count, LastSeen: last,
		})
	}
	sort.Slice(b.result.Events, func(i, j int) bool {
		return b.result.Events[i].LastSeen.After(b.result.Events[j].LastSeen.Time)
	})
	if len(b.result.Events) > overviewMaxEvents {
		b.result.Events = b.result.Events[:overviewMaxEvents]
	}
}

// mainImage returns the image of the container that identifies the pod's
// version: the first one whose image contains marker, else the mount
// container, else the first container.
func mainImage(pod *corev1.Pod, marker string) string {
	for _, c := range pod.Spec.Containers {
		if marker != "" && strings.Contains(c.Image, marker) {
			return c.Image
		}
	}
	for _, c := range pod.Spec.Containers {
		if c.Name == common.MountContainerName {
			return c.Image
		}
	}
	if len(pod.Spec.Containers) > 0 {
		return pod.Spec.Containers[0].Image
	}
	return ""
}

// imageVersion returns the tag of an image reference, without digest.
func imageVersion(image string) string {
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	slash := strings.LastIndex(image, "/")
	if colon := strings.LastIndex(image, ":"); colon > slash {
		return image[colon+1:]
	}
	return "latest"
}

func sortImageCounts(m map[string]int) []ImageCount {
	out := make([]ImageCount, 0, len(m))
	for img, c := range m {
		out = append(out, ImageCount{Image: img, Version: imageVersion(img), Count: c})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Image < out[j].Image
	})
	return out
}

func podReady(pod *corev1.Pod) bool {
	if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func nodeReady(node *corev1.Node) bool {
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func maxRestarts(pod *corev1.Pod) int32 {
	var r int32
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.RestartCount > r {
			r = cs.RestartCount
		}
	}
	return r
}

// podStateReason gives a short human readable reason for a pod that is not
// healthy, e.g. "CrashLoopBackOff" or "Unschedulable: 0/3 nodes are available".
func podStateReason(pod *corev1.Pod) string {
	if pod.DeletionTimestamp != nil {
		return "Terminating"
	}
	for _, cs := range append(append([]corev1.ContainerStatus{}, pod.Status.InitContainerStatuses...), pod.Status.ContainerStatuses...) {
		if w := cs.State.Waiting; w != nil && w.Reason != "" && w.Reason != "ContainerCreating" && w.Reason != "PodInitializing" {
			return joinReason(w.Reason, w.Message)
		}
		if t := cs.State.Terminated; t != nil && t.ExitCode != 0 {
			return joinReason(t.Reason, fmt.Sprintf("container %s exited with code %d", cs.Name, t.ExitCode))
		}
	}
	for _, c := range pod.Status.Conditions {
		if c.Status != corev1.ConditionTrue && c.Reason != "" {
			return joinReason(c.Reason, c.Message)
		}
	}
	if pod.Status.Reason != "" {
		return joinReason(pod.Status.Reason, pod.Status.Message)
	}
	return string(pod.Status.Phase)
}

func joinReason(reason, msg string) string {
	const maxLen = 200
	if len(msg) > maxLen {
		msg = msg[:maxLen] + "…"
	}
	if msg == "" {
		return reason
	}
	if reason == "" {
		return msg
	}
	return reason + ": " + msg
}
