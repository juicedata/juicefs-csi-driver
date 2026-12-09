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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	juicefsiov1 "github.com/juicedata/juicefs-operator/api/v1"
	operatorcommon "github.com/juicedata/juicefs-operator/pkg/common"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestFilterSortAndPaginateCacheGroupWorkers(t *testing.T) {
	worker := func(name, node string, createdAt int64) corev1.Pod {
		return corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				CreationTimestamp: metav1.NewTime(time.Unix(createdAt, 0)),
			},
			Spec: corev1.PodSpec{NodeName: node},
		}
	}
	withConditions := func(pod corev1.Pod, ready, containersReady corev1.ConditionStatus) corev1.Pod {
		pod.Status.Conditions = []corev1.PodCondition{
			{Type: corev1.PodReady, Status: ready},
			{Type: corev1.ContainersReady, Status: containersReady},
		}
		return pod
	}
	readyWorkers := []corev1.Pod{
		withConditions(worker("worker-ready", "node-a", 10), corev1.ConditionTrue, corev1.ConditionTrue),
		withConditions(worker("worker-containers-not-ready", "node-b", 20), corev1.ConditionTrue, corev1.ConditionFalse),
		withConditions(worker("worker-pending", "node-c", 30), corev1.ConditionFalse, corev1.ConditionFalse),
		worker("worker-no-conditions", "node-d", 40),
	}
	workers := []corev1.Pod{
		worker("worker-c", "node-a", 30),
		worker("worker-a", "node-c", 10),
		worker("worker-b", "node-b", 20),
		worker("worker-d", "node-b", 20),
	}

	tests := []struct {
		name                   string
		workers                []corev1.Pod
		nameFilter, nodeFilter string
		sortBy, order          string
		unready                bool
		current, pageSize      uint64
		wantNames              []string
		wantTotal              int
	}{
		{name: "default time ascending", workers: workers, current: 1, pageSize: 10, wantNames: []string{"worker-a", "worker-b", "worker-d", "worker-c"}, wantTotal: 4},
		{name: "name ascending", workers: workers, sortBy: "name", order: "ascend", current: 1, pageSize: 10, wantNames: []string{"worker-a", "worker-b", "worker-c", "worker-d"}, wantTotal: 4},
		{name: "name descending", workers: workers, sortBy: "name", order: "descend", current: 1, pageSize: 10, wantNames: []string{"worker-d", "worker-c", "worker-b", "worker-a"}, wantTotal: 4},
		{name: "node ascending", workers: workers, sortBy: "node", order: "ascend", current: 1, pageSize: 10, wantNames: []string{"worker-c", "worker-b", "worker-d", "worker-a"}, wantTotal: 4},
		{name: "node descending", workers: workers, sortBy: "node", order: "descend", current: 1, pageSize: 10, wantNames: []string{"worker-a", "worker-b", "worker-d", "worker-c"}, wantTotal: 4},
		{name: "unknown sort falls back to time", workers: workers, sortBy: "unknown", order: "ascend", current: 1, pageSize: 10, wantNames: []string{"worker-a", "worker-b", "worker-d", "worker-c"}, wantTotal: 4},
		{name: "filters intersect", workers: workers, nameFilter: "worker-d", nodeFilter: "node-b", current: 1, pageSize: 10, wantNames: []string{"worker-d"}, wantTotal: 1},
		{name: "filters before pagination", workers: workers, nameFilter: "worker-c", current: 1, pageSize: 1, wantNames: []string{"worker-c"}, wantTotal: 1},
		{name: "filtered total", workers: workers, nodeFilter: "node-b", current: 1, pageSize: 1, wantNames: []string{"worker-b"}, wantTotal: 2},
		{name: "page beyond end preserves total", workers: workers, nodeFilter: "node-b", current: 3, pageSize: 1, wantNames: []string{}, wantTotal: 2},
		{name: "equal primary keys use name ascending tie breaker", workers: workers, sortBy: "time", order: "descend", current: 1, pageSize: 10, wantNames: []string{"worker-c", "worker-b", "worker-d", "worker-a"}, wantTotal: 4},
		{name: "unready filter keeps only unready pods", workers: readyWorkers, unready: true, current: 1, pageSize: 10, wantNames: []string{"worker-containers-not-ready", "worker-pending", "worker-no-conditions"}, wantTotal: 3},
		{name: "unready filter combines with node filter before pagination", workers: readyWorkers, unready: true, nodeFilter: "node-b", current: 1, pageSize: 10, wantNames: []string{"worker-containers-not-ready"}, wantTotal: 1},
		{name: "unready filter disabled keeps ready pods", workers: readyWorkers, current: 1, pageSize: 10, wantNames: []string{"worker-ready", "worker-containers-not-ready", "worker-pending", "worker-no-conditions"}, wantTotal: 4},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			items, total := filterSortAndPaginateCacheGroupWorkers(tt.workers, tt.nameFilter, tt.nodeFilter, tt.unready, tt.sortBy, tt.order, tt.current, tt.pageSize)
			if total != tt.wantTotal {
				t.Fatalf("total = %d, want %d", total, tt.wantTotal)
			}
			if len(items) != len(tt.wantNames) {
				t.Fatalf("len(items) = %d, want %d", len(items), len(tt.wantNames))
			}
			for i, want := range tt.wantNames {
				if items[i].Name != want {
					t.Errorf("items[%d].Name = %q, want %q", i, items[i].Name, want)
				}
			}
		})
	}
}

