---
title: 卷快照
sidebar_position: 9
---

JuiceFS CSI Driver 支持 CSI 卷快照功能。你可以使用 `VolumeSnapshot` 资源来创建 JuiceFS 卷的快照，并使用快照来恢复数据。

## 前提条件

- Kubernetes 集群版本 >= 1.17
- 已安装 [Snapshot Controller](https://kubernetes-csi.github.io/docs/snapshot-controller.html) 和 CRD

  ```shell
  kubectl kustomize https://github.com/kubernetes-csi/external-snapshotter/client/config/crd | kubectl create -f -
  kubectl kustomize https://github.com/kubernetes-csi/external-snapshotter/deploy/kubernetes/snapshot-controller | kubectl create -f -
  ```

- JuiceFS CSI Driver 版本 >= 0.31.0
- 在 JuiceFS CSI Driver Chart 的 values 中启用快照功能：

  ```yaml
  snapshot:
    enabled: true
  ```

## 工作原理

JuiceFS CSI Driver 使用 [`juicefs clone`](https://juicefs.com/docs/zh/cloud/reference/command_reference/#snapshot) 命令来实现快照功能。

- **创建快照**：Job 挂载文件系统根目录，将源卷目录克隆到 `/.snapshots/<sourceVolumeID>/<snapshotID>`。源卷的 `subdir` 用于确定源目录。克隆命令使用 `-p` 保留文件的 UID、GID 和权限位。

  如果源卷没有正在运行的挂载 Pod，驱动会根据配置的挂载选项确定源目录。请将 `subdir` 作为 `mountOptions` 中的单独一项。共享挂载 Pod 也支持以逗号分隔的选项，例如 `debug,subdir=/team`。如果生效的选项指向不同的目录，驱动会在启动 Job 前返回错误。

- **恢复快照**：CSI Driver 会启动一个 Job，将快照目录克隆到新 PV 挂载的目录。如果目标卷配置了 `subdir` 挂载选项，恢复目录位于该子目录下。如果通过 PVC 选择器设置目标子目录，外部 CSI provisioner 需要启用 `--extra-create-metadata`，将 PVC 名称和命名空间传给驱动。社区版要求快照和目标卷属于同一文件系统。请将目标卷的 `subdir` 单独列为一项挂载选项。请在 `mountPodPatch` 中设置 `subdir=/groups/${VOLUME_ID}` 等模板，目标 PV 的 `mountOptions` 需要填写实际路径。共享挂载 Pod 使用按卷展开的 `subdir` 模板时，请先升级各节点上的 CSI 驱动，再恢复卷。如果多个 PV 已经共用同一个挂载 Pod，请先重新发布这些卷，再使用按卷展开的模板更新该 Pod。

  例如，全局补丁设置 `subdir=/groups/${VOLUME_ID}` 时，`/groups/A/data` 的快照存放在 `/.snapshots/A/<snapshotID>`，可以恢复到 `/groups/B/copy`。驱动会在新 PV 中记录恢复时的子目录。如果后续修改 PVC 标签或挂载补丁导致目录变化，挂载将失败，直到配置再次匹配。扩容和删除使用记录的子目录。

  如果挂载补丁要在所有节点设置相同的 `subdir`，请省略 `nodeSelector`。如果注入 sidecar 时没有可用于匹配的节点标签，驱动会跳过显式配置了 `nodeSelector: {}` 的补丁。

- **删除快照**：Job 删除该快照对应的归档目录。

快照 Job 使用的凭证必须允许挂载文件系统根目录并访问卷和快照目录。`mountPodPatch` 中的 `subdir` 仍然适用于应用挂载，但不会限制快照 Job。如果根目录挂载失败，Job 会报错，不会改用其他目录重试。重试时会复用快照的 Secret，因此仅修改快照类引用的 Secret 不会更新已有快照的凭证。

对于 Secret 中保存了 `subdir` 的旧快照，驱动在恢复和删除时仍挂载原来的子目录。恢复目标必须位于该子目录内。已有快照不会被移动。

## 使用方法

### 1. 创建 VolumeSnapshotClass

首先，你需要创建一个 `VolumeSnapshotClass`。

```yaml
apiVersion: snapshot.storage.k8s.io/v1
kind: VolumeSnapshotClass
metadata:
  name: juicefs-snapshot-class
driver: csi.juicefs.com
deletionPolicy: Delete
parameters:
  csi.storage.k8s.io/snapshotter-secret-name: juicefs-secret
  csi.storage.k8s.io/snapshotter-secret-namespace: juicefs-system
---
```

### 2. 创建 VolumeSnapshot

创建一个 `VolumeSnapshot` 资源来触发快照创建。

```yaml
apiVersion: snapshot.storage.k8s.io/v1
kind: VolumeSnapshot
metadata:
  name: my-snapshot
spec:
  volumeSnapshotClassName: juicefs-snapshot-class
  source:
    persistentVolumeClaimName: my-pvc
```

### 3. 从快照恢复

创建一个新的 PVC，并在 `dataSource` 中指定快照。

```yaml
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: my-restore-pvc
spec:
  storageClassName: juicefs-sc
  dataSource:
    name: my-snapshot
    kind: VolumeSnapshot
    apiGroup: snapshot.storage.k8s.io
  accessModes:
    - ReadWriteMany
  resources:
    requests:
      storage: 10Gi
```

## 注意事项

- 快照操作是异步的，由 Kubernetes Job 执行。
- 请确保 JuiceFS 文件系统有足够的空间来存储快照数据。
