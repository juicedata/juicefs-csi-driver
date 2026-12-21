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

package grace

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"

	operatorcommon "github.com/juicedata/juicefs-operator/pkg/common"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/juicedata/juicefs-csi-driver/pkg/config"
	k8s "github.com/juicedata/juicefs-csi-driver/pkg/k8sclient"
	"github.com/juicedata/juicefs-csi-driver/pkg/sidecar"
	"github.com/juicedata/juicefs-csi-driver/pkg/util"
)

const (
	defaultMountArgsPollInterval    = 500 * time.Millisecond
	defaultMountArgsInspectTimeout  = 15 * time.Second
	defaultMountArgsRestartTimeout  = 30 * time.Second
	defaultMountArgsStabilityWindow = 3200 * time.Millisecond
	maxRestartLogBufferBytes        = 32 * 1024
	mountArgsRollbackMarker         = "rollback to previous args"
	mountArgsFlushFailedMarker      = "flush buffered data failed:"
)

// immutableMountOptionKeys lists mount options that are bound to the CSI pod
// runtime, secret volume mounts, internal file layout, or kernel FUSE_INIT
// negotiation and therefore cannot be modified via worker SIGHUP restart
// without recreating the mount pod.
var immutableMountOptionKeys = map[string]struct{}{
	// CSI container lifecycle & config baseline
	"foreground":   {},
	"f":            {},
	"background":   {},
	"b":            {},
	"d":            {},
	"no-update":    {},
	"update-fstab": {},
	"subdir":       {},
	"cache-dir":    {},
	"rsa-key":      {},
	"conf-dir":     {},
	// Internal file visibility relied upon by CSI & Dashboard
	"prefix-internal": {},
	"no-internal":     {},
	// Credentials & console auth
	"token":         {},
	"access-key":    {},
	"secret-key":    {},
	"session-token": {},
	"passphrase":    {},
	"console-url":   {},
	// CacheGroup worker topology & migration lifecycle options
	"cache-group":   {},
	"group-ip":      {},
	"group-port":    {},
	"blockdev-port": {},
	"commission":    {},
	"decommission":  {},
	"group-backup":  {},
	// Kernel FUSE_INIT negotiated capabilities / superblock options
	"idmapped":            {},
	"max-write":           {},
	"enable-acl":          {},
	"enable-ioctl":        {},
	"enable-xattr":        {},
	"allow-other":         {},
	"allow_other":         {},
	"default_permissions": {},
	"writeback_cache":     {},
	"async_dio":           {},
	"fsname":              {},
	"nonempty":            {},
	"ro":                  {},
	"read-only":           {},
	"no-bsd-lock":         {},
	"no-posix-lock":       {},
}

// MountOptionsValidationError represents a client-side validation error (HTTP 400).
type MountOptionsValidationError struct {
	Msg string
}

func (e *MountOptionsValidationError) Error() string { return e.Msg }

// MountOptionsConflictError represents a busy / concurrent upgrade conflict (HTTP 409).
type MountOptionsConflictError struct {
	Msg string
}

func (e *MountOptionsConflictError) Error() string { return e.Msg }

type MountOptionsState struct {
	Supported         bool     `json:"supported"`
	Reason            string   `json:"reason,omitempty"`
	SupervisorVersion string   `json:"supervisorVersion,omitempty"`
	WorkerVersion     string   `json:"workerVersion,omitempty"`
	SupervisorPID     int      `json:"supervisorPid,omitempty"`
	WorkerPID         int      `json:"workerPid,omitempty"`
	MountPath         string   `json:"mountPath,omitempty"`
	BaselineOptions   []string `json:"baselineOptions"`
	CurrentOptions    []string `json:"currentOptions"`
	LockedKeys        []string `json:"lockedKeys"`
	Modified          bool     `json:"modified"`
}

type ApplyMountOptionsRequest struct {
	Options []string `json:"options"`
	Reset   bool     `json:"reset"`
}

type ApplyMountOptionsResult struct {
	State *MountOptionsState `json:"state"`
	Logs  []string           `json:"logs"`
}

