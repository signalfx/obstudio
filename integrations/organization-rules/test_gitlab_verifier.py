"""Exercise the published GitLab script's failure cleanup without a GitLab server."""

import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import textwrap
import unittest


class GitLabVerifierCleanupTest(unittest.TestCase):
    def run_failure(self, approved_project):
        source = Path(__file__).with_name("gitlab-verifier.yml").read_text()
        match = re.search(r"(?ms)^  script:\n    - \|\n(.*?)(?=^  artifacts:)", source)
        self.assertIsNotNone(match, "published verifier must expose its shell script")
        script = textwrap.dedent(match.group(1))
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            artifacts = root / "organization-rules-artifacts"
            artifacts.mkdir()
            old_report = artifacts / "otel-verify.json"
            old_report.write_text('{"organization_rules":{"status":"PASS"}}')
            commands = root / "commands"
            commands.mkdir()
            curl = commands / "curl"
            curl.write_text("#!/bin/sh\nexit 22\n")
            curl.chmod(0o755)
            mktemp = commands / "mktemp"
            mktemp.write_text(
                "#!" + sys.executable + "\n"
                "import json,os,tempfile\n"
                "p=tempfile.mkdtemp(dir=os.environ['TEST_TEMP_ROOT'])\n"
                "with open(os.environ['TEST_TEMP_LOG'],'a') as log:log.write(json.dumps(p)+'\\n')\n"
                "print(p)\n"
            )
            mktemp.chmod(0o755)
            log = root / "temporary-paths.jsonl"
            result = subprocess.run(
                ["bash", "-c", script],
                cwd=root,
                env={
                    **os.environ,
                    "PATH": str(commands) + os.pathsep + os.environ["PATH"],
                    "CI_PROJECT_DIR": str(root),
                    "CANDIDATE_PROJECT_ID": "1",
                    "APPROVED_PROJECT_ID": approved_project,
                    "CANDIDATE_SHA": "a" * 40,
                    "UPSTREAM_PIPELINE_ID": "1",
                    "CI_API_V4_URL": "https://example.invalid/api/v4",
                    "SOURCE_READ_TOKEN": "disposable-test-value",
                    "TEST_TEMP_ROOT": str(root),
                    "TEST_TEMP_LOG": str(log),
                },
                capture_output=True,
                text=True,
                timeout=10,
            )
            self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertTrue(artifacts.is_dir())
            self.assertEqual(list(artifacts.iterdir()), [], "old PASS must not be uploaded after failure")
            paths = [Path(json.loads(line)) for line in log.read_text().splitlines()] if log.exists() else []
            self.assertEqual(len(paths), 2 if approved_project == "1" else 0)
            self.assertTrue(all(not path.exists() for path in paths), "temporary checkouts/policies leaked")

    def test_api_failure_removes_previous_report_and_temporary_inputs(self):
        self.run_failure("1")

    def test_project_rejection_cannot_publish_previous_report(self):
        self.run_failure("2")


if __name__ == "__main__":
    unittest.main()
