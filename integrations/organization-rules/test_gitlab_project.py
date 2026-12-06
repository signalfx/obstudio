import os
import json
import re
import textwrap
from pathlib import Path
import subprocess
import tempfile
import unittest


SCRIPT = Path(__file__).with_name("gitlab-project.sh").resolve()
RUN = Path(__file__).with_name("run.sh").resolve()


class ProjectWorkflowTests(unittest.TestCase):
    def run_failure(self, changed, expect_api):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            project, jobs, commands = (root / name for name in ("project", "jobs", "bin"))
            for directory in (project, jobs, commands):
                directory.mkdir()
            artifacts = project / "organization-rules-artifacts"
            artifacts.mkdir()
            (artifacts / "otel-verify.json").write_text('{"status":"PASS"}')
            called = root / "api-called"
            curl = commands / "curl"
            curl.write_text('#!/bin/sh\nprintf called > "$CURL_CALLED"\nexit 22\n')
            curl.chmod(0o755)
            environment = {
                **os.environ,
                "PATH": str(commands) + os.pathsep + os.environ["PATH"],
                "CI_PROJECT_DIR": str(project),
                "APPROVED_PROJECT_ID": "12",
                "APPROVED_REPOSITORY_URL": "https://example.invalid/project.git",
                "SOURCE_READ_TOKEN": "test-value-not-a-credential",
                "ORG_RULES_JOB_ROOT": str(jobs),
                "CI_PROJECT_ID": "12",
                "CI_MERGE_REQUEST_SOURCE_PROJECT_ID": "12",
                "CI_PIPELINE_SOURCE": "merge_request_event",
                "CI_COMMIT_SHA": "a" * 40,
                "CI_PIPELINE_ID": "34",
                "CI_API_V4_URL": "https://example.invalid/api/v4",
                "CURL_CALLED": str(called),
                **changed,
            }
            result = subprocess.run(["bash", str(SCRIPT)], env=environment, capture_output=True, timeout=10)
            self.assertNotEqual(result.returncode, 0)
            self.assertFalse((artifacts / "otel-verify.json").exists())
            report = json.loads((artifacts / "organization-rules-ci.json").read_text())
            self.assertEqual(report["status"], "BLOCKED")
            self.assertEqual(report["issues"][0]["code"], "ci_configuration")
            self.assertTrue((artifacts / "organization-rules-ci.md").is_file())
            self.assertEqual(list(jobs.iterdir()), [])
            self.assertEqual(called.exists(), expect_api)

    def test_both_gitlab_collectors_keep_reports_and_skill_transcripts(self):
        for source in [SCRIPT, SCRIPT.with_name("gitlab-verifier.yml")]:
            with self.subTest(source=source.name), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                policy = root / "policy"
                artifacts = root / "organization-rules-artifacts"
                policy.mkdir()
                artifacts.mkdir()
                expected = {"otel-audit.md": "audit report", "otel-verify.html": "verification report", "organization-rules-ci.json": "result"}
                for name, content in expected.items():
                    (policy / name).write_text(content)
                for folder, name in [("skill-workspace-abc", "otel-audit-agent.jsonl"), ("skill-workspace", "otel-verify-agent.txt")]:
                    (policy / folder).mkdir()
                    (policy / folder / name).write_text("synthetic transcript")
                    expected[name] = "synthetic transcript"
                script = source.read_text()
                if source.suffix == ".yml":
                    script = textwrap.dedent(re.search(r"(?ms)^  script:\n    - \|\n(.*?)(?=^  artifacts:)", script).group(1))
                loop = re.search(r'(?ms)^for file in "\$PROTECTED_ROOT".*?^done$', script)
                self.assertIsNotNone(loop, "Published GitLab workflow must collect artifacts")
                subprocess.run(["bash", "-euo", "pipefail", "-c", loop.group(0)], env={**os.environ, "PROTECTED_ROOT": str(policy), "CI_PROJECT_DIR": str(root), "artifacts": str(artifacts)}, check=True, capture_output=True, timeout=10)
                self.assertEqual({file.name: file.read_text() for file in artifacts.iterdir()}, expected)

    def test_wrong_project_removes_old_report_before_network(self):
        self.run_failure({"CI_PROJECT_ID": "99"}, False)

    def test_fork_source_is_rejected_before_network(self):
        self.run_failure({"CI_MERGE_REQUEST_SOURCE_PROJECT_ID": "99"}, False)

    def test_api_failure_removes_temporary_inputs_and_old_report(self):
        self.run_failure({}, True)

    def test_missing_policy_does_not_retain_a_previous_verification_report(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            policy = root / "policy"
            policy.mkdir()
            for name in ("otel-verify.json", "otel-verify.html", "otel-instrumentation.json", "otel-instrumentation.html"):
                (policy / name).write_text("stale passing result")
            result = subprocess.run(["bash", str(RUN)], env={
                **os.environ,
                "OBSTUDIO_BIN": str(root / "missing-binary"),
                "CANDIDATE": str(root),
                "CANDIDATE_SHA": "a" * 40,
                "PROTECTED_ROOT": str(policy),
            }, capture_output=True, timeout=10)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(list(policy.iterdir()), [])


if __name__ == "__main__":
    unittest.main()