type MountOptionsTuner struct {
	Client          *k8s.K8sClient
	PollInterval    time.Duration
	InspectTimeout  time.Duration
	RestartTimeout  time.Duration
	StabilityWindow time.Duration
}

func NewMountOptionsTuner(client *k8s.K8sClient) *MountOptionsTuner {
	return &MountOptionsTuner{
		Client:          client,
		PollInterval:    defaultMountArgsPollInterval,
		InspectTimeout:  defaultMountArgsInspectTimeout,
		RestartTimeout:  defaultMountArgsRestartTimeout,
		StabilityWindow: defaultMountArgsStabilityWindow,
	}
}

type baselineMountSpec struct {
	binary    string
	source    string
	mountPath string
	options   []string
	isCe      bool
}

func IsCacheGroupWorkerPod(pod *corev1.Pod) bool {
	if pod == nil {
		return false
	}
	managedBy := pod.Labels[operatorcommon.LabelManagedBy]
	return pod.Labels[common.PodTypeKey] == operatorcommon.LabelWorkerValue &&
		(managedBy == operatorcommon.LabelManagedByValue || managedBy == "juicefs-cache-group-operator")
}

func parseBaselineMountSpec(pod *corev1.Pod, containerName string) (*baselineMountSpec, error) {
	if pod == nil {
		return nil, &MountOptionsValidationError{Msg: "pod is nil"}
	}
	isMountPod := pod.Labels[common.PodTypeKey] == common.PodTypeValue
	isCgWorker := IsCacheGroupWorkerPod(pod)
	if !isMountPod && !isCgWorker {
		return nil, &MountOptionsValidationError{
			Msg: fmt.Sprintf("pod %s/%s is neither a JuiceFS mount pod nor a CacheGroup worker pod", pod.Namespace, pod.Name),
		}
	}
	container, err := findSidecarContainer(pod, containerName)
	if err != nil {
		return nil, &MountOptionsValidationError{Msg: fmt.Sprintf("container %s not found in pod %s/%s", containerName, pod.Namespace, pod.Name)}
	}
	if config.IsCEMountPod(pod) ||
		util.ContainSubString(container.Command, "metaurl") ||
		util.ContainSubString(container.Command, "METAURL") ||
		strings.Contains(container.Image, ":ce-") {
		return &baselineMountSpec{isCe: true}, nil
	}
	if len(container.Command) < 3 {
		return nil, fmt.Errorf("unexpected container command length in pod %s/%s", pod.Namespace, pod.Name)
	}
	if isCgWorker && pod.Annotations[operatorcommon.AnnoWorkerTemplate] == operatorcommon.WorkerTemplateV2 {
		return parseCacheGroupWorkerV2Spec(pod, container.Command[2])
	}
	argv, err := sidecar.ParseMountCommand(container.Command[2])
	if err != nil {
		return nil, fmt.Errorf("parse mount pod command: %w", err)
	}
	if !strings.HasSuffix(argv[0], "mount.juicefs") || len(argv) < 3 {
		return nil, fmt.Errorf("unsupported mount binary %q in pod %s/%s", argv[0], pod.Namespace, pod.Name)
	}
	opts := normalizeMountOptions(extractDashOOptions(argv[3:]))
	return &baselineMountSpec{
		binary:    argv[0],
		source:    argv[1],
		mountPath: argv[2],
		options:   opts,
	}, nil
}

func parseCacheGroupWorkerV2Spec(pod *corev1.Pod, script string) (*baselineMountSpec, error) {
	var lastLine string
	for _, line := range strings.Split(script, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lastLine = line
		}
	}
	if lastLine == "" {
		return nil, fmt.Errorf("cache group worker mount command is empty in pod %s/%s", pod.Namespace, pod.Name)
	}
	prefix := lastLine
	if idx := strings.Index(prefix, " -o "); idx >= 0 {
		prefix = strings.TrimSpace(prefix[:idx])
	}
	fields := strings.Fields(prefix)
	if len(fields) > 0 && fields[0] == "exec" {
		fields = fields[1:]
	}
	if len(fields) < 3 || !strings.HasSuffix(fields[0], "mount.juicefs") {
		return nil, fmt.Errorf("unexpected cache group worker mount command %q in pod %s/%s", lastLine, pod.Namespace, pod.Name)
	}
	rawOpts := pod.Annotations[operatorcommon.AnnoWorkerMountOpts]
	return &baselineMountSpec{
		binary:    fields[0],
		source:    fields[1],
		mountPath: fields[2],
		options:   normalizeMountOptions(strings.Split(rawOpts, ",")),
	}, nil
}

