/*
Copyright 2022 Juicedata Inc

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

package builder

import (
	"crypto/sha256"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
	"github.com/juicedata/juicefs-csi-driver/pkg/util/security"
)

var log = klog.NewKlogr().WithName("job-builder")

const DefaultJobTTLSecond = int32(5)

type JobBuilder struct {
	PodBuilder
	mountRoot string
}

func NewJobBuilder(setting *config.JfsSetting, capacity int64) *JobBuilder {
	return &JobBuilder{PodBuilder: PodBuilder{
		BaseBuilder: BaseBuilder{
			jfsSetting: setting,
			capacity:   capacity,
		}},
	}
}

func NewRestoreJobBuilder(setting *config.JfsSetting, mountRoot string) *JobBuilder {
	r := NewJobBuilder(setting, 0)
	r.mountRoot = mountRoot
	return r
}

func (r *JobBuilder) snapshotOptions() []string {
	if r.mountRoot == "" {
		return slices.Clone(r.jfsSetting.Options)
	}
	var options []string
	for _, group := range r.jfsSetting.Options {
		options = append(options, strings.Split(group, ",")...)
	}
	for _, opt := range slices.Backward(options) {
		if value, ok := config.SubdirOption(opt); ok {
			if path.Join("/", value) == r.mountRoot {
				return options
			}
			break
		}
	}
	options = slices.DeleteFunc(options, func(option string) bool {
		_, ok := config.SubdirOption(option)
		return ok
	})
	if r.mountRoot != "/" {
		options = append(options, "subdir="+r.mountRoot)
	}
	return options
}

func legacyMountIdentity(line string) string {
	prefix, flags, ok := strings.Cut(line, " -o ")
	if !ok {
		return line
	}
	opts := slices.DeleteFunc(strings.Split(flags, ","), func(opt string) bool {
		name, v, ok := strings.Cut(opt, "=")
		if !ok || (name != "buffer-size" && name != "cache-size") {
			return false
		}
		_, err := strconv.ParseUint(v, 10, 64)
		return err == nil
	})
	if len(opts) == 0 {
		return prefix
	}
	return prefix + " -o " + strings.Join(opts, ",")
}

func (r *JobBuilder) MatchesLegacyRestore(job *batchv1.Job, snapshot, source, target, dest string) bool {
	script := r.LegacyRestoreScript(job, snapshot, source, target, dest)
	return script != "" && r.MatchesLegacyMount(script)
}

func (r *JobBuilder) LegacyRestoreScript(job *batchv1.Job, snapshot, source, target, dest string) string {
	if len(job.Spec.Template.Spec.Containers) != 1 || job.Labels["snapshot"] != snapshot || job.Labels["app"] != "juicefs-restore" {
		return ""
	}
	c := &job.Spec.Template.Spec.Containers[0]
	if len(c.Command) != 3 || c.Command[0] != "sh" || c.Command[1] != "-c" || len(c.Args) != 0 {
		return ""
	}
	for _, value := range []string{snapshot, source, target, dest} {
		if value == "" || strings.IndexFunc(value, func(ch rune) bool {
			return !unicode.IsLetter(ch) && !unicode.IsDigit(ch) && !unicode.IsMark(ch) && !strings.ContainsRune("/._-+@:", ch)
		}) >= 0 {
			return ""
		}
	}
	lines := strings.Split(c.Command[2], "\n")
	clonePrefix := fmt.Sprintf("juicefs clone -p /mnt/jfs/.snapshots/%s/%s /mnt/jfs/", source, snapshot)
	var sameDest bool
	for _, line := range lines {
		if arg, ok := strings.CutPrefix(line, clonePrefix); ok && !slices.Contains(strings.Split(arg, "/"), "..") {
			sameDest = path.Clean("/"+arg) == path.Clean("/"+dest)
		}
	}
	if !slices.Contains(lines, `echo "Target Volume: `+target+`"`) || !sameDest {
		return ""
	}
	for _, vol := range job.Spec.Template.Spec.Volumes {
		if vol.Secret != nil && vol.Secret.SecretName == r.jfsSetting.SecretName {
			return c.Command[2]
		}
	}
	for _, env := range c.Env {
		if env.ValueFrom != nil && env.ValueFrom.SecretKeyRef != nil && env.ValueFrom.SecretKeyRef.Name == r.jfsSetting.SecretName {
			return c.Command[2]
		}
	}
	return ""
}

func (r *JobBuilder) MatchesLegacyMount(script string) bool {
	expected := legacyMountIdentity(r.getJobCommand(r.snapshotOptions()))
	for line := range strings.SplitSeq(script, "\n") {
		if legacyMountIdentity(line) == expected {
			return true
		}
	}
	return false
}

func (r *JobBuilder) NewJobForCreateVolume() *batchv1.Job {
	jobName := GenJobNameByVolumeId(r.jfsSetting.VolumeId) + "-createvol"
	job := r.newJob(jobName)
	jobCmd := r.getCreateVolumeCmd()
	initCmd := r.genInitCommand()
	cmd := strings.Join([]string{initCmd, jobCmd}, "\n")
	job.Spec.Template.Spec.Containers[0].Command = []string{"sh", "-c", cmd}

	builderLog.Info("create volume job", "command", jobCmd)
	return job
}

func (r *JobBuilder) NewJobForDeleteVolume() *batchv1.Job {
	jobName := GenJobNameByVolumeId(r.jfsSetting.VolumeId) + "-delvol"
	job := r.newJob(jobName)
	jobCmd := r.getDeleteVolumeCmd()
	initCmd := r.genInitCommand()
	cmd := strings.Join([]string{initCmd, jobCmd}, "\n")
	job.Spec.Template.Spec.Containers[0].Command = []string{"sh", "-c", cmd}
	builderLog.Info("delete volume job", "command", jobCmd)
	return job
}

func (r *JobBuilder) NewJobForCleanCache() *batchv1.Job {
	jobName := GenJobNameByVolumeId(r.jfsSetting.VolumeId) + "-cleancache-" + util.RandStringRunes(6)
	job := r.newCleanJob(jobName)
	return job
}

func GenJobNameByVolumeId(volumeId string) string {
	h := sha256.New()
	h.Write([]byte(volumeId))
	return fmt.Sprintf("juicefs-%x", h.Sum(nil))[:16]
}

// GenRestoreJobName generates a deterministic, DNS-1123 label-safe Job name
// scoped to both snapshotID and targetVolumeID so restoring the same snapshot
// into different target volumes never collides on Job name.
func GenRestoreJobName(snapshotID, targetVolumeID string) string {
	h := sha256.New()
	h.Write([]byte(snapshotID))
	h.Write([]byte("\x00"))
	h.Write([]byte(targetVolumeID))
	return fmt.Sprintf("juicefs-restore-%x", h.Sum(nil))[:48]
}

func (r *JobBuilder) newJob(jobName string) *batchv1.Job {
	if r.jfsSetting.SecretName == "" {
		secretName := jobName + "-secret"
		r.jfsSetting.SecretName = secretName
	}
	podTemplate := r.genCommonJuicePod(r.genCommonContainer)
	ttlSecond := DefaultJobTTLSecond
	podTemplate.Spec.Containers[0].Lifecycle = &corev1.Lifecycle{
		PreStop: &corev1.LifecycleHandler{
			Exec: &corev1.ExecAction{Command: []string{"sh", "-c", "umount /mnt/jfs -l && rmdir /mnt/jfs"}},
		},
	}
	// set node name to empty to let k8s scheduler to choose a node
	podTemplate.Spec.NodeName = ""
	// set NodeSelector/Affinity/Tolerations follow the csi-node
	podTemplate.Spec.NodeSelector = config.CSIPod.Spec.NodeSelector
	podTemplate.Spec.Affinity = config.CSIPod.Spec.Affinity.DeepCopy()
	podTemplate.Spec.Tolerations = util.CopySlice(config.CSIPod.Spec.Tolerations)
	// set priority class name to empty to make job use default priority class
	podTemplate.Spec.PriorityClassName = ""
	// disable PreemptionPolicy to follow default priority class behavior
	podTemplate.Spec.PreemptionPolicy = nil
	podTemplate.Spec.RestartPolicy = corev1.RestartPolicyOnFailure
	job := batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: r.jfsSetting.Attr.Namespace,
			Labels: map[string]string{
				common.PodTypeKey: common.JobTypeValue,
			},
		},
		Spec: batchv1.JobSpec{
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Name:      jobName,
					Namespace: r.jfsSetting.Attr.Namespace,
				},
				Spec: podTemplate.Spec,
			},
			TTLSecondsAfterFinished: &ttlSecond,
		},
	}
	return &job
}

func (r *JobBuilder) newCleanJob(jobName string) *batchv1.Job {
	podTemplate := r.genCleanCachePod()
	ttlSecond := DefaultJobTTLSecond
	podTemplate.Spec.RestartPolicy = corev1.RestartPolicyNever
	podTemplate.Spec.NodeName = config.NodeName
	job := batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: r.jfsSetting.Attr.Namespace,
			Labels: map[string]string{
				common.PodTypeKey: common.JobTypeValue,
			},
		},
		Spec: batchv1.JobSpec{
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Name:      jobName,
					Namespace: r.jfsSetting.Attr.Namespace,
				},
				Spec: podTemplate.Spec,
			},
			TTLSecondsAfterFinished: &ttlSecond,
		},
	}
	return &job
}

func (r *JobBuilder) getCreateVolumeCmd() string {
	cmd := r.getJobCommand(r.jfsSetting.Options)
	subpath := security.EscapeBashStr(r.jfsSetting.SubPath)
	return fmt.Sprintf("%s && if [ ! -d /mnt/jfs/%s ]; then mkdir -m 777 /mnt/jfs/%s; fi;", cmd, subpath, subpath)
}

func (r *JobBuilder) getDeleteVolumeCmd() string {
	cmd := r.getJobCommand(r.jfsSetting.Options)
	subpath := security.EscapeBashStr(r.jfsSetting.SubPath)
	var jfsPath string
	if r.jfsSetting.IsCe {
		jfsPath = config.CeCliPath
	} else {
		jfsPath = config.CliPath
	}
	return fmt.Sprintf("%s && if [ -d /mnt/jfs/%s ]; then %s rmr /mnt/jfs/%s || rm -rf /mnt/jfs/%s; fi;", cmd, subpath, jfsPath, subpath, subpath)
}

func NewFuseAbortJob(mountpod *corev1.Pod, devMinor uint32, mntPath string) *batchv1.Job {
	jobName := fmt.Sprintf("%s-abort-fuse", GenJobNameByVolumeId(mountpod.Name))
	ttlSecond := DefaultJobTTLSecond
	privileged := true
	supFusePass := config.SupportFusePass(mountpod)
	command := fmt.Sprintf(`set -x
supFusePass=%t
if [ "$supFusePass" = "true" ]; then
  attempt=1
  while [ "$attempt" -le 5 ]; do
    if inode=$(timeout 1 stat -c %%i %s 2>/dev/null) && [ "$inode" = "1" ]; then
      echo "fuse mount point is normal, exit 0"
      exit 0
    fi
    sleep 1
    attempt=$((attempt+1))
  done
fi

conn_dir=/sys/fs/fuse/connections/%d
waiting_file="$conn_dir/waiting"
abort_file="$conn_dir/abort"

# If kernel/sysfs doesn't expose this connection anymore, there's nothing we can do.
if [ ! -d "$conn_dir" ]; then
    echo "fuse connection dir not found: $conn_dir, skip"
    exit 0
fi

# Some kernels may not provide waiting/abort files, handle gracefully.
if [ -f "$waiting_file" ]; then
    waiting=$(cat "$waiting_file" 2>/dev/null || echo "")
    waiting=$(echo "$waiting" | tr -d '[:space:]')
    echo "fuse connections 'waiting' value: ${waiting:-empty}"
    # If waiting is empty or 0, the fuse connection is healthy (no pending requests)
    if [ -z "$waiting" ] || [ "$waiting" = "0" ]; then
        echo "fuse connection is healthy (waiting=${waiting:-empty}), no need to abort, skip"
        exit 0
    fi
else
    echo "fuse connections 'waiting' file not found: $waiting_file, skip"
    exit 0
fi

echo "fuse mount point is hung or deadlocked, aborting..."
if [ -w "$abort_file" ]; then
    echo 1 > "$abort_file"
else
    echo "fuse connections 'abort' file not writable/found: $abort_file"
    exit 1
fi
`, supFusePass, mntPath, devMinor)

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: mountpod.Namespace,
		},
		Spec: batchv1.JobSpec{
			TTLSecondsAfterFinished: &ttlSecond,
			BackoffLimit:            util.ToPtr(int32(0)),
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:            "fuse-abort",
							Image:           mountpod.Spec.Containers[0].Image,
							ImagePullPolicy: corev1.PullIfNotPresent,
							Command: []string{
								"sh",
								"-c",
								command,
							},
							SecurityContext: &corev1.SecurityContext{
								Privileged: &privileged,
							},
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "fuse-connections",
									MountPath: "/sys/fs/fuse/connections",
								},
								{
									Name:      "jfs-dir",
									MountPath: "/jfs",
								},
							},
						},
					},
					NodeName:      mountpod.Spec.NodeName,
					RestartPolicy: corev1.RestartPolicyNever,
					Volumes: []corev1.Volume{
						{
							Name: "fuse-connections",
							VolumeSource: corev1.VolumeSource{
								HostPath: &corev1.HostPathVolumeSource{
									Path: "/sys/fs/fuse/connections",
								},
							},
						},
						{
							Name: "jfs-dir",
							VolumeSource: corev1.VolumeSource{
								HostPath: &corev1.HostPathVolumeSource{
									Path: config.MountPointPath,
								},
							},
						},
					},
				},
			},
		},
	}
}

func snapshotJobPath(relative string) string {
	return "/mnt/jfs/" + strings.ReplaceAll(strings.TrimPrefix(relative, "/"), "$", "$$")
}

// NewJobForSnapshot creates a Job to create a snapshot using juicefs clone
func (r *JobBuilder) NewJobForSnapshot(jobName, snapshotID, sourceVolumeID string, sourcePath string) *batchv1.Job {
	return r.snapshotJob(r.newJob(jobName), snapshotID, sourceVolumeID, sourcePath)
}

func (r *JobBuilder) NewJobForSnapshotVolume(jobName, snapshotID, sourceVolumeID, absolute string) (*batchv1.Job, error) {
	job := r.newJob(jobName)
	if len(r.jfsSetting.Options) > 0 {
		r.jfsSetting.Options = strings.Split(strings.Join(r.jfsSetting.Options, ","), ",")
	}
	relative, err := RelativeSnapshotPath(SnapshotMountRoot(r.jfsSetting.Options), absolute)
	if err != nil {
		return nil, err
	}
	return r.snapshotJob(job, snapshotID, sourceVolumeID, relative), nil
}

func SnapshotMountRoot(options []string) string {
	root := "/"
	for _, opt := range options {
		if v, ok := config.SubdirOption(opt); ok {
			root = path.Join("/", v)
		}
	}
	return root
}

func (r *JobBuilder) CheckSnapshotSecret(secret *corev1.Secret, source string) error {
	var saved config.JfsSetting
	if err := saved.Load(string(secret.Data["jfsSettings"])); err != nil {
		return fmt.Errorf("invalid settings in snapshot secret %s: %w", secret.Name, err)
	}
	saved.MountPath = ""
	options := config.ReplaceMountPodTemplate(strings.Join(saved.Options, ","), saved)
	if saved.VolumeId != source || SnapshotMountRoot(strings.Split(options, ",")) != SnapshotMountRoot(r.jfsSetting.Options) {
		return fmt.Errorf("source volume or mount root differs from snapshot secret %s", secret.Name)
	}
	return nil
}

func RelativeSnapshotPath(root, absolute string) (string, error) {
	if root == absolute {
		return "", fmt.Errorf("volume directory is the root of the snapshot Job mount")
	}
	if relative, ok := strings.CutPrefix(absolute, strings.TrimSuffix(root, "/")+"/"); ok {
		return relative, nil
	}
	return "", fmt.Errorf("directory %q is outside the snapshot Job mount %q", absolute, root)
}

func (r *JobBuilder) snapshotJob(job *batchv1.Job, snapshotID, sourceVolumeID, sourcePath string) *batchv1.Job {
	// Override TTL and BackoffLimit for snapshot jobs
	ttlSecond := int32(60)
	backoffLimit := int32(2)
	job.Spec.TTLSecondsAfterFinished = &ttlSecond
	job.Spec.BackoffLimit = &backoffLimit

	// Add snapshot-specific labels
	job.ObjectMeta.Labels["app"] = "juicefs-snapshot"
	job.ObjectMeta.Labels["snapshot"] = snapshotID
	job.Spec.Template.ObjectMeta.Labels = map[string]string{
		"app": "juicefs-snapshot",
		"job": job.Name,
	}

	// Generate mount command and modify for snapshot operation
	args, options := r.jobMountArgs(r.jfsSetting.Options)
	mountCmd := util.QuoteForShell(strings.Join(args, " "))
	if len(options) != 0 {
		mountCmd += ` -o "$2"`
	}
	initCmd := r.genInitCommand()

	snapshotCmd := fmt.Sprintf(`
set -ex
echo "=========================================="
echo "JuiceFS Snapshot Creation"
echo "Snapshot: %s"
echo "Source Volume: %s"
echo "=========================================="

echo "Mounting JuiceFS..."
%s
sleep 2

echo "Creating snapshot directory..."
mkdir -p /mnt/jfs/.snapshots/%s

echo "Cloning volume to snapshot..."
juicefs clone -p "$1" /mnt/jfs/.snapshots/%s/%s

echo "=========================================="
echo "Snapshot created successfully!"
echo "=========================================="

umount /mnt/jfs -l && rmdir /mnt/jfs || true
`, snapshotID, sourceVolumeID, mountCmd, sourceVolumeID, sourceVolumeID, snapshotID)

	cmd := strings.Join([]string{initCmd, snapshotCmd}, "\n")
	job.Spec.Template.Spec.Containers[0].Command = []string{"sh", "-c", cmd, "snapshot", snapshotJobPath(sourcePath), strings.ReplaceAll(strings.Join(options, ","), "$", "$$")}

	return job
}

// NewJobForRestore creates a Job to restore a snapshot using juicefs clone
func (r *JobBuilder) NewJobForRestore(jobName, snapshotID, sourceVolumeID, targetVolumeID, targetPath string) *batchv1.Job {
	job := r.newJob(jobName)
	// Override TTL and BackoffLimit for restore jobs
	ttlSecond := int32(300)
	backoffLimit := int32(3)
	job.Spec.TTLSecondsAfterFinished = &ttlSecond
	job.Spec.BackoffLimit = &backoffLimit

	// Add restore-specific labels
	job.ObjectMeta.Labels["app"] = "juicefs-restore"
	job.ObjectMeta.Labels["snapshot"] = snapshotID
	job.Spec.Template.ObjectMeta.Labels = map[string]string{
		"app": "juicefs-restore",
		"job": jobName,
	}

	// Generate mount command and modify for restore operation
	args, options := r.jobMountArgs(r.snapshotOptions())
	mountCmd := util.QuoteForShell(strings.Join(args, " "))
	if len(options) != 0 {
		mountCmd += ` -o "$3"`
	}
	initCmd := r.genInitCommand()

	restoreCmd := fmt.Sprintf(`
set -ex
echo "=========================================="
echo "JuiceFS Snapshot Restore"
echo "Time: $(date)"
echo "=========================================="

echo "Mounting JuiceFS..."
%s
sleep 2

echo "Preparing target directory..."
mkdir -p "$(dirname "$1")"
if [ -d "$1" ]; then
	rmdir "$1"
fi

echo "Cloning snapshot to new volume using native juicefs clone..."
juicefs clone -p "$2" "$1"

echo "=========================================="
echo "Restore completed successfully!"
echo "Time: $(date)"
echo "=========================================="

umount /mnt/jfs -l && rmdir /mnt/jfs || true
`, mountCmd)

	cmd := strings.Join([]string{initCmd, restoreCmd}, "\n")
	job.Spec.Template.Spec.Containers[0].Command = []string{"sh", "-c", cmd, "restore", snapshotJobPath(targetPath), snapshotJobPath(path.Join(".snapshots", sourceVolumeID, snapshotID)), strings.ReplaceAll(strings.Join(options, ","), "$", "$$")}

	return job
}

func (r *JobBuilder) NewJobForDeleteSnapshot(jobName, snapshotID, sourceVolumeID string) *batchv1.Job {
	job := r.newJob(jobName)
	ttlSecond := int32(300)
	backoffLimit := int32(3)
	job.Spec.TTLSecondsAfterFinished = &ttlSecond
	job.Spec.BackoffLimit = &backoffLimit

	// Add delete-specific labels
	job.ObjectMeta.Labels["app"] = "juicefs-delete-snapshot"
	job.ObjectMeta.Labels["snapshot"] = snapshotID
	job.Spec.Template.ObjectMeta.Labels = map[string]string{
		"app": "juicefs-delete-snapshot",
		"job": jobName,
	}

	// Generate mount command and modify for delete operation
	mountCmd := r.getJobCommand(r.jfsSetting.Options)
	initCmd := r.genInitCommand()

	deleteCmd := fmt.Sprintf(`
set -ex
echo "=========================================="
echo "JuiceFS Snapshot Deletion"
echo "Snapshot: %s"
echo "Source Volume: %s"
echo "=========================================="

echo "Mounting JuiceFS..."
%s
sleep 2

echo "Deleting snapshot directory..."
juicefs rmr /mnt/jfs/.snapshots/%s/%s || rm -rf /mnt/jfs/.snapshots/%s/%s

echo "=========================================="
echo "Snapshot deleted successfully!"
echo "=========================================="

umount /mnt/jfs -l && rmdir /mnt/jfs || true
`, snapshotID, sourceVolumeID, mountCmd, sourceVolumeID, snapshotID, sourceVolumeID, snapshotID)

	cmd := strings.Join([]string{initCmd, deleteCmd}, "\n")
	job.Spec.Template.Spec.Containers[0].Command = []string{"sh", "-c", cmd}

	return job
}
