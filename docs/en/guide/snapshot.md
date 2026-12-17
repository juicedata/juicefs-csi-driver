---
title: Volume Snapshot
sidebar_position: 9
---

JuiceFS CSI Driver supports the CSI Volume Snapshot feature. You can use the `VolumeSnapshot` resource to create snapshots of JuiceFS volumes and restore data from snapshots.

## Prerequisites

- Kubernetes cluster version >= 1.17
- [Snapshot Controller](https://kubernetes-csi.github.io/docs/snapshot-controller.html) and CRD installed

  ```shell
  kubectl kustomize https://github.com/kubernetes-csi/external-snapshotter/client/config/crd | kubectl create -f -
  kubectl kustomize https://github.com/kubernetes-csi/external-snapshotter/deploy/kubernetes/snapshot-controller | kubectl create -f -
  ```

- JuiceFS CSI Driver version >= 0.31.0
- Snapshot feature enabled in JuiceFS CSI Driver Chart values:

  ```yaml
  snapshot:
    enabled: true
  ```

## How it works

JuiceFS CSI Driver uses the [`juicefs clone`](https://juicefs.com/docs/cloud/reference/command_reference/#snapshot) command to implement the snapshot feature.

- **Create a Snapshot**: The CSI Driver starts a Job to clone the source directory to `.snapshots/<sourceVolumeID>/<snapshotID>` directory. If the source PV sets the `subdir` mount option, the Job clones the volume directory under that subdirectory. The clone command uses `-p` to preserve file UID, GID, and mode.

  If the source has no active Mount Pod, the driver uses the configured mount options. Specify `subdir` as a separate entry in `mountOptions`. Shared Mount Pods also support comma-separated entries such as `debug,subdir=/team`. If the effective options specify different directories, the driver returns an error before starting the Job.

- **Restore a Snapshot**: The CSI Driver starts a Job to clone the snapshot directory to the directory mounted by the new PV, using the target volume’s own `subdir` mount option if set. If a PVC selector sets the target subdirectory, the external CSI provisioner needs `--extra-create-metadata` to pass the PVC name and namespace to the driver. In Community Edition the snapshot and target must belong to the same filesystem. Specify the target `subdir` as its own mount option. When using per-volume `subdir` templates with shared Mount Pods, upgrade the CSI nodes before restoring volumes. Republish volumes that already share a Mount Pod across multiple PVs before renewing that Pod with a per-volume template.

  The restore destination must be inside the mount root used by the snapshot Job. For example, a global patch with `subdir=/groups/${VOLUME_ID}` puts the archive for A under /groups/A. A restore into /groups/B fails before the Job starts. Use a common Job root and set separate subdirectories on the PVs. The driver records the restored subdirectory in the new PV. If a later PVC label or mount patch selects a different directory, publish fails until the configuration matches again. Quota expansion and deletion use the recorded subdirectory.

  If a mount patch sets the same `subdir` on every node, omit `nodeSelector`. The sidecar injector skips `nodeSelector: {}` if it has no node labels to match.

- **Delete a Snapshot**: The CSI Driver starts a Job to delete `.snapshots/<sourceVolumeID>/<snapshotID>` directory.

## Usage

### 1. Create a VolumeSnapshotClass

create a `VolumeSnapshotClass`.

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

### 2. Create a VolumeSnapshot

Create a `VolumeSnapshot` resource to trigger snapshot creation.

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

### 3. Restore from a Snapshot

Create a new PVC and specify the snapshot in `dataSource`.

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

## Notes

- Snapshot operations are asynchronous and executed by Kubernetes Jobs.
- Snapshot data is stored in the `.snapshots` directory of the JuiceFS file system.
- Please ensure that the JuiceFS file system has enough space to store snapshot data.