// normalizeMountOptions trims whitespace and deduplicates options by key
// (keeping the last occurrence's value while preserving relative order).
func normalizeMountOptions(opts []string) []string {
	cleaned := make([]string, 0, len(opts))
	for _, opt := range opts {
		opt = strings.TrimSpace(opt)
		if opt != "" {
			cleaned = append(cleaned, opt)
		}
	}
	lastIdx := make(map[string]int, len(cleaned))
	for i, opt := range cleaned {
		lastIdx[optionKey(opt)] = i
	}
	out := make([]string, 0, len(lastIdx))
	for i, opt := range cleaned {
		if lastIdx[optionKey(opt)] == i {
			out = append(out, opt)
		}
	}
	return out
}

func equalNormalizedOptions(a, b []string) bool {
	return util.EqualStringLists(normalizeMountOptions(a), normalizeMountOptions(b))
}

func extractDashOOptions(args []string) []string {
	var opts []string
	for i := 0; i < len(args); i++ {
		if args[i] == "-o" && i+1 < len(args) {
			for _, item := range strings.Split(args[i+1], ",") {
				item = strings.TrimSpace(item)
				if item != "" {
					opts = append(opts, item)
				}
			}
			i++
		}
	}
	return opts
}

func optionKey(opt string) string {
	k, _, _ := strings.Cut(strings.TrimSpace(opt), "=")
	return k
}

func optionKeyValue(opt string) (string, string, bool) {
	return strings.Cut(strings.TrimSpace(opt), "=")
}