func TestBuildNodeLabelPatch(t *testing.T) {
	t.Run("add labels", func(t *testing.T) {
		patchBytes, err := buildNodeLabelPatch(map[string]string{"role": "cache"}, false)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]map[string]map[string]any
		if err := json.Unmarshal(patchBytes, &got); err != nil {
			t.Fatal(err)
		}
		if got["metadata"]["labels"]["role"] != "cache" {
			t.Fatalf("patch = %s, want role=cache", string(patchBytes))
		}
	})
	t.Run("remove labels", func(t *testing.T) {
		patchBytes, err := buildNodeLabelPatch(map[string]string{"role": "cache"}, true)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]map[string]map[string]any
		if err := json.Unmarshal(patchBytes, &got); err != nil {
			t.Fatal(err)
		}
		val, exists := got["metadata"]["labels"]["role"]
		if !exists || val != nil {
			t.Fatalf("patch = %s, want role=null", string(patchBytes))
		}
	})
}

func TestListCacheGroupWorkersOnlyListsRequestedNamespace(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := juicefsiov1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{
		operatorcommon.LabelCacheGroup: "shared",
		operatorcommon.LabelAppType:    operatorcommon.LabelWorkerValue,
	}
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&juicefsiov1.CacheGroup{ObjectMeta: metav1.ObjectMeta{Name: "shared", Namespace: "wanted"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "wanted-worker", Namespace: "wanted", Labels: labels}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "foreign-worker", Namespace: "foreign", Labels: labels}},
	).Build()

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/?current=1&pageSize=10", nil)
	c.Params = gin.Params{
		{Key: "namespace", Value: "wanted"},
		{Key: "name", Value: "shared"},
	}
	(&API{cachedReader: reader}).listCacheGroupWorkers()(c)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var response struct {
		Items []corev1.Pod `json:"items"`
		Total int          `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Total != 1 || len(response.Items) != 1 || response.Items[0].Name != "wanted-worker" {
		t.Fatalf("response = %#v, want only wanted-worker", response)
	}
}

type conflictOnceClient struct {
	client.Client
	conflictsLeft int
	updateCalls   int
}

func (c *conflictOnceClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	c.updateCalls++
	if c.conflictsLeft > 0 {
		c.conflictsLeft--
		return apierrors.NewConflict(
			schema.GroupResource{Group: juicefsiov1.GroupVersion.Group, Resource: "cachegroups"},
			obj.GetName(),
			fmt.Errorf("the object has been modified; please apply your changes to the latest version and try again"),
		)
	}
	return c.Client.Update(ctx, obj, opts...)
}

func newCacheGroupTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := juicefsiov1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func invokeUpdateCacheGroup(t *testing.T, api *API, namespace, name string, body juicefsiov1.CacheGroup) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPut, "/", bytes.NewReader(payload))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = gin.Params{
		{Key: "namespace", Value: namespace},
		{Key: "name", Value: name},
	}
	api.updateCacheGroup()(c)
	return w
}

func TestUpdateCacheGroupSucceedsWhenOnlyStatusChanged(t *testing.T) {
	scheme := newCacheGroupTestScheme(t)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "jfs-secret", Namespace: "default"}}
	serverCG := &juicefsiov1.CacheGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "train-data-cache",
			Namespace:       "default",
			ResourceVersion: "105",
			Generation:      3,
			Finalizers:      []string{"juicefs.io/finalizer"},
		},
		Spec: juicefsiov1.CacheGroupSpec{
			SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "jfs-secret"}},
			Worker: juicefsiov1.CacheGroupWorkerSpec{
				Template: juicefsiov1.CacheGroupWorkerTemplate{
					Image:        "juicedata/mount:ee-5.4.4",
					NodeSelector: map[string]string{"role": "cache"},
				},
			},
		},
		Status: juicefsiov1.CacheGroupStatus{
			CacheSize: "10Gi",
		},
	}
	staleCacheCG := serverCG.DeepCopy()
	staleCacheCG.ResourceVersion = "100"

	liveClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(secret, serverCG).Build()
	staleReader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(secret, staleCacheCG).Build()
	api := &API{
		cachedReader: staleReader,
		apiReader:    liveClient,
		mgrClient:    liveClient,
	}

	reqBody := *staleCacheCG.DeepCopy()
	reqBody.Finalizers = nil
	reqBody.Labels = map[string]string{"env": "prod"}
	reqBody.Spec.Worker.Template.Image = "juicedata/mount:ee-5.5.0"

	w := invokeUpdateCacheGroup(t, api, "default", "train-data-cache", reqBody)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}

	var resp juicefsiov1.CacheGroup
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Spec.Worker.Template.Image != "juicedata/mount:ee-5.5.0" {
		t.Fatalf("image = %q, want ee-5.5.0", resp.Spec.Worker.Template.Image)
	}
	if resp.Labels["env"] != "prod" {
		t.Fatalf("labels = %#v, want env=prod", resp.Labels)
	}
	if len(resp.Finalizers) != 1 || resp.Finalizers[0] != "juicefs.io/finalizer" {
		t.Fatalf("finalizers = %#v, want preserved server finalizer", resp.Finalizers)
	}
	if resp.Status.CacheSize != "10Gi" {
		t.Fatalf("status.cacheSize = %q, want 10Gi", resp.Status.CacheSize)
	}
}

func TestUpdateCacheGroupRetriesOnTransientConflict(t *testing.T) {
	scheme := newCacheGroupTestScheme(t)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "jfs-secret", Namespace: "default"}}
	serverCG := &juicefsiov1.CacheGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "train-data-cache",
			Namespace:       "default",
			ResourceVersion: "105",
			Generation:      3,
		},
		Spec: juicefsiov1.CacheGroupSpec{
			SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "jfs-secret"}},
			Worker: juicefsiov1.CacheGroupWorkerSpec{
				Template: juicefsiov1.CacheGroupWorkerTemplate{
					Image:        "juicedata/mount:ee-5.4.4",
					NodeSelector: map[string]string{"role": "cache"},
				},
			},
		},
	}

	baseClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(secret, serverCG).Build()
	flaky := &conflictOnceClient{Client: baseClient, conflictsLeft: 1}
	api := &API{
		cachedReader: baseClient,
		apiReader:    baseClient,
		mgrClient:    flaky,
	}

	reqBody := *serverCG.DeepCopy()
	reqBody.ResourceVersion = "100"
	reqBody.Spec.Worker.Template.Image = "juicedata/mount:ee-5.5.0"

	w := invokeUpdateCacheGroup(t, api, "default", "train-data-cache", reqBody)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if flaky.updateCalls != 2 {
		t.Fatalf("updateCalls = %d, want 2", flaky.updateCalls)
	}
}

func TestUpdateCacheGroupRejectsSpecGenerationConflict(t *testing.T) {
	scheme := newCacheGroupTestScheme(t)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "jfs-secret", Namespace: "default"}}
	serverCG := &juicefsiov1.CacheGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "train-data-cache",
			Namespace:       "default",
			ResourceVersion: "108",
			Generation:      4,
		},
		Spec: juicefsiov1.CacheGroupSpec{
			SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "jfs-secret"}},
			Worker: juicefsiov1.CacheGroupWorkerSpec{
				Template: juicefsiov1.CacheGroupWorkerTemplate{
					Image:        "juicedata/mount:ee-5.4.5",
					NodeSelector: map[string]string{"role": "cache"},
				},
			},
		},
	}

	baseClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(secret, serverCG).Build()
	wrapped := &conflictOnceClient{Client: baseClient}
	api := &API{
		cachedReader: baseClient,
		apiReader:    baseClient,
		mgrClient:    wrapped,
	}

	reqBody := *serverCG.DeepCopy()
	reqBody.ResourceVersion = "100"
	reqBody.Generation = 3
	reqBody.Spec.Worker.Template.Image = "juicedata/mount:ee-5.5.0"

	w := invokeUpdateCacheGroup(t, api, "default", "train-data-cache", reqBody)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body = %s", w.Code, w.Body.String())
	}
	if wrapped.updateCalls != 0 {
		t.Fatalf("updateCalls = %d, want 0", wrapped.updateCalls)
	}
}

func TestUpdateCacheGroupValidatesUpdatedBodyAndIdentity(t *testing.T) {
	scheme := newCacheGroupTestScheme(t)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "jfs-secret", Namespace: "default"}}
	serverCG := &juicefsiov1.CacheGroup{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "train-data-cache",
			Namespace:  "default",
			Generation: 2,
		},
		Spec: juicefsiov1.CacheGroupSpec{
			SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "jfs-secret"}},
			Worker: juicefsiov1.CacheGroupWorkerSpec{
				Template: juicefsiov1.CacheGroupWorkerTemplate{
					NodeSelector: map[string]string{"role": "cache"},
				},
			},
		},
	}
	baseClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(secret, serverCG).Build()
	api := &API{cachedReader: baseClient, apiReader: baseClient, mgrClient: baseClient}

	t.Run("rejects name change", func(t *testing.T) {
		body := *serverCG.DeepCopy()
		body.Name = "other-name"
		w := invokeUpdateCacheGroup(t, api, "default", "train-data-cache", body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400, body = %s", w.Code, w.Body.String())
		}
	})

	t.Run("validates updated secretRef", func(t *testing.T) {
		body := *serverCG.DeepCopy()
		body.Spec.SecretRef.Name = "missing-secret"
		w := invokeUpdateCacheGroup(t, api, "default", "train-data-cache", body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400, body = %s", w.Code, w.Body.String())
		}
	})

	t.Run("rejects deleting object", func(t *testing.T) {
		deletingCG := serverCG.DeepCopy()
		now := metav1.Now()
		deletingCG.DeletionTimestamp = &now
		deletingCG.Finalizers = []string{"juicefs.io/finalizer"}
		delClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(secret, deletingCG).Build()
		delAPI := &API{cachedReader: delClient, apiReader: delClient, mgrClient: delClient}

		w := invokeUpdateCacheGroup(t, delAPI, "default", "train-data-cache", *serverCG.DeepCopy())
		if w.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409, body = %s", w.Code, w.Body.String())
		}
	})
}
