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
	"testing"
	"time"

	juicefsiov1 "github.com/juicedata/juicefs-operator/api/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kfake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/juicedata/juicefs-csi-driver/pkg/dashboard/services/pods"
	"github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
)

func TestImageVersion(t *testing.T) {
	cases := map[string]string{
		"juicedata/juicefs-csi-driver:v0.34.0":           "v0.34.0",
		"registry:5000/juicedata/mount:ce-v1.3.0":        "ce-v1.3.0",
		"registry:5000/juicedata/mount":                  "latest",
		"juicedata/mount:ee-5.2.1@sha256:abcdef":         "ee-5.2.1",
		"juicedata/juicefs-csi-driver@sha256:abcdef0123": "latest",
	}
	for in, want := range cases {
		if got := imageVersion(in); got != want {
			t.Errorf("imageVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

// appPodService returns a fixed set of app pods; the filtering rules are
// covered by the pod service tests.
type appPodService struct {
	pods.PodService
	apps []corev1.Pod
}

func (s *appPodService) ListAllAppPods(context.Context) ([]corev1.Pod, error) {
	return s.apps, nil
}

func overviewPod(ns, name, node, image string, lbls map[string]string, ready bool, mut ...func(*corev1.Pod)) *corev1.Pod {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: lbls, CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour))},
		Spec:       corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "jfs-mount", Image: image}}},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: status}},
		},
	}
	for _, m := range mut {
		m(p)
	}
	return p
}

func TestBuildOverview(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := storagev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := juicefsiov1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	sys := "kube-system"
	mountLabels := map[string]string{"app.kubernetes.io/name": "juicefs-mount"}
	nodeLabels := map[string]string{"app": "juicefs-csi-node"}
	readyNode := func(name string, ready bool) *corev1.Node {
		s := corev1.ConditionTrue
		if !ready {
			s = corev1.ConditionFalse
		}
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: s}}}}
	}
	sc := "juicefs-sc"
	// app pods as the pod service returns them: labelled, sidecar, and one
	// stuck mounting a JuiceFS PVC
	apps := []corev1.Pod{
		*overviewPod("default", "app-1", "n1", "nginx", map[string]string{"juicefs-uniqueid": "pv-1"}, true),
		*overviewPod("default", "app-sidecar", "n2", "nginx", map[string]string{"done.sidecar.juicefs.com/inject": "true"}, true),
		*overviewPod("default", "app-stuck", "n1", "nginx", nil, false, func(p *corev1.Pod) {
			p.Status.Phase = corev1.PodPending
			p.Spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "bound"}}}}
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{
				Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}}}
		}),
	}
	objs := []client.Object{
		readyNode("n1", true), readyNode("n2", true), readyNode("n3", false),
		overviewPod(sys, "ctrl-0", "n1", "juicedata/juicefs-csi-driver:v0.34.0", map[string]string{"app": "juicefs-csi-controller"}, true),
		overviewPod(sys, "csi-node-a", "n1", "juicedata/juicefs-csi-driver:v0.34.0", nodeLabels, true),
		overviewPod(sys, "csi-node-b", "n2", "juicedata/juicefs-csi-driver:v0.33.0", nodeLabels, true),
		// n3 has mount pods but no CSI node and is not ready
		overviewPod(sys, "mp-1", "n1", "juicedata/mount:ce-v1.3.0", mountLabels, true),
		overviewPod(sys, "mp-2", "n1", "juicedata/mount:ce-v1.3.0", mountLabels, true, func(p *corev1.Pod) {
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "jfs-mount", RestartCount: 5}}
		}),
		overviewPod(sys, "mp-3", "n3", "juicedata/mount:ce-v1.2.0", mountLabels, false, func(p *corev1.Pod) {
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "jfs-mount", State: corev1.ContainerState{
				Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: "back-off"}}}}
		}),
		overviewPod(sys, "mp-4", "", "juicedata/mount:ce-v1.3.0", mountLabels, false, func(p *corev1.Pod) {
			p.Status.Phase = corev1.PodPending
		}),
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: sc}, Provisioner: "csi.juicefs.com"},
		&corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-1"},
			Spec:   corev1.PersistentVolumeSpec{PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: "csi.juicefs.com"}}},
			Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeBound}},
		&corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-2"},
			Spec:   corev1.PersistentVolumeSpec{PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: "csi.juicefs.com"}}},
			Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeReleased}},
		&corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "other"},
			Spec: corev1.PersistentVolumeSpec{PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: "ebs.csi.aws.com"}}}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "bound"},
			Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "pv-1"}, Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "pending", CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour))},
			Spec: corev1.PersistentVolumeClaimSpec{StorageClassName: &sc}, Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimPending}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "not-juicefs"},
			Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound}},
		&juicefsiov1.CacheGroup{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "cg"},
			Status: juicefsiov1.CacheGroupStatus{Phase: juicefsiov1.CacheGroupPhaseProgressing}},
	}
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	api := &API{sysNamespace: sys, cachedReader: reader, podSvc: &appPodService{apps: apps},
		client: &k8sclient.K8sClient{Interface: kfake.NewSimpleClientset()}}

	r := api.buildOverview(context.Background(), time.Now())

	if len(r.Errors) != 0 {
		t.Fatalf("unexpected errors: %v", r.Errors)
	}
	comps := map[string]ComponentStatus{}
	for _, c := range r.Components {
		comps[c.Name] = c
	}
	if c := comps["node"]; c.Total != 2 || c.Ready != 2 || len(c.Images) != 2 {
		t.Errorf("node component = %+v", c)
	}
	if c := comps["operator"]; c.Installed {
		t.Errorf("operator should not be detected: %+v", c)
	}
	mp := r.MountPods
	if mp.Total != 4 || mp.Running != 2 || mp.NotReady != 1 || mp.Pending != 1 || mp.Restarted != 1 || mp.Nodes != 2 {
		t.Errorf("mount pods = %+v", mp)
	}
	if r.Nodes != (NodeSummary{Total: 3, Ready: 2, WithCSI: 2, WithMounts: 2}) {
		t.Errorf("nodes = %+v", r.Nodes)
	}
	if r.PVs.Total != 2 || r.PVs.ByPhase["Released"] != 1 {
		t.Errorf("pvs = %+v", r.PVs)
	}
	if r.PVCs.Total != 2 || r.PVCs.ByPhase["Pending"] != 1 || r.StorageClasses != 1 {
		t.Errorf("pvcs = %+v, scs = %d", r.PVCs, r.StorageClasses)
	}
	if r.AppPods != (AppPodSummary{Total: 3, Ready: 2, Pending: 1, Sidecar: 1, MountStuck: 1}) {
		t.Errorf("app pods = %+v", r.AppPods)
	}
	if !r.CacheGroups.Installed || r.CacheGroups.Total != 1 {
		t.Errorf("cache groups = %+v", r.CacheGroups)
	}

	reasons := map[string]string{}
	for _, i := range r.Issues {
		reasons[i.Kind+"/"+i.Name+"/"+i.Reason] = i.Level
	}
	want := map[string]string{
		"Component/node/VersionSkew":            IssueWarning,
		"Pod/mp-2/FrequentRestarts":             IssueWarning,
		"Pod/mp-3/NotReady":                     IssueCritical,
		"Pod/mp-4/Pending":                      IssueCritical,
		"Node/n3/NodeNotReady":                  IssueCritical,
		"Node/n3/CSINodeMissing":                IssueCritical,
		"PersistentVolume/pv-2/Released":        IssueWarning,
		"PersistentVolumeClaim/pending/Pending": IssueWarning,
		"AppPod/app-stuck/MountStuck":           IssueWarning,
		"CacheGroup/cg/NotReady":                IssueWarning,
	}
	for k, lvl := range want {
		if reasons[k] != lvl {
			t.Errorf("issue %s: got level %q, want %q (all: %v)", k, reasons[k], lvl, reasons)
		}
	}
	if len(r.Issues) != len(want) || r.IssueTotal != len(want) {
		t.Errorf("got %d issues, want %d: %v", len(r.Issues), len(want), reasons)
	}
	if r.Issues[0].Level != IssueCritical {
		t.Errorf("critical issues should be sorted first")
	}
}

