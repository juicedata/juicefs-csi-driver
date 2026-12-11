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

package utils

import (
	"context"
	"reflect"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestIndexAdd(t *testing.T) {
	i := NewTimeIndexes[corev1.Pod]()
	pod1 := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pod1",
			Namespace: "default",
			UID:       "1",
			CreationTimestamp: metav1.Time{
				Time: time.Now().Add(-1 * time.Hour),
			},
		},
	}
	pod2 := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "pod2",
			Namespace:         "default",
			UID:               "2",
			CreationTimestamp: metav1.Now(),
		},
	}

	metaGetter := func(p *corev1.Pod) metav1.ObjectMeta {
		return p.ObjectMeta
	}
	resourceGetter := func(n types.NamespacedName) (*corev1.Pod, error) {
		if n.Name == "pod1" {
			return pod1, nil
		}
		if n.Name == "pod2" {
			return pod2, nil
		}
		return nil, nil
	}

	i.AddIndex(pod2, metaGetter, resourceGetter)
	i.AddIndex(pod1, metaGetter, resourceGetter)
	if i.Length() != 2 {
		t.Errorf("expected length of 2, got %d", i.Length())
	}
	if !reflect.DeepEqual(i.Debug(), []types.NamespacedName{
		{
			Namespace: "default",
			Name:      "pod1",
		},
		{
			Namespace: "default",
			Name:      "pod2",
		},
	}) {
		t.Errorf("expected index to be [pod1, pod2], got %v", i.Debug())
	}
	i.AddIndex(pod1, metaGetter, resourceGetter)
	i.AddIndex(pod1, metaGetter, resourceGetter)
	if i.Length() != 2 {
		t.Errorf("expected length of 2, got %d", i.Length())
	}
	if !reflect.DeepEqual(i.Debug(), []types.NamespacedName{
		{
			Namespace: "default",
			Name:      "pod1",
		},
		{
			Namespace: "default",
			Name:      "pod2",
		},
	}) {
		t.Errorf("expected index to be [pod1, pod2], got %v", i.Debug())
	}
}

func TestIndexAddNoDuplicateWhenStaleEntryRemoved(t *testing.T) {
	i := NewTimeIndexes[corev1.Pod]()
	pod1 := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pod1",
			Namespace: "default",
			UID:       "1",
			CreationTimestamp: metav1.Time{
				Time: time.Now().Add(-1 * time.Hour),
			},
		},
	}
	pod2 := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "pod2",
			Namespace:         "default",
			UID:               "2",
			CreationTimestamp: metav1.Now(),
		},
	}

	metaGetter := func(p *corev1.Pod) metav1.ObjectMeta {
		return p.ObjectMeta
	}

	// Initially both pods are available
	allAvailable := func(n types.NamespacedName) (*corev1.Pod, error) {
		if n.Name == "pod1" {
			return pod1, nil
		}
		if n.Name == "pod2" {
			return pod2, nil
		}
		return nil, nil
	}

	i.AddIndex(pod1, metaGetter, allAvailable)
	i.AddIndex(pod2, metaGetter, allAvailable)
	if i.Length() != 2 {
		t.Fatalf("expected length of 2, got %d", i.Length())
	}

	// Now pod2 is deleted from K8s but its entry is still in the list.
	// When pod1 gets an update, AddIndex is called with a resourceGetter
	// that returns nil for pod2 (stale entry).
	pod2Deleted := func(n types.NamespacedName) (*corev1.Pod, error) {
		if n.Name == "pod1" {
			return pod1, nil
		}
		// pod2 is gone
		return nil, nil
	}

	// Re-add pod1 (simulates a reconcile update event for pod1)
	i.AddIndex(pod1, metaGetter, pod2Deleted)

	// Should still have only 1 entry (pod2 removed, pod1 deduped)
	if i.Length() != 1 {
		t.Errorf("expected length of 1, got %d; list: %v", i.Length(), i.Debug())
	}
	if !reflect.DeepEqual(i.Debug(), []types.NamespacedName{
		{Namespace: "default", Name: "pod1"},
	}) {
		t.Errorf("expected index to be [pod1], got %v", i.Debug())
	}
}

func TestIndexIterateCancelReleasesLock(t *testing.T) {
	for _, descend := range []bool{false, true} {
		idx := NewTimeIndexes[corev1.Pod]()
		pods := []*corev1.Pod{
			{ObjectMeta: metav1.ObjectMeta{Name: "pod1", Namespace: "default", UID: "1", CreationTimestamp: metav1.NewTime(time.Now().Add(-2 * time.Minute))}},
			{ObjectMeta: metav1.ObjectMeta{Name: "pod2", Namespace: "default", UID: "2", CreationTimestamp: metav1.NewTime(time.Now().Add(-1 * time.Minute))}},
		}
		metaGetter := func(p *corev1.Pod) metav1.ObjectMeta { return p.ObjectMeta }
		resourceGetter := func(n types.NamespacedName) (*corev1.Pod, error) {
			for _, p := range pods {
				if p.Name == n.Name && p.Namespace == n.Namespace {
					return p, nil
				}
			}
			return nil, nil
		}
		for _, p := range pods {
			idx.AddIndex(p, metaGetter, resourceGetter)
		}

		ctx, cancel := context.WithCancel(context.Background())
		ch := idx.Iterate(ctx, descend)
		// Consume only the first item, leaving the iterator blocked trying to send the second.
		if _, ok := <-ch; !ok {
			t.Fatalf("descend=%v: expected first item from iterator", descend)
		}
		// Give the goroutine a moment to block on sending the second item, then cancel without draining.
		time.Sleep(10 * time.Millisecond)
		cancel()

		done := make(chan struct{})
		go func() {
			idx.RemoveIndex(types.NamespacedName{Namespace: "default", Name: "pod1"})
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatalf("descend=%v: RemoveIndex deadlocked after Iterate context cancellation", descend)
		}
	}
}
