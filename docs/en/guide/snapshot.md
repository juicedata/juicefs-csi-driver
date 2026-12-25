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

- **Create a Snapshot**: The Job mounts the file system root and clones the source volume's directory to `/.snapshots/<sourceVolumeID>/<snapshotID>`. The volume's `subdir` determines the source directory. The clone command uses `-p` to preserve file UIDs, GIDs, and mode.

  If the source has no active Mount Pod, the driver uses the configured mount options to determine the source directory. Specify `subdir` as a separate entry in `mountOptions`. Shared Mount Pods also support comma-separated options such as `debug,subdir=/team`. If the effective options specify different directories, the driver returns an error before starting the Job.

- **Restore a Snapshot**: The CSI Driver starts a Job to clone the snapshot directory to the directory mounted by the new PV. If the target volume has a `subdir` mount option, the restore destination is inside that subdirectory. If a PVC selector sets the target subdirectory, the external CSI provisioner must enable `--extra-create-metadata` to pass the PVC name and namespace to the driver. In Community Edition the snapshot and target volume must belong to the same file system. Specify the target volume's `subdir` as its own mount option. Set templates such as `subdir=/groups/${VOLUME_ID}` in `mountPodPatch`. The target PV's `mountOptions` must use the actual path. When using per-volume `subdir` templates with shared Mount Pods, upgrade the CSI nodes before restoring volumes. Republish volumes that already share a Mount Pod across multiple PVs before updating that Pod with a per-volume template.

  With a global `subdir=/groups/${VOLUME_ID}` patch, a snapshot of `/groups/A/data` is stored at `/.snapshots/A/<snapshotID>` and can be restored to `/groups/B/copy`. The driver records the restored subdirectory in the new PV. If a later PVC label or mount patch selects a different directory, publish fails until the configuration matches again. Quota expansion and deletion use the recorded subdirectory.

  If a mount patch sets the same `subdir` on every node, omit `nodeSelector`. The sidecar injector skips `nodeSelector: {}` if it has no node labels to match.

- **Delete a Snapshot**: The Job deletes the archive recorded for that snapshot.

Snapshot Jobs need credentials that can mount the filesystem root and access the volume and archive paths. A `subdir` in `mountPodPatch` still applies to application mounts. It does not restrict snapshot Jobs. If the root mount fails, the Job fails without retrying under a different directory. Retries reuse the snapshot Secret, so changing the credentials in the class Secret alone does not update an existing snapshot.

For older snapshots with a `subdir` saved in their Secret, the driver continues to mount that directory for restores and deletion. Restore targets must be inside that directory. Existing archives are not moved.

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
- Please ensure that the JuiceFS file system has enough space to store snapshot data.
