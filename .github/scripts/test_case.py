#  Copyright 2022 Juicedata Inc
#
#  Licensed under the Apache License, Version 2.0 (the "License");
#  you may not use this file except in compliance with the License.
#  You may obtain a copy of the License at
#
#      http://www.apache.org/licenses/LICENSE-2.0
#
#  Unless required by applicable law or agreed to in writing, software
#  distributed under the License is distributed on an "AS IS" BASIS,
#  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
#  See the License for the specific language governing permissions and
#  limitations under the License.
import os
import pathlib
import subprocess
import time
from contextlib import ExitStack

from kubernetes import client

from config import KUBE_SYSTEM, IS_CE, RESOURCE_PREFIX, \
    SECRET_NAME, STORAGECLASS_NAME, GLOBAL_MOUNTPOINT, \
    LOG, PVs, META_URL, MOUNT_MODE, CCI_MOUNT_IMAGE, IN_CCI, FS_NAME
from model import PVC, PV, Pod, StorageClass, Deployment, Job, Secret
from util import check_mount_point, wait_dir_empty, wait_dir_not_empty, \
    get_only_mount_pod_name, get_mount_pods, check_pod_ready, check_mount_pod_refs, gen_random_string, get_vol_uuid, \
    get_voldel_job, check_quota, is_quota_supported, is_quota_support_created, get_config, update_config, wait_get_only_mount_pod_name, check_quota_in_host


def test_deployment_using_storage_rw():
    LOG.info("[test case] Deployment using storageClass with rwm begin..")
    # deploy pvc
    pvc = PVC(name="pvc-dynamic-rw", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    deployment = Deployment(name="app-dynamic-rw", pvc=pvc.name, replicas=1)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                if not check_pod_ready(po):
                    subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/out.txt"
    result = check_mount_point(check_path)
    if not result:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
                subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))
    LOG.info("Test pass.")

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    return


def test_quota_using_storage_rw():
    if not is_quota_supported():
        LOG.info("juicefs donot support quota, skip.")
        return

    LOG.info("[test case] Quota using storageClass with rwm begin..")
    # deploy pvc
    pvc = PVC(name="pvc-quota-rw", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    deployment = Deployment(name="app-quota-rw", pvc=pvc.name, replicas=1)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                if not check_pod_ready(po):
                    subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/out.txt"
    result = check_mount_point(check_path)
    if not result:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
                subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))
    pods = client.CoreV1Api().list_namespaced_pod(
        namespace="default",
        label_selector="deployment={}".format(deployment.name)
    )
    check_quota(pods.items[0].metadata.name, "1.0G")
    LOG.info("Test pass.")

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    return


# this case is not valid.
def test_deployment_using_storage_ro():
    LOG.info("[test case] Deployment using storageClass with rom begin..")
    # deploy pvc
    pvc = PVC(name="pvc-dynamic-ro", access_mode="ReadOnlyMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    deployment = Deployment(name="app-dynamic-ro", pvc=pvc.name, replicas=1)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                if not check_pod_ready(po):
                    subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 5 min.".format(deployment.name))

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    LOG.info("Test pass.")
    return


def test_deployment_use_pv_rw():
    LOG.info("[test case] Deployment using pv with rwm begin..")
    # deploy pv
    pv = PV(name="pv-rw", access_mode="ReadWriteMany", volume_handle="pv-rw", secret_name=SECRET_NAME)
    LOG.info("Deploy pv {}".format(pv.name))
    pv.create()

    # deploy pvc
    pvc = PVC(name="pvc-static-rw", access_mode="ReadWriteMany", storage_name="", pv=pv.name)
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    out_put = gen_random_string(6) + ".txt"
    deployment = Deployment(name="app-static-rw", pvc=pvc.name, replicas=1, out_put=out_put)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                if not check_pod_ready(po):
                    subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 5 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pv.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    result = check_mount_point(out_put)
    if not result:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
                subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("Mount point of /mnt/jfs/{} are not ready within 5 min.".format(out_put))

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    LOG.info("Test pass.")
    return


def test_deployment_use_pv_ro():
    LOG.info("[test case] Deployment using pv with rwo begin..")
    # deploy pv
    pv = PV(name="pv-ro", access_mode="ReadOnlyMany", volume_handle="pv-ro", secret_name=SECRET_NAME)
    LOG.info("Deploy pv {}".format(pv.name))
    pv.create()

    # deploy pvc
    pvc = PVC(name="pvc-static-ro", access_mode="ReadOnlyMany", storage_name="", pv=pv.name)
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    out_put = gen_random_string(6) + ".txt"
    deployment = Deployment(name="app-static-ro", pvc=pvc.name, replicas=1, out_put=out_put)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                if not check_pod_ready(po):
                    subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 5 min.".format(deployment.name))

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    LOG.info("Test pass.")
    return


def test_delete_one():
    LOG.info("[test case] Deployment with 3 replicas begin..")
    # deploy pvc
    pvc = PVC(name="pvc-replicas", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # deploy pod
    deployment = Deployment(name="app-replicas", pvc=pvc.name, replicas=3)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 5 min.".format(deployment.name))

    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))

    # check mount pod refs
    unique_id = volume_id
    test_mode = os.getenv("TEST_MODE")
    if test_mode == "pod-mount-share":
        unique_id = STORAGECLASS_NAME 
    if test_mode == "fs-mount-share":
        unique_id = FS_NAME
    mount_pod_name = get_only_mount_pod_name(unique_id)
    LOG.info("Check mount pod {} refs.".format(mount_pod_name))
    result = check_mount_pod_refs(mount_pod_name, 3)
    if not result:
        raise Exception("Mount pod {} does not have {} juicefs- refs.".format(mount_pod_name, 3))

    # update replicas = 1
    LOG.info("Set deployment {} replicas to 1".format(deployment.name))
    deployment.update_replicas(1)
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(2)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    # check mount pod refs
    result = check_mount_pod_refs(mount_pod_name, 1)
    LOG.info("Check mount pod {} refs.".format(mount_pod_name))
    if not result:
        raise Exception("Mount pod {} does not have {} juicefs- refs.".format(mount_pod_name, 1))

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(1)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    LOG.info("Test pass.")
    return


def test_delete_all():
    LOG.info("[test case] Deployment and delete it begin..")
    # deploy pvc
    pvc = PVC(name="pvc-delete-deploy", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # deploy pod
    deployment = Deployment(name="app-delete-deploy", pvc=pvc.name, replicas=3)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 5 min.".format(deployment.name))

    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))

    # check mount pod refs
    unique_id = volume_id
    test_mode = os.getenv("TEST_MODE")
    if test_mode == "pod-mount-share":
        unique_id = STORAGECLASS_NAME
    if test_mode == "fs-mount-share":
        unique_id = FS_NAME
    mount_pod_name = get_only_mount_pod_name(unique_id)
    LOG.info("Check mount pod {} refs.".format(mount_pod_name))
    result = check_mount_pod_refs(mount_pod_name, 3)
    if not result:
        raise Exception("Mount pod {} does not have {} juicefs- refs.".format(mount_pod_name, 3))

    # delete deploy
    LOG.info("Delete deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(3)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))

    # check mount pod is delete or not
    LOG.info("Check mount pod {} is deleted or not.".format(mount_pod_name))
    pod = Pod(name=mount_pod_name, deployment_name="", replicas=1)
    result = pod.is_deleted()
    if not result:
        raise Exception("Mount pod {} does not been deleted within 5 min.".format(mount_pod_name))

    # delete test resources
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    LOG.info("Test pass.")
    return


def test_multi_pvc():
    LOG.info("[test case] application with multi pvcs begin..")
    # deploy pv
    volume1_handle = "multi-1"
    pv1 = PV(name="pv-multi-1", access_mode="ReadWriteMany", volume_handle=volume1_handle,
             secret_name=SECRET_NAME, annotation={"pv.kubernetes.io/provisioned-by": "csi.juicefs.com"})
    LOG.info("Deploy pv {}".format(pv1.name))
    pv1.create()

    volume2_handle = "multi-2"
    pv2 = PV(name="pv-multi-2", access_mode="ReadWriteMany", volume_handle=volume2_handle,
             secret_name=SECRET_NAME, annotation={"pv.kubernetes.io/provisioned-by": "csi.juicefs.com"})
    LOG.info("Deploy pv {}".format(pv2.name))
    pv2.create()

    # deploy pvc
    pvc1 = PVC(name="pvc-multi-1", access_mode="ReadWriteMany", storage_name="", pv=pv1.name)
    LOG.info("Deploy pvc {}".format(pvc1.name))
    pvc1.create()

    pvc2 = PVC(name="pvc-multi-2", access_mode="ReadWriteMany", storage_name="", pv=pv2.name)
    LOG.info("Deploy pvc {}".format(pvc2.name))
    pvc2.create()

    # deploy pod
    # wait for pvc bound
    for i in range(0, 60):
        if pvc1.check_is_bound() and pvc2.check_is_bound():
            break
        time.sleep(1)

    output = gen_random_string(6) + ".txt"
    # deploy pod
    deployment = Deployment(name="deploy-multi", pvc="", replicas=1, out_put=output, pvcs=[pvc1.name, pvc2.name])
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=1)
    LOG.info("Watch for pods of {} for success.".format(pod.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    result = check_mount_point(output)
    if not result:
        raise Exception("mount Point of /jfs/{} are not ready within 5 min.".format(output))

    # check app pod label and annotation
    test_mode = os.getenv("TEST_MODE")
    if test_mode == "fs-mount-share":
        volume1_handle = FS_NAME
        volume2_handle = FS_NAME
    mount_pod1_name = get_only_mount_pod_name(volume1_handle)
    mount_pod2_name = get_only_mount_pod_name(volume2_handle)
    LOG.info("Check app pod labels and annotations.")

    pods = client.CoreV1Api().list_namespaced_pod(
        namespace="default",
        label_selector="deployment={}".format(deployment.name)
    )
    pod = pods.items[0]
    meta = pod.metadata

    annos = meta.annotations
    if annos is None:
        annos = {}

    # unique1_id = volume1_handle
    # unique2_id = volume2_handle
    # key1 = f"juicefs-mountpod-{unique1_id}"
    # key2 = f"juicefs-mountpod-{unique2_id}"
    # mount_pod1 = annos[key1]
    # mount_pod2 = annos[key2]
    # if mount_pod1 != f"{KUBE_SYSTEM}/{mount_pod1_name}":
    #     raise Exception("App pod {} does not have [{}] annotation {}. pod annotations: {}".format(
    #         meta.name, key1, mount_pod1_name, annos))
    # if mount_pod2 != f"{KUBE_SYSTEM}/{mount_pod2_name}":
    #     raise Exception("App pod {} does not have [{}] annotation {}. pod annotations: {}".format(
    #         meta.name, key2, mount_pod2_name, annos))

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(1)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc1.name))
    pvc1.delete()
    LOG.info("Remove pvc {}".format(pvc2.name))
    pvc2.delete()
    LOG.info("Test pass.")
    return


def test_delete_pvc():
    LOG.info("[test case] Deployment and delete pvc begin..")
    # deploy pvc
    pvc = PVC(name="pvc-delete", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # deploy pod
    deployment = Deployment(name="app-delete-pvc", pvc=pvc.name, replicas=1)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 5 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/out.txt"
    result = check_mount_point(check_path)
    if not result:
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    LOG.info("Development delete..")
    deployment.delete()
    LOG.info("Watch deployment deleteed..")
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(1)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))

    LOG.info("PVC delete..")
    pvc.delete()
    for i in range(0, 60):
        if pvc.check_is_deleted():
            LOG.info("PVC is deleted.")
            break
        time.sleep(5)

    LOG.info("Check dir is deleted or not..")
    file_exist = True
    for i in range(0, 60):
        f = pathlib.Path(GLOBAL_MOUNTPOINT + "/" + volume_id)
        if f.exists() is False:
            file_exist = False
            break
        time.sleep(5)
    if file_exist:
        raise Exception("SubPath of volume_id {} still exists.".format(volume_id))

    LOG.info("Test pass.")


