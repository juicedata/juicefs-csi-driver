#  Copyright 2026 Juicedata Inc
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

import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

import yaml


ROOT = Path(__file__).resolve().parents[2]
JOBS = yaml.safe_load((ROOT / ".github/workflows/juicefs-image.yaml").read_text())["jobs"]


class TestCEImage(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.directory = Path(tmp.name)
        self.env = {"PATH": f"{tmp.name}:{os.environ['PATH']}",
                    "GITHUB_OUTPUT": str(self.directory / "output")}
        for name, command in {
            "curl": """echo '{"tag_name":"v1.4.2"}'""",
            "docker": 'echo "$@"; exit "${DOCKER_STATUS:-0}"',
            "sleep": "exit 0",
        }.items():
            tool = self.directory / name
            tool.write_text("#!/bin/bash\n" + command + "\n")
            tool.chmod(0o755)

    def test_release_selection(self):
        steps = JOBS["publish-ce-mount-image"]["steps"]
        resolve = next(step["run"] for step in steps if step.get("id") == "ce")
        output = self.directory / "output"
        for requested, pull_status, version, publish_latest in [
            ("v1.3.4", 0, "v1.3.4", False),
            ("v1.5.0-rc1", 0, "v1.5.0-rc1", False),
            ("v1.4.2", 0, "v1.4.2", True),
            ("", 0, None, False),
            ("", 1, "v1.4.2", True),
        ]:
            with self.subTest(requested=requested, pull_status=pull_status):
                output.write_text("")
                env = dict(self.env, REQUESTED_VERSION=requested, DOCKER_STATUS=str(pull_status))
                subprocess.check_output(["bash", "-eo", "pipefail", "-c", resolve], cwd=ROOT, env=env)
                values = dict(line.split("=", 1) for line in output.read_text().splitlines())
                self.assertEqual(values.get("version"), version)
                self.assertEqual(values.get("publish_latest") == "true", publish_latest)

    def test_sync_regions(self):
        script = ROOT / ".github/scripts/sync.sh"
        regions = json.loads(subprocess.check_output([script, "--list-regions"], env=self.env))
        self.assertTrue(regions)
        for tag in ["latest", "ce-v1.4.2"]:
            for region in [*regions, ""]:
                with self.subTest(tag=tag, region=region):
                    log = subprocess.check_output([script, f"juicedata/mount:{tag}"],
                                                  env=dict(self.env, ACR_REGION=region), text=True)
                    destinations = [line.split()[-1] for line in log.splitlines() if line.startswith("login ")]
                    self.assertEqual(destinations, [region] if region else regions)


if __name__ == "__main__":
    unittest.main()
