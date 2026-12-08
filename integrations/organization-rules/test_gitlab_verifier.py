"""Exercise the published GitLab script's failure cleanup without a GitLab server."""

import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import textwrap
import unittest


class GitLabVerifierCleanupTest(unittest.TestCase):
    def run_failure(self, approved_project, failed_allocation=0, directory="organization-rules-artifacts", complete=False):
        source = Path(__file__).with_name("gitlab-verifier.yml").read_text()
        match = re.search(r"(?ms)^  script:\n    - \|\n(.*?)(?=^  artifacts:)", source)
        self.assertIsNotNone(match, "published verifier must expose its shell script")
        script = textwrap.dedent(match.group(1))
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            artifacts = root / directory
            artifacts.mkdir(parents=True)
            old_report = artifacts / "otel-verify.json"
            old_report.write_text('{"organization_rules":{"status":"PASS"}}')
            commands = root / "commands"
            commands.mkdir()
            installation = root / "installation"
            installation.mkdir()
            shutil.copyfile(Path(__file__).with_name("report_directory.py"), installation / "report_directory.py")
            curl = commands / "curl"
            curl.write_text("#!/bin/sh\n" + ("printf '%s' '{\"sha\":\"" + "a" * 40 + "\"}'\n" if complete else "exit 22\n"))
            curl.chmod(0o755)
            if complete:
                (installation / "policy").mkdir()
                (installation / "run.sh").write_text("#!/bin/sh\nprintf '%s' '{\"status\":\"PASS\"}' > \"$PROTECTED_ROOT/organization-rules-ci.json\"\n")
                git = commands / "git"
                git.write_text("#!/bin/sh\ncase \" $* \" in *' fetch '*|*' checkout '*) exit 0;; esac\nexec " + shlex.quote(shutil.which("git")) + " \"$@\"\n")
                git.chmod(0o755)
            mktemp = commands / "mktemp"
            mktemp.write_text(
                "#!" + sys.executable + "\n"
                "import json,os,sys,tempfile\n"
                "assert os.environ['TMPDIR']==os.environ['TEST_TEMP_ROOT']\n"
                "assert os.path.dirname(sys.argv[-1])==os.environ['TEST_TEMP_ROOT']\n"
                "from pathlib import Path\n"
                "log=Path(os.environ['TEST_TEMP_LOG'])\n"
                "count=len(log.read_text().splitlines()) if log.exists() else 0\n"
                "if count+1==int(os.environ.get('TEST_FAIL_ALLOCATION','0')):sys.exit(73)\n"
                "p=tempfile.mkdtemp(dir=os.environ['TEST_TEMP_ROOT'])\n"
                "with open(os.environ['TEST_TEMP_LOG'],'a') as log:log.write(json.dumps(p)+'\\n')\n"
                "print(p)\n"
            )
            mktemp.chmod(0o755)
            log = root / "temporary-paths.jsonl"
            inherited = root / "runner-owned"
            inherited.mkdir()
            (inherited / "keep.txt").write_text("unrelated job state")
            result = subprocess.run(
                ["bash", "-c", script],
                cwd=root,
                env={
                    **os.environ,
                    "PATH": str(commands) + os.pathsep + os.environ["PATH"],
                    "CI_PROJECT_DIR": str(root),
                    "OBSTUDIO_CI_ROOT": str(installation),
                    "ORG_RULES_REPORT_DIRECTORY": directory,
                    "APPROVED_REPOSITORY_URL": "https://example.invalid/source.git",
                    "CANDIDATE_PROJECT_ID": "1",
                    "APPROVED_PROJECT_ID": approved_project,
                    "CANDIDATE_SHA": "a" * 40,
                    "UPSTREAM_PIPELINE_ID": "1",
                    "CI_API_V4_URL": "https://example.invalid/api/v4",
                    "SOURCE_READ_TOKEN": "disposable-test-value",
                    "TEST_TEMP_ROOT": str(root),
                    "ORG_RULES_JOB_ROOT": str(root),
                    "TEST_TEMP_LOG": str(log),
                    "TEST_FAIL_ALLOCATION": str(failed_allocation),
                    "PROTECTED_ROOT": str(inherited),
                },
                capture_output=True,
                text=True,
                timeout=10,
            )
            if complete:
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            else:
                self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertTrue(artifacts.is_dir())
            if complete:
                self.assertEqual(json.loads((artifacts / "organization-rules-ci.json").read_text())["status"], "PASS")
                self.assertFalse(old_report.exists())
            else:
                self.assertEqual(list(artifacts.iterdir()), [], "old PASS must not be uploaded after failure")
            paths = [Path(json.loads(line)) for line in log.read_text().splitlines()] if log.exists() else []
            expected = (failed_allocation - 1 if failed_allocation else 2) if approved_project == "1" else 0
            self.assertEqual(len(paths), expected, result.stdout + result.stderr)
            self.assertEqual((inherited / "keep.txt").read_text(), "unrelated job state")
            self.assertTrue(all(not path.exists() for path in paths), "temporary checkouts/policies leaked")

    def test_api_failure_removes_previous_report_and_temporary_inputs(self):
        self.run_failure("1")

    def test_allocation_failure_cleans_only_directories_created_by_the_job(self):
        for allocation in (1, 2):
            with self.subTest(allocation=allocation):
                self.run_failure("1", failed_allocation=allocation)

    def test_project_rejection_cannot_publish_previous_report(self):
        self.run_failure("2")

    def test_custom_report_directory_publishes_success_and_clears_failed_results(self):
        self.run_failure("1", directory="ci/reports", complete=True)
        self.run_failure("1", directory="ci/reports")


if __name__ == "__main__":
    unittest.main()