def test_static_delete_policy():
    LOG.info("[test case] Delete Reclaim policy of static begin..")
    volume_id = "pv-static-delete"

    LOG.info("create subdir {}".format(volume_id))
    subdir = GLOBAL_MOUNTPOINT + "/" + volume_id
    if not os.path.exists(subdir):
        os.mkdir(subdir)

    # deploy pv
    pv = PV(name="pv-static-delete", access_mode="ReadWriteMany", volume_handle=volume_id,
            secret_name=SECRET_NAME, annotation={"pv.kubernetes.io/provisioned-by": "csi.juicefs.com"})
    LOG.info("Deploy pv {}".format(pv.name))
    pv.create()

    # deploy pvc
    pvc = PVC(name="pvc-static-delete", access_mode="ReadWriteMany", storage_name="", pv=pv.name)
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # check pvc and pv status
    LOG.info("check pv status")
    bound = False
    for i in range(0, 60):
        pv_status = pv.get_volume_status()
        if pv_status.phase == "Bound":
            bound = True
            break
        time.sleep(5)

    if not bound:
        raise Exception("PersistentVolume {} not bound".format(pv.name))

    LOG.info("PVC delete..")
    pvc.delete()
    for i in range(0, 60):
        if pvc.check_is_deleted():
            LOG.info("PVC is deleted.")
            break
        time.sleep(5)
    PVs.remove(pv)

    LOG.info("Check dir is deleted or not..")
    file_exist = True
    for i in range(0, 60):
        f = pathlib.Path(subdir)
        if f.exists() is False:
            file_exist = False
            break
        time.sleep(5)
    if not file_exist:
        raise Exception("SubPath of static pv volume_id {} is deleted.".format(volume_id))

    LOG.info("Test pass.")


