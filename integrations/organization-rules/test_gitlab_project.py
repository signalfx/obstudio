import os
import json
import re
import shlex
import shutil
import textwrap
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


SCRIPT = Path(__file__).with_name("gitlab-project.sh").resolve()
RUN = Path(__file__).with_name("run.sh").resolve()


class ProjectWorkflowTests(unittest.TestCase):
    def run_failure(self, changed, expect_api, failed_allocation=0, complete_local=False, directory="organization-rules-artifacts", publish=False):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            project, jobs, commands = (root / name for name in ("project", "jobs", "bin"))
            for path in (project, jobs, commands):
                path.mkdir()
            artifacts = project / directory
            artifacts.mkdir(parents=True)
            (artifacts / "otel-verify.json").write_text('{"status":"PASS"}')
            called = root / "api-called"
            curl = commands / "curl"
            curl.write_text('#!/bin/sh\nprintf "%s" "$TMPDIR" > "$CURL_CALLED"\n' + ("printf '%s' '{\"project_id\":12,\"sha\":\"" + "a" * 40 + "\",\"source\":\"merge_request_event\"}'\n" if complete_local else 'exit 22\n'))
            curl.chmod(0o755)
            inherited_source, inherited_policy = root / "runner-rules", root / "runner-policy"
            for path in (inherited_source, inherited_policy):
                path.mkdir()
                (path / "keep").write_text("runner-owned state")
            mktemp = commands / "mktemp"
            mktemp.write_text("#!" + sys.executable + "\nimport os,sys,tempfile\nfrom pathlib import Path\np=Path(os.environ['TEST_ALLOCATION_COUNT'])\nn=int(p.read_text())+1 if p.exists() else 1\np.write_text(str(n))\nif n==int(os.environ['TEST_FAILED_ALLOCATION']):sys.exit(73)\nprint(tempfile.mkdtemp(dir=os.environ['ORG_RULES_JOB_ROOT']))\n")
            mktemp.chmod(0o755)
            installation = root / "installation"
            installation.mkdir()
            shutil.copyfile(SCRIPT.with_name("report_directory.py"), installation / "report_directory.py")
            if publish:
                (installation / "ci_summary.py").write_text(textwrap.dedent("""
                    import json, os, sys
                    from pathlib import Path
                    assert os.environ["ORG_RULES_SUMMARY_TOKEN"] == "summary-test-token"
                    assert sys.argv[1] == "gitlab"
                    report = Path(sys.argv[sys.argv.index("--report") + 1])
                    assert json.loads(report.read_text())["status"] == "FAIL"
                    Path(os.environ["TEST_SUMMARY_CALLED"]).touch()
                    sys.exit(75)
                """))
            if complete_local:
                (installation / "policy").mkdir(parents=True)
                (installation / "policy/rules.yaml").write_text("approved fixture")
                verifier_status, verifier_exit = ("FAIL", 9) if publish else ("PASS", 0)
                (installation / "run.sh").write_text("#!/bin/sh\n" + textwrap.dedent(f"""
                    test "${{ORG_RULES_SUMMARY_TOKEN+x}}" != x || exit 91
                    printf '%s' '{{"status":"{verifier_status}"}}' > "$PROTECTED_ROOT/organization-rules-ci.json"
                    printf '%s' '{verifier_status}' > "$PROTECTED_ROOT/organization-rules-ci.md"
                    exit {verifier_exit}
                """))
                git = commands / "git"
                git.write_text("#!/bin/sh\ncase \" $* \" in *' fetch '*|*' checkout '*) exit 0;; esac\nexec " + shlex.quote(shutil.which("git")) + " \"$@\"\n")
                git.chmod(0o755)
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
                "RULES_SOURCE": str(inherited_source),
                "PROTECTED_ROOT": str(inherited_policy),
                "OBSTUDIO_CI_ROOT": str(installation),
                "ORG_RULES_REPORT_DIRECTORY": directory,
                "APPROVED_RULES_MODE": "local",
                "TEST_SUMMARY_CALLED": str(root / "summary-called"),
                "ORG_RULES_SUMMARY_TOKEN": "summary-test-token" if publish else "",
                "CI_MERGE_REQUEST_IID": "8",
                "CI_JOB_URL": "https://example.invalid/application/-/jobs/11",
                "TEST_FAILED_ALLOCATION": str(failed_allocation),
                "TEST_ALLOCATION_COUNT": str(root / "allocation-count"),
                **changed,
            }
            result = subprocess.run(["bash", str(SCRIPT)], env=environment, capture_output=True, timeout=10)
            if complete_local:
                self.assertEqual(result.returncode, verifier_exit, result.stdout + result.stderr)
            else:
                self.assertNotEqual(result.returncode, 0)
            self.assertFalse((artifacts / "otel-verify.json").exists())
            if not failed_allocation:
                report = json.loads((artifacts / "organization-rules-ci.json").read_text())
                self.assertEqual(report["status"], verifier_status if complete_local else "BLOCKED")
                if not complete_local:
                    self.assertEqual(report["issues"][0]["code"], "ci_configuration")
                self.assertTrue((artifacts / "organization-rules-ci.md").is_file())
            self.assertEqual((root / "summary-called").exists(), publish and complete_local)
            if publish and complete_local:
                self.assertIn(b"Organization standards section could not be updated", result.stderr)
            self.assertEqual(list(jobs.iterdir()), [])
            for path in (inherited_source, inherited_policy):
                self.assertEqual((path / "keep").read_text(), "runner-owned state")
            self.assertEqual(called.exists(), expect_api)
            if expect_api:
                self.assertEqual(called.read_text(), str(jobs))

    def test_both_gitlab_collectors_publish_reports_and_omit_private_diagnostics(self):
        for source in [SCRIPT, SCRIPT.with_name("gitlab-verifier.yml")]:
            with self.subTest(source=source.name), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                policy = root / "policy"
                artifacts = root / "organization-rules-artifacts"
                policy.mkdir()
                artifacts.mkdir()
                expected = {"otel-verify.html": "verification report", "organization-rules-ci.json": "result"}
                (policy / "otel-audit.md").write_text("private source draft")
                for name, content in expected.items():
                    (policy / name).write_text(content)
                for folder, name in [("skill-workspace-abc", "otel-audit-agent.jsonl"), ("skill-workspace", "otel-verify-agent.txt")]:
                    (policy / folder).mkdir()
                    (policy / folder / name).write_text("synthetic transcript")
                (policy / "console.txt").write_text("private verifier console output")
                script = source.read_text()
                if source.suffix == ".yml":
                    script = textwrap.dedent(re.search(r"(?ms)^  script:\n    - \|\n(.*?)(?=^  artifacts:)", script).group(1))
                loop = re.search(r'(?ms)^for file in "\$PROTECTED_ROOT".*?^done$', script)
                self.assertIsNotNone(loop, "Published GitLab workflow must collect artifacts")
                subprocess.run(["bash", "-euo", "pipefail", "-c", loop.group(0)], env={**os.environ, "PROTECTED_ROOT": str(policy), "CI_PROJECT_DIR": str(root), "artifacts": str(artifacts)}, check=True, capture_output=True, timeout=10)
                self.assertEqual({file.name: file.read_text() for file in artifacts.iterdir()}, expected)

    def test_materialized_rules_replace_the_installed_remote_source(self):
        script = SCRIPT.read_text()
        start = script.index('elif [[ "$rules_mode" = remote')
        end = script.index('unset SOURCE_READ_TOKEN', start)
        branch = 'if false; then :\n' + script[start:end]
        for mode in ("branch", "commit"):
            with self.subTest(mode=mode), tempfile.TemporaryDirectory() as temporary:
                root = Path(temporary)
                policy, installation, commands = (root / name for name in ("policy", "installation", "commands"))
                for path in (policy, installation / "bin", commands):
                    path.mkdir(parents=True)
                (policy / ".obstudio").mkdir()
                (policy / ".obstudio/rules-source.json").write_text('{"mode":"remote","url":"wrong-source"}')
                (policy / "rules.yaml.source.json").write_text('{"url":"stale-source"}')
                binary = installation / "bin/obstudio"
                binary.write_text("#!/bin/sh\nif [ \"$2\" = resolve ]; then printf '%s' '{\"yaml\":\"rules: [approved]\",\"rulesSource\":{\"url\":\"selected-source\"}}'; fi\n")
                binary.chmod(0o755)
                git = commands / "git"
                git.write_text("#!/bin/sh\ncase \"$*\" in *rev-parse*) printf '%s' \"$APPROVED_RULES_COMMIT\";; *show*) printf 'rules: [approved]';; esac\n")
                git.chmod(0o755)
                result = subprocess.run(["bash", "-euo", "pipefail", "-c", branch], env={
                    **os.environ, "PATH": str(commands) + os.pathsep + os.environ["PATH"],
                    "rules_mode": "remote" if mode == "branch" else "", "install_root": str(installation),
                    "PROTECTED_ROOT": str(policy), "ORG_RULES_JOB_ROOT": str(root),
                    "APPROVED_RULES_REPOSITORY_URL": "https://example.invalid/policy.git", "APPROVED_RULES_PATH": "rules.yaml",
                    "APPROVED_RULES_BRANCH": "main" if mode == "branch" else "",
                    "APPROVED_RULES_COMMIT": "" if mode == "branch" else "a" * 40,
                }, capture_output=True, text=True, timeout=10)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual((policy / "rules.yaml").read_text(), "rules: [approved]")
                self.assertFalse((policy / ".obstudio/rules-source.json").exists())
                if mode == "branch":
                    self.assertEqual(json.loads((policy / "rules.yaml.source.json").read_text()), {"url":"selected-source"})
                else:
                    self.assertFalse((policy / "rules.yaml.source.json").exists())

    def test_wrong_project_removes_old_report_before_network(self):
        self.run_failure({"CI_PROJECT_ID": "99"}, False)

    def test_fork_source_is_rejected_before_network(self):
        self.run_failure({"CI_MERGE_REQUEST_SOURCE_PROJECT_ID": "99"}, False)

    def test_api_failure_removes_temporary_inputs_and_old_report(self):
        self.run_failure({}, True)

    def test_allocation_failure_preserves_inherited_directories(self):
        for allocation in (1, 2):
            with self.subTest(allocation=allocation):
                self.run_failure({}, False, failed_allocation=allocation)

    def test_installed_rules_completion_preserves_inherited_directories(self):
        self.run_failure({}, True, complete_local=True)

    def test_custom_report_directory_publishes_success_and_configuration_failure(self):
        self.run_failure({}, True, complete_local=True, directory="ci/reports")
        self.run_failure({}, True, directory="ci/reports")

    def test_summary_credential_stays_with_publisher_and_preserves_verifier_failure(self):
        self.run_failure({}, True, complete_local=True, publish=True)
        self.run_failure({"CI_PROJECT_ID": "99", "summary_ready": "yes"}, False, publish=True)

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
                "CANDIDATE": str(root / "candidate"),
                "CANDIDATE_SHA": "a" * 40,
                "PROTECTED_ROOT": str(policy),
            }, capture_output=True, timeout=10)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(list(policy.iterdir()), [])


if __name__ == "__main__":
    unittest.main()
