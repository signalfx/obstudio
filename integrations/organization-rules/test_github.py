"""Run the published GitHub reporting steps with a recording API client."""

import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import textwrap
import unittest


WORKFLOW = Path(__file__).with_name("github.yml")


def step_script(title):
    text = WORKFLOW.read_text()
    match = re.search(r"(?ms)^      - name: " + re.escape(title) + r"\n(?:(?!^      - ).)*?        run: \|\n(.*?)(?=^      - |\Z)", text)
    if not match:
        raise AssertionError("Missing published workflow step: " + title)
    return textwrap.dedent(match.group(1))


class GitHubReportTests(unittest.TestCase):
    def test_exact_candidate_check_and_result_reports(self):
        for outcome in ("success", "failure", "cancelled", "skipped"):
            with self.subTest(outcome=outcome), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                policy = root / "protected/policy"
                policy.mkdir(parents=True)
                summary = "# Organization rules CI\n\nMissing result for R2\n"
                (policy / "organization-rules-ci.md").write_text(summary)
                commands = root / "bin"
                commands.mkdir()
                client = commands / "gh"
                client.write_text("#!" + sys.executable + "\n" + textwrap.dedent('''
                    import json,os,sys
                    from pathlib import Path
                    args=sys.argv[1:]
                    with open(os.environ['TEST_CALLS'],'a') as f: f.write(json.dumps(args)+'\\n')
                    if '--input' in args:
                        body=json.loads(Path(args[args.index('--input')+1]).read_text())
                        Path(os.environ['TEST_PAYLOAD']).write_text(json.dumps(body))
                    else:
                        print(42)
                '''))
                client.chmod(0o755)
                environment = {
                    **os.environ, "PATH": str(commands) + os.pathsep + os.environ["PATH"],
                    "GITHUB_WORKSPACE": str(root), "RUNNER_TEMP": str(root),
                    "GITHUB_REPOSITORY": "organization/application", "CANDIDATE_SHA": "b" * 40,
                    "GITHUB_OUTPUT": str(root / "outputs"), "GITHUB_STEP_SUMMARY": str(root / "summary"),
                    "CHECK_ID": "42", "VERIFY_OUTCOME": outcome, "REPORT_DIR": str(policy),
                    "TEST_CALLS": str(root / "calls"), "TEST_PAYLOAD": str(root / "payload"),
                }
                for title in ("Start check on exact candidate", "Show organization check report", "Complete independently owned check"):
                    subprocess.run(["bash", "-euo", "pipefail", "-c", step_script(title)], env=environment, check=True, capture_output=True, timeout=10)
                calls = [json.loads(line) for line in (root / "calls").read_text().splitlines()]
                self.assertIn("head_sha=" + "b" * 40, calls[0])
                self.assertIn("repos/organization/application/check-runs/42", calls[1])
                payload = json.loads((root / "payload").read_text())
                self.assertEqual(payload["status"], "completed")
                self.assertEqual(payload["conclusion"], "success" if outcome == "success" else "failure")
                self.assertEqual(payload["output"]["summary"], summary)
                self.assertEqual((root / "summary").read_text(), summary)

    def test_setup_failure_replaces_an_earlier_pass_for_the_same_candidate(self):
        workflow = WORKFLOW.read_text()
        self.assertLess(workflow.index("Start check on exact candidate"), workflow.index("Check protected configuration"))
        self.assertLess(workflow.index("Start check on exact candidate"), workflow.index("uses: actions/checkout"))
        for failure in ("configuration", "checkout"):
            with self.subTest(failure=failure), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                commands = root / "bin"
                commands.mkdir()
                state = root / "state.json"
                state.write_text(json.dumps({"status":"completed", "conclusion":"success"}))
                client = commands / "gh"
                client.write_text("#!" + sys.executable + "\n" + textwrap.dedent('''
                    import json,os,sys
                    from pathlib import Path
                    state=Path(os.environ['TEST_STATE'])
                    args=sys.argv[1:]
                    if '--input' in args:
                        state.write_text(Path(args[args.index('--input')+1]).read_text())
                    else:
                        state.write_text(json.dumps({'status':'in_progress','head_sha':os.environ['CANDIDATE_SHA']}))
                        print(42)
                '''))
                client.chmod(0o755)
                env = {**os.environ, "PATH":str(commands)+os.pathsep+os.environ["PATH"],
                    "TEST_STATE":str(state), "CANDIDATE_SHA":"b"*40, "GITHUB_REPOSITORY":"organization/application",
                    "GITHUB_OUTPUT":str(root/"output"), "GITHUB_WORKSPACE":str(root), "RUNNER_TEMP":str(root),
                    "CHECK_ID":"42", "VERIFY_OUTCOME":"skipped", "REPORT_DIR":"", "CONTROL_REPOSITORY":"", "CONTROL_COMMIT":"bad"}
                subprocess.run(["bash","-euo","pipefail","-c",step_script("Start check on exact candidate")],env=env,check=True,capture_output=True)
                self.assertEqual(json.loads(state.read_text())["status"],"in_progress")
                failing_script = step_script("Check protected configuration") if failure == "configuration" else "exit 128"
                result = subprocess.run(["bash","-euo","pipefail","-c",failing_script],env=env,capture_output=True)
                self.assertNotEqual(result.returncode,0)
                subprocess.run(["bash","-euo","pipefail","-c",step_script("Complete independently owned check")],env=env,check=True,capture_output=True)
                self.assertEqual(json.loads(state.read_text())["conclusion"],"failure")

    def test_description_publisher_uses_protected_code_and_preserves_job_result(self):
        workflow = WORKFLOW.read_text()
        title = "Update organization standards section"
        step = workflow.split("- name: " + title, 1)[1]
        self.assertIn("steps.summary-app.outcome == 'success'", step)
        self.assertNotIn("ORG_RULES_SUMMARY_TOKEN", workflow.split("- name: " + title, 1)[0])
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "protected").mkdir()
            (root / "protected/ci_summary.py").write_text(textwrap.dedent("""
                import json, os, sys
                assert os.environ["ORG_RULES_SUMMARY_TOKEN"] == "summary-test-token"
                print(json.dumps(sys.argv[1:]))
                sys.exit(75)
            """))
            result = subprocess.run(
                ["bash", "-euo", "pipefail", "-c", step_script(title)],
                env={**os.environ, "GITHUB_WORKSPACE": str(root), "GITHUB_REPOSITORY": "org/app",
                     "GITHUB_API_URL": "https://api.github.com", "GITHUB_SERVER_URL": "https://github.com",
                     "GITHUB_RUN_ID": "31", "PR_NUMBER": "8", "CANDIDATE_SHA": "b" * 40,
                     "ORG_RULES_SUMMARY_TOKEN": "summary-test-token", "REPORT_DIR": str(root / "reports")},
                check=True, text=True, capture_output=True, timeout=10,
            )
            args = json.loads(result.stdout)
            self.assertEqual(args[0], "github")
            self.assertEqual(args[args.index("--revision") + 1], "b" * 40)
            self.assertEqual(args[args.index("--report-url") + 1], "https://github.com/org/app/actions/runs/31")
            self.assertEqual(args[args.index("--report") + 1], str(root / "reports/organization-rules-ci.json"))
            self.assertIn("Organization standards section could not be updated", result.stderr)

    def test_description_uses_blocked_fallback_when_verification_never_publishes_a_directory(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            policy = root / "protected/policy"
            policy.mkdir(parents=True)
            (policy / "organization-rules-ci.json").write_text('{"status":"PASS"}')
            shutil.copyfile(WORKFLOW.with_name("ci_summary.py"), root / "protected/ci_summary.py")
            (root / "protected/publish_fallback.py").write_text(textwrap.dedent("""
                from pathlib import Path
                from types import SimpleNamespace
                import sys
                import ci_summary
                args = SimpleNamespace(provider="github", project="org/app", number=8,
                    revision="b"*40, report_url="https://github.com/org/app/actions/runs/31",
                    report=Path(sys.argv[sys.argv.index("--report") + 1]))
                assert not args.report.exists()
                def call(method, path, data=None):
                    if method == "GET":
                        return {"state":"open","head":{"sha":"b"*40},"body":"Previous result"}
                    print(data["body"])
                ci_summary.publish(args, call)
            """))
            script = step_script("Update organization standards section").replace("ci_summary.py", "publish_fallback.py")
            result = subprocess.run(["bash", "-euo", "pipefail", "-c", script],
                env={**os.environ, "GITHUB_WORKSPACE": str(root), "RUNNER_TEMP": str(root), "REPORT_DIR": "",
                     "GITHUB_API_URL": "https://api.github.com", "GITHUB_REPOSITORY": "org/app",
                     "GITHUB_SERVER_URL": "https://github.com", "GITHUB_RUN_ID": "31",
                     "PR_NUMBER": "8", "CANDIDATE_SHA": "b"*40},
                check=True, text=True, capture_output=True, timeout=10)
            self.assertIn("Studio could not finish verification", result.stdout)
            self.assertIn("Blocked", result.stdout)
            self.assertIn("Previous result", result.stdout)
            self.assertEqual((policy / "organization-rules-ci.json").read_text(), '{"status":"PASS"}')

    def test_missing_report_has_failure_guidance(self):
        script = step_script("Complete independently owned check")
        self.assertIn("See the verifier job and its artifacts", script)
        workflow = WORKFLOW.read_text()
        self.assertIn("steps.verify.outputs.report-dir }}/organization-rules-ci.json", workflow)
        self.assertIn("steps.verify.outputs.report-dir }}/organization-rules-ci.md", workflow)
        self.assertIn("github.event.pull_request.head.sha", workflow)
        self.assertNotIn("protected/policy/skill-workspace*/*-agent", workflow)
        self.assertNotIn("protected/policy/console.txt", workflow)

    def test_app_separates_required_check_from_optional_description_access(self):
        workflow = WORKFLOW.read_text()
        check = workflow.split("id: check-app", 1)[1].split("- name:", 1)[0]
        summary = workflow.split("- name: Create PR summary token", 1)[1].split("- name:", 1)[0]
        self.assertIn("permission-checks: write", check)
        self.assertNotIn("permission-pull-requests", check)
        self.assertIn("vars.ORG_RULES_PUBLISH_SUMMARY == 'true'", summary)
        self.assertIn("steps.control.outcome == 'success'", summary)
        self.assertIn("permission-pull-requests: write", summary)
        self.assertNotIn("permission-checks", summary)
        self.assertIn("continue-on-error: true", summary)
        self.assertIn("ORG_RULES_SUMMARY_TOKEN: ${{ steps.summary-app.outputs.token }}", workflow)

    def test_protected_runner_neither_publishes_stale_reports_nor_prints_private_output(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            policy = root / "protected" / "policy"
            policy.mkdir(parents=True)
            (policy.parent / "run.sh").write_text("printf 'private verifier console output\\n' >&2\nexit 19\n")
            (policy / "console.txt").write_text("existing policy file")
            (policy / "organization-rules-ci.md").write_text("old PASS for this commit")
            shutil.copyfile(WORKFLOW.with_name("report_directory.py"), policy.parent / "report_directory.py")
            runner_temp = root / "runner-temp"
            runner_temp.mkdir()
            result = subprocess.run(
                ["bash", "-euo", "pipefail", "-c", step_script("Verify with protected code and policy")],
                env={**os.environ, "GITHUB_WORKSPACE": str(root), "RUNNER_TEMP": str(runner_temp),
                     "GITHUB_OUTPUT": str(root / "outputs")},
                capture_output=True, text=True, timeout=10,
            )
            self.assertEqual(result.returncode, 19, result.stderr)
            self.assertNotIn("private verifier console output", result.stdout + result.stderr)
            self.assertEqual((policy / "console.txt").read_text(), "existing policy file")
            self.assertEqual((policy / "organization-rules-ci.md").read_text(), "old PASS for this commit")
            report_dir = Path((root / "outputs").read_text().strip().removeprefix("report-dir="))
            self.assertEqual(list(runner_temp.iterdir()), [report_dir.parent])
            self.assertEqual(report_dir.parent.stat().st_mode & 0o777, 0o700)
            self.assertFalse((report_dir / "organization-rules-ci.md").exists())


if __name__ == "__main__":
    unittest.main()