def test_dynamic_delete_pod():
    LOG.info("[test case] Deployment with dynamic storage and delete pod begin..")
    # deploy pvc
    pvc = PVC(name="pvc-dynamic-available", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # deploy pod
    pod = Pod(name="app-dynamic-available", deployment_name="", replicas=1, namespace="default", pvc=pvc.name)
    pod.create()
    LOG.info("Watch for pod {} for success.".format(pod.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 5 min.".format(pod.name))
    app_pod_id = pod.get_id()

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/out.txt"
    result = check_mount_point(check_path)
    if not result:
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    LOG.info("Mount pod delete..")
    unique_id = volume_id
    test_mode = os.getenv("TEST_MODE")
    if test_mode == "pod-mount-share":
        unique_id = STORAGECLASS_NAME
    if test_mode == "fs-mount-share":
        unique_id = FS_NAME
    mount_pod = Pod(name=get_only_mount_pod_name(unique_id), deployment_name="", replicas=1, namespace=KUBE_SYSTEM)
    mount_pod.delete()
    LOG.info("Wait for a sec..")
    time.sleep(5)

    # watch mount pod recovery
    LOG.info("Watch mount pod recovery..")
    is_ready = False
    for i in range(0, 60):
        try:
            new_mount_pod = Pod(name=get_only_mount_pod_name(unique_id), deployment_name="", replicas=1, namespace=KUBE_SYSTEM)
            is_ready = new_mount_pod.is_ready()
            if is_ready:
                break
            time.sleep(5)
        except Exception as e:
            LOG.info(e)
            time.sleep(5)
            continue
    if not is_ready:
        raise Exception("Mount pod {} didn't recovery within 5 min.".format(mount_pod.name))

    LOG.info("Check mount point is ok..")
    source_path = "/var/snap/microk8s/common/var/lib/kubelet/pods/{}/volumes/kubernetes.io~csi/{}/mount".format(
        app_pod_id, volume_id)
    for _ in range(60):
        try:
            subprocess.check_output(["sudo", "stat", source_path], stderr=subprocess.STDOUT)
            break
        except subprocess.CalledProcessError as e:
            LOG.info(e)
            time.sleep(5)
    else:
        raise Exception("Application pod {} didn't recover within 5 min.".format("app-dynamic-available"))

    # delete test resources
    LOG.info("Remove pod {}".format(pod.name))
    pod.delete()
    LOG.info("Watch for pods for delete.".format(pod.name))
    result = pod.watch_for_delete(1)
    if not result:
        raise Exception("Pods are not delete within 5 min.".format(pod.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    LOG.info("Test pass.")


def test_shared_mount_recovery_after_unmount():
    LOG.info("[test case] Recover shared targets after deleting a mount pod and an app pod..")
    pvc = PVC(name="pvc-shared-mount-recovery", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="",
              labels={"recovery-test": "shared-targets"})
    pods = [Pod(name="app-shared-mount-recovery-{}".format(i), deployment_name="", replicas=1,
                namespace="default", pvc=pvc.name) for i in range(2)]

    def wait_for_io(app_pods, timeout):
        deadline = time.monotonic() + timeout
        for app_pod in app_pods:
            # A fresh write/read checks the container's mount, rather than old data on the host.
            probe = "echo recovery > /data/{}.probe && test \"$(cat /data/{}.probe)\" = recovery".format(
                app_pod.name, app_pod.name)
            last_error = ""
            while time.monotonic() < deadline:
                try:
                    result = subprocess.run(
                        ["kubectl", "exec", "-n", app_pod.namespace, app_pod.name, "-c", "app", "--",
                         "sh", "-c", probe], stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                        universal_newlines=True, timeout=min(3, deadline - time.monotonic()))
                    if result.returncode == 0:
                        break
                    last_error = result.stderr
                except subprocess.TimeoutExpired as e:
                    last_error = str(e)
                time.sleep(1)
            else:
                raise Exception("Pod {} did not recover IO within {}s: {}".format(
                    app_pod.name, timeout, last_error))

    def mount_devices(app_pod):
        output = subprocess.check_output(
            ["kubectl", "exec", "-n", app_pod.namespace, app_pod.name, "-c", "app", "--",
             "cat", "/proc/self/mountinfo"], universal_newlines=True, timeout=10)
        return [line.split()[2] for line in output.splitlines() if line.split()[4] == "/data"]

    # An umount preStop disables smooth FUSE FD handover, so deletion leaves a broken lower mount.
    old_config = get_config()
    test_config = dict(old_config)
    test_config["mountPodPatch"] = (old_config.get("mountPodPatch") or []) + [{
        "pvcSelector": {"matchLabels": {"recovery-test": "shared-targets"}},
        "lifecycle": {"preStop": {"exec": {"command": [
            "sh", "-c", "umount -l ${MOUNT_POINT}; rmdir ${MOUNT_POINT}; exit 0"
        ]}}},
    }]
    try:
        update_config(test_config)
        subprocess.check_call([
            "kubectl", "annotate", "pods", "--overwrite", "-n", KUBE_SYSTEM, "-l", "app=juicefs-csi-node",
            "updatedAt=" + str(time.time_ns())])
        pvc.create()
        pods[0].create()
        if not pods[0].watch_for_success():
            raise Exception("First application pod is not ready")
        node_name = pods[0].get_spec().node_name
        pods[1].create(node_name=node_name)
        if not pods[1].watch_for_success():
            raise Exception("Second application pod is not ready")
        wait_for_io(pods, 30)
        old_devices = [mount_devices(pod) for pod in pods]
        if any(len(devices) != 1 for devices in old_devices):
            raise Exception("Expected one initial mount at /data: {}".format(old_devices))

        unique_id = pvc.get_volume_id()
        test_mode = os.getenv("TEST_MODE")
        if test_mode == "pod-mount-share":
            unique_id = STORAGECLASS_NAME
        if test_mode == "fs-mount-share":
            unique_id = FS_NAME
        mount_pod = Pod(name=get_only_mount_pod_name(unique_id), deployment_name="", replicas=1,
                        namespace=KUBE_SYSTEM)
        if not check_mount_pod_refs(mount_pod.name, 2):
            raise Exception("Expected both app pods to share one mount pod")
        lifecycle = mount_pod.get_spec().containers[0].lifecycle
        if lifecycle is None or lifecycle.pre_stop is None or lifecycle.pre_stop._exec is None or not any(
                "umount" in arg for arg in lifecycle.pre_stop._exec.command):
            raise Exception("Recovery test's umount preStop was not applied")
        mount_pod.delete()
        for _ in range(60):
            mount_pods = get_mount_pods(unique_id).items
            ready = [po for po in mount_pods if po.metadata.name != mount_pod.name
                     and po.metadata.deletion_timestamp is None and check_pod_ready(po)]
            if len(ready) == 1:
                new_mount_pod_name = ready[0].metadata.name
                break
            time.sleep(5)
        else:
            raise Exception("Mount pod was not recreated within 5 min")
        # The new mount pod can be ready while the old FUSE client still serves IO.
        deadline = time.monotonic() + 300
        for pod, devices in zip(pods, old_devices):
            recovered_devices = []
            while time.monotonic() < deadline:
                recovered_devices = mount_devices(pod)
                if len(recovered_devices) == 2 and devices[0] in recovered_devices and len(set(recovered_devices)) == 2:
                    break
                time.sleep(1)
            else:
                raise Exception("Pod {} did not retain a broken lower mount and a new upper mount: {}".format(
                    pod.name, recovered_devices))
        wait_for_io(pods, 60)

        LOG.info("Both app pods recovered; delete the first and check the surviving pod")
        pods[0].delete()
        # Pod deletion can precede NodeUnpublishVolume. Wait for the reference to be removed.
        for _ in range(300):
            if check_mount_pod_refs(new_mount_pod_name, 1):
                break
            time.sleep(1)
        else:
            raise Exception("Deleted pod's target was not unpublished within 5 min")
        started = time.monotonic()
        wait_for_io([pods[1]], 30)
        LOG.info("Surviving pod recovered IO within %.1fs of target unpublish", time.monotonic() - started)

        pods[1].delete()
        for _ in range(300):
            try:
                client.CoreV1Api().read_namespaced_pod(pods[1].name, pods[1].namespace)
            except client.exceptions.ApiException as e:
                if e.status == 404:
                    break
                raise
            time.sleep(1)
        else:
            raise Exception("Surviving pod was not deleted within 5 min")
        pvc.delete()
        LOG.info("Test pass.")
    finally:
        update_config(old_config)
        subprocess.check_call([
            "kubectl", "annotate", "pods", "--overwrite", "-n", KUBE_SYSTEM, "-l", "app=juicefs-csi-node",
            "updatedAt=" + str(time.time_ns())])


def test_static_delete_pod():
    LOG.info("[test case] Pod with static storage and delete mount pod begin..")
    # deploy pv
    pv = PV(name="pv-static-available", access_mode="ReadWriteMany", volume_handle="pv-static-available",
            secret_name=SECRET_NAME)
    LOG.info("Deploy pv {}".format(pv.name))
    pv.create()

    # deploy pvc
    pvc = PVC(name="pvc-static-available", access_mode="ReadWriteMany", storage_name="", pv=pv.name)
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # deploy pod
    out_put = gen_random_string(6) + ".txt"
    pod = Pod(name="app-static-available", deployment_name="", replicas=1, namespace="default", pvc=pvc.name,
              out_put=out_put)
    pod.create()
    LOG.info("Watch for pod {} for success.".format(pod.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 5 min.".format(pod.name))
    app_pod_id = pod.get_id()

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    result = check_mount_point(out_put)
    if not result:
        raise Exception("mount Point of /jfs/out.txt are not ready within 5 min.")
    test_mode = os.getenv("TEST_MODE")
    if test_mode == "fs-mount-share":
        volume_id = FS_NAME
    LOG.info("Mount pod delete..")
    mount_pod = Pod(name=get_only_mount_pod_name(volume_id), deployment_name="", replicas=1, namespace=KUBE_SYSTEM)
    mount_pod.delete()
    LOG.info("Wait for a sec..")
    time.sleep(5)

    # watch mount pod recovery
    LOG.info("Watch mount pod recovery..")
    is_ready = False
    for i in range(0, 60):
        try:
            new_mount_pod = Pod(name=get_only_mount_pod_name(volume_id), deployment_name="", replicas=1, namespace=KUBE_SYSTEM)
            is_ready = new_mount_pod.is_ready()
            if is_ready:
                break
            time.sleep(5)
        except Exception as e:
            LOG.info(e)
            time.sleep(5)
            continue
    if not is_ready:
        raise Exception("Mount pod {} didn't recovery within 5 min.".format(mount_pod.name))

    LOG.info("Check mount point is ok..")
    source_path = "/var/snap/microk8s/common/var/lib/kubelet/pods/{}/volumes/kubernetes.io~csi/{}/mount".format(
        app_pod_id, pv.name)
    for _ in range(0, 60):
        try:
            subprocess.check_output(["sudo", "stat", source_path], stderr=subprocess.STDOUT)
            break
        except subprocess.CalledProcessError as e:
            LOG.info(e)
            time.sleep(5)
    else:
        raise Exception("Application pod {} didn't recover within 5 min.".format("app-static-available"))

    # delete test resources
    LOG.info("Remove pod {}".format(pod.name))
    pod.delete()
    LOG.info("Watch for pods for delete.".format(pod.name))
    result = pod.watch_for_delete(1)
    if not result:
        raise Exception("Pods are not delete within 5 min.".format(pod.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    LOG.info("Test pass.")


def test_pod_resource_err():
    LOG.info("[test case] Pod resource error begin..")
    # deploy pv
    pv = PV(name="pv-resource-err", access_mode="ReadWriteMany", volume_handle="pv-resource-err",
            secret_name=SECRET_NAME,
            parameters={"juicefs/mount-cpu-request": "10", "juicefs/mount-memory-request": "50Gi",
                        "juicefs/mount-cpu-limit": "10", "juicefs/mount-memory-limit": "50Gi", })
    LOG.info("Deploy pv {}".format(pv.name))
    pv.create()

    # deploy pvc
    pvc = PVC(name="pvc-resource-err", access_mode="ReadWriteMany", storage_name="", pv=pv.name)
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # deploy pod
    out_put = gen_random_string(6) + ".txt"
    pod = Pod(name="app-resource-err", deployment_name="", replicas=1, namespace="default", pvc=pvc.name,
              out_put=out_put)
    pod.create()
    LOG.info("Watch for pod {} for success.".format(pod.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 5 min.".format(pod.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    test_mode = os.getenv("TEST_MODE")
    if test_mode == "fs-mount-share":
        volume_id = FS_NAME
    LOG.info("Get volume_id {}".format(volume_id))
    result = check_mount_point(out_put)
    if not result:
        raise Exception("mount Point of /jfs/out.txt are not ready within 5 min.")

    LOG.info("Check resources of mount pod..")
    mount_pod = Pod(name=get_only_mount_pod_name(volume_id), deployment_name="", replicas=1, namespace=KUBE_SYSTEM)
    spec = mount_pod.get_spec()
    resource_requests = spec.containers[0].resources.requests
    if resource_requests["cpu"] != "0" and resource_requests["memory"] != "0":
        raise Exception("Mount pod {} resources request is not zero.".format(mount_pod.name))

    # delete test resources
    LOG.info("Remove pod {}".format(pod.name))
    pod.delete()
    LOG.info("Watch for pods for delete.".format(pod.name))
    result = pod.watch_for_delete(1)
    if not result:
        raise Exception("Pods are not delete within 5 min.".format(pod.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    LOG.info("Remove pv {}".format(pv.name))
    pv.delete()
    for i in range(0, 300):
        if mount_pod.is_deleted():
            break
        time.sleep(5)
    else:
        raise Exception("Mount pod {} not deleted within timeout.".format(volume_id))
    LOG.info("Test pass.")


def test_cache_client_conf():
    LOG.info("[test case] Pod with static storage and clean cache upon umount begin..")
    secret = Secret(secret_name=SECRET_NAME)
    # create a used pv
    # deploy pv with secret
    pv = PV(name="pv-cache-client-conf", access_mode="ReadWriteMany", volume_handle="pv-cache-client-conf", secret_name=SECRET_NAME)
    LOG.info("Deploy pv {}".format(pv.name))
    pv.create()
    secret.watch_for_initconfig_injection()
    pv.delete()
    LOG.info("Test pass.")

def test_static_cache_clean_upon_umount():
    LOG.info("[test case] Pod with static storage and clean cache upon umount begin..")
    by_process = MOUNT_MODE == "process"

    cache_dir = "/mnt/static/cache1:/mnt/static/cache2"
    cache_dirs = ["/mnt/static/cache1", "/mnt/static/cache2"]
    if by_process:
        cache_dir = "/jfs/static/cache1:/jfs/static/cache2"
        cache_dirs = ["/var/lib/juicefs/volume/static/cache1", "/var/lib/juicefs/volume/static/cache2"]

    # deploy pv
    pv = PV(name="pv-static-cache-umount", access_mode="ReadWriteMany", volume_handle="pv-static-cache-umount",
            secret_name=SECRET_NAME, parameters={"juicefs/clean-cache": "true"},
            options=[f"cache-dir={cache_dir}", f"free-space-ratio=0.01"])
    LOG.info("Deploy pv {}".format(pv.name))
    pv.create()

    # deploy pvc
    pvc = PVC(name="pvc-static-cache-umount", access_mode="ReadWriteMany", storage_name="", pv=pv.name)
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # deploy pod
    out_put = gen_random_string(6) + ".txt"
    pod = Pod(name="app-static-cache-umount", deployment_name="", replicas=1, namespace="default", pvc=pvc.name,
              out_put=out_put)
    pod.create()
    LOG.info("Watch for pod {} for success.".format(pod.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 5 min.".format(pod.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    result = check_mount_point(out_put)
    if not result:
        raise Exception("mount Point of /jfs/out.txt are not ready within 5 min.")

    # get volume uuid
    uuid = SECRET_NAME
    if IS_CE:
        if not by_process:
            unique_id = volume_id
            test_mode = os.getenv("TEST_MODE")
            if test_mode == "fs-mount-share":
                unique_id = FS_NAME
            mount_pod_name = get_only_mount_pod_name(unique_id)
            mount_pod = client.CoreV1Api().read_namespaced_pod(name=mount_pod_name, namespace=KUBE_SYSTEM)
            annotations = mount_pod.metadata.annotations
            if annotations is None or annotations.get("juicefs-uuid") is None:
                raise Exception("Can't get uuid of volume")
            uuid = annotations["juicefs-uuid"]
        else:
            uuid = get_vol_uuid(META_URL)
    LOG.info("Get volume uuid {}".format(uuid))

    # check cache dir not empty
    time.sleep(10)
    LOG.info("Check cache dir..")
    for cache in cache_dirs:
        not_empty = wait_dir_not_empty(f"{cache}/{uuid}/raw")
        if not not_empty:
            raise Exception("Cache empty")
    LOG.info("App pod delete..")
    pod.delete()
    LOG.info("Wait for a sec..")

    result = pod.watch_for_delete(1)
    if not result:
        raise Exception("Pods {} are not delete within 5 min.".format(pod.name))
    # check cache dir is deleted
    LOG.info("Watch cache dir clear..")
    for cache in cache_dirs:
        empty = wait_dir_empty(f"{cache}/{uuid}/raw")
        if not empty:
            raise Exception("Cache not clear")

    LOG.info("Test pass.")


def test_dynamic_cache_clean_upon_umount():
    LOG.info("[test case] Pod with dynamic storage and clean cache upon umount begin..")
    by_process = MOUNT_MODE == "process"

    cache_dir = "/mnt/dynamic/cache1:/mnt/dynamic/cache2"
    cache_dirs = ["/mnt/dynamic/cache1", "/mnt/dynamic/cache2"]
    if by_process:
        cache_dir = "/jfs/dynamic/cache1:/jfs/dynamic/cache2"
        cache_dirs = ["/var/lib/juicefs/volume/dynamic/cache1", "/var/lib/juicefs/volume/dynamic/cache2"]

    sc_name = RESOURCE_PREFIX + "-sc-cache"
    # deploy sc
    sc = StorageClass(name=sc_name, secret_name=SECRET_NAME,
                      parameters={"juicefs/clean-cache": "true"},
                      options=[f"cache-dir={cache_dir}", f"free-space-ratio=0.01"])
    LOG.info("Deploy storageClass {}".format(sc.name))
    sc.create()

    # deploy pvc
    pvc = PVC(name="pvc-dynamic-cache-umount", access_mode="ReadWriteMany", storage_name=sc.name, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # deploy pod
    out_put = gen_random_string(6) + ".txt"
    pod = Pod(name="app-dynamic-cache-umount", deployment_name="", replicas=1, namespace="default", pvc=pvc.name,
              out_put=out_put)
    pod.create()
    LOG.info("Watch for pod {} for success.".format(pod.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods {} are not ready within 5 min.".format(pod.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/" + out_put
    result = check_mount_point(check_path)
    if not result:
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    # get volume uuid
    uuid = SECRET_NAME
    if IS_CE:
        if not by_process:
            unique_id = volume_id
            test_mode = os.getenv("TEST_MODE")
            if test_mode == "pod-mount-share":
                unique_id = sc_name
            if test_mode == "fs-mount-share":
                unique_id = FS_NAME
            mount_pod_name = get_only_mount_pod_name(unique_id)
            mount_pod = client.CoreV1Api().read_namespaced_pod(name=mount_pod_name, namespace=KUBE_SYSTEM)
            annotations = mount_pod.metadata.annotations
            if annotations is None or annotations.get("juicefs-uuid") is None:
                raise Exception("Can't get uuid of volume")
            uuid = annotations["juicefs-uuid"]
        else:
            uuid = get_vol_uuid(META_URL)
    LOG.info("Get volume uuid {}".format(uuid))

    # check cache dir not empty
    time.sleep(5)
    LOG.info("Check cache dir..")
    for cache in cache_dirs:
        exist = wait_dir_not_empty(f"{cache}/{uuid}/raw")
        if not exist:
            subprocess.run(["sudo", "ls", f"{cache}/{uuid}/raw"])
            raise Exception("Cache empty")
    LOG.info("App pod delete..")
    pod.delete()
    LOG.info("Wait for a sec..")

    result = pod.watch_for_delete(1)
    if not result:
        raise Exception("Pods {} are not delete within 5 min.".format(pod.name))
    # check cache dir is deleted
    LOG.info("Watch cache dir clear..")
    for cache in cache_dirs:
        exist = wait_dir_empty(f"{cache}/{uuid}/raw")
        if not exist:
            raise Exception("Cache not clear")

    LOG.info("Test pass.")


def test_deployment_dynamic_patch_pv():
    LOG.info("[test case] Deployment dynamic update pv")
    # deploy pvc
    pvc = PVC(name="pvc-dynamic-update-pv", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    deployment = Deployment(name="app-dynamic-update-pv", pvc=pvc.name, replicas=2)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/out.txt"
    result = check_mount_point(check_path)
    if not result:
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    # patch pv
    subdir = gen_random_string(6)
    pv_name = volume_id
    pv = client.CoreV1Api().read_persistent_volume(name=pv_name)
    pv.spec.mount_options = ["subdir={}".format(subdir), "verbose"]
    LOG.info(f"Patch PV {pv_name}: add subdir={subdir} and verbose in mountOptions")
    client.CoreV1Api().patch_persistent_volume(pv_name, pv)

    # delete one app pod
    pods = client.CoreV1Api().list_namespaced_pod(
        namespace="default",
        label_selector="deployment={}".format(deployment.name)
    )
    pod = pods.items[0]
    pod_name = pod.metadata.name
    pod_namespace = pod.metadata.namespace
    LOG.info("Delete pod {}".format(pod_name))
    client.CoreV1Api().delete_namespaced_pod(pod_name, pod_namespace)
    # wait for pod deleted
    LOG.info("Wait for pod {} deleting...".format(pod_name))
    for i in range(0, 60):
        try:
            client.CoreV1Api().read_namespaced_pod(pod_name, pod_namespace)
            time.sleep(5)
            continue
        except client.exceptions.ApiException as e:
            if e.status == 404:
                LOG.info("Pod {} has been deleted.".format(pod_name))
                break
            raise Exception(e)

    # wait for app pod ready again
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    pod_ready = True
    for i in range(0, 60):
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_ready = True
            if not check_pod_ready(po):
                pod_ready = False
                time.sleep(2)
                break
        if pod_ready:
            break

    if not pod_ready:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                if not check_pod_ready(po):
                    subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 2 min.".format(deployment.name))

    # check mount pod
    LOG.info("Check 2 mount pods.")
    unique_id = volume_id
    test_mode = os.getenv("TEST_MODE")
    if test_mode == "pod-mount-share":
        unique_id = STORAGECLASS_NAME
    if test_mode == "fs-mount-share":
        unique_id = FS_NAME
    mount_pods = get_mount_pods(unique_id)
    if len(mount_pods.items) != 2:
        raise Exception("There should be 2 mount pods, [{}] are found.".format(len(mount_pods.items)))

    # check subdir
    LOG.info("Check subdir {}".format(subdir))
    result = check_mount_point(subdir + "/{}/out.txt".format(volume_id))
    if not result:
        raise Exception("mount Point of {}/{}/out.txt are not ready within 5 min.".format(subdir,volume_id))

    # check target
    LOG.info("Check target path is ok..")
    pods = client.CoreV1Api().list_namespaced_pod(
        namespace="default",
        label_selector="deployment={}".format(deployment.name)
    )
    for pod in pods.items:
        source_path = "/var/snap/microk8s/common/var/lib/kubelet/pods/{}/volumes/kubernetes.io~csi/{}/mount".format(
            pod.metadata.uid, volume_id)
        try:
            subprocess.check_output(["sudo", "stat", source_path], stderr=subprocess.STDOUT)
        except subprocess.CalledProcessError as e:
            raise Exception(e)

    LOG.info("Test pass.")

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    return


def test_deployment_static_patch_pv():
    LOG.info("[test case] Deployment static update pv")
    # deploy pv
    pv = PV(name="pv-update-pv", access_mode="ReadWriteMany", volume_handle="pv-update-pv", secret_name=SECRET_NAME)
    LOG.info("Deploy pv {}".format(pv.name))
    pv.create()

    # deploy pvc
    pvc = PVC(name="pvc-static-update-pv", access_mode="ReadWriteMany", storage_name="", pv=pv.name)
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    out_put = gen_random_string(6) + ".txt"
    deployment = Deployment(name="app-static-update-pv", pvc=pvc.name, replicas=2, out_put=out_put)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 5 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pv.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    result = check_mount_point(out_put)
    if not result:
        raise Exception("Mount point of /mnt/jfs/{} are not ready within 5 min.".format(out_put))

    # patch pv
    subdir = gen_random_string(6)
    pv_name = pv.name
    pv = client.CoreV1Api().read_persistent_volume(name=pv_name)
    pv.spec.mount_options.append("subdir={}".format(subdir))
    LOG.info(f"Patch PV {pv_name}: add subdir={subdir} in mountOptions")
    client.CoreV1Api().patch_persistent_volume(pv_name, pv)

    # delete one app pod
    pods = client.CoreV1Api().list_namespaced_pod(
        namespace="default",
        label_selector="deployment={}".format(deployment.name)
    )
    pod = pods.items[0]
    pod_name = pod.metadata.name
    pod_namespace = pod.metadata.namespace
    LOG.info("Delete pod {}".format(pod_name))
    client.CoreV1Api().delete_namespaced_pod(pod_name, pod_namespace)
    # wait for pod deleted
    LOG.info("Wait for pod {} deleting...".format(pod_name))
    for i in range(0, 60):
        try:
            client.CoreV1Api().read_namespaced_pod(pod_name, pod_namespace)
            time.sleep(5)
            continue
        except client.exceptions.ApiException as e:
            if e.status == 404:
                LOG.info("Pod {} has been deleted.".format(pod_name))
                break
            raise Exception(e)

    # wait for app pod ready again
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    pod_ready = True
    for i in range(0, 60):
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_ready = True
            if not check_pod_ready(po):
                pod_ready = False
                time.sleep(2)
                break
        if pod_ready:
            break

    if not pod_ready:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                if not check_pod_ready(po):
                    subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 2 min.".format(deployment.name))

    # check mount pod
    LOG.info("Check 2 mount pods.")
    test_mode = os.getenv("TEST_MODE")
    if test_mode == "fs-mount-share":
        volume_id = FS_NAME
    mount_pods = get_mount_pods(volume_id)
    if len(mount_pods.items) != 2:
        raise Exception("There should be 2 mount pods, [{}] are found.".format(len(mount_pods.items)))

    # check subdir
    LOG.info("Check subdir {}".format(subdir))
    result = check_mount_point(subdir + "/" + out_put)
    if not result:
        raise Exception("mount Point of /{}/out.txt are not ready within 5 min.".format(subdir))

    # check target
    LOG.info("Check target path is ok..")
    pods = client.CoreV1Api().list_namespaced_pod(
        namespace="default",
        label_selector="deployment={}".format(deployment.name)
    )
    for pod in pods.items:
        source_path = "/var/snap/microk8s/common/var/lib/kubelet/pods/{}/volumes/kubernetes.io~csi/{}/mount".format(
            pod.metadata.uid, pv_name)
        try:
            subprocess.check_output(["sudo", "stat", source_path], stderr=subprocess.STDOUT)
        except subprocess.CalledProcessError as e:
            raise Exception(e)

    LOG.info("Test pass.")

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    return


def test_dynamic_mount_image():
    LOG.info("[test case] Deployment set mount image in storageClass begin..")
    mount_image = "juicedata/mount:ee-nightly"
    if IS_CE:
        mount_image = "juicedata/mount:ce-nightly"
    if IN_CCI:
        mount_image = CCI_MOUNT_IMAGE
    # deploy sc
    sc_name = "mount-image-dynamic"
    sc = StorageClass(name=sc_name, secret_name=SECRET_NAME,
                      parameters={"juicefs/mount-image": mount_image})
    LOG.info("Deploy storageClass {}".format(sc.name))
    sc.create()

    # deploy pvc
    pvc = PVC(name="pvc-mount-image-dynamic", access_mode="ReadWriteMany", storage_name=sc.name, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    deployment = Deployment(name="app-mount-image-dynamic", pvc=pvc.name, replicas=1)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/out.txt"
    result = check_mount_point(check_path)
    if not result:
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    LOG.info("Check mount pod image")
    unique_id = volume_id
    test_mode = os.getenv("TEST_MODE")
    if test_mode == "pod-mount-share":
        unique_id = sc.name
    if test_mode == "fs-mount-share":
        unique_id = FS_NAME
    mount_pods = get_mount_pods(unique_id)
    if len(mount_pods.items) != 1:
        raise Exception("There should be 1 mount pods, [{}] are found.".format(len(mount_pods.items)))
    mount_pod = mount_pods.items[0]
    # check mount pod image
    if mount_pod.spec.containers[0].image != mount_image:
        raise Exception("Image of mount pod is not {}".format(mount_image))

    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))

    LOG.info("Check voldel pod image")
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    job = get_voldel_job(volume_id)
    # check voldel pod image
    if job.spec.template.spec.containers[0].image != mount_image:
        raise Exception("Image of voldel pod is not {}".format(mount_image))

    # delete test resources
    LOG.info("Remove sc {}".format(pvc.name))
    sc.delete()
    LOG.info("Test pass.")
    return


def test_static_mount_image():
    LOG.info("[test case] Deployment set mount image in PV begin..")
    mount_image = "juicedata/mount:ee-nightly"
    if IS_CE:
        mount_image = "juicedata/mount:ce-nightly"
    if IN_CCI:
        mount_image = CCI_MOUNT_IMAGE
    # deploy pv
    pv_name = "mount-image-pv"
    pv = PV(name=pv_name, access_mode="ReadWriteMany", volume_handle=pv_name,
            secret_name=SECRET_NAME, parameters={"juicefs/mount-image": mount_image})
    LOG.info("Deploy pv {}".format(pv.name))
    pv.create()

    # deploy pvc
    pvc = PVC(name="pvc-mount-image-static", access_mode="ReadWriteMany", storage_name="", pv=pv.name)
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    out_put = gen_random_string(6) + ".txt"
    deployment = Deployment(name="app-mount-image-static", pvc=pvc.name, replicas=1, out_put=out_put)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pv.get_volume_id()
    test_mode = os.getenv("TEST_MODE")
    if test_mode == "fs-mount-share":
        volume_id = FS_NAME
    LOG.info("Get volume_id {}".format(volume_id))
    result = check_mount_point(out_put)
    if not result:
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    LOG.info("Check mount pod image")
    mount_pods = get_mount_pods(volume_id)
    if len(mount_pods.items) != 1:
        raise Exception("There should be 1 mount pods, [{}] are found.".format(len(mount_pods.items)))
    mount_pod = mount_pods.items[0]
    # check mount pod image
    if mount_pod.spec.containers[0].image != mount_image:
        raise Exception("Image of mount pod is not {}".format(mount_image))

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    LOG.info("Remove pv {}".format(pvc.name))
    pv.delete()
    LOG.info("Test pass.")
    return


def test_share_mount():
    LOG.info("[test case] Two Deployment using storageClass shared mount begin..")
    # deploy pvc
    pvc1 = PVC(name="pvc-share-mount-1", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc1.name))
    pvc1.create()
    pvc2 = PVC(name="pvc-share-mount-2", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc2.name))
    pvc2.create()

    # deploy pod
    deployment1 = Deployment(name="app-share-mount-1", pvc=pvc1.name, replicas=1)
    LOG.info("Deploy deployment {}".format(deployment1.name))
    deployment1.create()
    pod1 = Pod(name="", deployment_name=deployment1.name, replicas=deployment1.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment1.name))
    result = pod1.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment1.name))
    deployment2 = Deployment(name="app-share-mount-2", pvc=pvc2.name, replicas=1)
    LOG.info("Deploy deployment {}".format(deployment2.name))
    deployment2.create()
    pod2 = Pod(name="", deployment_name=deployment2.name, replicas=deployment2.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment2.name))
    result = pod2.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment2.name))

    # check mount pod refs
    volume_id = STORAGECLASS_NAME
    test_mode = os.getenv("TEST_MODE")
    if test_mode == "fs-mount-share":
        volume_id = FS_NAME
    mount_pod_name = get_only_mount_pod_name(volume_id)
    LOG.info("Check mount pod {} refs.".format(mount_pod_name))
    result = check_mount_pod_refs(mount_pod_name, 2)
    if not result:
        raise Exception("Mount pod {} does not have {} juicefs- refs.".format(mount_pod_name, 2))

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment1.name))
    deployment1.delete()
    pod = Pod(name="", deployment_name=deployment1.name, replicas=deployment1.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment1.name))
    result = pod.watch_for_delete(deployment1.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment1.name))
    LOG.info("Remove pvc {}".format(pvc1.name))
    pvc1.delete()

    LOG.info("Remove deployment {}".format(deployment2.name))
    deployment2.delete()
    pod = Pod(name="", deployment_name=deployment2.name, replicas=deployment2.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment2.name))
    result = pod.watch_for_delete(deployment2.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment2.name))
    LOG.info("Remove pvc {}".format(pvc2.name))
    pvc2.delete()

    LOG.info("Test pass.")
    return


def test_path_pattern_in_storage_class():
    LOG.info("[test case] Path pattern in storageClass begin..")
    label_value = gen_random_string(3)
    anno_value = gen_random_string(3)
    # deploy sc
    sc_name = "path-pattern-dynamic"
    sc = StorageClass(
        name=sc_name, secret_name=SECRET_NAME,
        parameters={"pathPattern": "${.PVC.namespace}-${.PVC.name}-${.PVC.labels.abc}-${.PVC.annotations.abc}"})
    LOG.info("Deploy storageClass {}".format(sc.name))
    sc.create()

    # deploy pvc
    pvc = PVC(name="path-pattern-dynamic", access_mode="ReadWriteMany",
              storage_name=sc.name, pv="", labels={"abc": label_value}, annotations={"abc": anno_value})
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    out_put = gen_random_string(6) + ".txt"
    deployment = Deployment(name="app-path-pattern-dynamic", pvc=pvc.name, replicas=1, out_put=out_put)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                if not check_pod_ready(po):
                    subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    check_path = "{}-{}-{}-{}/{}".format("default", pvc.name, label_value, anno_value, out_put)
    result = check_mount_point(check_path)
    if not result:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
                subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
                subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("mount Point of {} are not ready within 5 min.".format(check_path))
    LOG.info("Test pass.")

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    LOG.info("Remove sc {}".format(pvc.name))
    sc.delete()
    return


def test_dynamic_pvc_delete_with_path_pattern():
    LOG.info("[test case] delete pvc with path pattern in storageClass begin..")
    label_value = gen_random_string(3)
    anno_value = gen_random_string(3)
    # deploy sc
    sc_name = "delete-pvc-path-pattern-dynamic"
    sc = StorageClass(
        name=sc_name, secret_name=SECRET_NAME,
        parameters={"pathPattern": "${.PVC.namespace}-${.PVC.name}-${.PVC.labels.abc}-${.PVC.annotations.abc}"})
    LOG.info("Deploy storageClass {}".format(sc.name))
    sc.create()

    # deploy pvc
    pvc = PVC(name="delete-pvc-path-pattern-dynamic", access_mode="ReadWriteMany",
              storage_name=sc.name, pv="", labels={"abc": label_value}, annotations={"abc": anno_value})
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    out_put = gen_random_string(6) + ".txt"
    deployment = Deployment(name="app-delete-pvc-path-pattern-dynamic", pvc=pvc.name, replicas=1, out_put=out_put)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                if not check_pod_ready(po):
                    subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    check_path = "{}-{}-{}-{}/{}".format("default", pvc.name, label_value, anno_value, out_put)
    result = check_mount_point(check_path)
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("mount Point of {} are not ready within 5 min.".format(check_path))

    LOG.info("Development delete..")
    deployment.delete()
    LOG.info("Watch deployment deleted..")
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(1)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))

    LOG.info("PVC delete..")
    pvc.delete()
    for i in range(0, 60):
        if pvc.check_is_deleted():
            LOG.info("PVC is deleted.")
            break
        LOG.info("PVC is not deleted.")
        time.sleep(5)

    LOG.info("Check dir is deleted or not..")
    file_exist = True
    for i in range(0, 60):
        f = pathlib.Path(GLOBAL_MOUNTPOINT + "/" + check_path)
        if f.exists() is False:
            file_exist = False
            break
        time.sleep(5)

    if file_exist:
        LOG.info("Mount point dir: ")
        LOG.info(os.listdir(GLOBAL_MOUNTPOINT))
        raise Exception("SubPath of volume_id {} still exists.".format(check_path))

    LOG.info("Test pass.")
    # delete test resources
    LOG.info("Remove sc {}".format(sc.name))
    sc.delete()
    return


def test_deployment_dynamic_patch_pv_with_webhook():
    LOG.info("[test case] Deployment dynamic update pv with webhook")
    # deploy pvc
    pvc = PVC(name="pvc-dynamic-update-pv-webhook", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    deployment = Deployment(name="app-dynamic-update-pv-webhook", pvc=pvc.name, replicas=2)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            if not check_pod_ready(po):
                subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/out.txt"
    result = check_mount_point(check_path)
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("mount Point of /{}/out.txt are not ready within 5 min.".format(volume_id))

    # patch pv
    subdir = gen_random_string(6)
    pv_name = volume_id
    pv = client.CoreV1Api().read_persistent_volume(name=pv_name)
    pv.spec.mount_options = ["subdir={}".format(subdir), "verbose"]
    LOG.info(f"Patch PV {pv_name}: add subdir={subdir} and verbose in mountOptions")
    client.CoreV1Api().patch_persistent_volume(pv_name, pv)

    # delete one app pod
    pods = client.CoreV1Api().list_namespaced_pod(
        namespace="default",
        label_selector="deployment={}".format(deployment.name)
    )
    pod = pods.items[0]
    pod_name = pod.metadata.name
    pod_namespace = pod.metadata.namespace
    LOG.info("Delete pod {}".format(pod_name))
    client.CoreV1Api().delete_namespaced_pod(pod_name, pod_namespace)
    # wait for pod deleted
    LOG.info("Wait for pod {} deleting...".format(pod_name))
    for i in range(0, 60):
        try:
            client.CoreV1Api().read_namespaced_pod(pod_name, pod_namespace)
            time.sleep(5)
            continue
        except client.exceptions.ApiException as e:
            if e.status == 404:
                LOG.info("Pod {} has been deleted.".format(pod_name))
                break
            raise Exception(e)

    # wait for app pod ready again
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    pod_ready = True
    for i in range(0, 60):
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_ready = True
            if not check_pod_ready(po):
                pod_ready = False
                time.sleep(2)
                break
        if pod_ready:
            break

    if not pod_ready:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            if not check_pod_ready(po):
                subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 2 min.".format(deployment.name))

    # check subdir
    LOG.info("Check subdir {}".format(subdir))
    result = check_mount_point(subdir + "/{}/out.txt".format(volume_id))
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("mount Point of /{}/out.txt are not ready within 5 min.".format(subdir))

    LOG.info("Test pass.")

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    return


def test_deployment_static_patch_pv_with_webhook():
    LOG.info("[test case] Deployment static update pv with webhook")
    # deploy pv
    pv = PV(name="pv-update-pv-webhook", access_mode="ReadWriteMany", volume_handle="pv-update-pv-webhook",
            secret_name=SECRET_NAME)
    LOG.info("Deploy pv {}".format(pv.name))
    pv.create()

    # deploy pvc
    pvc = PVC(name="pvc-static-update-pv-webhook", access_mode="ReadWriteMany", storage_name="", pv=pv.name)
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    out_put = gen_random_string(6) + ".txt"
    deployment = Deployment(name="app-static-update-pv-webhook", pvc=pvc.name, replicas=2, out_put=out_put)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            if not check_pod_ready(po):
                subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 5 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pv.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    result = check_mount_point(out_put)
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("Mount point of /mnt/jfs/{} are not ready within 5 min.".format(out_put))

    # patch pv
    subdir = gen_random_string(6)
    pv_name = pv.name
    pv = client.CoreV1Api().read_persistent_volume(name=pv_name)
    pv.spec.mount_options.append("subdir={}".format(subdir))
    LOG.info(f"Patch PV {pv_name}: add subdir={subdir} in mountOptions")
    client.CoreV1Api().patch_persistent_volume(pv_name, pv)

    # delete one app pod
    pods = client.CoreV1Api().list_namespaced_pod(
        namespace="default",
        label_selector="deployment={}".format(deployment.name)
    )
    pod = pods.items[0]
    pod_name = pod.metadata.name
    pod_namespace = pod.metadata.namespace
    LOG.info("Delete pod {}".format(pod_name))
    client.CoreV1Api().delete_namespaced_pod(pod_name, pod_namespace)
    # wait for pod deleted
    LOG.info("Wait for pod {} deleting...".format(pod_name))
    for i in range(0, 60):
        try:
            client.CoreV1Api().read_namespaced_pod(pod_name, pod_namespace)
            time.sleep(5)
            continue
        except client.exceptions.ApiException as e:
            if e.status == 404:
                LOG.info("Pod {} has been deleted.".format(pod_name))
                break
            raise Exception(e)

    # wait for app pod ready again
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    pod_ready = True
    for i in range(0, 60):
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_ready = True
            if not check_pod_ready(po):
                pod_ready = False
                time.sleep(2)
                break
        if pod_ready:
            break

    if not pod_ready:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            if not check_pod_ready(po):
                subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 2 min.".format(deployment.name))

    # check subdir
    LOG.info("Check subdir {}".format(subdir))
    result = check_mount_point(subdir + "/" + out_put)
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("mount Point of /{}/out.txt are not ready within 5 min.".format(subdir))

    LOG.info("Test pass.")

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    return


def test_dynamic_pvc_delete_not_last_with_path_pattern():
    LOG.info("[test case] delete pvc with path pattern not last in storageClass begin..")
    label_value = gen_random_string(3)
    anno_value = gen_random_string(3)
    # deploy sc
    sc_name = "delete-pvc-path-pattern-dynamic-not-last"
    sc = StorageClass(
        name=sc_name, secret_name=SECRET_NAME,
        parameters={"pathPattern": "${.PVC.namespace}-${.PVC.labels.abc}-${.PVC.annotations.abc}"})
    LOG.info("Deploy storageClass {}".format(sc.name))
    sc.create()

    # deploy pvc
    pvc = PVC(name="delete-pvc-path-pattern-not-last", access_mode="ReadWriteMany",
              storage_name=sc.name, pv="", labels={"abc": label_value}, annotations={"abc": anno_value})
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # deploy the other pvc
    other_pvc = PVC(name="other-delete-pvc-path-pattern-not-last", access_mode="ReadWriteMany",
                    storage_name=sc.name, pv="", labels={"abc": label_value}, annotations={"abc": anno_value})
    LOG.info("Deploy pvc {}".format(pvc.name))
    other_pvc.create()

    # deploy pod
    out_put = gen_random_string(6) + ".txt"
    deployment = Deployment(name="app-delete-pvc-path-pattern-not-last", pvc=pvc.name, replicas=1, out_put=out_put)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    check_path = "{}-{}-{}/{}".format("default", label_value, anno_value, out_put)
    result = check_mount_point(check_path)
    if not result:
        raise Exception("mount Point of {} are not ready within 5 min.".format(check_path))

    LOG.info("Development delete..")
    deployment.delete()
    LOG.info("Watch deployment deleted..")
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(1)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))

    LOG.info("PVC delete..")
    pvc.delete()
    for i in range(0, 60):
        if pvc.check_is_deleted():
            LOG.info("PVC is deleted.")
            break
        LOG.info("PVC is not deleted.")
        time.sleep(5)

    LOG.info("Check dir is deleted or not..")
    file_exist = True
    for i in range(0, 60):
        f = pathlib.Path(GLOBAL_MOUNTPOINT + "/" + check_path)
        if f.exists() is False:
            file_exist = False
            break
        time.sleep(5)

    if not file_exist:
        LOG.info("Mount point dir: ")
        LOG.info(os.listdir(GLOBAL_MOUNTPOINT))
        raise Exception(
            "SubPath of volume_id {} not exists, it should not be deleted because not the last".format(check_path))

    LOG.info("Test pass.")
    # delete test resources
    LOG.info("Remove sc {}".format(sc.name))
    sc.delete()
    LOG.info("Remove pvc {}".format(other_pvc.name))
    other_pvc.delete()


def test_dynamic_mount_image_with_webhook():
    LOG.info("[test case] Deployment set mount image in storageClass with webhook begin..")
    mount_image = "juicedata/mount:ee-nightly"
    if IS_CE:
        mount_image = "juicedata/mount:ce-nightly"
    if IN_CCI:
        mount_image = CCI_MOUNT_IMAGE
    # deploy sc
    sc_name = "mount-image-dynamic-webhook"
    sc = StorageClass(name=sc_name, secret_name=SECRET_NAME,
                      parameters={"juicefs/mount-image": mount_image})
    LOG.info("Deploy storageClass {}".format(sc.name))
    sc.create()

    # deploy pvc
    pvc = PVC(name="pvc-mount-image-dynamic-webhook", access_mode="ReadWriteMany", storage_name=sc.name, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    deployment = Deployment(name="app-mount-image-dynamic-webhook", pvc=pvc.name, replicas=1)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            if not check_pod_ready(po):
                subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/out.txt"
    result = check_mount_point(check_path)
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    # check sidecar image
    LOG.info("Check sidecar image")
    pods = client.CoreV1Api().list_namespaced_pod(
        namespace="default",
        label_selector="deployment={}".format(deployment.name)
    )
    if len(pods.items) != 1:
        raise Exception("Pods of deployment {} are not ready.".format(deployment.name))

    pod = pods.items[0]
    found_image = ""
    for container in pod.spec.containers:
        if container.name == "jfs-mount":
            found_image = container.image
    if found_image == "":
        for container in pod.spec.init_containers:
            if container.name == "jfs-mount":
                found_image = container.image

    if found_image != mount_image:
        raise Exception("Image of sidecar is not {}".format(mount_image))

    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))

    LOG.info("Check voldel pod image")
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    job = get_voldel_job(volume_id)
    # check voldel pod image
    if job.spec.template.spec.containers[0].image != mount_image:
        raise Exception("Image of voldel pod is not {}".format(mount_image))

    # delete test resources
    LOG.info("Remove sc {}".format(pvc.name))
    sc.delete()
    LOG.info("Test pass.")
    return


