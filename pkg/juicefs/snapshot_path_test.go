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

package juicefs

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	k8s "github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
)

func TestCreateSnapshotSource(t *testing.T) {
	oldConfig := config.GlobalConfig
	t.Cleanup(func() { config.GlobalConfig = oldConfig })
	for _, tc := range []struct {
		name, pvName, subPath, attrOptions          string
		pvOptions, jobOptions                       []string
		shared                                      bool
		publishedRoot                               string
		wantSource, wantError, oldRoot, mountOption string
	}{
		{name: "matching retry", subPath: "volume", oldRoot: "/current", jobOptions: []string{"subdir=/current"}, wantSource: "/mnt/jfs/volume"},
		{name: "changed root on retry", subPath: "volume", oldRoot: "/old", wantError: "differs from snapshot secret"},
		{name: "spaces in mount and clone", subPath: "my volume", jobOptions: []string{"subdir=/worker data"}, mountOption: "subdir=/worker data", wantSource: "/mnt/jfs/my volume"},
		{name: "plain", subPath: "volume", wantSource: "/mnt/jfs/volume"},
		{name: "PV subdir", subPath: "volume", pvOptions: []string{"subdir=/data"}, wantSource: "/mnt/jfs/data/volume"},
		{name: "conflicting subdirs retain the mounted directory", publishedRoot: "/old/nested/vol", subPath: "nested/vol", attrOptions: "ro,subdir=/old", pvOptions: []string{"subdir=/my data"}, wantSource: "/mnt/jfs/old/nested/vol"},
		{name: "shared subdir first", shared: true, subPath: "vol", pvOptions: []string{"subdir=/team,debug"}, wantSource: "/mnt/jfs/team/vol"},
		{name: "shared subdir last", shared: true, subPath: "vol", pvOptions: []string{"debug,subdir=/team"}, wantSource: "/mnt/jfs/team/vol"},
		{name: "shared compound patch", shared: true, subPath: "vol", jobOptions: []string{"debug,subdir=/team"}, mountOption: "debug,subdir=/team", wantSource: "/mnt/jfs/vol"},
		{name: "compound option without shared mount", subPath: "vol", pvOptions: []string{"debug,subdir=/team"}, wantError: "separate mountOptions entry"},
		{name: "process and Pod mounts disagree on the source", subPath: "data", pvOptions: []string{"subdir=/a"}, attrOptions: "subdir=/z", wantError: "conflicting subdir"},
		{name: "reverse conflicting PV and attribute subdirs", subPath: "data", pvOptions: []string{"subdir=/z"}, attrOptions: "subdir=/a", wantError: "conflicting subdir"},
		{name: "equivalent PV and attribute subdirs", subPath: "data", pvOptions: []string{"subdir=/a/"}, attrOptions: "subdir=/a", wantSource: "/mnt/jfs/a/data"},
		{name: "shared compound conflict", shared: true, subPath: "vol", pvOptions: []string{"debug,subdir=/team"}, jobOptions: []string{"subdir=/archive"}, wantError: "conflicting subdir"},
		{name: "patch overrides conflicting subdirs", subPath: "vol", pvOptions: []string{"subdir=/a"}, attrOptions: "subdir=/z", jobOptions: []string{"subdir=/fixed"}, wantSource: "/mnt/jfs/vol"},
		{name: "conflicting subdirs in one PV", subPath: "vol", pvOptions: []string{"subdir=/z", "subdir=/a"}, wantError: "conflicting subdir"},
		{name: "attribute subdir", subPath: "volume", attrOptions: "subdir=/group", wantSource: "/mnt/jfs/group/volume"},
		{name: "Job already scoped", subPath: "volume", pvOptions: []string{"subdir=/data"}, jobOptions: []string{"subdir=/configured"}, wantSource: "/mnt/jfs/volume"},
		{name: "static volume handle", pvName: "static-pv", pvOptions: []string{"subdir=/my-volume"}, wantSource: "/mnt/jfs/my-volume"},
		{name: "templated subdir", subPath: "vol", jobOptions: []string{"subdir=/base/${SUB_PATH}"}, wantSource: "/mnt/jfs/vol/vol"},
		{name: "source outside Job mount", subPath: "vol", jobOptions: []string{"subdir=/${SUB_PATH}base"}, wantError: "outside"},
		{name: "filesystem root", wantError: "root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldShared := config.FSShareMount
			config.FSShareMount = tc.shared
			t.Cleanup(func() { config.FSShareMount = oldShared })
			config.GlobalConfig = &config.Config{MountPodPatch: []config.MountPodPatch{{MountOptions: tc.jobOptions}}}
			pvName := tc.pvName
			if pvName == "" {
				pvName = "volume"
			}
			pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: pvName}, Spec: corev1.PersistentVolumeSpec{
				MountOptions: tc.pvOptions,
				PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{
					Driver: config.DriverName, VolumeHandle: "volume",
					VolumeAttributes: map[string]string{"subPath": tc.subPath, "mountOptions": tc.attrOptions},
				}},
			}}
			client := fake.NewSimpleClientset(pv)
			if tc.publishedRoot != "" {
				pod := snapshotMountPod(pvName, pv.Spec.CSI.VolumeHandle, tc.publishedRoot)
				_, err := client.CoreV1().Pods(config.Namespace).Create(t.Context(), pod, metav1.CreateOptions{})
				require.NoError(t, err)
			}
			if tc.oldRoot != "" {
				secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "juicefs-snapshot-snap-secret", Namespace: config.Namespace},
					Data: map[string][]byte{"jfsSettings": []byte((&config.JfsSetting{VolumeId: "volume", Options: []string{"subdir=" + tc.oldRoot}}).String())}}
				_, err := client.CoreV1().Secrets(config.Namespace).Create(t.Context(), secret, metav1.CreateOptions{})
				require.NoError(t, err)
			}
			capture := captureSnapshotJobs(client)
			driver := &juicefs{K8sClient: &k8s.K8sClient{Interface: client}}
			err := driver.CreateSnapshot(t.Context(), "snap", "volume", map[string]string{"name": "jfs"}, nil)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				require.Empty(t, capture.jobs)
				return
			}
			job := capture.take(t, err)
			if tc.mountOption != "" {
				cmd := job.Spec.Template.Spec.Containers[0].Command
				require.Contains(t, cmd[2], `-o "$2"`)
				var mountLine string
				for _, line := range strings.Split(cmd[2], "\n") {
					if strings.HasPrefix(line, config.JfsMountPath+" ") {
						mountLine = strings.TrimPrefix(line, config.JfsMountPath)
					}
				}
				require.NotEmpty(t, mountLine)
				args, err := exec.Command("sh", append([]string{"-c", `printf '%s\n' ` + mountLine}, cmd[3:]...)...).Output()
				require.NoError(t, err)
				require.Equal(t, []string{"jfs", "/mnt/jfs", "-o", tc.mountOption + ",background"}, strings.Split(strings.TrimSpace(string(args)), "\n"))
			}
			require.Equal(t, []string{"clone", "-p", tc.wantSource, "/mnt/jfs/.snapshots/volume/snap"}, snapshotCloneArgs(t, job))
		})
	}
}

