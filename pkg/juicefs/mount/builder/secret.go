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
	"slices"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/juicedata/juicefs-csi-driver/pkg/common"
)

const (
	checkMountScriptName = "check_mount.sh"
	// checkMountScriptDir is the directory where the check mount script is mounted.
	// We mount the entire secret directory instead of using subPath to avoid the
	// race condition with projected volumes (kubernetes/kubernetes#63726).
	checkMountScriptDir  = "/jfs-scripts"
	checkMountScriptPath = checkMountScriptDir + "/" + checkMountScriptName
)

var (
	checkMountScriptContent = `ConditionPathIsMountPoint="$1"
count=0
while ! mount | grep $ConditionPathIsMountPoint | grep JuiceFS
do
    sleep 3
    count=¬expr $count + 1¬
    if test $count -eq 20
    then
        echo "timed out!"
        exit 1
    fi
done
echo "$(date "+%Y-%m-%d %H:%M:%S")"
echo "succeed in checking mount point $ConditionPathIsMountPoint"
if [ -n "${subpath}" ]; then
	if [ -n "${capacity}" ]; then
		if [ "${community}" == ce ]; then
			echo "set quota in ${subpath}"
			/usr/local/bin/juicefs quota > /dev/null; 
			if [ $? -eq 0 ]; then 
				timeout 5 /usr/local/bin/juicefs quota set "${metaurl}" --path "${quotaPath}" --capacity ${capacity} &
			fi 
		fi
		if [ "${community}" == ee ]; then
			echo "set quota in ${subpath}"
			/usr/bin/juicefs quota > /dev/null; if [ $? -eq 0 ]; then timeout 5 /usr/bin/juicefs quota set "${name}" --path "${quotaPath}" --capacity ${capacity}; fi;
		fi
	fi
fi
`
)

func SidecarSecretName(claim string) string {
	return claim + "-jfs-secret"
}

func UsesSidecarScript(container *corev1.Container, volumes []corev1.Volume, claim string) bool {
	for _, v := range volumes {
		if v.Secret == nil || v.Secret.SecretName != SidecarSecretName(claim) {
			continue
		}
		for _, mount := range container.VolumeMounts {
			if mount.Name != v.Name {
				continue
			}
			if len(v.Secret.Items) == 0 && mount.SubPath == checkMountScriptName {
				return true
			}
			if slices.ContainsFunc(v.Secret.Items, func(item corev1.KeyToPath) bool { return item.Key == checkMountScriptName }) {
				return true
			}
		}
	}
	return false
}

func (r *BaseBuilder) NewSecret() corev1.Secret {
	data := make(map[string]string)
	data["jfsSettings"] = r.jfsSetting.String()
	if r.jfsSetting.MetaUrl != "" {
		data["metaurl"] = r.jfsSetting.MetaUrl
	}
	if r.jfsSetting.SecretKey != "" {
		data["secretkey"] = r.jfsSetting.SecretKey
	}
	if r.jfsSetting.SecretKey2 != "" {
		data["secretkey2"] = r.jfsSetting.SecretKey2
	}
	if r.jfsSetting.Token != "" {
		data["token"] = r.jfsSetting.Token
	}
	if r.jfsSetting.Passphrase != "" {
		data["passphrase"] = r.jfsSetting.Passphrase
	}
	if r.jfsSetting.EncryptRsaKey != "" {
		data["encrypt_rsa_key"] = r.jfsSetting.EncryptRsaKey
	}
	if r.jfsSetting.InitConfig != "" {
		data["initconfig"] = r.jfsSetting.InitConfig
	}
	replacer := strings.NewReplacer("¬", "`")
	data[checkMountScriptName] = replacer.Replace(checkMountScriptContent)
	if options, err := r.jfsSetting.ParseFormatOptions(); err == nil {
		for _, pair := range options {
			if pair[0] == "session-token" {
				data["session-token"] = pair[1]
			}
		}
	}
	for k, v := range r.jfsSetting.Envs {
		data[k] = v
	}
	secret := corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: r.jfsSetting.Attr.Namespace,
			Name:      r.jfsSetting.SecretName,
			Labels: map[string]string{
				common.JuicefsSecretLabelKey: "true",
			},
		},
		StringData: data,
	}
	return secret
}

func (r *BaseBuilder) GetEnvKey() []string {
	keys := []string{}
	if r.jfsSetting.MetaUrl != "" {
		keys = append(keys, "metaurl")
	}
	if r.jfsSetting.InitConfig == "" {
		if r.jfsSetting.SecretKey != "" {
			keys = append(keys, "secretkey")
		}
		if r.jfsSetting.SecretKey2 != "" {
			keys = append(keys, "secretkey2")
		}
		if r.jfsSetting.Token != "" {
			keys = append(keys, "token")
		}
		if r.jfsSetting.Passphrase != "" {
			keys = append(keys, "passphrase")
		}
		if strings.Contains(r.jfsSetting.FormatOptions, "session-token") {
			keys = append(keys, "session-token")
		}
	}

	for k := range r.jfsSetting.Envs {
		keys = append(keys, k)
	}
	return keys
}

func SetPodAsOwner(secret *corev1.Secret, owner corev1.Pod) {
	controller := true
	secret.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: "v1",
		Kind:       "Pod",
		Name:       owner.Name,
		UID:        owner.UID,
		Controller: &controller,
	}})
}

func SetPVCAsOwner(secret *corev1.Secret, owner *corev1.PersistentVolumeClaim) {
	controller := true
	secret.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: "v1",
		Kind:       "PersistentVolumeClaim",
		Name:       owner.Name,
		UID:        owner.UID,
		Controller: &controller,
	}})
}

func SetPVAsOwner(secret *corev1.Secret, owner *corev1.PersistentVolume) {
	if owner == nil {
		return
	}
	controller := false
	secret.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: "v1",
		Kind:       "PersistentVolume",
		Name:       owner.Name,
		UID:        owner.UID,
		Controller: &controller,
	}})
}

func SetStorageClassAsOwner(secret *corev1.Secret, owner *storagev1.StorageClass) {
	if owner == nil {
		return
	}
	controller := false
	secret.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: "storage.k8s.io/v1",
		Kind:       "StorageClass",
		Name:       owner.Name,
		UID:        owner.UID,
		Controller: &controller,
	}})
}

func SetJobAsOwner(secret *corev1.Secret, owner batchv1.Job) {
	controller := true
	secret.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: "batch/v1",
		Kind:       "Job",
		Name:       owner.Name,
		UID:        owner.UID,
		Controller: &controller,
	}})
}