def test_static_mount_image_with_webhook():
    LOG.info("[test case] Deployment set mount image in PV begin..")
    mount_image = "juicedata/mount:ee-nightly"
    if IS_CE:
        mount_image = "juicedata/mount:ce-nightly"
    if IN_CCI:
        mount_image = CCI_MOUNT_IMAGE
    # deploy pv
    pv_name = "mount-image-pv-webhook"
    pv = PV(name=pv_name, access_mode="ReadWriteMany", volume_handle=pv_name,
            secret_name=SECRET_NAME, parameters={"juicefs/mount-image": mount_image})
    LOG.info("Deploy pv {}".format(pv.name))
    pv.create()

    # deploy pvc
    pvc = PVC(name="pvc-mount-image-static-webhook", access_mode="ReadWriteMany", storage_name="", pv=pv.name)
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    out_put = gen_random_string(6) + ".txt"
    deployment = Deployment(name="app-mount-image-static-webhook", pvc=pvc.name, replicas=1, out_put=out_put)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            if not check_pod_ready(po):
                subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pv.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    result = check_mount_point(out_put)
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    # check sidecar image
    LOG.info("Check sidecar image")
    pods = client.CoreV1Api().list_namespaced_pod(
        namespace="default",
        label_selector="deployment={}".format(deployment.name)
    )
    if len(pods.items) != 1:
        raise Exception("Pods of deployment {} are not ready.".format(deployment.name))

    pod = pods.items[0]
    found_image = ""
    for container in pod.spec.containers:
        if container.name == "jfs-mount":
            found_image = container.image
    if found_image == "":
        for container in pod.spec.init_containers:
            if container.name == "jfs-mount":
                found_image = container.image

    if found_image != mount_image:
        raise Exception("Image of sidecar is not {}".format(mount_image))

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    LOG.info("Remove pv {}".format(pvc.name))
    pv.delete()
    LOG.info("Test pass.")
    return