func TestSnapshotJobUsesRenderedNodeOptions(t *testing.T) {
	old := config.GlobalConfig
	t.Cleanup(func() { config.GlobalConfig = old })
	config.GlobalConfig = &config.Config{MountPodPatch: []config.MountPodPatch{{
		NodeSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"pool": "worker"}},
		MountOptions: []string{"subdir=/worker data"},
	}}}
	pod := snapshotMountPod("source", "source", "/published/data")
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "source"}}
	pv.Spec.CSI = &corev1.CSIPersistentVolumeSource{Driver: config.DriverName, VolumeHandle: "source"}
	client := fake.NewSimpleClientset(pv, pod)
	capture := captureSnapshotJobs(client)
	driver := &juicefs{K8sClient: &k8s.K8sClient{Interface: client}}
	captured := capture.take(t, driver.CreateSnapshot(t.Context(), "snap", "source", map[string]string{"name": "jfs"}, nil))
	require.Equal(t, "/mnt/jfs/published/data", snapshotCloneArgs(t, captured)[2])
}

func snapshotMountPod(pvName, volumeID, root string) *corev1.Pod {
	ref := "/var/lib/kubelet/pods/app/volumes/kubernetes.io~csi/" + pvName + "/mount"
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "mounted", Namespace: config.Namespace,
		Labels:      map[string]string{common.PodTypeKey: common.PodTypeValue, common.PodUniqueIdLabelKey: volumeID},
		Annotations: map[string]string{util.GetReferenceKey(ref): ref, common.JuiceFSUUID: "jfs"}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}, {Type: corev1.ContainersReady, Status: corev1.ConditionTrue}}},
		Spec:   corev1.PodSpec{NodeName: "worker", Containers: []corev1.Container{{Command: []string{"sh", "-c", "exec mount /mnt -o subdir=" + root}}}},
	}
}

