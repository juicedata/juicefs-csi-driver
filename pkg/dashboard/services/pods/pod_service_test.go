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

package pods

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
)

// paginatedPodClient simulates kube-apiserver List pagination, namespace
// filtering, label selectors, and metadata.name field selector for tests.
type paginatedPodClient struct {
	client.Client
	pods []corev1.Pod
}

func (c *paginatedPodClient) Get(_ context.Context, key types.NamespacedName, obj client.Object, _ ...client.GetOption) error {
	for i := range c.pods {
		if c.pods[i].Namespace == key.Namespace && c.pods[i].Name == key.Name {
			p := obj.(*corev1.Pod)
			*p = *c.pods[i].DeepCopy()
			return nil
		}
	}
	return apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, key.Name)
}

func (c *paginatedPodClient) List(_ context.Context, list client.ObjectList, opts ...client.ListOption) error {
	lo := &client.ListOptions{}
	for _, o := range opts {
		o.ApplyToList(lo)
	}
	var matched []corev1.Pod
	for _, p := range c.pods {
		if lo.Namespace != "" && p.Namespace != lo.Namespace {
			continue
		}
		if lo.LabelSelector != nil && !lo.LabelSelector.Matches(labels.Set(p.Labels)) {
			continue
		}
		if lo.FieldSelector != nil {
			if nameVal, ok := lo.FieldSelector.RequiresExactMatch("metadata.name"); ok && p.Name != nameVal {
				continue
			}
		}
		matched = append(matched, *p.DeepCopy())
	}

	start := 0
	if lo.Continue != "" {
		offset, err := strconv.Atoi(lo.Continue)
		if err != nil {
			return fmt.Errorf("invalid continue token %q: %w", lo.Continue, err)
		}
		start = offset
	}
	if start > len(matched) {
		start = len(matched)
	}
	end := len(matched)
	nextContinue := ""
	if lo.Limit > 0 && start+int(lo.Limit) < len(matched) {
		end = start + int(lo.Limit)
		nextContinue = strconv.Itoa(end)
	}

	pl := list.(*corev1.PodList)
	pl.Items = matched[start:end]
	pl.Continue = nextContinue
	return nil
}

func newGinContext(query url.Values) *gin.Context {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/syspods?"+query.Encode(), nil)
	return c
}

func makePod(ns, name string, lbls map[string]string) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns,
			Name:      name,
			Labels:    lbls,
		},
	}
}