# only for webhook
def test_job_complete_using_storage():
    LOG.info("[test case] Job using storageClass with rwm begin..")
    # deploy pvc
    pvc = PVC(name="pvc-job-dynamic", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    job = Job(name="job-dynamic", pvc=pvc.name)
    LOG.info("Deploy Job {}".format(job.name))
    job.create()
    pod = Pod(name="", deployment_name=job.name, replicas=1)
    LOG.info("Watch for pods of {} for success.".format(job.name))
    result = pod.watch_for_success()
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(job.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            if not check_pod_ready(po):
                subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of job {} are not ready within 10 min.".format(job.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/out.txt"
    result = check_mount_point(check_path)
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(job.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    # check job complete
    LOG.info("Check job complete..")
    result = job.watch_for_complete()
    if not result:
        raise Exception("Job {} is not complete within 1 min.".format(job.name))
    LOG.info("Test pass.")

    # delete test resources
    LOG.info("Remove job {}".format(job.name))
    job.delete()
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    return


def test_static_job_complete():
    LOG.info("[test case] Job static with rwm begin..")
    # deploy pv
    pv_name = "pv-for-job"
    pv = PV(name=pv_name, access_mode="ReadWriteMany", volume_handle=pv_name, secret_name=SECRET_NAME)
    LOG.info("Deploy pv {}".format(pv.name))
    pv.create()

    # deploy pvc
    pvc = PVC(name="pvc-job-static", access_mode="ReadWriteMany", storage_name="", pv=pv.name)
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    out_put = gen_random_string(6) + ".txt"
    job = Job(name="job-static", pvc=pvc.name, out_put=out_put)
    LOG.info("Deploy Job {}".format(job.name))
    job.create()
    pod = Pod(name="", deployment_name=job.name, replicas=1)
    LOG.info("Watch for pods of {} for success.".format(job.name))
    result = pod.watch_for_success()
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(job.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            if not check_pod_ready(po):
                subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of job {} are not ready within 10 min.".format(job.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = out_put
    result = check_mount_point(check_path)
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(job.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    # check job complete
    LOG.info("Check job complete..")
    result = job.watch_for_complete()
    if not result:
        raise Exception("Job {} is not complete within 1 min.".format(job.name))
    LOG.info("Test pass.")

    # delete test resources
    LOG.info("Remove job {}".format(job.name))
    job.delete()
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    return


def test_webhook_two_volume():
    LOG.info("[test case] Deployment using two PVC with rwm begin..")
    # deploy pv
    pv_name1 = "pv-one"
    pv1 = PV(name=pv_name1, access_mode="ReadWriteMany", volume_handle=pv_name1, secret_name=SECRET_NAME,
             options=[f"subdir={pv_name1}"])
    LOG.info("Deploy pv {}".format(pv1.name))
    pv1.create()

    pv_name2 = "pv-two"
    pv2 = PV(name=pv_name2, access_mode="ReadWriteMany", volume_handle=pv_name2, secret_name=SECRET_NAME,
             options=[f"subdir={pv_name2}"])
    LOG.info("Deploy pv {}".format(pv2.name))
    pv2.create()

    # deploy pvc
    pvc1 = PVC(name="pvc-one", access_mode="ReadWriteMany", storage_name="", pv=pv1.name)
    LOG.info("Deploy pvc {}".format(pvc1.name))
    pvc1.create()
    pvc2 = PVC(name="pvc-two", access_mode="ReadWriteMany", storage_name="", pv=pv2.name)
    LOG.info("Deploy pvc {}".format(pvc2.name))
    pvc2.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc1.check_is_bound() and pvc2.check_is_bound():
            break
        time.sleep(1)

    output = gen_random_string(6) + ".txt"
    # deploy pod
    deployment = Deployment(name="deploy-two", pvc="", replicas=1, out_put=output, pvcs=[pvc1.name, pvc2.name])
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=1)
    LOG.info("Watch for pods of {} for success.".format(pod.name))
    result = pod.watch_for_success()
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            if not check_pod_ready(po):
                subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point for pvc1
    LOG.info("Check mount point..")
    volume_id = pvc1.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/" + output
    result = check_mount_point(check_path)
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    volume_id = pvc2.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/" + output
    result = check_mount_point(check_path)
    if not result:
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        for po in pods.items:
            pod_name = po.metadata.name
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
            subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    # check sidecar
    LOG.info("Check sidecar..")
    pods = client.CoreV1Api().list_namespaced_pod(
        namespace="default",
        label_selector="deployment={}".format(deployment.name)
    )
    if len(pods.items) != 1:
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))
    pod = pods.items[0]
    if len(pod.spec.containers) != 3 and len(pod.spec.init_containers) != 2:
        raise Exception(
            "Pod {} should have 3 containers/ 2 init_containers, only {}/{} has been found".format(pod.name, len(pod.spec.containers), len(pod.spec.init_containers)))
    LOG.info("Test pass.")

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    LOG.info("Remove pvc 1 {}".format(pvc1.name))
    pvc1.delete()
    LOG.info("Remove pvc 2 {}".format(pvc2.name))
    pvc2.delete()
    return


def test_sidecar_config_with_node_selector():
    LOG.info("[test case] Sidecar mountPodPatch nodeSelector config begin..")
    node_selector_key = "jfs-e2e-sidecar-node-selector"
    test_cfg = {
        "mountPodPatch": [
            {
                "nodeSelector": {
                    "matchLabels": {
                        node_selector_key: "matched"
                    }
                },
                "env": [
                    {
                        "name": "JFS_E2E_NODE_SELECTOR",
                        "value": "matched"
                    }
                ]
            },
            {
                "nodeSelector": {
                    "matchLabels": {
                        node_selector_key: "unmatched"
                    }
                },
                "env": [
                    {
                        "name": "JFS_E2E_NODE_SELECTOR_UNMATCHED",
                        "value": "unmatched"
                    }
                ]
            }
        ]
    }
    update_config(test_cfg)
    subprocess.check_call(
        ["kubectl", "annotate", "pods", "--overwrite", "-n", KUBE_SYSTEM, "-l", "app=juicefs-csi-controller",
         "updatedAt=" + str(int(time.time()))])

    time.sleep(2)
    pvc = PVC(name="pvc-sidecar-config-node-selector", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME,
              pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    deployment = Deployment(name="app-sidecar-config-node-selector", pvc=pvc.name, replicas=1,
                            node_selector={node_selector_key: "matched"})
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = None
    for i in range(0, 60):
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        if len(pods.items) == 1:
            pod = pods.items[0]
            break
        time.sleep(1)
    if pod is None:
        raise Exception("Pod of deployment {} is not created within 1 min.".format(deployment.name))

    mount_container = None
    for container in pod.spec.containers:
        if container.name == "jfs-mount":
            mount_container = container
    if mount_container is None and pod.spec.init_containers:
        for container in pod.spec.init_containers:
            if container.name == "jfs-mount":
                mount_container = container
    if mount_container is None:
        raise Exception("Pod {} should have jfs-mount container".format(pod.metadata.name))

    envs = {env.name: env.value for env in mount_container.env or []}
    if envs.get("JFS_E2E_NODE_SELECTOR") != "matched":
        raise Exception("sidecar nodeSelector config env not set")
    if "JFS_E2E_NODE_SELECTOR_UNMATCHED" in envs:
        raise Exception("sidecar unmatched nodeSelector config env should not be applied")

    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    deploy_pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = deploy_pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()

    update_config({})
    subprocess.check_call(
        ["kubectl", "annotate", "pods", "--overwrite", "-n", KUBE_SYSTEM, "-l", "app=juicefs-csi-controller",
         "updatedAt=" + str(int(time.time()))])

    LOG.info("Test pass.")
    return


def test_sidecar_config_resource_percentages_with_node_selector():
    LOG.info("[test case] Sidecar resourcePercentages nodeSelector config begin..")
    node_selector_key = "jfs-e2e-sidecar-resource-percentages"
    test_cfg = {
        "mountPodPatch": [
            {
                "nodeSelector": {
                    "matchLabels": {
                        node_selector_key: "matched"
                    }
                },
                "resourcePercentages": {
                    "requests": {
                        "cpu": "30%",
                        "memory": "30%"
                    },
                    "limits": {
                        "cpu": "30%",
                        "memory": "30%"
                    },
                    "minLimits": {
                        "cpu": "800m",
                        "memory": "128Mi"
                    }
                },
                "mountOptions": [
                    "buffer-size=50%"
                ]
            }
        ]
    }
    update_config(test_cfg)
    subprocess.check_call(
        ["kubectl", "annotate", "pods", "--overwrite", "-n", KUBE_SYSTEM, "-l", "app=juicefs-csi-controller",
         "updatedAt=" + str(int(time.time()))])

    time.sleep(10)
    app_pvc = PVC(name="pvc-sidecar-resource-percentages-app", access_mode="ReadWriteMany",
                  storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(app_pvc.name))
    app_pvc.create()
    init_pvc = PVC(name="pvc-sidecar-resource-percentages-init", access_mode="ReadWriteMany",
                   storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(init_pvc.name))
    init_pvc.create()

    for i in range(0, 60):
        if app_pvc.check_is_bound() and init_pvc.check_is_bound():
            break
        time.sleep(1)

    init_container = client.V1Container(
        name="init-app",
        image="ubuntu",
        command=["sh", "-c", "true"],
        volume_mounts=[client.V1VolumeMount(
            name="juicefs-init-pv",
            mount_path="/init-data",
        )],
        resources=client.V1ResourceRequirements(
            requests={
                "cpu": "1",
                "memory": "2Gi",
            },
            limits={
                "cpu": "3",
                "memory": "4Gi",
            }
        )
    )
    init_volume = client.V1Volume(
        name="juicefs-init-pv",
        persistent_volume_claim=client.V1PersistentVolumeClaimVolumeSource(claim_name=init_pvc.name)
    )
    deployment = Deployment(name="app-sidecar-resource-percentages", pvc=app_pvc.name, replicas=1,
                            node_selector={node_selector_key: "matched"},
                            resources=client.V1ResourceRequirements(
                                requests={
                                    "cpu": "2",
                                    "memory": "1Gi",
                                },
                                limits={
                                    "cpu": "4",
                                    "memory": "2Gi",
                                }
                            ),
                            init_containers=[init_container],
                            additional_volumes=[init_volume])
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()

    pod = None
    for i in range(0, 60):
        pods = client.CoreV1Api().list_namespaced_pod(
            namespace="default",
            label_selector="deployment={}".format(deployment.name)
        )
        if len(pods.items) == 1:
            pod = pods.items[0]
            break
        time.sleep(1)
    if pod is None:
        raise Exception("Pod of deployment {} is not created within 1 min.".format(deployment.name))

    mount_containers = {}
    for container in pod.spec.containers or []:
        if container.name.startswith("jfs-mount"):
            mount_containers[container.name] = container
    for container in pod.spec.init_containers or []:
        if container.name.startswith("jfs-mount"):
            mount_containers[container.name] = container

    expected_resources = {
        "jfs-mount": {
            "requests": {"cpu": "600m", "memory": "308Mi"},
            "limits": {"cpu": "1200m", "memory": "615Mi"},
            "buffer-size": "308",
        },
        "jfs-mount-1": {
            "requests": {"cpu": "300m", "memory": "615Mi"},
            "limits": {"cpu": "900m", "memory": "1229Mi"},
            "buffer-size": "615",
        },
    }
    for name, expected in expected_resources.items():
        mount_container = mount_containers.get(name)
        if mount_container is None:
            raise Exception("Pod {} should have {} container".format(pod.metadata.name, name))
        requests = mount_container.resources.requests or {}
        limits = mount_container.resources.limits or {}
        if requests != expected["requests"]:
            raise Exception("{} requests should be {}, got {}".format(name, expected["requests"], requests))
        if limits != expected["limits"]:
            raise Exception("{} limits should be {}, got {}".format(name, expected["limits"], limits))
        command = " ".join(mount_container.command or [])
        if "buffer-size={}".format(expected["buffer-size"]) not in command:
            raise Exception("{} buffer-size should be {}, command: {}".format(
                name, expected["buffer-size"], command))

    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    deploy_pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = deploy_pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(app_pvc.name))
    app_pvc.delete()
    LOG.info("Remove pvc {}".format(init_pvc.name))
    init_pvc.delete()

    update_config({})
    subprocess.check_call(
        ["kubectl", "annotate", "pods", "--overwrite", "-n", KUBE_SYSTEM, "-l", "app=juicefs-csi-controller",
         "updatedAt=" + str(int(time.time()))])

    LOG.info("Test pass.")
    return


def test_dynamic_expand():
    if not is_quota_supported():
        LOG.info("juicefs donot support quota, skip.")
        return
    LOG.info("[test case] Dynamic PVC capacity expand begin..")
    # deploy pvc
    pvc = PVC(name="pvc-cap-expand", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    deployment = Deployment(name="app-dynamic-cap-expand", pvc=pvc.name, replicas=1)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                if not check_pod_ready(po):
                    subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/out.txt"
    result = check_mount_point(check_path)
    if not result:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                subprocess.check_call(["kubectl", "logs", pod_name, "-c", "jfs-mount", "-n", "default"])
                subprocess.check_call(["kubectl", "logs", pod_name, "-c", "app", "-n", "default"])
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))
    LOG.info("Test pass.")

    # expand pvc
    LOG.info("Expand pvc {} to 2Gi".format(pvc.name))
    pvc.update_capacity("2Gi")
    pods = client.CoreV1Api().list_namespaced_pod(
        namespace="default",
        label_selector="deployment={}".format(deployment.name)
    )
    check_quota(pods.items[0].metadata.name, "2.0G")

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    return


def test_mountpod_recreated():
    if MOUNT_MODE != "pod":
        return

    LOG.info("[test case] Test mountpod delete and recreated begin..")
    # deploy pvc
    pvc = PVC(name="pvc-mountpod-recreated", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    deployment = Deployment(name="app-recreated", pvc=pvc.name, replicas=1)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()

    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/out.txt"
    result = check_mount_point(check_path)
    if not result:
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    LOG.info("Start to delete mountpod..")
    mount_pod = Pod(name=get_only_mount_pod_name(volume_id), deployment_name="", replicas=1, namespace=KUBE_SYSTEM)
    mount_pod.delete()

    # wait for mountpod recreated
    LOG.info("Wait for mountpod recreated..")
    is_ready = False
    for i in range(0, 60):
        try:
            new_mount_pod = Pod(name=get_only_mount_pod_name(volume_id), deployment_name="", replicas=1, namespace=KUBE_SYSTEM)
            is_ready = new_mount_pod.is_ready()
            if is_ready:
                break
            time.sleep(5)
        except Exception as e:
            LOG.info(e)
            time.sleep(5)
            continue
    if not is_ready:
        raise Exception("Mount pod {} didn't recovery within 5 min.".format(mount_pod.name))

    # check mount point
    LOG.info("Check mount point..")
    result = check_mount_point(check_path)
    if not result:
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))
    LOG.info("Test pass.")

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()
    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of deployment {} for delete.".format(deployment.name))
    result = pod.watch_for_delete(deployment.replicas)
    if not result:
        raise Exception("Pods of deployment {} are not delete within 5 min.".format(deployment.name))
    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    return


