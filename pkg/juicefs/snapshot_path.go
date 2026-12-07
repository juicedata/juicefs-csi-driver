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
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/juicedata/juicefs-csi-driver/pkg/config"
)

func relativeSnapshotPath(root, absolute string) (string, error) {
	if root == absolute {
		return "", fmt.Errorf("volume directory is the root of the snapshot Job mount")
	}
	if relative, ok := strings.CutPrefix(absolute, strings.TrimSuffix(root, "/")+"/"); ok {
		return relative, nil
	}
	return "", fmt.Errorf("directory %q is outside the snapshot Job mount %q", absolute, root)
}

func snapshotVolumePath(volume config.JfsSetting, options []string, unknownPVC bool) (string, error) {
	root, err := config.GlobalConfig.SnapshotSubdir(volume, options, unknownPVC)
	if err != nil {
		return "", err
	}
	if slices.Contains(strings.Split(volume.SubPath, "/"), "..") {
		return "", fmt.Errorf("invalid volume subPath %q", volume.SubPath)
	}
	return path.Join(root, volume.SubPath), nil
}
