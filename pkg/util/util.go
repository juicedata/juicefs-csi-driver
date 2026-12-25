/*
Copyright 2018 The Kubernetes Authors.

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

package util

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/klog/v2"
	"k8s.io/utils/io"
	"k8s.io/utils/mount"
)

const (
	maxListTries                         = 3
	expectedAtLeastNumFieldsPerMountInfo = 10
	procMountInfoPath                    = "/proc/self/mountinfo"
)

var (
	utilLog = klog.NewKlogr().WithName("util")
)

type mountInfo struct {
	// Unique ID for the mount (maybe reused after umount).
	id int
	// The ID of the parent mount (or of self for the root of this mount namespace's mount tree).
	parentID int
	// The value of `st_dev` for files on this filesystem.
	majorMinor string
	// The pathname of the directory in the filesystem which forms the root of this mount.
	root string
	// Mount source, filesystem-specific information. e.g. device, tmpfs name.
	source string
	// Mount point, the pathname of the mount point.
	mountPoint string
	// Optional fieds, zero or more fields of the form "tag[:value]".
	optionalFields []string
	// The filesystem type in the form "type[.subtype]".
	fsType string
	// Per-mount options.
	mountOptions []string
	// Per-superblock options.
	superOptions []string
}

func ParseEndpoint(endpoint string) (string, string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", "", fmt.Errorf("could not parse endpoint: %v", err)
	}

	addr := path.Join(u.Host, filepath.FromSlash(u.Path))

	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "tcp":
	case "unix":
		addr = path.Join("/", addr)
		if err := os.Remove(addr); err != nil && !os.IsNotExist(err) {
			return "", "", fmt.Errorf("could not remove unix domain socket %q: %v", addr, err)
		}
	default:
		return "", "", fmt.Errorf("unsupported protocol: %s", scheme)
	}

	return scheme, addr, nil
}

func startsWithBackstep(rel string) bool {
	// normalize to / and check for ../
	return rel == ".." || strings.HasPrefix(filepath.ToSlash(rel), "../")
}

func pathWithinBase(fullPath, basePath string) bool {
	rel, err := filepath.Rel(basePath, fullPath)
	if err != nil {
		return false
	}
	return !startsWithBackstep(rel)
}

func parseMountInfo(filename string) ([]mountInfo, error) {
	content, err := io.ConsistentRead(filename, maxListTries)
	if err != nil {
		return []mountInfo{}, err
	}
	contentStr := string(content)
	infos := []mountInfo{}

	for _, line := range strings.Split(contentStr, "\n") {
		if line == "" {
			// the last split() item is empty string following the last \n
			continue
		}
		// See `man proc` for authoritative description of format of the file.
		fields := strings.Fields(line)
		if len(fields) < expectedAtLeastNumFieldsPerMountInfo {
			return nil, fmt.Errorf("wrong number of fields in (expected at least %d, got %d): %s", expectedAtLeastNumFieldsPerMountInfo, len(fields), line)
		}
		id, err := strconv.Atoi(fields[0])
		if err != nil {
			return nil, err
		}
		parentID, err := strconv.Atoi(fields[1])
		if err != nil {
			return nil, err
		}
		info := mountInfo{
			id:           id,
			parentID:     parentID,
			majorMinor:   fields[2],
			root:         fields[3],
			mountPoint:   fields[4],
			mountOptions: strings.Split(fields[5], ","),
		}
		// All fields until "-" are "optional fields".
		i := 6
		for ; i < len(fields) && fields[i] != "-"; i++ {
			info.optionalFields = append(info.optionalFields, fields[i])
		}
		// Parse the rest 3 fields.
		i += 1
		if len(fields)-i < 3 {
			return nil, fmt.Errorf("expect 3 fields in %s, got %d", line, len(fields)-i)
		}
		info.fsType = fields[i]
		info.source = fields[i+1]
		info.superOptions = strings.Split(fields[i+2], ",")
		infos = append(infos, info)
	}
	return infos, nil
}

func searchMountPoints(hostSource, mountInfoPath string) ([]string, error) {
	mis, err := parseMountInfo(mountInfoPath)
	if err != nil {
		return nil, err
	}

	var (
		mountID                      int
		rootPath, majorMinor, fsType string
	)
	// Finding the underlying root path and major:minor if possible.
	// We need search in backward order because it's possible for later mounts
	// to overlap earlier mounts.
	for i := len(mis) - 1; i >= 0; i-- {
		if hostSource == mis[i].mountPoint || pathWithinBase(hostSource, mis[i].mountPoint) {
			// If it's a mount point or path under a mount point.
			mountID = mis[i].id
			rootPath = filepath.Join(mis[i].root, strings.TrimPrefix(hostSource, mis[i].mountPoint))
			majorMinor = mis[i].majorMinor
			fsType = mis[i].fsType
			break
		}
	}

	if rootPath == "" || majorMinor == "" {
		return nil, fmt.Errorf("failed to get root path and major:minor for %s", hostSource)
	}

	var refs []string
	for _, mi := range mis {
		if mi.id == mountID {
			// Ignore mount entry for mount source itself.
			continue
		}
		if mi.majorMinor == majorMinor && mi.fsType == fsType {
			// NOTE: CAN ONLY BE USED HERE!!!
			// add all the same sources
			refs = append(refs, mi.mountPoint)
		}
	}
	return refs, nil
}

// GetMountDeviceRefs Get all mountpoints whose source is the device of `pathname` mountpoint,
// the `pathname` will be excluded.
// The `pathname` must be a mountpoint, and if the `corrupted` is true,
// the `pathname` is a corrupted mountpoint.
func GetMountDeviceRefs(pathname string, corrupted bool) ([]string, error) {
	var realpath string
	var err error

	if corrupted { // Corrupted mountpoint will fail in Lstat which is used by filepath.EvalSymlinks()
		pathname = strings.TrimSuffix(pathname, string(filepath.Separator))
		realpath, err = filepath.EvalSymlinks(filepath.Dir(pathname))
		if err != nil {
			return nil, err
		}
		realpath = filepath.Join(realpath, filepath.Base(pathname))
	} else if realpath, err = filepath.EvalSymlinks(pathname); err != nil {
		return nil, err
	}
	return searchMountPoints(realpath, procMountInfoPath)
}

// ContainsString checks if a string is in a string slice.
func ContainsString(slice []string, s string) bool {
	for _, item := range slice {
		if item == s {
			return true
		}
	}
	return false
}

// EqualStringLists reports whether a and b contain the same elements,
// ignoring order but preserving duplicate counts.
func EqualStringLists(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[string]int, len(a))
	for _, s := range a {
		counts[s]++
	}
	for _, s := range b {
		if counts[s] == 0 {
			return false
		}
		counts[s]--
	}
	return true
}

// ContainsPrefix String checks if a string slice contains a string with a given prefix
func ContainsPrefix(slice []string, s string) bool {
	for _, item := range slice {
		if strings.HasPrefix(item, s) {
			return true
		}
	}
	return false
}

func ContainSubString(slice []string, s string) bool {
	for _, item := range slice {
		if strings.Contains(item, s) {
			return true
		}
	}
	return false
}

func GetReferenceKey(target string) string {
	h := sha256.New()
	h.Write([]byte(target))
	return fmt.Sprintf("juicefs-%x", h.Sum(nil))[:63]
}

// GetTimeAfterDelay get time which after delay
func GetTimeAfterDelay(delayStr string) (string, error) {
	delay, err := time.ParseDuration(delayStr)
	if err != nil {
		return "", err
	}
	// RFC3339 in UTC so the timestamp carries its zone and round-trips regardless of local timezone.
	return time.Now().UTC().Add(delay).Format(time.RFC3339), nil
}

// GetTime accepts RFC3339 and the legacy zone-less layout, which was written in
// local time and so must be parsed in local time to avoid a UTC-offset shift.
func GetTime(str string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, str); err == nil {
		return t, nil
	}
	return time.ParseInLocation("2006-01-02 15:04:05", str, time.Local)
}

func QuoteForShell(cmd string) string {
	if strings.Contains(cmd, "(") {
		cmd = strings.ReplaceAll(cmd, "(", "\\(")
	}
	if strings.Contains(cmd, ")") {
		cmd = strings.ReplaceAll(cmd, ")", "\\)")
	}
	return cmd
}

func StripReadonlyOption(options []string) []string {
	news := make([]string, 0)
	for _, option := range options {
		if option != "ro" && option != "read-only" {
			news = append(news, option)
		}
	}
	return news
}

func StripPasswd(uri string) string {
	p := strings.Index(uri, "@")
	if p < 0 {
		return uri
	}
	sp := strings.Index(uri, "://")
	cp := strings.Index(uri[sp+3:], ":")
	if cp < 0 || sp+3+cp > p {
		return uri
	}
	return uri[:sp+3+cp] + ":****" + uri[p:]
}

var letterRunes = []rune("abcdefghijklmnopqrstuvwxyz")

func RandStringRunes(n int) string {
	b := make([]rune, n)
	r := rand.New(rand.NewSource(time.Now().UnixNano()))
	for i := range b {
		b[i] = letterRunes[r.Intn(len(letterRunes))]
	}
	return string(b)
}

func DoWithTimeout(parent context.Context, timeout time.Duration, f func(ctx context.Context) error) error {
	subCtx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	doneCh := make(chan error, 1)
	go func() {
		doneCh <- f(subCtx)
	}()

	select {
	case <-parent.Done():
		return parent.Err()
	case <-subCtx.Done():
		return errors.New("function timeout")
	case err := <-doneCh:
		return err
	}
}

func CheckDynamicPV(name string) (bool, error) {
	return regexp.Match("pvc-\\w{8}(-\\w{4}){3}-\\w{12}", []byte(name))
}

func UmountPath(ctx context.Context, sourcePath string, lazy bool) error {
	log := GenLog(ctx, utilLog, "Umount")
	var (
		out []byte
		err error
	)
	if lazy {
		out, err = exec.CommandContext(ctx, "umount", "-l", sourcePath).CombinedOutput()
	} else {
		out, err = exec.CommandContext(ctx, "umount", sourcePath).CombinedOutput()
	}
	if err == nil ||
		strings.Contains(string(out), "not mounted") ||
		strings.Contains(string(out), "mountpoint not found") ||
		strings.Contains(string(out), "no mount point specified") {
		return nil
	}
	log.Error(err, "Could not unmount", "lazy umount", lazy, "path", sourcePath, "out", string(out))
	return err
}

func GetMountPathOfSidecar(pod corev1.Pod, containerName string) (string, string, error) {
	if pod.Labels[common.InjectSidecarDone] != "true" {
		return "", "", fmt.Errorf("pod %v has no sidecar", pod.Name)
	}
	containers := pod.Spec.InitContainers
	containers = append(containers, pod.Spec.Containers...)
	for _, container := range containers {
		if container.Name == containerName {
			if len(container.Command) < 3 {
				return "", "", fmt.Errorf("get error sidecar command:%v", container.Command)
			}
			return parseMntPath(container.Command[2])
		}
	}
	return "", "", fmt.Errorf("pod %v has no mount sidecar", pod.Name)
}

func GetMountPathOfPod(pod corev1.Pod) (string, string, error) {
	if len(pod.Spec.Containers) == 0 {
		return "", "", fmt.Errorf("pod %v has no container", pod.Name)
	}
	cmd := pod.Spec.Containers[0].Command
	if len(cmd) < 3 {
		return "", "", fmt.Errorf("get error pod command:%v", cmd)
	}
	sourcePath, volumeId, err := parseMntPath(cmd[2])
	if err != nil {
		return "", "", err
	}
	return sourcePath, volumeId, nil
}

// parseMntPath return mntPath, volumeId (/jfs/volumeId, volumeId err)
func parseMntPath(cmd string) (string, string, error) {
	cmds := strings.Split(cmd, "\n")
	mountCmd := cmds[len(cmds)-1]
	args := strings.Fields(mountCmd)
	if args[0] == "exec" {
		args = args[1:]
	}
	if len(args) < 3 || (!strings.HasPrefix(args[2], "/jfs") && !strings.HasPrefix(args[2], "/mnt/jfs")) {
		return "", "", fmt.Errorf("err cmd:%s", cmd)
	}
	argSlice := strings.Split(args[2], "/")
	if len(argSlice) < 3 {
		return "", "", fmt.Errorf("err mntPath:%s", args[2])
	}
	return args[2], argSlice[2], nil
}

// CheckExpectValue Check if the key has the expected value
func CheckExpectValue(m map[string]string, key string, targetValue string) bool {
	if len(m) == 0 {
		return false
	}
	if v, ok := m[key]; ok {
		return v == targetValue
	}
	return false
}

// ImageResol check if image contains CE or EE
// ce image starts with "ce-" (latest image is CE)
// ee image starts with "ee-"
// Compatible with previous images: has both ce and ee
func ImageResol(image string) (hasCE, hasEE bool) {
	images := strings.Split(image, ":")
	if len(images) < 2 {
		// if image has no tag, it is CE
		return true, false
	}
	tag := images[1]
	if tag == "latest" {
		return true, false
	}
	if strings.HasPrefix(tag, "ee-") {
		return false, true
	}
	if strings.HasPrefix(tag, "ce-") {
		return true, false
	}
	return true, true
}

func GetDiskUsage(path string) (uint64, uint64, uint64, uint64) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err == nil {
		// in bytes
		blockSize := uint64(stat.Bsize)
		totalSize := blockSize * stat.Blocks
		freeSize := blockSize * stat.Bfree
		totalFiles := stat.Files
		freeFiles := stat.Ffree
		return totalSize, freeSize, totalFiles, freeFiles
	} else {
		utilLog.Error(err, "GetDiskUsage: syscall.Statfs failed")
		return 1, 1, 1, 1
	}
}

func NewPrometheus(nodeName string) (prometheus.Registerer, *prometheus.Registry) {
	registry := prometheus.NewRegistry() // replace default so only JuiceFS metrics are exposed
	registerer := prometheus.WrapRegistererWithPrefix("juicefs_", prometheus.WrapRegistererWith(prometheus.Labels{"node_name": nodeName}, registry))
	return registerer, registry
}

func ParsePercentageToFloat(value string) (float64, error) {
	value = strings.TrimSpace(value)
	if !strings.HasSuffix(value, "%") {
		return 0, fmt.Errorf("percentage must end with %%")
	}
	value = strings.TrimSpace(strings.TrimSuffix(value, "%"))
	if value == "" {
		return 0, fmt.Errorf("empty percentage")
	}
	percentage, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0, err
	}
	if percentage < 0 || math.IsInf(percentage, 0) || math.IsNaN(percentage) {
		return 0, fmt.Errorf("percentage must be a non-negative number")
	}
	return percentage, nil
}

// ParseToBytes parses a string with a unit suffix (e.g. "1M", "2G") to bytes.
// default unit is M
func ParseToBytes(value string) (uint64, error) {
	if len(value) == 0 {
		return 0, nil
	}
	s := value
	unit := byte('M')
	if c := s[len(s)-1]; c < '0' || c > '9' {
		unit = c
		s = s[:len(s)-1]
	}
	val, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("cannot parse %s to bytes", value)
	}
	var shift int
	switch unit {
	case 'B':
	case 'k', 'K':
		shift = 10
	case 'm', 'M':
		shift = 20
	case 'g', 'G':
		shift = 30
	case 't', 'T':
		shift = 40
	case 'p', 'P':
		shift = 50
	case 'e', 'E':
		shift = 60
	default:
		return 0, fmt.Errorf("cannot parse %s to bytes, invalid unit", value)
	}
	val *= float64(uint64(1) << shift)

	return uint64(val), nil
}

func Exists(path string) (bool, error) {
	return mount.PathExists(path)
}

func MkdirIfNotExist(ctx context.Context, mntPath string) (err error) {
	return DoWithTimeout(ctx, 3*time.Second, func(ctx context.Context) error {
		exist, err := Exists(mntPath)
		if exist {
			// a corrupted mount point is reported as existing together with its error;
			// keep the old contract and let the caller go on to recreate the mount pod
			return nil
		}
		if err != nil {
			return err
		}
		return os.MkdirAll(mntPath, 0777)
	})
}

type ClientVersion struct {
	IsCe    bool
	Nightly bool
	Dev     bool
	Major   int
	Minor   int
	Patch   int
}

const ceImageRegex = `ce-v(\d+)\.(\d+)\.(\d+)`
const eeImageRegex = `ee-(\d+)\.(\d+)\.(\d+)`
const ceVersionRegex = `version (\d+)\.(\d+)\.(\d+)+`
const ceDevVersionRegex = `version (\d+)\.(\d+)\.(\d+)-dev`
const eeVersionRegex = `version (\d+)\.(\d+)\.(\d+) `

func (v ClientVersion) LessThan(o ClientVersion) bool {
	if o.Dev {
		// dev version is always greater
		return true
	}
	if v.Dev {
		return false
	}
	if v.Major != o.Major {
		return v.Major < o.Major
	}
	if v.Minor != o.Minor {
		return v.Minor < o.Minor
	}
	return v.Patch < o.Patch
}

func parseClientVersionFromImage(image string) ClientVersion {
	if image == "" {
		return ClientVersion{}
	}
	// Strip digest so "repo:tag@sha256:..." / "repo@sha256:..." are handled correctly.
	if at := strings.LastIndex(image, "@"); at >= 0 {
		image = image[:at]
	}
	// Tag lives in the last path component. Splitting the whole reference on the first
	// ":" breaks images whose registry includes a port, e.g.
	// "registry.example.com:5000/juicedata/mount:ce-v1.2.3".
	name := image
	if slash := strings.LastIndex(image, "/"); slash >= 0 {
		name = image[slash+1:]
	}
	imageSplits := strings.SplitN(name, ":", 2)
	if len(imageSplits) < 2 {
		// latest
		return ClientVersion{IsCe: true, Major: math.MaxInt32}
	}
	tag := imageSplits[1]
	version := ClientVersion{Dev: true}
	var re *regexp.Regexp

	if strings.HasPrefix(tag, "ce-") {
		version.IsCe = true
		re = regexp.MustCompile(ceImageRegex)
	} else if strings.HasPrefix(tag, "ee-") {
		version.IsCe = false
		re = regexp.MustCompile(eeImageRegex)
	}

	if strings.Contains(tag, "nightly") {
		version.Nightly = true
		return version
	}

	if re != nil {
		matches := re.FindStringSubmatch(tag)
		if len(matches) == 4 {
			version.Major, _ = strconv.Atoi(matches[1])
			version.Minor, _ = strconv.Atoi(matches[2])
			version.Patch, _ = strconv.Atoi(matches[3])
			version.Dev = false
		}
	}

	return version
}

func parseClientVersion(ce bool, version string) ClientVersion {
	v := ClientVersion{IsCe: ce}
	var re *regexp.Regexp
	if !ce {
		re = regexp.MustCompile(eeVersionRegex)
	} else {
		if strings.Contains(version, "dev") {
			re = regexp.MustCompile(ceDevVersionRegex)
			v.Dev = true
		} else {
			re = regexp.MustCompile(ceVersionRegex)
		}
	}

	matches := re.FindStringSubmatch(version)
	if len(matches) == 4 {
		v.Major, _ = strconv.Atoi(matches[1])
		v.Minor, _ = strconv.Atoi(matches[2])
		v.Patch, _ = strconv.Atoi(matches[3])
	}
	return v
}

func SupportUpgradeRecreate(ce bool, version string) bool {
	v := parseClientVersion(ce, version)
	return supportFusePass(v)
}

func SupportUpgradeBinary(ce bool, version string) bool {
	v := parseClientVersion(ce, version)
	return supportUpgradeBinary(v)
}

func SupportQuotaPathCreate(ce bool, version string) bool {
	if version == "" || strings.Contains(version, "nightly") {
		return true
	}
	v := parseClientVersion(ce, version)
	if ce {
		return !v.LessThan(ClientVersion{IsCe: true, Major: 1, Minor: 3, Patch: 0})
	}
	return !v.LessThan(ClientVersion{IsCe: false, Major: 5, Minor: 2, Patch: 0})
}

func SupportConfigEncrypt(image string) bool {
	if image == "" || strings.Contains(image, "nightly") {
		return true
	}
	v := parseClientVersionFromImage(image)
	return !v.LessThan(ClientVersion{IsCe: false, Major: 5, Minor: 1, Patch: 0})
}

func SupportFusePass(pod *corev1.Pod) bool {
	if pod == nil {
		return false
	}
	if len(pod.Spec.Containers) == 0 {
		return false
	}

	if pod.Spec.Containers[0].Lifecycle != nil && pod.Spec.Containers[0].Lifecycle.PreStop != nil && pod.Spec.Containers[0].Lifecycle.PreStop.Exec != nil {
		prestopCmd := pod.Spec.Containers[0].Lifecycle.PreStop.Exec.Command
		for _, cmd := range prestopCmd {
			if strings.Contains(cmd, "umount") {
				return false
			}
		}
	}

	image := pod.Spec.Containers[0].Image
	v := parseClientVersionFromImage(image)
	if v.Nightly {
		return true
	}
	if v.Dev {
		return true
	}
	return supportFusePass(v)
}

func ImageSupportBinary(image string) bool {
	v := parseClientVersionFromImage(image)
	if v.Nightly {
		return true
	}
	if v.Dev {
		return true
	}
	return supportUpgradeBinary(v)
}

func ImageSupportSidecarRestartArgs(image string) bool {
	v := parseClientVersionFromImage(image)
	if v.Nightly || v.Dev {
		return true
	}
	return !v.LessThan(ClientVersion{Major: 5, Minor: 4, Patch: 3})
}

func supportFusePass(v ClientVersion) bool {
	ceFuseVersion := ClientVersion{
		IsCe:  true,
		Dev:   false,
		Major: 1,
		Minor: 2,
		Patch: 1,
	}
	eeFuseVersion := ClientVersion{
		IsCe:  false,
		Dev:   false,
		Major: 5,
		Minor: 1,
		Patch: 0,
	}
	if v.IsCe {
		return !v.LessThan(ceFuseVersion)
	}
	return !v.LessThan(eeFuseVersion)
}

func supportUpgradeBinary(v ClientVersion) bool {
	ceFuseVersion := ClientVersion{
		IsCe:  true,
		Dev:   false,
		Major: 1,
		Minor: 2,
		Patch: 0,
	}
	eeFuseVersion := ClientVersion{
		IsCe:  false,
		Dev:   false,
		Major: 5,
		Minor: 0,
		Patch: 0,
	}
	if v.IsCe {
		return !v.LessThan(ceFuseVersion)
	}
	return !v.LessThan(eeFuseVersion)
}

type JuiceConf struct {
	Meta struct {
		Sid  uint64
		Args string
	}
	Version   string
	Pid       int
	PPid      int
	CommPath  string // e.g. /tmp/fuse_fd_comm.355135
	StatePath string
}

func ParseConfig(conf []byte) (*JuiceConf, error) {
	var juiceConf JuiceConf
	err := json.Unmarshal(conf, &juiceConf)
	if err != nil {
		klog.Errorf("ParseConfig: %v", err)
		return nil, err
	}
	return &juiceConf, nil
}

func ContainsEnv(envs []corev1.EnvVar, key string) bool {
	for _, env := range envs {
		if env.Name == key {
			return true
		}
	}
	return false
}

func ContainsVolumes(volumes []corev1.Volume, name string) bool {
	for _, volume := range volumes {
		if volume.Name == name {
			return true
		}
	}
	return false
}
func ContainsVolumeDevices(vds []corev1.VolumeDevice, name string) bool {
	for _, vd := range vds {
		if vd.Name == name {
			return true
		}
	}
	return false
}
func ContainsVolumeMounts(vms []corev1.VolumeMount, name string) bool {
	for _, vm := range vms {
		if vm.Name == name {
			return true
		}
	}
	return false
}

func GetMountOptionsOfPod(pod *corev1.Pod) []string {
	if len(pod.Spec.Containers) == 0 {
		return nil
	}
	return getMountOptions(pod.Spec.Containers[0].Command)
}

func GetMountOptionsOfContainer(container *corev1.Container) []string {
	if container == nil {
		return nil
	}
	return getMountOptions(container.Command)
}

func getMountOptions(cmd []string) []string {
	if len(cmd) < 3 {
		return nil
	}
	line := strings.TrimSpace(cmd[2])
	line = line[strings.LastIndexByte(line, '\n')+1:]
	if _, arg, ok := strings.Cut(line, " -o '"); ok {
		if !strings.HasSuffix(arg, "'") {
			return nil
		}
		value := strings.TrimSuffix(arg, "'")
		if strings.Contains(strings.ReplaceAll(value, "'\\''", ""), "'") {
			return nil
		}
		return strings.Split(strings.ReplaceAll(value, "'\\''", "'"), ",")
	}
	mountCmds := strings.Fields(line)
	// not valid cmd
	if len(mountCmds) < 3 {
		return nil
	}
	// not valid cmd
	if mountCmds[len(mountCmds)-2] != "-o" || strings.ContainsAny(mountCmds[len(mountCmds)-1], "'\"") {
		return nil
	}
	return strings.Split(mountCmds[len(mountCmds)-1], ",")
}

// GetJfsInternalFileName returns the correct filename for JuiceFS internal files
// (e.g., .accesslog, .stats, .config) based on whether prefix-internal option is set.
// If prefix-internal is set in mount options, it returns ".jfs.<filename>" (e.g., ".jfs.accesslog")
// Otherwise, it returns the original filename (e.g., ".accesslog")
func GetJfsInternalFileName(pod *corev1.Pod, fileName string) string {
	options := GetMountOptionsOfPod(pod)
	return getJfsInternalFileName(options, fileName)
}

func GetJfsInternalFileNameOfContainer(container *corev1.Container, fileName string) string {
	return getJfsInternalFileName(GetMountOptionsOfContainer(container), fileName)
}

func getJfsInternalFileName(options []string, fileName string) string {
	if options == nil {
		return fileName
	}
	for _, option := range options {
		if strings.HasPrefix(option, "prefix-internal") {
			// prefix-internal option is set, use .jfs prefix
			return ".jfs" + fileName
		}
	}
	return fileName
}

func ToPtr[T any](v T) *T {
	return &v
}

func CpNotNil[T any](s, d *T) *T {
	if s != nil {
		return s
	}
	return d
}

func CpNotEmpty(s, d string) string {
	if s != "" {
		return s
	}
	return d
}

func MergeMap(s, d map[string]string) map[string]string {
	if d == nil {
		return s
	}
	for k, v := range s {
		d[k] = v
	}
	return d
}

func SortBy[T any](slice []T, less func(i, j int) bool) {
	if slice == nil {
		return
	}
	sort.Slice(slice, less)
}

func DeDuplicate(target []string) []string {
	if len(target) <= 1 {
		return target
	}
	var result []string
	m := make(map[string]struct{})
	for _, t := range target {
		if _, ok := m[t]; !ok {
			result = append(result, t)
			m[t] = struct{}{}
		}
	}
	return result
}

func ParseSubdirFromMountOptions(mountOptions []string) string {
	for _, option := range mountOptions {
		if strings.HasPrefix(option, "subdir=") {
			parts := strings.SplitN(option, "=", 2)
			if len(parts) == 2 {
				return parts[1]
			}
		}
	}
	return ""
}

func IsConfigEncrypted(initconfig string) bool {
	if initconfig == "" {
		return false
	}

	config := map[string]interface{}{}
	if err := json.Unmarshal([]byte(initconfig), &config); err != nil {
		utilLog.Error(err, "IsConfigEncrypted: json.Unmarshal failed", "config", config)
		return false
	}
	if v, ok := config["encryptkeys"]; ok {
		if encrypt, ok := v.(bool); ok {
			return encrypt
		}
		utilLog.Error(nil, "IsConfigEncrypted: config[encryptkeys] is not a bool", "config", config)
		return false
	}
	return false
}

func CopySlice[T any](src []T) []T {
	if len(src) == 0 {
		return nil
	}
	newSlice := make([]T, len(src))
	copy(newSlice, src)
	return newSlice
}

var (
	reNonPrintable = regexp.MustCompile(`[^\x20-\x7E]`)
	reEscapedNull  = regexp.MustCompile(`\\x[0-9a-fA-F]{2}`)
)

func RemoveIllegalChars(s string) string {
	s = reEscapedNull.ReplaceAllString(s, "")
	// Remove all non-printable characters
	return strings.TrimSpace(reNonPrintable.ReplaceAllString(s, ""))
}

func EnsureSnapshotHandle(snapshotId, sourceVolumeId string) string {
	return fmt.Sprintf("%s|%s", snapshotId, sourceVolumeId)
}

func ParseSnapshotHandle(snapshotHandle string) (snapshotId string, sourceVolumeId string, err error) {
	snapshotId, sourceVolumeId, ok := strings.Cut(snapshotHandle, "|")
	if !ok || snapshotId == "" || sourceVolumeId == "" {
		return "", "", fmt.Errorf("invalid snapshot ID format: %s, expected format: snapshot-uid|source-volume-id", snapshotHandle)
	}
	return snapshotId, sourceVolumeId, nil
}