def test_validate_pv():
    LOG.info("[test case] Test validate pv begin..")
    # deploy one pv
    pv = PV(name="pv-with-duplicate-handle", access_mode="ReadWriteMany", volume_handle="pv-with-duplicate-handle",
            secret_name=SECRET_NAME)
    LOG.info("Deploy pv {}".format(pv.name))
    pv.create()

    # deploy pv with duplicate handle
    pv1 = PV(name="pv-with-duplicate-handle-1", access_mode="ReadWriteMany", volume_handle="pv-with-duplicate-handle",
             secret_name=SECRET_NAME)
    LOG.info("Deploy pv {}".format(pv1.name))
    try:
        pv1.create()
    except Exception as e:
        LOG.info(e)
        LOG.info("Test pass.")
        # delete test resources
        LOG.info("Remove pv {}".format(pv.name))
        pv.delete()
        return

    raise Exception("PV with duplicate handle should not be created.")


def test_config():
    LOG.info("[test case] Test config begin..")
    test_cfg = {
        "mountPodPatch": [
            {
                "labels": {
                    "apply": "global_labels"
                },
                "hostNetwork": True,
            },
            {
                "pvcSelector": {
                    "matchLabels": {
                        "enable_liveness": "true"
                    },
                },
                "livenessProbe": {
                    "exec": {
                        "command": [
                            "stat",
                            "${MOUNT_POINT}"
                        ]
                    },
                    "failureThreshold": 3,
                    "initialDelaySeconds": 10,
                    "periodSeconds": 5,
                    "successThreshold": 1
                }
            },
            {
                "nodeSelector": {
                    "matchLabels": {
                        "kubernetes.io/os": "linux"
                    }
                },
                "hostPID": True
            },
            {
                "nodeSelector": {
                    "matchLabels": {
                        "kubernetes.io/os": "windows"
                    }
                },
                "hostIPC": True
            }
        ]
    }
    update_config(test_cfg)
    # patch all csi-node pods anno to make cfg update faster
    subprocess.check_call(
        ["kubectl", "annotate", "pods", "--overwrite", "-n", KUBE_SYSTEM, "-l", "app=juicefs-csi-node",
         "updatedAt=" + str(int(time.time()))])

    time.sleep(2)
    # deploy pvc
    pvc1 = PVC(name="pvc-config-without-labels", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc1.name))
    pvc1.create()

    pvc2 = PVC(name="pvc-config-enable-liveness", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="",
               labels={"enable_liveness": "true"})
    LOG.info("Deploy pvc {}".format(pvc2.name))
    pvc2.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc1.check_is_bound() and pvc2.check_is_bound():
            break
        time.sleep(1)

    deployment = Deployment(name="app-config", replicas=1, pvc=pvc1.name, pvcs=[pvc1.name, pvc2.name])
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()

    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    volume_id_1 = pvc1.get_volume_id()
    volume_id_2 = pvc2.get_volume_id()
    LOG.info("Check mountpod config..")
    mount_pod_1 = Pod(name=get_only_mount_pod_name(volume_id_1), deployment_name="", replicas=1, namespace=KUBE_SYSTEM)
    mount_pod_2 = Pod(name=get_only_mount_pod_name(volume_id_2), deployment_name="", replicas=1, namespace=KUBE_SYSTEM)
    metadata_1 = mount_pod_1.get_metadata()
    spce_1 = mount_pod_1.get_spec()
    spce_2 = mount_pod_2.get_spec()

    if metadata_1.labels.get("apply") != "global_labels":
        raise Exception("mountpod config labels not set")

    if spce_1.host_network != True:
        raise Exception("mountpod config hostNetwork not set")
    if spce_1.host_pid != True:
        raise Exception("mountpod nodeSelector hostPID not set")
    if spce_1.host_ipc == True:
        raise Exception("mountpod unmatched nodeSelector hostIPC should not be applied")

    metadata_2 = mount_pod_2.get_metadata()
    if metadata_2.labels.get("apply") != "global_labels":
        raise Exception("mountpod config labels not set for second volume")
    if spce_2.host_pid != True:
        raise Exception("mountpod nodeSelector hostPID not set for second volume")
    if spce_2.host_ipc == True:
        raise Exception("mountpod unmatched nodeSelector hostIPC should not be applied for second volume")

    if volume_id_2 not in spce_2.containers[0].liveness_probe._exec.command[1]:
        raise Exception("mountpod config livenessProbe not set")

    LOG.info("Check mount point..")
    LOG.info("Get volume_id {}".format(volume_id_1))
    check_path = volume_id_1 + "/out.txt"
    result = check_mount_point(check_path)
    if not result:
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id_1))

    LOG.info("Get volume_id {}".format(volume_id_2))
    check_path = volume_id_2 + "/out.txt"
    result = check_mount_point(check_path)
    if not result:
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id_2))

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()

    LOG.info("Remove pvc 1 {}".format(pvc1.name))
    pvc1.delete()

    LOG.info("Remove pvc 2 {}".format(pvc2.name))
    pvc2.delete()

    # reset to empty config
    update_config({})

    # patch all csi-node pods anno to make cfg update faster
    subprocess.check_call(
        ["kubectl", "annotate", "pods", "--overwrite", "-n", KUBE_SYSTEM, "-l", "app=juicefs-csi-node",
         "updatedAt=" + str(int(time.time()))])

    LOG.info("Test pass.")


