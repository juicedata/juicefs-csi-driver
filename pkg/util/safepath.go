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

// Copied and adapted from kubelet safe subpath implementation:
// https://github.com/kubernetes/kubernetes/blob/master/pkg/volume/util/subpath/subpath_linux.go

package util

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/unix"
)

// SafeOpenSubPath traverses subPath under baseDir step-by-step using openat(O_NOFOLLOW),
// rejecting ".." components and symlinks. On Linux it returns an open fd and /proc/<pid>/fd/<fd>
// for TOCTOU-safe bind mounts; caller must close fd if >= 0.
func SafeOpenSubPath(baseDir, subPath string) (int, string, error) {
	if strings.ContainsRune(subPath, '\x00') {
		return -1, "", fmt.Errorf("invalid subPath %q: contains NUL byte", subPath)
	}
	var parts []string
	for _, p := range strings.Split(subPath, "/") {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return -1, "", fmt.Errorf("invalid subPath %q: must not contain '..'", subPath)
		}
		parts = append(parts, p)
	}

	curFD, err := unix.Open(baseDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, "", err
	}
	for i, part := range parts {
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
		if i < len(parts)-1 {
			flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
		}
		nextFD, err := unix.Openat(curFD, part, flags, 0)
		_ = unix.Close(curFD)
		if err != nil {
			return -1, "", fmt.Errorf("open %q in %q: %w", part, subPath, err)
		}
		curFD = nextFD
	}
	if runtime.GOOS != "linux" {
		_ = unix.Close(curFD)
		return -1, filepath.Join(append([]string{baseDir}, parts...)...), nil
	}
	return curFD, fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), curFD), nil
}
