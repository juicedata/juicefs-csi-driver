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
	"encoding/json"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/juicedata/juicefs-csi-driver/pkg/dashboard/services/pods"
	"github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
)

type failingPodService struct {
	pods.PodService
	err error
}

func (f failingPodService) ListAllAppPods(ctx context.Context) ([]corev1.Pod, error) {
	return nil, f.err
}

type failingReader struct {
	client.Reader
	err error
}

func (f failingReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	return f.err
}

func (f failingReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	return f.err
}

func TestBuildOverviewInitializesEmptyComponentsOnListError(t *testing.T) {
	api := &API{
		sysNamespace: "kube-system",
		client:       &k8sclient.K8sClient{Interface: fake.NewSimpleClientset()},
		cachedReader: failingReader{err: errors.New("forbidden")},
		podSvc:       failingPodService{err: errors.New("forbidden")},
	}

	res := api.buildOverview(context.Background(), time.Now())
	if res.Components == nil {
		t.Fatalf("expected Components to be non-nil empty slice")
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal overview result: %v", err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal overview result: %v", err)
	}
	if string(decoded["components"]) != "[]" {
		t.Fatalf("expected components JSON to be [], got %s", string(decoded["components"]))
	}
}

func TestCollectEventsUsesSeriesLastObservedTime(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	twoHoursAgo := now.Add(-2 * time.Hour)
	fiveMinsAgo := now.Add(-5 * time.Minute)

	ev := &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "series-warning",
			Namespace:         "kube-system",
			CreationTimestamp: metav1.NewTime(twoHoursAgo),
		},
		Type:      corev1.EventTypeWarning,
		Reason:    "BackOff",
		Message:   "restarting failed container",
		EventTime: metav1.NewMicroTime(twoHoursAgo),
		Series: &corev1.EventSeries{
			Count:            12,
			LastObservedTime: metav1.NewMicroTime(fiveMinsAgo),
		},
		InvolvedObject: corev1.ObjectReference{
			Namespace: "kube-system",
			Kind:      "Pod",
			Name:      "juicefs-mount-1",
		},
	}

	api := &API{
		sysNamespace: "kube-system",
		client:       &k8sclient.K8sClient{Interface: fake.NewSimpleClientset(ev)},
	}
	b := &overviewBuilder{
		api: api,
		now: now,
		result: &OverviewResult{
			Events: []OverviewEvent{},
		},
	}

	b.collectEvents(context.Background())

	if len(b.result.Events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(b.result.Events))
	}
	got := b.result.Events[0]
	if !got.LastSeen.Time.Equal(fiveMinsAgo) {
		t.Fatalf("expected LastSeen=%v, got %v", fiveMinsAgo, got.LastSeen.Time)
	}
	if got.Count != 12 {
		t.Fatalf("expected Count=12, got %d", got.Count)
	}
}