func TestSnapshotPublishedDirectory(t *testing.T) {
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "source"}}
	pod := snapshotMountPod(pv.Name, "source", "/live/data")
	volume := config.JfsSetting{UUID: "jfs", VolumeId: "source", PV: pv, SubPath: "data"}
	for _, shared := range []bool{false, true} {
		if shared {
			pod.Annotations[common.JuicefsMountShareMode] = "fsShareMount"
			pod.Spec.Containers[0].Command[2] = "exec mount /mnt -o subdir=/live"
		}
		client := fake.NewSimpleClientset(pod)
		j := &juicefs{K8sClient: &k8s.K8sClient{Interface: client}}
		got, err := j.publishedSnapshotPath(t.Context(), volume, nil)
		require.NoError(t, err)
		require.Equal(t, "/live/data", got)
	}
	volume.Envs = map[string]string{"BASE_URL": "other"}
	mismatch := &juicefs{K8sClient: &k8s.K8sClient{Interface: fake.NewSimpleClientset(pod)}}
	_, err := mismatch.publishedSnapshotPath(t.Context(), volume, nil)
	require.ErrorContains(t, err, "filesystem console")
	volume.Envs = nil
	other := pod.DeepCopy()
	other.Name = "second"
	other.Spec.Containers[0].Command[2] = "exec mount /mnt -o subdir=/changed"
	j := &juicefs{K8sClient: &k8s.K8sClient{Interface: fake.NewSimpleClientset(pod, other)}}
	_, err = j.publishedSnapshotPath(t.Context(), volume, nil)
	require.ErrorContains(t, err, "disagree")
}

func TestSnapshotSourcePublication(t *testing.T) {
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "source"}}
	pv.Spec.CSI = &corev1.CSIPersistentVolumeSource{Driver: config.DriverName, VolumeHandle: "source", VolumeAttributes: map[string]string{"subPath": "data"}}
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "app"}}
	pv.Spec.ClaimRef = &corev1.ObjectReference{Name: pvc.Name, Namespace: pvc.Namespace}
	for _, tc := range []struct {
		name           string
		wantErr        string
		ephemeralOwner types.UID
		changeMount    func(*corev1.Pod)
		changeApp      func(*corev1.Pod)
		failedMount    bool
	}{
		{name: "published"},
		{name: "ephemeral", ephemeralOwner: "app"},
		{name: "wrong owner", ephemeralOwner: "other", wantErr: "publication"},
		{name: "pending", changeMount: func(p *corev1.Pod) { p.Status.Phase = corev1.PodPending }, wantErr: "not ready"},
		{name: "terminating", changeMount: func(p *corev1.Pod) { now := metav1.Now(); p.DeletionTimestamp = &now }, wantErr: "not ready"},
		{name: "containers not ready", changeMount: func(p *corev1.Pod) { p.Status.Conditions = p.Status.Conditions[:1] }, wantErr: "not ready"},
		{name: "pending application", changeApp: func(p *corev1.Pod) { p.Status.Phase = corev1.PodPending }, wantErr: "publication"},
		{name: "different node", changeApp: func(p *corev1.Pod) { p.Spec.NodeName = "other" }, wantErr: "publication"},
		{name: "wrong UUID", changeMount: func(p *corev1.Pod) { p.Annotations[common.JuiceFSUUID] = "other" }, wantErr: "filesystem"},
		{name: "old mount without UUID", changeMount: func(p *corev1.Pod) { delete(p.Annotations, common.JuiceFSUUID) }, wantErr: "filesystem"},
		{name: "failed mount ignored", failedMount: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pvc, pv := pvc.DeepCopy(), pv.DeepCopy()
			pod := snapshotMountPod("source", "source", "/live/data")
			app := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: pvc.Namespace, UID: "app"},
				Spec: corev1.PodSpec{NodeName: pod.Spec.NodeName, Volumes: []corev1.Volume{{
					Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvc.Name}},
				}}}, Status: corev1.PodStatus{Phase: corev1.PodRunning},
			}
			if tc.ephemeralOwner != "" {
				app.Spec.Volumes[0].VolumeSource = corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{}}
				pvc.Name = app.Name + "-data"
				controller := true
				pvc.OwnerReferences = []metav1.OwnerReference{{UID: tc.ephemeralOwner, Controller: &controller}}
				pv.Spec.ClaimRef.Name = pvc.Name
			}
			if tc.changeMount != nil {
				tc.changeMount(pod)
			}
			if tc.changeApp != nil {
				tc.changeApp(app)
			}
			client := fake.NewSimpleClientset(pod, app, pvc, pv)
			if tc.failedMount {
				bad := snapshotMountPod("source", "source", "/wrong")
				bad.Name = "failed"
				bad.Status.Phase = corev1.PodFailed
				_, err := client.CoreV1().Pods(config.Namespace).Create(t.Context(), bad, metav1.CreateOptions{})
				require.NoError(t, err)
			}
			driver := &juicefs{K8sClient: &k8s.K8sClient{Interface: client}}
			root, err := driver.snapshotSourcePath(t.Context(), &config.JfsSetting{IsCe: true, UUID: "jfs", VolumeId: "source"})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "/live/data", root)
		})
	}
}