def _apply_template_config(config, revision):
    update_config(config)
    subprocess.check_call(
        ["kubectl", "annotate", "pods", "--overwrite", "-n", KUBE_SYSTEM, "-l", "app=juicefs-csi-node",
         "updatedAt=" + revision])


def _wait_for_template_config(config_id):
    kube = client.CoreV1Api()

    def loaded_config(pod):
        log = kube.read_namespaced_pod_log(
            pod.metadata.name, KUBE_SYSTEM, container="juicefs-plugin", tail_lines=200)
        return any("config loaded" in line and config_id in line for line in log.splitlines())

    for _ in range(120):
        pods = kube.list_namespaced_pod(
            namespace=KUBE_SYSTEM, label_selector="app=juicefs-csi-node").items
        active = [pod for pod in pods if pod.metadata.deletion_timestamp is None]
        if active and all(loaded_config(pod) for pod in active):
            return
        time.sleep(1)
    raise Exception("CSI node did not load the template config within 2 min")


def _wait_for_replacement_mount_pod(volume_id, old_uid):
    for _ in range(60):
        replacements = [
            pod for pod in get_mount_pods(volume_id).items
            if pod.metadata.uid != old_uid and pod.metadata.deletion_timestamp is None
        ]
        if len(replacements) == 1 and check_pod_ready(replacements[0]):
            return replacements[0]
        time.sleep(1)
    raise Exception("Replacement mount pod was not ready within 1 min")


def test_recreate_mountpod_with_template_config():
    LOG.info("[test case] Test recreate mountpod with template config..")

    config_id = str(time.time_ns())
    config_label = "e2e-template-config"
    new_cfg = {
        "mountPodPatch": [
            {
                "labels": {config_label: config_id},
                "readinessProbe": {
                    "initialDelaySeconds": 3,
                    "exec": {
                        "command": [
                            "stat",
                            "${MOUNT_POINT}"
                        ]
                    }
                }
            }
        ]
    }
    original = get_config()
    try:
        _apply_template_config(new_cfg, config_id)
        _wait_for_template_config(config_id)
        with ExitStack() as cleanup:
            _check_recreated_mount_pod(config_label, config_id, cleanup)
    finally:
        _apply_template_config(original, str(time.time_ns()))
    LOG.info("Test pass.")