func TestBuildOverviewMissingCSI(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := storagev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	// CSI runs in juicefs-system but the dashboard looks in kube-system
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		overviewPod("juicefs-system", "csi-node-a", "n1", "juicedata/juicefs-csi-driver:v0.34.0", map[string]string{"app": "juicefs-csi-node"}, true),
	).Build()
	api := &API{sysNamespace: "kube-system", cachedReader: reader, podSvc: &appPodService{},
		client: &k8sclient.K8sClient{Interface: kfake.NewSimpleClientset()}}

	r := api.buildOverview(context.Background(), time.Now())

	missing := map[string]bool{}
	for _, i := range r.Issues {
		if i.Reason == "ComponentMissing" {
			if i.Level != IssueCritical || i.Namespace != "kube-system" {
				t.Errorf("unexpected issue %+v", i)
			}
			missing[i.Name] = true
		}
	}
	if !missing["controller"] || !missing["node"] || len(missing) != 2 {
		t.Errorf("missing components = %v, want controller and node", missing)
	}
}

// ctxReader fails reads on a cancelled context, as the real client does; the
// fake client ignores the context.
type ctxReader struct{ client.Client }

func (r ctxReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.Client.List(ctx, list, opts...)
}

func TestOverviewCache(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, storagev1.AddToScheme, juicefsiov1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	reader := ctxReader{fake.NewClientBuilder().WithScheme(scheme).Build()}
	api := &API{sysNamespace: "kube-system", cachedReader: reader, podSvc: &appPodService{},
		client: &k8sclient.K8sClient{Interface: kfake.NewSimpleClientset()}}

	first := api.cachedOverview(context.Background())
	if second := api.cachedOverview(context.Background()); second != first {
		t.Fatal("expected the cached result within the TTL")
	}
	// a cancelled request must not break the shared build
	api.overview.at = time.Now().Add(-2 * overviewCacheTTL)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	third := api.cachedOverview(ctx)
	if third == first {
		t.Fatal("expected a rebuild after the TTL")
	}
	if len(third.Errors) != 0 {
		t.Fatalf("build used the cancelled request context: %v", third.Errors)
	}
}