func TestSnapshotWithSidecar(t *testing.T) {
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "app"}}
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "volume"}}
	pv.Spec.ClaimRef = &corev1.ObjectReference{Name: pvc.Name, Namespace: pvc.Namespace}
	pv.Spec.CSI = &corev1.CSIPersistentVolumeSource{Driver: config.DriverName, VolumeHandle: "volume", VolumeAttributes: map[string]string{"subPath": "data"}}
	for _, tc := range []struct {
		name, secret, opts, upgradedRoot, wantErr string
		native, legacy, restarted                 bool
		phase                                     corev1.PodPhase
	}{
		{name: "running", secret: "data-jfs-secret", opts: "-o subdir=/data"},
		{name: "native", native: true, secret: "data-jfs-secret", opts: "-o subdir=/data"},
		{name: "quoted options", secret: "data-jfs-secret", opts: "-o 'cache-dir=/my cache,subdir=/data'"},
		{name: "old script mount", legacy: true, secret: "data-jfs-secret", opts: "-o subdir=/old/data", wantErr: "disagree"},
		{name: "stale sidecar", secret: "data-jfs-secret", opts: "-o subdir=/old/data", wantErr: "disagree"},
		{name: "stale native", native: true, secret: "data-jfs-secret", opts: "-o subdir=/old/data", wantErr: "disagree"},
		{name: "EE upgraded to snapshot source", upgradedRoot: "/data", secret: "data-jfs-secret", opts: "-o subdir=/old/data"},
		{name: "EE updated mount arguments", upgradedRoot: "/previous/data", secret: "data-jfs-secret", opts: "-o subdir=/data", wantErr: "disagree"},
		{name: "EE restarted container", upgradedRoot: "/previous/data", restarted: true, secret: "data-jfs-secret", opts: "-o subdir=/data"},
		{name: "cannot read options", secret: "data-jfs-secret", wantErr: "cannot determine"},
		{name: "other claim", secret: "other-jfs-secret", opts: "-o subdir=/other"},
		{name: "completed", secret: "data-jfs-secret", phase: corev1.PodSucceeded, opts: "-o subdir=/old/data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: pvc.Namespace},
				Status: corev1.PodStatus{Phase: tc.phase}}
			pod.Spec.Volumes = []corev1.Volume{{Name: "scripts", VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{SecretName: tc.secret, Items: []corev1.KeyToPath{{Key: "check_mount.sh", Path: "check_mount.sh"}}},
			}}}
			sidecar := corev1.Container{Name: "jfs-mount-1", VolumeMounts: []corev1.VolumeMount{{Name: "scripts", MountPath: "/jfs-scripts"}},
				Command: []string{"sh", "-c", "exec /sbin/mount.juicefs fs /mnt " + tc.opts}}
			if tc.upgradedRoot != "" {
				pod.Annotations = map[string]string{common.SidecarBinaryUpgradeAnnotationKey: fmt.Sprintf(`{"jfs-mount-1":{"containerID":"id","cmd":["mount","/mnt","-o",%q]}}`, "subdir="+tc.upgradedRoot)}
				pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: sidecar.Name, ContainerID: "id"}}
				if tc.restarted {
					pod.Status.ContainerStatuses[0].ContainerID = "new-id"
				}
			}
			if tc.legacy {
				pod.Spec.Volumes[0].Secret.Items = nil
				sidecar.VolumeMounts[0].MountPath = "/check_mount.sh"
				sidecar.VolumeMounts[0].SubPath = "check_mount.sh"
			}
			if tc.native {
				policy := corev1.ContainerRestartPolicyAlways
				sidecar.RestartPolicy = &policy
				pod.Spec.InitContainers = []corev1.Container{sidecar}
			} else {
				pod.Spec.Containers = []corev1.Container{sidecar}
			}
			client := fake.NewSimpleClientset(pvc, pv, pod)
			j := &juicefs{K8sClient: &k8s.K8sClient{Interface: client}}
			got, err := j.snapshotSourcePath(t.Context(), &config.JfsSetting{PV: pv, VolumeId: "volume"})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Empty(t, got)
			} else {
				require.NoError(t, err)
				require.Equal(t, "/data", got)
			}
		})
	}
}

