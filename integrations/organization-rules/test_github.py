"""Run the published GitHub reporting steps with a recording API client."""

import json
import os
from pathlib import Path
import re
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
                    "CHECK_ID": "42", "VERIFY_OUTCOME": outcome,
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

    def test_missing_report_has_failure_guidance(self):
        script = step_script("Complete independently owned check")
        self.assertIn("See the verifier job and its artifacts", script)
        workflow = WORKFLOW.read_text()
        self.assertIn("protected/policy/organization-rules-ci.json", workflow)
        self.assertIn("protected/policy/organization-rules-ci.md", workflow)
        self.assertIn("github.event.pull_request.head.sha", workflow)
        self.assertIn("protected/policy/skill-workspace*/*-agent.jsonl", workflow)
        self.assertIn("protected/policy/skill-workspace*/*-agent.txt", workflow)


if __name__ == "__main__":
    unittest.main()