// ComputeLockedOptionKeys returns the sorted list of option keys that the UI
// should mark as read-only.
func ComputeLockedOptionKeys() []string {
	out := make([]string, 0, len(immutableMountOptionKeys))
	for k := range immutableMountOptionKeys {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ParseOptionsFromMountArgv extracts the "-o <opts>" list from a mount process
// argv reconstructed from .jfsconfig Meta.Args.
func ParseOptionsFromMountArgv(argv []string) ([]string, error) {
	for i := 0; i < len(argv); i++ {
		if argv[i] == "-o" && i+1 < len(argv) {
			return normalizeMountOptions(strings.Split(argv[i+1], ",")), nil
		}
	}
	return nil, fmt.Errorf("unable to locate -o options in mount argv %q", argv)
}

// ValidateAndBuildMountOptions validates requested mount options against the
// active worker's current mount options, enforcing CSI and FUSE_INIT safety boundaries.
func ValidateAndBuildMountOptions(currentOpts, requestedOpts []string) ([]string, error) {
	currentOpts = normalizeMountOptions(currentOpts)
	baseLocked := make(map[string][]string)
	for _, opt := range currentOpts {
		k := optionKey(opt)
		if _, locked := immutableMountOptionKeys[k]; locked {
			baseLocked[k] = append(baseLocked[k], opt)
		}
	}

	reqLocked := make(map[string][]string)
	cleaned := make([]string, 0, len(requestedOpts))
	for _, raw := range requestedOpts {
		opt := strings.TrimSpace(raw)
		if opt == "" {
			continue
		}
		if strings.ContainsAny(opt, ",\r\n\x00") {
			return nil, &MountOptionsValidationError{
				Msg: fmt.Sprintf("invalid mount option %q: commas and control characters are not allowed", opt),
			}
		}
		k, _, _ := optionKeyValue(opt)
		if k == "" || strings.ContainsAny(k, " \t'\"`;|&<>") {
			return nil, &MountOptionsValidationError{
				Msg: fmt.Sprintf("invalid mount option key in %q", opt),
			}
		}
		if _, locked := immutableMountOptionKeys[k]; locked {
			reqLocked[k] = append(reqLocked[k], opt)
		}
		cleaned = append(cleaned, opt)
	}

	var missingBaselineLocked []string
	for k, baseVals := range baseLocked {
		reqVals, exists := reqLocked[k]
		if !exists {
			switch k {
			case "foreground", "f", "no-update", "subdir", "cache-dir", "rsa-key", "conf-dir", "prefix-internal",
				"token", "access-key", "secret-key", "session-token", "passphrase", "console-url",
				"cache-group", "group-ip", "group-port", "blockdev-port", "commission", "decommission", "group-backup":
				missingBaselineLocked = append(missingBaselineLocked, baseVals...)
			default:
				return nil, &MountOptionsValidationError{
					Msg: fmt.Sprintf("mount option %q is bound to the active FUSE session and cannot be removed without recreating the mount pod", k),
				}
			}
			continue
		}
		if !equalNormalizedOptions(baseVals, reqVals) {
			return nil, &MountOptionsValidationError{
				Msg: fmt.Sprintf("mount option %q cannot be modified without recreating the mount pod", k),
			}
		}
	}
	for k := range reqLocked {
		if _, inBase := baseLocked[k]; !inBase {
			return nil, &MountOptionsValidationError{
				Msg: fmt.Sprintf("mount option %q cannot be added dynamically without recreating the mount pod", k),
			}
		}
	}

	all := make([]string, 0, len(missingBaselineLocked)+len(cleaned))
	all = append(all, missingBaselineLocked...)
	all = append(all, cleaned...)
	return normalizeMountOptions(all), nil
}

// BuildResetMountOptions resets adjustable mount options to the pod spec baseline
// while preserving the active worker's immutable options (for example, an operator-added
// decommission flag on a draining CacheGroup worker).
func BuildResetMountOptions(currentOpts, baselineOpts []string) ([]string, error) {
	currentOpts = normalizeMountOptions(currentOpts)
	baselineOpts = normalizeMountOptions(baselineOpts)
	requested := make([]string, 0, len(currentOpts)+len(baselineOpts))
	for _, opt := range currentOpts {
		if _, locked := immutableMountOptionKeys[optionKey(opt)]; locked {
			requested = append(requested, opt)
		}
	}
	for _, opt := range baselineOpts {
		if _, locked := immutableMountOptionKeys[optionKey(opt)]; !locked {
			requested = append(requested, opt)
		}
	}
	return ValidateAndBuildMountOptions(currentOpts, requested)
}

// InspectMountOptions inspects the pod's active mount worker state and baseline
// options without mutating any Kubernetes object.
func (t *MountOptionsTuner) InspectMountOptions(ctx context.Context, pod *corev1.Pod, containerName string) (*MountOptionsState, error) {
	inspectTimeout := t.InspectTimeout
	if inspectTimeout <= 0 {
		inspectTimeout = defaultMountArgsInspectTimeout
	}
	ctx, cancel := withDefaultTimeout(ctx, inspectTimeout)
	defer cancel()

	spec, err := parseBaselineMountSpec(pod, containerName)
	if err != nil {
		return nil, err
	}
	if spec.isCe {
		return &MountOptionsState{
			Supported:       false,
			Reason:          "Smooth mount option tuning is only supported for JuiceFS Enterprise Edition (>= 5.4.3)",
			BaselineOptions: []string{},
			CurrentOptions:  []string{},
			LockedKeys:      []string{},
		}, nil
	}

	lockedKeys := ComputeLockedOptionKeys()
	state := &MountOptionsState{
		MountPath:       spec.mountPath,
		BaselineOptions: spec.options,
		CurrentOptions:  append([]string(nil), spec.options...),
		LockedKeys:      lockedKeys,
	}

	if pod.DeletionTimestamp != nil {
		state.Supported = false
		state.Reason = "Mount pod is terminating"
		return state, nil
	}

	confPath := path.Join(spec.mountPath, ".jfsconfig")
	jfsConf, err := readContainerJfsConfig(ctx, t.Client, pod, containerName, confPath)
	if err != nil {
		return nil, err
	}
	state.WorkerPID = jfsConf.Pid
	if jfsConf.Pid <= 0 || jfsConf.CommPath == "" {
		state.Supported = false
		state.Reason = "Mount process does not expose FUSE fd communication socket for smooth restart"
		return state, nil
	}
	supervisorPID, err := resolvePpid(jfsConf, pod.Spec.HostPID)
	if err != nil {
		return nil, err
	}
	state.SupervisorPID = supervisorPID

	state.SupervisorVersion = readContainerProcessVersion(ctx, t.Client, pod, containerName, supervisorPID)
	state.WorkerVersion = readContainerBinaryVersion(ctx, t.Client, pod, containerName, false)

	if !supportsSidecarRestartArgs(state.SupervisorVersion) {
		state.Supported = false
		state.Reason = fmt.Sprintf("Supervisor process version %q is below 5.4.3 or unknown (recreate mount pod if binary was upgraded in-place from < 5.4.3)", state.SupervisorVersion)
		return state, nil
	}
	if !supportsSidecarRestartArgsForProcesses(state.WorkerVersion, state.SupervisorVersion) {
		state.Supported = false
		state.Reason = fmt.Sprintf("JuiceFS client binary version %q is below 5.4.3 or unknown", state.WorkerVersion)
		return state, nil
	}

	activeArgv, err := readActiveMountArgv(jfsConf, spec.mountPath)
	if err != nil {
		return nil, err
	}
	currentOpts, err := ParseOptionsFromMountArgv(activeArgv)
	if err != nil {
		return nil, err
	}
	state.CurrentOptions = currentOpts
	state.Modified = !equalNormalizedOptions(state.BaselineOptions, state.CurrentOptions)

	state.Supported = true
	return state, nil
}

// ApplyMountOptions writes /tmp/jfs_restart_args.<supervisorPID>, triggers SIGHUP
// on the worker process, waits through the supervisor's 3-second fast-exit rollback
// window, and verifies that the new worker is serving the mount point with the
// expected options.
func (t *MountOptionsTuner) ApplyMountOptions(ctx context.Context, pod *corev1.Pod, containerName string, req ApplyMountOptionsRequest) (*ApplyMountOptionsResult, error) {
	if pod == nil {
		return nil, &MountOptionsValidationError{Msg: "pod is nil"}
	}

	lockKey := pod.Labels[common.PodJuiceHashLabelKey]
	if lockKey == "" {
		lockKey = pod.Namespace + "/" + pod.Name
	}
	unlock, err := config.LockPod(ctx, lockKey)
	if err != nil {
		return nil, &MountOptionsConflictError{Msg: fmt.Sprintf("failed to lock mount pod %s: %v", pod.Name, err)}
	}
	defer unlock()

	spec, err := parseBaselineMountSpec(pod, containerName)
	if err != nil {
		return nil, err
	}
	state, err := t.InspectMountOptions(ctx, pod, containerName)
	if err != nil {
		return nil, err
	}
	if !state.Supported {
		return nil, &MountOptionsValidationError{Msg: state.Reason}
	}

	var logs []string
	logStep := func(format string, args ...interface{}) {
		msg := fmt.Sprintf(format, args...)
		logs = append(logs, fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), msg))
	}

	var targetOpts []string
	if req.Reset {
		targetOpts, err = BuildResetMountOptions(state.CurrentOptions, state.BaselineOptions)
		if err != nil {
			return nil, err
		}
		logStep("Resetting adjustable mount options to pod spec baseline")
	} else {
		targetOpts, err = ValidateAndBuildMountOptions(state.CurrentOptions, req.Options)
		if err != nil {
			return nil, err
		}
		logStep("Validated target mount options (%d options)", len(targetOpts))
	}

	if equalNormalizedOptions(state.CurrentOptions, targetOpts) {
		logStep("Current mount options already match target options; skipping worker restart")
		return &ApplyMountOptionsResult{State: state, Logs: logs}, nil
	}

	pollInterval := t.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultMountArgsPollInterval
	}
	restartTimeout := t.RestartTimeout
	if restartTimeout <= 0 {
		restartTimeout = defaultMountArgsRestartTimeout
	}
	stability := t.StabilityWindow
	if stability < 0 {
		stability = 0
	} else if stability == 0 {
		stability = defaultMountArgsStabilityWindow
	}

	targetArgv := []string{spec.binary, spec.source, spec.mountPath, "-o", strings.Join(targetOpts, ",")}
	restartFile := sidecarRestartArgsPath(state.SupervisorPID)
	logStep("Writing temporary restart args to %s (supervisor PID=%d, worker PID=%d)", restartFile, state.SupervisorPID, state.WorkerPID)
	if err := writeContainerRestartArgs(ctx, t.Client, pod, containerName, state.SupervisorPID, targetArgv); err != nil {
		return nil, err
	}
	defer removeContainerRestartArgs(context.WithoutCancel(ctx), t.Client, pod, containerName, state.SupervisorPID)

	logWatcher := startMountRestartLogWatcher(ctx, t.Client, pod.Namespace, pod.Name, containerName, restartTimeout+stability+defaultMountArgsInspectTimeout)
	defer logWatcher.Close()

	oldWorkerPID := state.WorkerPID
	logStep("Sending SIGHUP to worker process %d", oldWorkerPID)
	if err := sendContainerSighup(ctx, t.Client, pod, containerName, oldWorkerPID); err != nil {
		return nil, err
	}

	waitCtx, cancelWait := context.WithTimeout(ctx, restartTimeout)
	defer cancelWait()
	newPID, err := t.waitForWorkerReplacement(waitCtx, pod, containerName, spec.mountPath, oldWorkerPID, pollInterval, logWatcher)
	if err != nil {
		return nil, err
	}
	logStep("Detected new worker process PID=%d; verifying stability across 3s rollback window...", newPID)

	if stability > 0 {
		timer := time.NewTimer(stability)
		select {
		case err := <-logWatcher.ErrCh():
			timer.Stop()
			return nil, err
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}

	if err := logWatcher.Err(); err != nil {
		return nil, err
	}

	if err := verifyContainerMountRootInode(ctx, t.Client, pod, containerName, spec.mountPath); err != nil {
		return nil, err
	}

	finalState, err := t.InspectMountOptions(ctx, pod, containerName)
	if err != nil {
		return nil, err
	}
	if finalState.WorkerPID <= 0 || finalState.WorkerPID == oldWorkerPID {
		return nil, fmt.Errorf("worker PID did not update after SIGHUP (still %d)", finalState.WorkerPID)
	}
	if !finalState.Supported {
		return nil, fmt.Errorf("unable to verify restarted worker %d: %s", finalState.WorkerPID, finalState.Reason)
	}
	if !equalNormalizedOptions(finalState.CurrentOptions, targetOpts) {
		return nil, &MountOptionsValidationError{
			Msg: fmt.Sprintf("active worker options rolled back or did not match target options (active=%v, expected=%v)", finalState.CurrentOptions, targetOpts),
		}
	}

	actionMsg := fmt.Sprintf("[%s] Temporarily updated debug mount options (worker PID %d -> %d)", pod.Name, oldWorkerPID, finalState.WorkerPID)
	if req.Reset {
		actionMsg = fmt.Sprintf("[%s] Reset debug mount options to pod spec baseline (worker PID %d -> %d)", pod.Name, oldWorkerPID, finalState.WorkerPID)
	}
	logStep("Mount options applied smoothly (new worker PID=%d)", finalState.WorkerPID)
	if err := t.Client.CreateEvent(ctx, *pod, corev1.EventTypeNormal, "DebugMountOptions", actionMsg); err != nil {
		log.Info("failed to create DebugMountOptions event", "pod", pod.Name, "error", err)
	}

	return &ApplyMountOptionsResult{
		State: finalState,
		Logs:  logs,
	}, nil
}