func TestSnapshotSourceRequiresUniqueVolume(t *testing.T) {
	for _, names := range [][]string{nil, {"pv-a", "pv-b"}, {"shared-id", "second"}} {
		client := fake.NewSimpleClientset()
		setting := config.JfsSetting{VolumeId: "shared-id"}
		for _, name := range names {
			pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: name}}
			pv.Spec.CSI = &corev1.CSIPersistentVolumeSource{Driver: config.DriverName, VolumeHandle: "shared-id"}
			if name == setting.VolumeId {
				setting.PV = pv
			}
			_, err := client.CoreV1().PersistentVolumes().Create(t.Context(), pv, metav1.CreateOptions{})
			require.NoError(t, err)
		}
		driver := &juicefs{K8sClient: &k8s.K8sClient{Interface: client}}
		_, err := driver.snapshotSourcePath(t.Context(), &setting)
		require.ErrorContains(t, err, "expected one JuiceFS PV")
	}
}

func snapshotCloneArgs(t *testing.T, job *batchv1.Job) []string {
	t.Helper()
	cmd := job.Spec.Template.Spec.Containers[0].Command
	for _, line := range strings.Split(cmd[2], "\n") {
		if strings.HasPrefix(line, "juicefs clone ") {
			probe := `juicefs() { printf '%s\n' "$@"; }; ` + line
			out, err := exec.Command("sh", append([]string{"-c", probe}, cmd[3:]...)...).Output()
			require.NoError(t, err)
			return strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		}
	}
	t.Fatal("snapshot Job has no clone command")
	return nil
}

type snapshotJobCapture struct {
	jobs []*batchv1.Job
	stop error
}

func captureSnapshotJobs(client *fake.Clientset) *snapshotJobCapture {
	c := &snapshotJobCapture{stop: errors.New("captured snapshot Job")}
	client.PrependReactor("create", "jobs", func(action ktesting.Action) (bool, runtime.Object, error) {
		c.jobs = append(c.jobs, action.(ktesting.CreateAction).GetObject().(*batchv1.Job))
		return true, nil, c.stop
	})
	return c
}

func (c *snapshotJobCapture) take(t *testing.T, err error) *batchv1.Job {
	t.Helper()
	require.ErrorIs(t, err, c.stop)
	require.Len(t, c.jobs, 1)
	job := c.jobs[0]
	c.jobs = nil
	return job
}