func TestListSysPodsNameFilterRespectsTypeAndNamespace(t *testing.T) {
	cli := &paginatedPodClient{
		pods: []corev1.Pod{
			makePod("kube-system", "mount-1", map[string]string{common.PodTypeKey: common.PodTypeValue}),
			makePod("kube-system", "csi-1", map[string]string{common.PodTypeKey: "juicefs-csi-driver"}),
			makePod("op-ns", "operator-1", map[string]string{common.PodTypeKey: "juicefs-operator"}),
			makePod("sync-ns", "sync-1", map[string]string{"app.kubernetes.io/managed-by": "juicefs-operator"}),
			makePod("default", "app-1", map[string]string{"app": "nginx"}),
		},
	}
	svc := &podService{client: cli, sysNamespace: "kube-system"}

	// CSI pod must not match under type=mount.
	res, err := svc.ListSysPods(newGinContext(url.Values{"name": {"csi-1"}, "type": {"mount"}}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Pods) != 0 {
		t.Fatalf("expected 0 pods for csi-1 under type=mount, got %d", len(res.Pods))
	}

	// Operator pod outside sysNamespace is found when namespace is provided.
	res, err = svc.ListSysPods(newGinContext(url.Values{"name": {"operator-1"}, "type": {"operator"}, "namespace": {"op-ns"}}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Pods) != 1 || res.Pods[0].Name != "operator-1" {
		t.Fatalf("expected operator-1, got %+v", res.Pods)
	}

	// Operator pod outside sysNamespace is also found cluster-wide without namespace param.
	res, err = svc.ListSysPods(newGinContext(url.Values{"name": {"sync-1"}, "type": {"operator"}}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Pods) != 1 || res.Pods[0].Namespace != "sync-ns" {
		t.Fatalf("expected sync-ns/sync-1, got %+v", res.Pods)
	}

	// All filter (type="") finds operator pod outside sysNamespace, but excludes unrelated app pod.
	res, err = svc.ListSysPods(newGinContext(url.Values{"name": {"operator-1"}}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Pods) != 1 || res.Pods[0].Namespace != "op-ns" {
		t.Fatalf("expected op-ns/operator-1 under All, got %+v", res.Pods)
	}

	res, err = svc.ListSysPods(newGinContext(url.Values{"name": {"app-1"}}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Pods) != 0 {
		t.Fatalf("expected non-sys pod app-1 to be excluded, got %d", len(res.Pods))
	}
}

func TestListSysPodsAllIncludesOtherNamespacesAndPaginatesBothSelectors(t *testing.T) {
	cli := &paginatedPodClient{
		pods: []corev1.Pod{
			makePod("kube-system", "mount-1", map[string]string{common.PodTypeKey: common.PodTypeValue}),
			makePod("kube-system", "csi-1", map[string]string{common.PodTypeKey: "juicefs-csi-driver"}),
			makePod("op-ns", "operator-1", map[string]string{common.PodTypeKey: "juicefs-operator"}),
			// Matches both app.kubernetes.io/name and managed-by; must appear only once.
			makePod("cache-ns", "worker-1", map[string]string{
				common.PodTypeKey:              "juicefs-cache-group-worker",
				"app.kubernetes.io/managed-by": "juicefs-cache-group-operator",
			}),
			// Managed-by-only pods (beyond pageSize=2, so second selector must paginate).
			makePod("sync-ns", "managed-1", map[string]string{"app.kubernetes.io/managed-by": "juicefs-operator"}),
			makePod("sync-ns", "managed-2", map[string]string{"app.kubernetes.io/managed-by": "juicefs-operator"}),
			makePod("sync-ns", "managed-3", map[string]string{"app.kubernetes.io/managed-by": "juicefs-cache-group-operator"}),
		},
	}
	svc := &podService{client: cli, sysNamespace: "kube-system"}

	collectAll := func(typeFilter string, pageSize int) []string {
		var got []string
		cont := ""
		for page := 0; page < 20; page++ {
			q := url.Values{"pageSize": {strconv.Itoa(pageSize)}}
			if typeFilter != "" {
				q.Set("type", typeFilter)
			}
			if cont != "" {
				q.Set("continue", cont)
			}
			res, err := svc.ListSysPods(newGinContext(q))
			if err != nil {
				t.Fatalf("type=%q page=%d error: %v", typeFilter, page, err)
			}
			if len(res.Pods) > pageSize {
				t.Fatalf("type=%q page=%d returned %d pods > pageSize=%d", typeFilter, page, len(res.Pods), pageSize)
			}
			for _, p := range res.Pods {
				got = append(got, p.Namespace+"/"+p.Name)
			}
			if res.Continue == "" {
				break
			}
			cont = res.Continue
		}
		return got
	}

	assertSet := func(label string, got, want []string) {
		t.Helper()
		sort.Strings(got)
		sort.Strings(want)
		if len(got) != len(want) {
			t.Fatalf("%s: got %v (%d), want %v (%d)", label, got, len(got), want, len(want))
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%s: got %v, want %v", label, got, want)
			}
		}
	}

	assertSet("all (pageSize=2)", collectAll("", 2), []string{
		"cache-ns/worker-1",
		"kube-system/csi-1",
		"kube-system/mount-1",
		"op-ns/operator-1",
		"sync-ns/managed-1",
		"sync-ns/managed-2",
		"sync-ns/managed-3",
	})

	assertSet("operator (pageSize=2)", collectAll("operator", 2), []string{
		"cache-ns/worker-1",
		"op-ns/operator-1",
		"sync-ns/managed-1",
		"sync-ns/managed-2",
		"sync-ns/managed-3",
	})

	// Also verify odd pageSize=3 where selector 0 ends mid-page and spills into selector 1.
	assertSet("all (pageSize=3)", collectAll("", 3), []string{
		"cache-ns/worker-1",
		"kube-system/csi-1",
		"kube-system/mount-1",
		"op-ns/operator-1",
		"sync-ns/managed-1",
		"sync-ns/managed-2",
		"sync-ns/managed-3",
	})
}
