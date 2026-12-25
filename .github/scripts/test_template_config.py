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
import unittest
from types import SimpleNamespace
from unittest.mock import call, patch

with patch.dict(os.environ, {"TEST_MODE": "pod"}):
    import test_case


class TemplateConfigTest(unittest.TestCase):
    @patch.object(test_case.time, "sleep")
    @patch.object(test_case.client, "CoreV1Api")
    @patch.object(test_case.subprocess, "check_call")
    @patch.object(test_case, "update_config")
    @patch.object(test_case, "get_config")
    def test_timeout_restores_original_config(self, read, update, annotate, api, sleep):
        original = {"mountPodPatch": [{"labels": {"keep": "yes"}}]}
        read.return_value = original
        api.return_value.list_namespaced_pod.return_value.items = []
        with self.assertRaisesRegex(Exception, "did not load the template config"):
            test_case.test_recreate_mountpod_with_template_config()
        self.assertEqual(update.call_count, 2)
        self.assertEqual(update.call_args, call(original))
        self.assertEqual(annotate.call_count, 2)

    @patch.object(test_case.time, "sleep")
    @patch.object(test_case.client, "CoreV1Api")
    def test_require_same_log_line_on_every_active_node(self, api, sleep):
        kube = api.return_value
        kube.list_namespaced_pod.return_value.items = [
            SimpleNamespace(metadata=SimpleNamespace(name=name, deletion_timestamp=None))
            for name in ("a", "b")
        ]
        kube.read_namespaced_pod_log.side_effect = [
            "config loaded\nrevision-1", "config loaded revision-1", "config loaded revision-1"]
        test_case._wait_for_template_config("revision-1")
        self.assertEqual([c.args[0] for c in kube.read_namespaced_pod_log.call_args_list], ["a", "a", "b"])
        sleep.assert_called_once_with(1)

    @patch.object(test_case.time, "sleep")
    @patch.object(test_case, "check_pod_ready", return_value=True)
    @patch.object(test_case, "get_mount_pods")
    def test_wait_for_one_new_mount(self, pods, ready, sleep):
        def pod(uid, deleting=False):
            return SimpleNamespace(metadata=SimpleNamespace(uid=uid, deletion_timestamp=1 if deleting else None))

        replacement = pod("new")
        pods.side_effect = [
            SimpleNamespace(items=[pod("old")]),
            SimpleNamespace(items=[replacement, pod("pending")]),
            SimpleNamespace(items=[pod("old"), replacement, pod("pending", deleting=True)]),
        ]
        self.assertIs(test_case._wait_for_replacement_mount_pod("vol", "old"), replacement)
        ready.assert_called_once_with(replacement)
        self.assertEqual(sleep.call_count, 2)

    @patch.object(test_case, "get_config", return_value={"original": True})
    @patch.object(test_case, "_apply_template_config")
    @patch.object(test_case, "_wait_for_template_config")
    @patch.object(test_case, "PVC")
    @patch.object(test_case, "Deployment")
    @patch.object(test_case, "Pod")
    def test_failure_after_deploy_cleans_up_in_order(self, pod, deployment, pvc, wait, apply, read):
        events = []
        apply.side_effect = lambda config, revision: events.append(config)
        deployment.return_value.delete.side_effect = lambda: events.append("deployment")
        pvc.return_value.delete.side_effect = lambda: events.append("pvc")
        pod.return_value.watch_for_success.return_value = False
        with self.assertRaisesRegex(Exception, "not ready"):
            test_case.test_recreate_mountpod_with_template_config()
        self.assertEqual(events[1:], ["deployment", "pvc", read.return_value])

    @patch.object(test_case.time, "sleep")
    @patch.object(test_case, "PVC")
    @patch.object(test_case, "Deployment")
    def test_unbound_pvc_does_not_start_deployment(self, deployment, pvc, sleep):
        pvc.return_value.check_is_bound.return_value = False
        with self.assertRaisesRegex(Exception, "not bound"):
            with test_case.ExitStack() as cleanup:
                test_case._check_recreated_mount_pod("label", "revision", cleanup)
        deployment.assert_not_called()
        pvc.return_value.delete.assert_called_once_with()