type mountRestartLogWatcher struct {
	cancel    context.CancelFunc
	rc        io.ReadCloser
	closeOnce sync.Once
	errCh     chan error
	doneCh    chan struct{}
	mu        sync.Mutex
	err       error
}

func startMountRestartLogWatcher(ctx context.Context, client *k8s.K8sClient, namespace, podName, containerName string, maxDuration time.Duration) *mountRestartLogWatcher {
	if client == nil {
		return nil
	}
	watchCtx, cancel := withDefaultTimeout(ctx, maxDuration)
	var zero int64
	rc, err := client.CoreV1().Pods(namespace).GetLogs(podName, &corev1.PodLogOptions{
		Container: containerName,
		Follow:    true,
		TailLines: &zero,
	}).Stream(watchCtx)
	if err != nil {
		cancel()
		log.Info("failed to stream mount restart logs", "pod", podName, "container", containerName, "error", err)
		return nil
	}
	return newMountRestartLogWatcher(watchCtx, cancel, rc)
}

func newMountRestartLogWatcher(ctx context.Context, cancel context.CancelFunc, rc io.ReadCloser) *mountRestartLogWatcher {
	w := &mountRestartLogWatcher{
		cancel: cancel,
		rc:     rc,
		errCh:  make(chan error, 1),
		doneCh: make(chan struct{}),
	}
	go func() {
		defer close(w.doneCh)
		defer w.closeReader()

		reader := bufio.NewReaderSize(rc, 4096)
		var buf strings.Builder
		for {
			line, readErr := reader.ReadString('\n')
			if line != "" {
				if len(line) > maxRestartLogBufferBytes {
					line = line[len(line)-maxRestartLogBufferBytes:]
				}
				if buf.Len()+len(line) > maxRestartLogBufferBytes {
					combined := buf.String() + line
					cut := combined[len(combined)-maxRestartLogBufferBytes:]
					if nl := strings.IndexByte(cut, '\n'); nl >= 0 && nl+1 < len(cut) {
						cut = cut[nl+1:]
					}
					buf.Reset()
					buf.WriteString(cut)
				} else {
					buf.WriteString(line)
				}
				if strings.Contains(line, sidecarFuseBusyMarker) ||
					strings.Contains(line, mountArgsFlushFailedMarker) ||
					strings.Contains(line, mountArgsRollbackMarker) {
					if checkErr := checkMountRestartLogErrors(buf.String()); checkErr != nil {
						w.mu.Lock()
						w.err = checkErr
						w.mu.Unlock()
						w.errCh <- checkErr
						return
					}
				}
			}
			if readErr != nil || ctx.Err() != nil {
				return
			}
		}
	}()
	return w
}