def _check_recreated_mount_pod(config_label, config_id, cleanup):
    pvc = PVC(name="pvc-mountpod-recreated-with-template-config", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME,
              pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()
    cleanup.callback(pvc.delete)

    for _ in range(60):
        if pvc.check_is_bound():
            break
        time.sleep(1)
    else:
        raise Exception(f"PVC {pvc.name} was not bound within 1 min")

    deployment = Deployment(name="app-recreated-with-template-config", pvc=pvc.name, replicas=1)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()
    cleanup.callback(deployment.delete)

    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/out.txt"
    result = check_mount_point(check_path)
    if not result:
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    LOG.info("Start to delete mountpod..")
    mount_pod = Pod(name=get_only_mount_pod_name(volume_id), deployment_name="", replicas=1, namespace=KUBE_SYSTEM)
    mount_metadata = mount_pod.get_metadata()
    labels = mount_metadata.labels or {}
    old_hash = labels.get("juicefs-hash")
    if labels.get(config_label) != config_id or not old_hash:
        raise Exception("Initial mount pod is missing the template config or its hash")
    mount_pod.delete()

    # wait for mountpod recreated
    LOG.info("Wait for mountpod recreated..")

    result = pod.watch_for_success()
    if not result:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                if not check_pod_ready(po):
                    subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    result = check_mount_point(check_path)
    if not result:
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    replacement = _wait_for_replacement_mount_pod(volume_id, mount_metadata.uid)
    labels = replacement.metadata.labels or {}
    if labels.get(config_label) != config_id or labels.get("juicefs-hash") != old_hash:
        raise Exception("Replacement mount pod has a different config or hash")


def test_recreate_mountpod_reload_config():
    LOG.info("[test case] Test recreate mountpod need reload config begin..")

    init_config = {
        "mountPodPatch": [
            {
                "labels": {
                    "apply": "global_labels"
                },
                "hostNetwork": True,
            },
            {
                "ceMountImage": "juicedata/mount:ce-nightly",
                "eeMountImage": "juicedata/mount:ee-nightly",
            },
            {
                "resources": {
                    "requests": {
                        "cpu": "100m",
                        "memory": "128Mi"
                    },
                    "limits": {
                        "cpu": "2",
                        "memory": "2Gi"
                    }
                }
            }
        ]
    }
    update_config(init_config)
    # patch all csi-node pods anno to make cfg update faster
    subprocess.check_call(
        ["kubectl", "annotate", "pods", "--overwrite", "-n", KUBE_SYSTEM, "-l", "app=juicefs-csi-node",
         "updatedAt=" + str(int(time.time()))])

    pvc = PVC(name="pvc-mountpod-recreated-reload-config", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME,
              pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # deploy pod
    deployment = Deployment(name="app-recreated-reload-config", pvc=pvc.name, replicas=1)
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()

    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    LOG.info("Check mount point..")
    volume_id = pvc.get_volume_id()
    LOG.info("Get volume_id {}".format(volume_id))
    check_path = volume_id + "/out.txt"
    result = check_mount_point(check_path)
    if not result:
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    # update cfg
    new_cfg = {
        "mountPodPatch": [
            {
                "labels": {
                    "apply": "updated_config",
                    "volume_id": r"${VOLUME_ID}",
                    "volume_name": r"${VOLUME_NAME}",
                },
                "hostNetwork": False,
            },
            {
                "ceMountImage": "juicedata/mount:ce-v1.2.0",
                "eeMountImage": "juicedata/mount:ee-5.0.20-c87a555",
            },
            {
                "resources": {
                    "requests": {
                        "cpu": "200m",
                        "memory": "128Mi"
                    },
                    "limits": {
                        "cpu": "2",
                        "memory": "2Gi"
                    }
                }
            }
        ]
    }
    update_config(new_cfg)

    # patch all csi-node pods anno to make cfg update faster
    subprocess.check_call(
        ["kubectl", "annotate", "pods", "--overwrite", "-n", KUBE_SYSTEM, "-l", "app=juicefs-csi-node",
         "updatedAt=" + str(int(time.time()))])
    # sleep 2s to wait config update
    time.sleep(2)

    LOG.info("Start to delete mountpod..")
    mount_pod = Pod(name=get_only_mount_pod_name(volume_id), deployment_name="", replicas=1, namespace=KUBE_SYSTEM)
    mount_pod.delete()

    # wait for mountpod recreated
    LOG.info("Wait for mountpod recreated..")

    result = pod.watch_for_success()
    if not result:
        if MOUNT_MODE == "webhook":
            pods = client.CoreV1Api().list_namespaced_pod(
                namespace="default",
                label_selector="deployment={}".format(deployment.name)
            )
            for po in pods.items:
                pod_name = po.metadata.name
                if not check_pod_ready(po):
                    subprocess.check_call(["kubectl", "get", "po", pod_name, "-o", "yaml", "-n", "default"])
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check mount point
    LOG.info("Check mount point..")
    result = check_mount_point(check_path)
    if not result:
        raise Exception("mount Point of /jfs/{}/out.txt are not ready within 5 min.".format(volume_id))

    mount_pod = Pod(name=wait_get_only_mount_pod_name(volume_id), deployment_name="", replicas=1, namespace=KUBE_SYSTEM)
    if mount_pod.get_metadata().labels.get("apply") != "updated_config":
        raise Exception("mountpod config labels not set")
    if mount_pod.get_metadata().labels.get("volume_id") != volume_id:
        raise Exception("mountpod config volume id not set")
    if mount_pod.get_metadata().labels.get("volume_name") == "":
        raise Exception("mountpod config volume name not set")

    if mount_pod.get_spec().host_network == True:
        raise Exception("mountpod config hostNetwork not set to false")

    updated_image = "juicedata/mount:ee-5.0.20-c87a555"
    if IS_CE:
        updated_image = "juicedata/mount:ce-v1.2.0"
    if mount_pod.get_spec().containers[0].image != updated_image:
        raise Exception("mountpod config image not set")

    if mount_pod.get_spec().containers[0].resources.requests["cpu"] != "200m":
        raise Exception("mountpod config resources not set")

    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()

    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()

    # reset to empty config
    update_config({})

    # patch all csi-node pods anno to make cfg update faster
    subprocess.check_call(
        ["kubectl", "annotate", "pods", "--overwrite", "-n", KUBE_SYSTEM, "-l", "app=juicefs-csi-node",
         "updatedAt=" + str(int(time.time()))])

    LOG.info("Test pass.")

def test_secret_has_owner_reference():
    LOG.info("[test case] test secret has owner reference begin...")

    dynamic_pvc_1 = PVC(name="pv-secret-owner-reference-dynamic-1", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME,
              pv="")
    LOG.info("Deploy pvc {}".format(dynamic_pvc_1.name))
    dynamic_pvc_1.create()

    static_pv = PV(name="pv-secret-owner-reference-static", access_mode="ReadWriteMany", volume_handle="pv-secret-owner-reference-static-different", secret_name=SECRET_NAME)
    LOG.info("Deploy pv {}".format(static_pv.name))
    static_pv.create()
    static_pvc = PVC(name="pvc-secret-owner-reference-static", access_mode="ReadWriteMany", storage_name="", pv=static_pv.name)
    LOG.info("Deploy pvc {}".format(static_pvc.name))
    static_pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if dynamic_pvc_1.check_is_bound() and static_pvc.check_is_bound():
            break
        time.sleep(1)

    deployment = Deployment(name="app-secret-owner-reference", replicas=1, pvc=dynamic_pvc_1.name, pvcs=[static_pvc.name, dynamic_pvc_1.name])
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()

    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check secret has owner reference
    dynamic_pv = dynamic_pvc_1.get_volume()
    static_pv = static_pvc.get_volume()
    
    dynamic_secret = Secret(secret_name="juicefs-"+dynamic_pv.spec.csi.volume_handle+"-secret")
    LOG.info("Check secret {} has owner reference..".format(dynamic_secret.secret_name))
    owner_references = dynamic_secret.get_owner_reference()
    if len(owner_references) != 1 and owner_references[0].uid != dynamic_pv.metadata.uid:
        raise Exception("Secret {} has no owner reference for pv {}".format(dynamic_secret.secret_name, dynamic_pv.metadata.name))

    static_secret = Secret(secret_name="juicefs-"+static_pv.spec.csi.volume_handle+"-secret")
    LOG.info("Check secret {} has owner reference..".format(static_secret.secret_name))
    owner_references = static_secret.get_owner_reference()
    if len(owner_references) != 1 and owner_references[0].uid != static_pv.metadata.uid:
        raise Exception("Secret {} has no owner reference for pv {}".format(static_secret.secret_name, static_pv.metadata.name))
    
    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()

    LOG.info("Remove dynamic_pvc_1 {}".format(dynamic_pvc_1.name))
    dynamic_pvc_1.delete()

    LOG.info("Remove static pvc {}".format(static_pvc.name))
    static_pvc.delete()

    LOG.info("Test pass.")
    return

def test_secret_has_owner_reference_shared_mount():
    LOG.info("[test case] test secret has owner reference share mount begin...")

    dynamic_pvc_1 = PVC(name="pv-secret-owner-reference-dynamic-1", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME,
              pv="")
    LOG.info("Deploy pvc {}".format(dynamic_pvc_1.name))
    dynamic_pvc_1.create()

    dynamic_pvc_2 = PVC(name="pv-secret-owner-reference-dynamic-2", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME,
              pv="")
    LOG.info("Deploy pvc {}".format(dynamic_pvc_2.name))
    dynamic_pvc_2.create()

    # wait for pvc bound
    for i in range(0, 60):
        if dynamic_pvc_1.check_is_bound() and dynamic_pvc_2.check_is_bound():
            break
        time.sleep(1)

    deployment = Deployment(name="app-secret-owner-reference-shared-mount", replicas=1, pvc=dynamic_pvc_1.name, pvcs=[dynamic_pvc_1.name, dynamic_pvc_2.name])
    LOG.info("Deploy deployment {}".format(deployment.name))
    deployment.create()

    pod = Pod(name="", deployment_name=deployment.name, replicas=deployment.replicas)
    LOG.info("Watch for pods of {} for success.".format(deployment.name))
    result = pod.watch_for_success()
    if not result:
        raise Exception("Pods of deployment {} are not ready within 10 min.".format(deployment.name))

    # check secret has owner reference
    LOG.info("Check secret has owner reference..")
    test_mode = os.getenv("TEST_MODE")
    secret_name = "juicefs-"+STORAGECLASS_NAME+"-secret"
    if test_mode == "fs-mount-share":
        secret_name = "juicefs-"+FS_NAME+"-secret"
    dynamic_secret = Secret(secret_name=secret_name)
    LOG.info("Check secret {} has owner reference..".format(dynamic_secret.secret_name))
    owner_references = dynamic_secret.get_owner_reference()

    if test_mode == "fs-mount-share":
        if len(owner_references) != 2:
            raise Exception("Secret {} has {} owner reference, expect 2.".format(dynamic_secret.secret_name, len(owner_references)))
        owners = [owner.uid for owner in owner_references]
        # check has each pv uid
        dynamic_pv_1 = dynamic_pvc_1.get_volume()
        if dynamic_pv_1.metadata.uid not in owners:
            raise Exception("Secret {} has no owner reference for pv {}".format(dynamic_secret.secret_name, dynamic_pv_1.metadata.name))
        dynamic_pv_2 = dynamic_pvc_2.get_volume()
        if dynamic_pv_2.metadata.uid not in owners:
            raise Exception("Secret {} has no owner reference for pv {}".format(dynamic_secret.secret_name, dynamic_pv_2.metadata.name))
    else:
        if len(owner_references) != 1:
            raise Exception("Secret {} has {} owner reference, expect 1.".format(dynamic_secret.secret_name, len(owner_references)))
        storage_class = client.StorageV1Api().read_storage_class(name=STORAGECLASS_NAME)
        owner = owner_references[0]
        if owner.kind != "StorageClass" or owner.uid != storage_class.metadata.uid:
            raise Exception("Secret {} has no owner reference for storage class {}".format(dynamic_secret.secret_name, STORAGECLASS_NAME))
    
    # delete test resources
    LOG.info("Remove deployment {}".format(deployment.name))
    deployment.delete()

    LOG.info("Remove dynamic_pvc_1 {}".format(dynamic_pvc_1.name))
    dynamic_pvc_1.delete()
    LOG.info("Remove dynamic_pvc_2 {}".format(dynamic_pvc_2.name))
    dynamic_pvc_2.delete()


    test_mode = os.getenv("TEST_MODE")
    unique_id = STORAGECLASS_NAME
    if test_mode == "fs-mount-share":
        unique_id = FS_NAME
    mount_pod_name = get_only_mount_pod_name(unique_id)
    mount_pod = Pod(name=mount_pod_name, deployment_name="", replicas=1, namespace=KUBE_SYSTEM)
    LOG.info("Wait for mount pod {} to be deleted..".format(mount_pod_name))
    for i in range(0, 300):
        if mount_pod.is_deleted():
            LOG.info("Mount pod {} deleted.".format(mount_pod_name))
            break
        time.sleep(5)
    else:
        raise Exception("Mount pod {} not deleted within timeout.".format(mount_pod_name))

    LOG.info("Test pass.")
    return


def test_mount_secret_not_updated_when_reused():
    LOG.info("[test case] mount secret should not be updated when reused begin...")

    test_mode = os.getenv("TEST_MODE")
    pvc_1 = PVC(name="pvc-mount-secret-resource-version-1", access_mode="ReadWriteMany",
                storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc_1.name))
    pvc_1.create()

    pvcs = [pvc_1]
    if test_mode == "pod-mount-share":
        pvc_2 = PVC(name="pvc-mount-secret-resource-version-2", access_mode="ReadWriteMany",
                    storage_name=STORAGECLASS_NAME, pv="")
        LOG.info("Deploy pvc {}".format(pvc_2.name))
        pvc_2.create()
        pvcs.append(pvc_2)

    for i in range(0, 60):
        if all(pvc.check_is_bound() for pvc in pvcs):
            break
        time.sleep(1)

    pod_1 = Pod(name="app-mount-secret-resource-version-1", deployment_name="", replicas=1,
                namespace="default", pvc=pvc_1.name)
    LOG.info("Deploy pod {}".format(pod_1.name))
    pod_1.create()
    if not pod_1.watch_for_success():
        raise Exception("Pod {} is not ready within 10 min.".format(pod_1.name))

    unique_id = pvc_1.get_volume_id()
    if test_mode == "pod-mount-share":
        unique_id = STORAGECLASS_NAME
    secret_name = "juicefs-{}-secret".format(unique_id)
    secret = client.CoreV1Api().read_namespaced_secret(name=secret_name, namespace=KUBE_SYSTEM)
    resource_version = secret.metadata.resource_version
    LOG.info("Secret {} resource version after first mount is {}".format(secret_name, resource_version))

    pod_2 = Pod(name="app-mount-secret-resource-version-2", deployment_name="", replicas=1,
                namespace="default", pvc=pvcs[-1].name)
    LOG.info("Deploy pod {}".format(pod_2.name))
    pod_2.create()
    if not pod_2.watch_for_success():
        raise Exception("Pod {} is not ready within 10 min.".format(pod_2.name))

    secret = client.CoreV1Api().read_namespaced_secret(name=secret_name, namespace=KUBE_SYSTEM)
    if secret.metadata.resource_version != resource_version:
        raise Exception("Secret {} resource version changed from {} to {} after second mount."
                        .format(secret_name, resource_version, secret.metadata.resource_version))

    for pod in [pod_2, pod_1]:
        LOG.info("Remove pod {}".format(pod.name))
        pod.delete()
        if not pod.watch_for_delete(1):
            raise Exception("Pod {} is not deleted within 5 min.".format(pod.name))

    for pvc in reversed(pvcs):
        LOG.info("Remove pvc {}".format(pvc.name))
        pvc.delete()

    LOG.info("Test pass.")
    return


def test_set_quota_in_controller():
    if not is_quota_supported():
        LOG.info("juicefs donot support quota, skip.")
        return
    if not is_quota_support_created():
        LOG.info("juicefs donot support quota in controller, skip.")
        return
    LOG.info("[test case] Set quota in controller begin..")
    # deploy pvc
    pvc = PVC(name="pvc-set-quota-in-controller", access_mode="ReadWriteMany", storage_name=STORAGECLASS_NAME, pv="")
    LOG.info("Deploy pvc {}".format(pvc.name))
    pvc.create()

    # wait for pvc bound
    for i in range(0, 60):
        if pvc.check_is_bound():
            break
        time.sleep(1)

    # check quota
    LOG.info("Check quota..")
    check_quota_in_host(pvc.get_volume_id(), "1.0G")

    LOG.info("Remove pvc {}".format(pvc.name))
    pvc.delete()
    return
