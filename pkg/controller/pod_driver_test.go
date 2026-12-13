//go:build !darwin
// +build !darwin

/*
Copyright 2021 Juicedata Inc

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

package controller

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"reflect"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	. "github.com/agiledragon/gomonkey/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	k8sexec "k8s.io/utils/exec"
	"k8s.io/utils/mount"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/driver/mocks"
	"github.com/juicedata/juicefs-csi-driver/pkg/fuse/passfd"
	"github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
)

var (
	volErr       = errors.New("not connected")
	notExistsErr = os.ErrNotExist
	mountErr     = errors.New("target busy")
	podRequest   = map[corev1.ResourceName]resource.Quantity{
		corev1.ResourceCPU:    resource.MustParse("3"),
		corev1.ResourceMemory: resource.MustParse("4G"),
	}
	testResources = corev1.ResourceRequirements{
		Requests: podRequest,
	}
)

var target = "/poddir/uid-1/volumes/kubernetes.io~csi/pvn/mount"

var readyPod = &corev1.Pod{
	ObjectMeta: metav1.ObjectMeta{
		Name: "juicefs-test-node-ready",
		Annotations: map[string]string{
			util.GetReferenceKey(target): target},
		Labels: map[string]string{
			common.PodJuiceHashLabelKey: "e11ef7a140d2e8bac9c75b1c44dcba22954402edc5015a8eae931d389b82db9",
			common.PodUniqueIdLabelKey:  "test",
		},
		Finalizers: []string{common.Finalizer},
	},
	Spec: corev1.PodSpec{
		Containers: []corev1.Container{{
			Name:    "test",
			Image:   "juicedata/mount:ce-v1.2.1",
			Command: []string{"sh", "-c", "exec /bin/mount.juicefs redis://127.0.0.1/6379 /jfs/pvc-xxx"},
		}},
	},
	Status: corev1.PodStatus{
		Phase: corev1.PodRunning,
		Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionTrue},
			{Type: corev1.ContainersReady, Status: corev1.ConditionTrue},
			{Type: corev1.PodScheduled, Status: corev1.ConditionTrue},
			{Type: corev1.PodInitialized, Status: corev1.ConditionTrue},
		},
		ContainerStatuses: []corev1.ContainerStatus{{
			Name: "test",
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{
				StartedAt: metav1.Time{},
			}},
			Ready: true,
		}},
	},
}

var errCmdPod = &corev1.Pod{
	ObjectMeta: metav1.ObjectMeta{
		Name: "juicefs-test-err-mount-cmd-pod",
		Annotations: map[string]string{
			util.GetReferenceKey("/mnt/abc"): "/mnt/abc"},
		Labels: map[string]string{
			common.PodJuiceHashLabelKey: "e11ef7a140d2e8bac9c75b1c44dcba22954402edc5015a8eae931d389b82db9",
			common.PodUniqueIdLabelKey:  "test",
		},
		Finalizers: []string{common.Finalizer},
	},
	Spec: corev1.PodSpec{
		Containers: []corev1.Container{{
			Name:    "test",
			Image:   "juicedata/mount:ce-v1.2.1",
			Command: []string{"sh", "-c"},
		}},
	},
}

var deletedPod = &corev1.Pod{
	ObjectMeta: metav1.ObjectMeta{
		Name: "juicefs-test-node-deleted",
		Annotations: map[string]string{
			util.GetReferenceKey("/mnt/abc"): "/mnt/abc"},
		Labels: map[string]string{
			common.PodJuiceHashLabelKey: "e11ef7a140d2e8bac9c75b1c44dcba22954402edc5015a8eae931d389b82db9",
			common.PodUniqueIdLabelKey:  "test",
		},
		DeletionTimestamp: &metav1.Time{Time: time.Now()},
		Finalizers:        []string{common.Finalizer},
	},
	Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Image: "juicedata/mount:ce-v1.2.1"}},
	},
	Status: corev1.PodStatus{
		Phase: corev1.PodRunning,
		Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionTrue},
			{Type: corev1.ContainersReady, Status: corev1.ConditionTrue},
			{Type: corev1.PodScheduled, Status: corev1.ConditionTrue},
			{Type: corev1.PodInitialized, Status: corev1.ConditionTrue},
		},
		ContainerStatuses: []corev1.ContainerStatus{{
			Name: "test",
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{
				StartedAt: metav1.Time{},
			}},
			Ready: true,
		}},
	},
}

// CrashLoopBackOff pod
var errorPod1 = &corev1.Pod{
	ObjectMeta: metav1.ObjectMeta{
		Name: "juicefs-test-node-error1",
		Annotations: map[string]string{
			util.GetReferenceKey("/mnt/abc"): "/mnt/abc"},
		Labels: map[string]string{
			common.PodJuiceHashLabelKey: "e11ef7a140d2e8bac9c75b1c44dcba22954402edc5015a8eae931d389b82db9",
			common.PodUniqueIdLabelKey:  "test",
		},
		Finalizers: []string{common.Finalizer},
	},
	Spec: corev1.PodSpec{
		Containers: []corev1.Container{
			{
				Name:      "pvc-node01-xxx",
				Image:     "juicedata/mount:ce-v1.2.1",
				Command:   []string{"sh", "-c", "exec /bin/mount.juicefs redis://127.0.0.1/6379 /jfs/pvc-xxx"},
				Resources: testResources,
			},
		},
	},
	Status: corev1.PodStatus{
		Reason: "OutOfCPU",
		Phase:  corev1.PodRunning,
		Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionTrue},
			{Type: corev1.ContainersReady, Status: corev1.ConditionFalse},
			{Type: corev1.PodScheduled, Status: corev1.ConditionTrue},
			{Type: corev1.PodInitialized, Status: corev1.ConditionTrue},
		},
		ContainerStatuses: []corev1.ContainerStatus{
			{
				Name: "test",
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{
					Reason:  "CrashLoopBackOff",
					Message: "CrashLoopBackOff",
				}},
				Ready: false,
			},
		},
	},
}

// resourceErr pod
var resourceErrPod = &corev1.Pod{
	ObjectMeta: metav1.ObjectMeta{
		Name: "juicefs-test-node-resourceErr",
		Annotations: map[string]string{
			util.GetReferenceKey("/mnt/abc"): "/mnt/abc"},
		Labels: map[string]string{
			common.PodJuiceHashLabelKey: "e11ef7a140d2e8bac9c75b1c44dcba22954402edc5015a8eae931d389b82db9",
			common.PodUniqueIdLabelKey:  "test",
		},
		Finalizers: []string{common.Finalizer},
	},
	Spec: corev1.PodSpec{
		Containers: []corev1.Container{
			{
				Name:      "pvc-node01-xxx",
				Image:     "juicedata/mount:ce-v1.2.1",
				Command:   []string{"sh", "-c", "exec /bin/mount.juicefs redis://127.0.0.1/6379 /jfs/pvc-xxx"},
				Resources: testResources,
			},
		},
	},
	Status: corev1.PodStatus{
		Reason: "OutOfCPU",
		Phase:  corev1.PodFailed,
		Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionTrue},
			{Type: corev1.ContainersReady, Status: corev1.ConditionFalse},
			{Type: corev1.PodScheduled, Status: corev1.ConditionTrue},
			{Type: corev1.PodInitialized, Status: corev1.ConditionTrue},
		},
		ContainerStatuses: []corev1.ContainerStatus{
			{
				Name: "test",
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{
					Reason:  "CrashLoopBackOff",
					Message: "CrashLoopBackOff",
				}},
				Ready: false,
			},
		},
	},
}

// terminated error pod
var errorPod2 = &corev1.Pod{
	ObjectMeta: metav1.ObjectMeta{
		Name: "juicefs-test-node-error2",
		Annotations: map[string]string{
			util.GetReferenceKey("/mnt/abc"): "/mnt/abc"},
		Labels: map[string]string{
			common.PodJuiceHashLabelKey: "e11ef7a140d2e8bac9c75b1c44dcba22954402edc5015a8eae931d389b82db9",
			common.PodUniqueIdLabelKey:  "test",
		},
		Finalizers: []string{common.Finalizer},
	},
	Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Image: "juicedata/mount:ce-v1.2.1"}},
	},
	Status: corev1.PodStatus{
		Phase: corev1.PodFailed,
		Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionFalse},
			{Type: corev1.ContainersReady, Status: corev1.ConditionFalse},
			{Type: corev1.PodScheduled, Status: corev1.ConditionTrue},
			{Type: corev1.PodInitialized, Status: corev1.ConditionTrue},
		},
		ContainerStatuses: []corev1.ContainerStatus{
			{
				Name: "test",
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
					ExitCode: 2,
					Reason:   "OOMKilled",
				}},
				Ready: false,
			},
		},
	},
}

// unknown error pod
var errorPod3 = &corev1.Pod{
	ObjectMeta: metav1.ObjectMeta{
		Name: "juicefs-test-node-error4",
		Annotations: map[string]string{
			util.GetReferenceKey("/mnt/abc"): "/mnt/abc"},
		Labels: map[string]string{
			common.PodJuiceHashLabelKey: "e11ef7a140d2e8bac9c75b1c44dcba22954402edc5015a8eae931d389b82db9",
			common.PodUniqueIdLabelKey:  "test",
		},
		Finalizers: []string{common.Finalizer},
	},
	Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Image: "juicedata/mount:ce-v1.2.1"}},
	},
	Status: corev1.PodStatus{
		Phase: corev1.PodUnknown,
		Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionFalse},
			{Type: corev1.ContainersReady, Status: corev1.ConditionFalse},
			{Type: corev1.PodScheduled, Status: corev1.ConditionFalse},
			{Type: corev1.PodInitialized, Status: corev1.ConditionFalse},
		},
		ContainerStatuses: []corev1.ContainerStatus{},
	},
}

// unscheduled pending pod
var pendingPod = &corev1.Pod{
	ObjectMeta: metav1.ObjectMeta{
		Name: "juicefs-test-node-error3",
		Annotations: map[string]string{
			util.GetReferenceKey("/mnt/abc"): "/mnt/abc"},
		Labels: map[string]string{
			common.PodJuiceHashLabelKey: "e11ef7a140d2e8bac9c75b1c44dcba22954402edc5015a8eae931d389b82db9",
			common.PodUniqueIdLabelKey:  "test",
		},
		Finalizers: []string{common.Finalizer},
	},
	Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Image: "juicedata/mount:ce-v1.2.1"}},
	},
	Status: corev1.PodStatus{
		Phase: corev1.PodPending,
		Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionFalse},
			{Type: corev1.ContainersReady, Status: corev1.ConditionFalse},
			{Type: corev1.PodScheduled, Status: corev1.ConditionFalse},
			{Type: corev1.PodInitialized, Status: corev1.ConditionFalse},
		},
		ContainerStatuses: []corev1.ContainerStatus{},
	},
}

// running pod
var runningPod = &corev1.Pod{
	ObjectMeta: metav1.ObjectMeta{
		Name: "juicefs-test-pod-running",
		Annotations: map[string]string{
			util.GetReferenceKey("/mnt/abc"): "/mnt/abc"},
		Labels: map[string]string{
			common.PodJuiceHashLabelKey: "e11ef7a140d2e8bac9c75b1c44dcba22954402edc5015a8eae931d389b82db9",
			common.PodUniqueIdLabelKey:  "test",
		},
		Finalizers: []string{common.Finalizer},
	},
	Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Image: "juicedata/mount:ce-v1.2.1"}},
	},
	Status: corev1.PodStatus{
		Phase: corev1.PodPending,
		Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionTrue},
			{Type: corev1.ContainersReady, Status: corev1.ConditionFalse},
		},
		ContainerStatuses: []corev1.ContainerStatus{},
	},
}

func TestPodDriver_getPodStatus(t *testing.T) {
	type fields struct {
		Client *k8sclient.K8sClient
	}
	type args struct {
		pod *corev1.Pod
	}
	tests := []struct {
		name   string
		fields fields
		args   args
		want   podStatus
	}{
		{
			name: "error-nil pod",
			fields: fields{
				Client: &k8sclient.K8sClient{Interface: fake.NewSimpleClientset()},
			},
			args: args{
				pod: nil,
			},
			want: podError,
		},
		{
			name: "ready",
			fields: fields{
				Client: &k8sclient.K8sClient{Interface: fake.NewSimpleClientset()},
			},
			args: args{
				pod: readyPod,
			},
			want: podReady,
		},
		{
			name: "error1",
			fields: fields{
				Client: &k8sclient.K8sClient{Interface: fake.NewSimpleClientset()},
			},
			args: args{
				pod: errorPod1,
			},
			want: podError,
		},
		{
			name: "error2",
			fields: fields{
				Client: &k8sclient.K8sClient{Interface: fake.NewSimpleClientset()},
			},
			args: args{
				pod: errorPod2,
			},
			want: podError,
		},
		{
			name: "error3",
			fields: fields{
				Client: &k8sclient.K8sClient{Interface: fake.NewSimpleClientset()},
			},
			args: args{
				pod: errorPod3,
			},
			want: podError,
		},
		{
			name: "pending",
			fields: fields{
				Client: &k8sclient.K8sClient{Interface: fake.NewSimpleClientset()},
			},
			args: args{
				pod: pendingPod,
			},
			want: podPending,
		},
		{
			name: "delete",
			fields: fields{
				Client: &k8sclient.K8sClient{Interface: fake.NewSimpleClientset()},
			},
			args: args{
				pod: deletedPod,
			},
			want: podDeleted,
		}, {
			name: "running",
			fields: fields{
				Client: &k8sclient.K8sClient{Interface: fake.NewSimpleClientset()},
			},
			args: args{
				pod: runningPod,
			},
			want: podPending,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := getPodStatus(tt.args.pod); got != tt.want {
				t.Errorf("getPodStatus() = %v, want %v", got, tt.want)
			}
		})
	}
}

func copyPod(oldPod *corev1.Pod) *corev1.Pod {
	var newPod = corev1.Pod{}
	newPod.ObjectMeta = oldPod.ObjectMeta
	newPod.Spec = oldPod.Spec
	newPod.Spec.Containers = make([]corev1.Container, 0)
	if len(oldPod.Spec.Containers) != 0 {
		newPod.Spec.Containers = append(newPod.Spec.Containers, oldPod.Spec.Containers...)
	}
	newPod.Status = oldPod.Status
	return &newPod
}

func genMountInfos() []mount.MountInfo {
	var mis []mount.MountInfo
	var mi mount.MountInfo
	mi.Root = "/"
	mi.MountPoint = target
	mis = append(mis, mi)
	return mis
}

var _ = Describe("pod handler", Ordered, func() {
	var (
		d *PodDriver
	)
	BeforeEach(func() {
		passfd.InitTestFds()
		d = NewPodDriver(&k8sclient.K8sClient{Interface: fake.NewSimpleClientset()}, mount.SafeFormatAndMount{
			Interface: mount.New(""),
			Exec:      k8sexec.New(),
		}, &corev1.PodList{})
	})

	AfterEach(func() {
		_ = os.RemoveAll("tmp")
	})

	Describe("Test pod ready handler", Ordered, func() {
		Context("pod ready add need recovery", Ordered, func() {
			var patches []*Patches
			BeforeEach(func() {
				patches = append(patches,
					ApplyFuncSeq(os.Stat, []OutputCell{
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
					}),
					ApplyFuncSeq(syscall.Statfs, []OutputCell{
						{Values: Params{syscall.ENOTCONN}},
						{Values: Params{nil}},
					}),
					ApplyMethod(reflect.TypeOf(d.Interface), "Mount", func(_ *mount.Mounter, _, _, _ string, _ []string) error {
						return nil
					}),
					ApplyFunc(mount.ParseMountInfo, func(filename string) ([]mount.MountInfo, error) {
						return genMountInfos(), nil
					}),
				)
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})
			It("should succeed", func() {
				_, err := d.podReadyHandler(context.Background(), readyPod)
				Expect(err).Should(BeNil())
			})
		})
		Context("pod ready add don't need recovery", Ordered, func() {
			var patches []*Patches
			BeforeEach(func() {
				patches = append(patches,
					ApplyFuncSeq(os.Stat, []OutputCell{
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
					}),
					ApplyFuncSeq(syscall.Statfs, []OutputCell{
						{Values: Params{nil}},
					}),
					ApplyFunc(mount.ParseMountInfo, func(filename string) ([]mount.MountInfo, error) {
						return genMountInfos(), nil
					}),
				)
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})
			It("should succeed", func() {
				_, err := d.podReadyHandler(context.Background(), readyPod)
				Expect(err).Should(BeNil())
			})
		})
		Context("mountinfo parse err", Ordered, func() {
			var patches []*Patches
			BeforeEach(func() {
				patches = append(patches,
					ApplyFunc(mount.ParseMountInfo, func(filename string) ([]mount.MountInfo, error) {
						return genMountInfos(), errors.New("mountinfo parse fail")
					}),
					ApplyFuncSeq(os.Stat, []OutputCell{
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
					}),
				)
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})
			It("should not succeed", func() {
				_, err := d.podReadyHandler(context.Background(), readyPod)
				Expect(err).ShouldNot(BeNil())
			})
		})
		Context("pod ready add target mntPath not exists", Ordered, func() {
			var patches []*Patches
			BeforeEach(func() {
				patches = append(patches,
					ApplyFuncSeq(os.Stat, []OutputCell{
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
						{Values: Params{nil, notExistsErr}},
					}),
					ApplyFunc(mount.ParseMountInfo, func(filename string) ([]mount.MountInfo, error) { return genMountInfos(), nil }),
				)
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})
			It("should succeed", func() {
				_, err := d.podReadyHandler(context.Background(), readyPod)
				Expect(err).Should(BeNil())
			})
		})
		Context("pod ready and mount err", Ordered, func() {
			var patches []*Patches
			BeforeEach(func() {
				patches = append(patches,
					ApplyFuncSeq(os.Stat, []OutputCell{
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
					}),
					ApplyFuncSeq(syscall.Statfs, []OutputCell{
						{Values: Params{syscall.ENOTCONN}},
						{Values: Params{nil}},
					}),
					ApplyMethod(reflect.TypeOf(d.Interface), "Mount", func(_ *mount.Mounter, source string, target string, fstype string, options []string) error {
						return mountErr
					}),
					ApplyFunc(mount.ParseMountInfo, func(filename string) ([]mount.MountInfo, error) {
						return genMountInfos(), nil
					}),
				)
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})
			It("should not succeed", func() {
				_, err := d.podReadyHandler(context.Background(), readyPod)
				Expect(err).ShouldNot(BeNil())
			})
		})
		Context("get nil pod", Ordered, func() {
			It("should succeed", func() {
				_, err := d.podReadyHandler(context.Background(), nil)
				Expect(err).Should(BeNil())
			})
		})
		Context("pod Annotations is nil", Ordered, func() {
			It("should not succeed", func() {
				_, err := d.podReadyHandler(context.Background(), &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:        "juicefs-test-err-pod",
						Annotations: nil,
						Finalizers:  []string{common.Finalizer},
					},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Image: "juicedata/mount:ce-v1.2.1",
						}},
					},
				})
				Expect(err).Should(BeNil())
			})
		})
		Context("pod mount cmd <3", Ordered, func() {
			It("should not succeed", func() {
				_, err := d.podReadyHandler(context.Background(), errCmdPod)
				Expect(err).ShouldNot(BeNil())
			})
		})
		Context("parse pod mount cmd mntPath err", Ordered, func() {
			It("should not succeed", func() {
				pod := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name: "juicefs-test-err-mount-cmd-pod",
						Annotations: map[string]string{
							util.GetReferenceKey("/mnt/abc"): "/mnt/abc"},
						Finalizers: []string{common.Finalizer},
					},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name:    "test",
							Image:   "juicedata/mount:ce-v1.2.1",
							Command: []string{"sh", "-c", "exec /bin/mount.juicefs redis://127.0.0.1/6379/jfs/pvc-xxx"},
						}},
					},
				}
				_, err := d.podReadyHandler(context.Background(), pod)
				Expect(err).ShouldNot(BeNil())
			})
		})
		Context("pod sourcePath err ", Ordered, func() {
			var patches []*Patches
			BeforeEach(func() {
				patches = append(patches,
					ApplyFuncSeq(os.Stat, []OutputCell{
						{Values: Params{nil, volErr}, Times: 121},
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}, Times: 4},
					}),
					ApplyFunc(util.UmountPath, func(ctx context.Context, sourcePath string, lazy bool) error {
						return nil
					}),
					ApplyMethod(reflect.TypeOf(d), "DoAbortFuse", func(_ *PodDriver, mountpod *corev1.Pod, devMinor uint32) error {
						return nil
					}),
				)
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})
			It("should not succeed", func() {
				_, err := d.podReadyHandler(context.Background(), readyPod)
				Expect(err).ShouldNot(BeNil())
			})
		})
		Context("pod sourcePath subpath err ", Ordered, func() {
			var patches []*Patches
			BeforeEach(func() {
				patches = append(patches,
					ApplyFuncSeq(os.Stat, []OutputCell{
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
						{Values: Params{nil, os.NewSyscallError("", syscall.ENOTCONN)}},
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
					}),
					ApplyFuncSeq(syscall.Statfs, []OutputCell{
						{Values: Params{nil}},
					}),
					ApplyFunc(mount.ParseMountInfo, func(filename string) ([]mount.MountInfo, error) {
						mis := genMountInfos()
						mis[0].Root = "/dir"
						return mis, nil
					}),
				)
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})
			It("should not succeed", func() {
				_, err := d.podReadyHandler(context.Background(), readyPod)
				Expect(err).Should(BeNil())
			})
		})
		Context("pod target status unexpected ", Ordered, func() {
			var patches []*Patches
			BeforeEach(func() {
				patches = append(patches,
					ApplyFuncSeq(os.Stat, []OutputCell{
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
					}),
					ApplyFuncSeq(syscall.Statfs, []OutputCell{
						{Values: Params{volErr}},
					}),
					ApplyFunc(mount.ParseMountInfo, func(filename string) ([]mount.MountInfo, error) {
						return genMountInfos(), nil
					}),
				)
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})
			It("should not succeed", func() {
				_, err := d.podReadyHandler(context.Background(), readyPod)
				Expect(err).ShouldNot(BeNil())
			})
		})
		Context("pod target format invalid ", Ordered, func() {
			var patches []*Patches
			BeforeEach(func() {
				patches = append(patches,
					ApplyFuncSeq(os.Stat, []OutputCell{
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
						{Values: Params{mocks.FakeFileInfoIno1{}, nil}},
					}),
					ApplyFunc(mount.ParseMountInfo, func(filename string) ([]mount.MountInfo, error) {
						return genMountInfos(), nil
					}),
				)
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})
			It("should succeed", func() {
				pod := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name: "juicefs-test-err-mount-cmd-pod",
						Annotations: map[string]string{
							util.GetReferenceKey("/mnt/abc"): "/mnt/abc"},
						Finalizers: []string{common.Finalizer},
					},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name:    "test",
							Image:   "juicedata/juicefs-csi-driver",
							Command: []string{"sh", "-c", "/bin/mount.juicefs redis://127.0.0.1/6379 /jfs/pvc-xxx"},
						}},
					},
				}
				_, err := d.podReadyHandler(context.Background(), pod)
				Expect(err).Should(BeNil())
			})
		})
	})

	Describe("Test pod delete handler", Ordered, func() {
		Context("umount fail", func() {
			var (
				patches []*Patches
				tmpCmd  = &exec.Cmd{}
				k       = &k8sclient.K8sClient{}
				tmpPod  = copyPod(deletedPod)
			)
			BeforeEach(func() {
				_, err := d.Client.CreatePod(context.TODO(), tmpPod)
				Expect(err).Should(BeNil())
				patches = append(patches,
					ApplyFunc(util.GetMountPathOfPod, func(pod corev1.Pod) (string, string, error) {
						return "/test", "test", nil
					}),
					ApplyMethod(reflect.TypeOf(tmpCmd), "CombinedOutput", func(_ *exec.Cmd) ([]byte, error) {
						return []byte(""), errors.New("test")
					}),
					ApplyMethod(reflect.TypeOf(k), "PatchPod", func(_ *k8sclient.K8sClient, _ context.Context, podName, namespace string, data []byte, pt types.PatchType) error {
						return nil
					}),
					ApplyMethod(reflect.TypeOf(k), "CreatePod", func(_ *k8sclient.K8sClient, _ context.Context, pod *corev1.Pod) (*corev1.Pod, error) {
						return nil, nil
					}),
					ApplyFunc(mount.PathExists, func(path string) (bool, error) {
						return true, nil
					}),
					ApplyFunc(os.Stat, func(name string) (os.FileInfo, error) {
						return mocks.FakeFileInfoIno1{}, nil
					}),
				)
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})

			It("should succeed", func() {
				_, err := d.podDeletedHandler(context.Background(), tmpPod)
				Expect(err).Should(BeNil())
			})
		})
		Context("new pod create", func() {
			var (
				patches []*Patches
				tmpCmd  = &exec.Cmd{}
				k       = &k8sclient.K8sClient{}
				tmpPod  = copyPod(deletedPod)
			)
			BeforeEach(func() {
				_, err := d.Client.CreatePod(context.TODO(), tmpPod)
				Expect(err).Should(BeNil())
				patches = append(patches,
					ApplyFunc(util.GetMountPathOfPod, func(pod corev1.Pod) (string, string, error) {
						return "/test", "test", nil
					}),
					ApplyMethod(reflect.TypeOf(tmpCmd), "CombinedOutput", func(_ *exec.Cmd) ([]byte, error) {
						return []byte(""), nil
					}),
					ApplyMethod(reflect.TypeOf(k), "PatchPod", func(_ *k8sclient.K8sClient, _ context.Context, podName, namespace string, data []byte, pt types.PatchType) error {
						return nil
					}),
					ApplyMethod(reflect.TypeOf(k), "CreatePod", func(_ *k8sclient.K8sClient, _ context.Context, pod *corev1.Pod) (*corev1.Pod, error) {
						return nil, nil
					}),
					ApplyFunc(mount.PathExists, func(path string) (bool, error) {
						return true, nil
					}),
					ApplyFunc(os.Stat, func(name string) (os.FileInfo, error) {
						return mocks.FakeFileInfoIno1{}, nil
					}),
				)
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})
			It("should succeed", func() {
				_, err := d.podDeletedHandler(context.Background(), tmpPod)
				Expect(err).Should(BeNil())
			})
		})
		Context("pod delete success ", func() {
			var (
				patches []*Patches
				tmpCmd  = &exec.Cmd{}
				tmpPod  = copyPod(readyPod)
			)
			BeforeEach(func() {
				patches = append(patches,
					ApplyFunc(exec.Command, func(name string, args ...string) *exec.Cmd {
						return tmpCmd
					}),
					ApplyMethod(reflect.TypeOf(tmpCmd), "CombinedOutput", func(_ *exec.Cmd) ([]byte, error) {
						err := d.Client.DeletePod(context.TODO(), tmpPod)
						Expect(err).Should(BeNil())
						return []byte(""), nil
					}),
				)
				_, err := d.Client.CreatePod(context.TODO(), tmpPod)
				Expect(err).Should(BeNil())
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})
			It("should succeed", func() {
				_, err := d.podDeletedHandler(context.Background(), tmpPod)
				Expect(err).Should(BeNil())
			})
		})
		Context("get nil pod", func() {
			It("should succeed", func() {
				_, err := d.podDeletedHandler(context.Background(), nil)
				Expect(err).Should(BeNil())
			})
		})
		Context("pod no finalizer", func() {
			It("should succeed", func() {
				tmpPod := copyPod(readyPod)
				tmpPod.Finalizers = nil
				_, err := d.podDeletedHandler(context.Background(), tmpPod)
				Expect(err).Should(BeNil())
			})
		})
		Context("skip delete resource err pod", func() {
			var (
				patches []*Patches
				k       = &k8sclient.K8sClient{}
				tmpPod  = copyPod(resourceErrPod)
			)
			BeforeEach(func() {
				patches = append(patches,
					ApplyMethod(reflect.TypeOf(k), "PatchPod", func(_ *k8sclient.K8sClient, _ context.Context, podName, namespace string, data []byte, pt types.PatchType) error {
						return nil
					}),
				)
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})
			It("should succeed", func() {
				_, err := d.podDeletedHandler(context.Background(), tmpPod)
				Expect(err).Should(BeNil())
			})
		})
		Context("remove pod finalizer err ", func() {
			It("should not succeed", func() {
				tmpPod := copyPod(readyPod)
				_, err := d.Client.CreatePod(context.TODO(), tmpPod)
				Expect(err).Should(BeNil())
				d.Client.Interface.(*fake.Clientset).PrependReactor("patch", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, nil, errors.New("test")
				})
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				_, err = d.podDeletedHandler(ctx, tmpPod)
				Expect(err).ShouldNot(BeNil())
			})
		})
		Context("pod no Annotations", func() {
			It("should not succeed", func() {
				tmpPod := copyPod(resourceErrPod)
				tmpPod.Annotations = nil
				_, err := d.Client.CreatePod(context.TODO(), tmpPod)
				Expect(err).Should(BeNil())
				_, err = d.podDeletedHandler(context.Background(), tmpPod)
				Expect(err).Should(BeNil())
			})
		})
		Context("can not get mntTarget from pod Annotations", func() {
			It("should succeed", func() {
				tmpPod := copyPod(resourceErrPod)
				tmpPod.Annotations = map[string]string{
					"/var/lib/xxx": "/var/lib/xxx",
				}
				_, err := d.Client.CreatePod(context.TODO(), tmpPod)
				Expect(err).Should(BeNil())
				_, err = d.podDeletedHandler(context.Background(), tmpPod)
				Expect(err).Should(BeNil())
			})
		})
		Context("get sourcePath from pod cmd failed", func() {
			It("should not succeed", func() {
				tmpPod := copyPod(readyPod)
				tmpPod.Spec.Containers[0].Command = []string{}
				_, err := d.Client.CreatePod(context.TODO(), tmpPod)
				Expect(err).Should(BeNil())
				_, err = d.podDeletedHandler(context.Background(), tmpPod)
				Expect(err).ShouldNot(BeNil())
			})
		})
		Context("umount source err and need mount lazy ", func() {
			var (
				patches []*Patches
				tmpPod  = copyPod(readyPod)
				tmpCmd  = &exec.Cmd{}
			)
			BeforeEach(func() {
				patches = append(patches,
					ApplyFunc(exec.Command, func(name string, args ...string) *exec.Cmd {
						return tmpCmd
					}),
					ApplyMethod(reflect.TypeOf(tmpCmd), "CombinedOutput", func(_ *exec.Cmd) ([]byte, error) {
						return []byte(""), mountErr
					}),
				)
				_, err := d.Client.CreatePod(context.TODO(), tmpPod)
				Expect(err).Should(BeNil())
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})
			It("should succeed", func() {
				_, err := d.podDeletedHandler(context.Background(), tmpPod)
				Expect(err).Should(BeNil())
			})
		})
	})

	Describe("Test pod error handler", Ordered, func() {
		Context("get sourcePath from pod cmd failed", func() {
			It("should succeed", func() {
				pod := copyPod(readyPod)
				pod.Spec.Containers = nil
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, err := d.podErrorHandler(ctx, pod)
				Expect(err).Should(BeNil())
			})
		})
		Context("pod ResourceError but pod no resource", func() {
			It("should succeed", func() {
				errPod := copyPod(resourceErrPod)
				errPod.Spec.Containers[0].Resources = corev1.ResourceRequirements{}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, err := d.podErrorHandler(ctx, errPod)
				Expect(err).Should(BeNil())
			})
		})
		Context("GetPod error", func() {
			var (
				patches []*Patches
				k       = &k8sclient.K8sClient{}
			)
			BeforeEach(func() {
				patches = append(patches,
					ApplyMethod(reflect.TypeOf(k), "GetPod", func(_ *k8sclient.K8sClient, ctx context.Context, podName, namespace string) (*corev1.Pod, error) {
						select {
						case <-ctx.Done():
							return nil, apierrors.NewTimeoutError("timeout", 10)
						default:
							return &corev1.Pod{
								ObjectMeta: metav1.ObjectMeta{
									Finalizers: []string{common.Finalizer},
								},
							}, nil
						}
					}),
					ApplyMethod(reflect.TypeOf(k), "PatchPod", func(_ *k8sclient.K8sClient, _ context.Context, podName, namespace string, data []byte, pt types.PatchType) error {
						return errors.New("test")
					}),
					ApplyMethod(reflect.TypeOf(k), "DeletePod", func(_ *k8sclient.K8sClient, _ context.Context, pod *corev1.Pod) error {
						return nil
					}),
				)
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})
			It("should succeed", func() {
				pod := copyPod(resourceErrPod)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, err := d.podErrorHandler(ctx, pod)
				Expect(err).Should(BeNil())
			})
		})
		Context("pod err add need delete ", func() {
			var patches []*Patches
			BeforeEach(func() {
				patches = append(patches,
					ApplyFunc(mount.PathExists, func(path string) (bool, error) {
						return false, notExistsErr
					}),
				)
				_, err := d.Client.CreatePod(context.TODO(), errorPod1)
				Expect(err).Should(BeNil())
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
				_ = d.Client.DeletePod(context.TODO(), errorPod1)
			})
			It("should succeed", func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, err := d.podErrorHandler(ctx, errorPod1)
				Expect(err).Should(BeNil())
			})
		})
		Context("get nil pod", func() {
			It("should succeed", func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, err := d.podErrorHandler(ctx, nil)
				Expect(err).Should(BeNil())
			})
		})
		Context("pod ResourceError", func() {
			var (
				patches []*Patches
				errPod  = copyPod(resourceErrPod)
			)
			BeforeEach(func() {
				patches = append(patches,
					ApplyFunc(mount.PathExists, func(path string) (bool, error) {
						return false, notExistsErr
					}),
				)
				_, err := d.Client.CreatePod(context.TODO(), errPod)
				Expect(err).Should(BeNil())
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
				err := d.Client.DeletePod(context.TODO(), errPod)
				Expect(err).Should(BeNil())
			})
			It("should succeed", func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, err := d.podErrorHandler(ctx, errPod)
				Expect(err).Should(BeNil())
			})
		})
		Context("pod ResourceError and remove pod Finalizer err", func() {
			It("should succeed", func() {
				errPod := copyPod(resourceErrPod)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, err := d.podErrorHandler(ctx, errPod)
				Expect(err).Should(BeNil())
			})
		})
		Context("sourcePath not mount", func() {
			var (
				patches []*Patches
				pod     = copyPod(readyPod)
			)
			BeforeEach(func() {
				patches = append(patches,
					ApplyFunc(mount.PathExists, func(path string) (bool, error) {
						return true, nil
					}),
					ApplyMethod(reflect.TypeOf(d.Interface), "IsLikelyNotMountPoint",
						func(_ *mount.Mounter, file string) (bool, error) {
							return true, nil
						},
					),
				)
			})
			AfterEach(func() {
				for _, patch := range patches {
					patch.Reset()
				}
			})

			It("should succeed", func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, err := d.podErrorHandler(ctx, pod)
				Expect(err).Should(BeNil())
			})
		})
	})
})

// versionPods gives each write of a pod a new resourceVersion, as the API server does and the fake client doesn't
func versionPods(client *fake.Clientset) {
	tracker := client.Tracker()
	var version atomic.Int64
	client.PrependReactor("*", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		switch action.GetVerb() {
		case "create", "update", "patch":
		default:
			return false, nil, nil
		}
		_, obj, err := k8stesting.ObjectReaction(tracker)(action)
		if err != nil {
			return true, nil, err
		}
		pod := obj.(*corev1.Pod)
		pod.ResourceVersion = fmt.Sprint(version.Add(1))
		return true, pod, tracker.Update(corev1.SchemeGroupVersion.WithResource("pods"), pod, pod.Namespace)
	})
}

var _ = Describe("Keeping a mount until its staging blocks are uploaded", func() {
	var (
		ctx          = context.Background()
		flushStaging = map[string]string{common.FlushStagingKey: common.True}
		d            *PodDriver
		patches      []*Patches
		mntPath      string
		mu           sync.Mutex
		umounted     []string
		stopped      []string
	)
	BeforeEach(func() {
		passfd.InitTestFds()
		fakeClient := fake.NewSimpleClientset()
		versionPods(fakeClient)
		d = NewPodDriver(&k8sclient.K8sClient{Interface: fakeClient}, mount.SafeFormatAndMount{
			Interface: mount.New(""),
			Exec:      k8sexec.New(),
		}, &corev1.PodList{})
		var err error
		mntPath, err = os.MkdirTemp("", "jfs-mnt")
		Expect(err).Should(BeNil())
		DeferCleanup(os.RemoveAll, mntPath)
		mu.Lock()
		umounted, stopped = nil, nil
		mu.Unlock()
		patches = append(patches,
			ApplyFunc(util.GetMountPathOfPod, func(pod corev1.Pod) (string, string, error) {
				return mntPath, pod.Name, nil
			}),
			ApplyFunc(util.UmountPath, func(_ context.Context, sourcePath string, _ bool) error {
				mu.Lock()
				defer mu.Unlock()
				umounted = append(umounted, sourcePath)
				return nil
			}),
			ApplyMethod(reflect.TypeOf(passfd.GlobalFds), "StopFd", func(_ *passfd.Fds, _ context.Context, pod *corev1.Pod) {
				mu.Lock()
				defer mu.Unlock()
				stopped = append(stopped, pod.Name)
			}),
		)
	})
	AfterEach(func() {
		for _, patch := range patches {
			patch.Reset()
		}
		patches = nil
	})

	umounts := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), umounted...)
	}
	fdStops := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), stopped...)
	}
	newMountPod := func(name string, annotations map[string]string) *corev1.Pod {
		anno := map[string]string{common.UniqueId: name}
		for k, v := range annotations {
			anno[k] = v
		}
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:        name,
				Annotations: anno,
				Labels: map[string]string{
					common.PodJuiceHashLabelKey: name,
					common.PodUniqueIdLabelKey:  name,
				},
				Finalizers: []string{common.Finalizer},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{
					Name:    common.MountContainerName,
					Image:   "juicedata/mount:ce-v1.4.2",
					Command: []string{"sh", "-c", "exec /bin/mount.juicefs redis://127.0.0.1/6379 /jfs/" + name},
				}},
			},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:  common.MountContainerName,
					State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				}},
			},
		}
	}
	deletingMountPod := func(name string, annotations map[string]string) *corev1.Pod {
		pod := newMountPod(name, annotations)
		pod.DeletionTimestamp = &metav1.Time{Time: time.Now()}
		return pod
	}
	writeStats := func(file string, blocks int) {
		stats := fmt.Sprintf("juicefs_fuse_ops_total 42\njuicefs_staging_blocks %d\njuicefs_staging_block_bytes %d\n", blocks, blocks<<22)
		Expect(os.WriteFile(path.Join(mntPath, file), []byte(stats), 0644)).Should(Succeed())
	}
	eventMessages := func(eventType string) []string {
		list, err := d.Client.CoreV1().Events("").List(ctx, metav1.ListOptions{})
		Expect(err).Should(BeNil())
		var messages []string
		for _, e := range list.Items {
			if e.Type == eventType {
				messages = append(messages, e.Message)
			}
		}
		return messages
	}
	createPod := func(pod *corev1.Pod) {
		created, err := d.Client.CreatePod(ctx, pod)
		Expect(err).Should(BeNil())
		pod.ResourceVersion = created.ResourceVersion // as the informer gives the pod
	}
	getPod := func(pod *corev1.Pod) (*corev1.Pod, error) {
		return d.Client.GetPod(ctx, pod.Name, pod.Namespace)
	}
	podNames := func() []string {
		list, err := d.Client.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
		Expect(err).Should(BeNil())
		var names []string
		for _, p := range list.Items {
			names = append(names, p.Name)
		}
		return names
	}

	Context("when no app pod uses the mount any more", func() {
		It("keeps the mount and the mount pod while staging blocks are not uploaded", func() {
			pod := newMountPod("flush-held", flushStaging)
			writeStats(".stats", 3)
			createPod(pod)

			result, err := d.checkAnnotations(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(result.RequeueImmediately).Should(BeFalse())
			Expect(result.RequeueAfter).Should(BeNumerically(">", 0))
			Expect(umounts()).Should(BeEmpty())
			Expect(fdStops()).Should(BeEmpty())
			_, err = getPod(pod)
			Expect(err).Should(BeNil())
			Expect(eventMessages(corev1.EventTypeNormal)).Should(ContainElement(ContainSubstring("3 staging blocks")))
		})

		It("reads the prefixed stats file when the mount uses prefix-internal", func() {
			pod := newMountPod("flush-prefixed", flushStaging)
			pod.Spec.Containers[0].Command[2] += " -o prefix-internal"
			writeStats(".stats", 0)
			writeStats(".jfs.stats", 2)
			createPod(pod)

			result, err := d.checkAnnotations(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(result.RequeueAfter).Should(BeNumerically(">", 0))
			Expect(umounts()).Should(BeEmpty())
			Expect(eventMessages(corev1.EventTypeNormal)).Should(ContainElement(ContainSubstring("2 staging blocks")))
		})

		It("keeps the mount when its stats can't be read", func() {
			// no stats file, as on a path the mount is gone from
			pod := newMountPod("flush-unread", flushStaging)
			createPod(pod)

			result, err := d.checkAnnotations(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(result.RequeueAfter).Should(BeNumerically(">", 0))
			Expect(umounts()).Should(BeEmpty())
			Expect(fdStops()).Should(BeEmpty())
			_, err = getPod(pod)
			Expect(err).Should(BeNil())
		})

		It("unmounts and deletes the mount pod once its staging blocks are uploaded", func() {
			pod := newMountPod("flush-drained", flushStaging)
			writeStats(".stats", 0)
			createPod(pod)

			result, err := d.checkAnnotations(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(result.RequeueImmediately).Should(BeTrue())
			Expect(umounts()).Should(Equal([]string{mntPath}))
			Expect(fdStops()).Should(Equal([]string{pod.Name}))
			_, err = getPod(pod)
			Expect(apierrors.IsNotFound(err)).Should(BeTrue())
			Expect(eventMessages(corev1.EventTypeWarning)).Should(BeEmpty())
		})

		It("reads the staging blocks again after removing the refs of deleted app pods", func() {
			pod := newMountPod("flush-refs", map[string]string{
				common.FlushStagingKey:       common.True,
				util.GetReferenceKey(target): target,
			})
			writeStats(".stats", 0)
			createPod(pod)

			result, err := d.checkAnnotations(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(result.RequeueAfter).Should(BeNumerically(">", 0))
			Expect(umounts()).Should(BeEmpty())
			current, err := getPod(pod)
			Expect(err).Should(BeNil())
			Expect(current.Annotations).ShouldNot(HaveKey(util.GetReferenceKey(target)))

			result, err = d.checkAnnotations(ctx, current)

			Expect(err).Should(BeNil())
			Expect(result.RequeueImmediately).Should(BeTrue())
			Expect(umounts()).Should(Equal([]string{mntPath}))
			_, err = getPod(pod)
			Expect(apierrors.IsNotFound(err)).Should(BeTrue())
		})

		It("keeps the mount when a target writes to it and is removed while it waits for the lock", func() {
			pod := newMountPod("flush-stale", flushStaging)
			writeStats(".stats", 0)
			createPod(pod)
			setRef := func(ref bool) {
				current, err := getPod(pod)
				Expect(err).Should(BeNil())
				if ref {
					current.Annotations[util.GetReferenceKey(target)] = target
				} else {
					delete(current.Annotations, util.GetReferenceKey(target))
				}
				Expect(d.Client.UpdatePod(ctx, current)).Should(Succeed())
			}
			var once sync.Once
			patches = append(patches, ApplyFunc(config.LockPod, func(context.Context, string) (func(), error) {
				once.Do(func() {
					setRef(true)
					writeStats(".stats", 3)
					setRef(false)
				})
				return func() {}, nil
			}))

			result, err := d.checkAnnotations(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(result.RequeueAfter).Should(BeNumerically(">", 0))
			Expect(umounts()).Should(BeEmpty())
			Expect(fdStops()).Should(BeEmpty())
			_, err = getPod(pod)
			Expect(err).Should(BeNil())
		})

		It("unmounts at once when the option is not set", func() {
			pod := newMountPod("flush-off", nil)
			writeStats(".stats", 3)
			createPod(pod)

			result, err := d.checkAnnotations(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(result.RequeueImmediately).Should(BeTrue())
			Expect(umounts()).Should(Equal([]string{mntPath}))
			Expect(fdStops()).Should(Equal([]string{pod.Name}))
			_, err = getPod(pod)
			Expect(apierrors.IsNotFound(err)).Should(BeTrue())
			Expect(eventMessages(corev1.EventTypeNormal)).Should(BeEmpty())
		})
	})

	Context("when the mount pod is being deleted", func() {
		It("tells that it keeps the mount, as the other holds do", func() {
			pod := deletingMountPod("flush-deleting-told", flushStaging)
			createPod(pod)

			_, err := d.podDeletedHandler(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(eventMessages(corev1.EventTypeNormal)).Should(ContainElement(ContainSubstring("mount container")))
			current, err := getPod(pod)
			Expect(err).Should(BeNil())
			Expect(current.Annotations).Should(HaveKey(common.FlushStagingWarnAtKey))
		})

		It("warns when it has kept the mount for long", func() {
			passed := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
			pod := deletingMountPod("flush-deleting-warned", map[string]string{
				common.FlushStagingKey:       common.True,
				common.FlushStagingWarnAtKey: passed,
			})
			createPod(pod)

			_, err := d.podDeletedHandler(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(eventMessages(corev1.EventTypeWarning)).Should(ContainElement(ContainSubstring(common.FlushStagingKey)))
		})

		It("keeps the mount and the finalizer while the mount container runs", func() {
			pod := deletingMountPod("flush-deleting-running", flushStaging)
			createPod(pod)

			result, err := d.podDeletedHandler(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(result.RequeueAfter).Should(BeNumerically(">", 0))
			Expect(umounts()).Should(BeEmpty())
			Expect(fdStops()).Should(BeEmpty())
			current, err := getPod(pod)
			Expect(err).Should(BeNil())
			Expect(current.Finalizers).Should(ContainElement(common.Finalizer))
		})

		It("cleans up once the mount container has exited", func() {
			pod := deletingMountPod("flush-deleting-exited", flushStaging)
			pod.Status.ContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}
			createPod(pod)

			_, err := d.podDeletedHandler(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(umounts()).Should(Equal([]string{mntPath}))
			Expect(fdStops()).Should(Equal([]string{pod.Name}))
			current, err := getPod(pod)
			Expect(err).Should(BeNil())
			Expect(current.Finalizers).ShouldNot(ContainElement(common.Finalizer))
		})

		Context("with a FUSE mount that may get stuck", func() {
			var podGets, handled atomic.Int32
			// each handling gets the pod once under its lock, the rest of the gets are the stuck checks'
			checkGets := func() int32 { return podGets.Load() - handled.Load() }
			handle := func(pod *corev1.Pod) (Result, error) {
				handled.Add(1)
				return d.podDeletedHandler(ctx, pod)
			}
			// stuckMountPod is a deleted mount pod, kept while its container runs, whose
			// stuck check polls the API server until the pod is gone or not deleted
			stuckMountPod := func(name string, getPod func() (runtime.Object, error)) *corev1.Pod {
				pod := deletingMountPod(name, flushStaging)
				pod.UID = types.UID(name)
				grace := int64(3600)
				pod.Spec.TerminationGracePeriodSeconds = &grace
				createPod(pod)
				DeferCleanup(func() {
					// the stuck checks still in flight return at their next poll
					_ = d.Client.CoreV1().Pods(pod.Namespace).Delete(ctx, pod.Name, metav1.DeleteOptions{})
				})
				podGets.Store(0)
				handled.Store(0)
				d.Client.Interface.(*fake.Clientset).PrependReactor("get", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
					if action.(k8stesting.GetAction).GetName() != pod.Name {
						return false, nil, nil
					}
					podGets.Add(1)
					if getPod == nil {
						return false, nil, nil
					}
					obj, err := getPod()
					return true, obj, err
				})
				patches = append(patches, ApplyFunc(util.GetSavedFuseDevMinor, func(string) (uint32, bool) {
					return 7, true
				}))
				return pod
			}

			It("polls the mount pod from one stuck check however often it is handled", func() {
				pod := stuckMountPod("flush-deleting-stuck-check", nil)

				for i := 0; i < 5; i++ {
					result, err := handle(pod)
					Expect(err).Should(BeNil())
					Expect(result.RequeueAfter).Should(BeNumerically(">", 0))
				}

				Eventually(checkGets).Should(BeNumerically(">=", 1))
				Consistently(checkGets, time.Second).Should(BeEquivalentTo(1))
			})

			It("checks the mount pod again once its last stuck check has returned", func() {
				pod := stuckMountPod("flush-deleting-check-again", func() (runtime.Object, error) {
					return nil, apierrors.NewNotFound(corev1.Resource("pods"), "flush-deleting-check-again")
				})

				Eventually(func() int32 {
					_, err := handle(pod)
					Expect(err).Should(BeNil())
					return checkGets()
				}).Should(BeNumerically(">=", 2))
			})
		})

		It("cleans up a mount pod deleted before its container started", func() {
			pod := deletingMountPod("flush-deleting-never-started", flushStaging)
			pod.Status.ContainerStatuses = nil
			createPod(pod)

			_, err := d.podDeletedHandler(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(umounts()).Should(Equal([]string{mntPath}))
			current, err := getPod(pod)
			Expect(err).Should(BeNil())
			Expect(current.Finalizers).ShouldNot(ContainElement(common.Finalizer))
		})

		It("cleans up at once when the option is not set", func() {
			pod := deletingMountPod("flush-deleting-off", nil)
			createPod(pod)

			_, err := d.podDeletedHandler(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(umounts()).Should(Equal([]string{mntPath}))
			Expect(fdStops()).Should(Equal([]string{pod.Name}))
			current, err := getPod(pod)
			Expect(err).Should(BeNil())
			Expect(current.Finalizers).ShouldNot(ContainElement(common.Finalizer))
		})

		It("keeps the mount, and makes no new mount pod, when the refs it had are of app pods gone from the node", func() {
			pod := deletingMountPod("flush-deleting-orphaned", map[string]string{
				common.FlushStagingKey:       common.True,
				util.GetReferenceKey(target): target,
			})
			createPod(pod)

			result, err := d.Run(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(podNames()).Should(Equal([]string{pod.Name}))
			Expect(result.RequeueAfter).Should(BeNumerically(">", 0))
			Expect(umounts()).Should(BeEmpty())
			Expect(fdStops()).Should(BeEmpty())
			current, err := getPod(pod)
			Expect(err).Should(BeNil())
			Expect(current.Annotations).ShouldNot(HaveKey(util.GetReferenceKey(target)))
			Expect(current.Finalizers).Should(ContainElement(common.Finalizer))
			Expect(current.Annotations).Should(HaveKey(common.FlushStagingWarnAtKey))
			Expect(eventMessages(corev1.EventTypeNormal)).Should(ContainElement(ContainSubstring("mount container")))
		})

		It("cleans up, and makes no new mount pod, when the refs it had are of app pods gone from the node and the option is not set", func() {
			pod := deletingMountPod("flush-deleting-orphaned-off", map[string]string{
				util.GetReferenceKey(target): target,
			})
			createPod(pod)

			result, err := d.Run(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(podNames()).Should(Equal([]string{pod.Name}))
			Expect(result).Should(Equal(Result{}))
			Expect(umounts()).Should(Equal([]string{mntPath}))
			Expect(fdStops()).Should(Equal([]string{pod.Name}))
			current, err := getPod(pod)
			Expect(err).Should(BeNil())
			Expect(current.Finalizers).ShouldNot(ContainElement(common.Finalizer))
		})

		It("keeps the mount when its last ref is removed while it waits for the lock", func() {
			pod := deletingMountPod("flush-deleting-unmounted", map[string]string{
				common.FlushStagingKey:       common.True,
				util.GetReferenceKey(target): target,
			})
			createPod(pod)
			var once sync.Once
			patches = append(patches, ApplyFunc(config.LockPod, func(context.Context, string) (func(), error) {
				once.Do(func() {
					// as the unmount of the last target does
					current, err := getPod(pod)
					Expect(err).Should(BeNil())
					delete(current.Annotations, util.GetReferenceKey(target))
					Expect(d.Client.UpdatePod(ctx, current)).Should(Succeed())
				})
				return func() {}, nil
			}))

			result, err := d.podDeletedHandler(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(podNames()).Should(Equal([]string{pod.Name}))
			Expect(result.RequeueAfter).Should(BeNumerically(">", 0))
			Expect(umounts()).Should(BeEmpty())
			Expect(fdStops()).Should(BeEmpty())
			current, err := getPod(pod)
			Expect(err).Should(BeNil())
			Expect(current.Finalizers).Should(ContainElement(common.Finalizer))
		})

		It("leaves the mount alone when it was cleaned up while it waited for the lock", func() {
			pod := deletingMountPod("flush-deleting-cleaned", nil)
			pod.Finalizers = append(pod.Finalizers, "example.org/other")
			createPod(pod)
			var once sync.Once
			patches = append(patches, ApplyFunc(config.LockPod, func(context.Context, string) (func(), error) {
				once.Do(func() {
					// as another pass over the pod does once it has cleaned up
					current, err := getPod(pod)
					Expect(err).Should(BeNil())
					current.Finalizers = []string{"example.org/other"}
					Expect(d.Client.UpdatePod(ctx, current)).Should(Succeed())
				})
				return func() {}, nil
			}))

			result, err := d.podDeletedHandler(ctx, pod)

			Expect(err).Should(BeNil())
			Expect(result).Should(Equal(Result{}))
			Expect(umounts()).Should(BeEmpty())
			Expect(fdStops()).Should(BeEmpty())
			current, err := getPod(pod)
			Expect(err).Should(BeNil())
			Expect(current.Finalizers).Should(Equal([]string{"example.org/other"}))
		})
	})
})