func (w *mountRestartLogWatcher) closeReader() {
	w.closeOnce.Do(func() {
		_ = w.rc.Close()
	})
}

func (w *mountRestartLogWatcher) Close() {
	if w == nil {
		return
	}
	w.cancel()
	w.closeReader()
	<-w.doneCh
}

func (w *mountRestartLogWatcher) Err() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

func (w *mountRestartLogWatcher) ErrCh() <-chan error {
	if w == nil {
		return nil
	}
	return w.errCh
}

func (t *MountOptionsTuner) waitForWorkerReplacement(
	ctx context.Context,
	pod *corev1.Pod,
	containerName string,
	mountPath string,
	oldWorkerPID int,
	pollInterval time.Duration,
	logWatcher *mountRestartLogWatcher,
) (int, error) {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	confPath := path.Join(mountPath, ".jfsconfig")
	var lastErr error
	for {
		if err := logWatcher.Err(); err != nil {
			return 0, err
		}

		conf, err := readContainerJfsConfig(ctx, t.Client, pod, containerName, confPath)
		if err != nil {
			lastErr = err
		} else if conf.Pid > 0 && conf.Pid != oldWorkerPID {
			if inodeErr := verifyContainerMountRootInode(ctx, t.Client, pod, containerName, mountPath); inodeErr == nil {
				return conf.Pid, nil
			} else {
				lastErr = inodeErr
			}
		}

		select {
		case err := <-logWatcher.ErrCh():
			return 0, err
		case <-ctx.Done():
			if lastErr != nil {
				return 0, fmt.Errorf("timeout waiting for mount worker %d to restart: %v", oldWorkerPID, lastErr)
			}
			return 0, fmt.Errorf("timeout waiting for mount worker %d to restart", oldWorkerPID)
		case <-ticker.C:
		}
	}
}
