"""Exercise CI publishing contracts without calling a live provider."""

import json
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest

import ci_summary


REVISION = "b" * 40
URL = "https://git.example.test/application/-/jobs/1234"


def report():
    return {
        "revision": REVISION, "status": "FAIL", "mode": "agent",
        "runtime": {"checks": [
            {"ruleId": "R1", "target": {"id": "app"}, "case": "success",
             "status": "FAIL", "reason": "Required deployment attribute missing."},
            {"ruleId": "R2", "target": {"id": "GET /orders"}, "case": "server_error",
             "status": "BLOCKED", "reason": "Test request is missing."},
            {"ruleId": "R3", "status": "PASS", "reason": "Do not display passing rows."},
        ]},
        "issues": [
            {"code": "runtime_fail", "message": "Duplicated runtime failure"},
            {"code": "runtime_blocked", "message": "Duplicated runtime block"},
            {"code": "rule_not_assessed", "message": "R4: Written instruction needs review."},
        ],
    }


class SummaryTests(unittest.TestCase):
    def test_failure_and_block_are_separate_in_one_section(self):
        text = ci_summary.render_summary(report(), REVISION, URL)
        self.assertIn("## Organization standards", text)
        self.assertIn("Runtime checks · 1 passed · 1 failed · 1 blocked", text)
        self.assertIn("### Failed checks", text)
        self.assertIn("**R1 · app · success** — Required deployment attribute missing.", text)
        self.assertIn("### Blocked checks", text)
        self.assertIn("**R2 · GET /orders · server\\_error** — Test request is missing.", text)
        self.assertIn("Written instruction needs review", text)
        self.assertIn(f"[View full organization standards report]({URL})", text)
        self.assertNotIn("passing rows", text)
        self.assertNotIn("Duplicated", text)

    def test_submitted_failures_and_blocks_have_details(self):
        value = report()
        value["submittedChecks"] = value.pop("runtime")["checks"]
        value["status"] = "BLOCKED"
        value["mode"] = "basic"
        value["issues"] = [{"code": "report_invalid", "message": "instrumentation results are missing or unfinished"}]
        text = ci_summary.render_summary(value, REVISION, URL)
        self.assertIn("### Failed checks", text)
        self.assertIn("### Blocked checks", text)
        self.assertNotIn("instrumentation results are missing or unfinished", text)
        self.assertNotIn("Runtime checks ·", text)
        value["issues"][0]["message"] = "instrumentation results are missing a required test case"
        self.assertIn("missing a required test case", ci_summary.render_summary(value, REVISION, URL))

    def test_changed_inputs_display_only_the_current_blocker(self):
        for code in ci_summary.STALE_INPUTS:
            with self.subTest(code=code):
                value = report()
                value["status"] = "BLOCKED"
                value["submittedChecks"] = value["runtime"]["checks"]
                value["reviews"] = [{"id": "R7", "status": "concern", "reason": "Stale review"}]
                value["issues"].append({"code": code, "message": "Rerun with the current rules and code."})
                text = ci_summary.render_summary(value, REVISION, URL)
                self.assertIn("### Blocked checks", text)
                self.assertIn("Rerun with the current rules and code.", text)
                for stale in ("### Failed checks", "Runtime checks ·", "deployment attribute missing", "Test request", "Stale review"):
                    self.assertNotIn(stale, text)

    def test_report_text_cannot_insert_markup_or_a_quick_action(self):
        value = report()
        value["runtime"]["checks"][0]["reason"] = "<details>\\n/assign @someone [link](bad)"
        text = ci_summary.render_summary(value, REVISION, URL)
        self.assertIn("&lt;details&gt;", text)
        self.assertNotIn("\n/assign", text)
        self.assertNotIn("@someone", text)
        self.assertNotIn("[link](bad)", text)

    def test_preserves_existing_description_and_removes_section_on_pass(self):
        body = "# Overview\n\nOriginal description.\n"
        first = ci_summary.update_description(body, "## Organization standards")
        self.assertTrue(first.endswith(body))
        second = ci_summary.update_description(first, "## Organization standards\n\nUpdated")
        self.assertEqual(second.count(ci_summary.START), 1)
        self.assertEqual(ci_summary.update_description(second, ""), body)
        prefix = "Added by the developer\n\n"
        self.assertEqual(ci_summary.update_description(prefix + first, "## Organization standards\n\nUpdated"), prefix + second)
        self.assertEqual(ci_summary.update_description(prefix + second, ""), prefix + body)
        with self.assertRaises(ValueError):
            ci_summary.update_description(body + ci_summary.START, "new")

    def test_github_and_gitlab_publish_only_to_current_change(self):
        for provider in ("github", "gitlab"):
            for scenario in ("current", "stale_head", "closed", "superseded", "passing", "missing_markdown", "merged_results", "stale_merge_source"):
                if provider == "github" and scenario in {"superseded", "merged_results", "stale_merge_source"}:
                    continue
                with self.subTest(provider=provider, scenario=scenario), tempfile.TemporaryDirectory() as directory:
                    original = "Developer-authored description"
                    args = SimpleNamespace(
                        provider=provider, revision=REVISION, number=8, pipeline=7,
                        source_revision="a" * 40 if scenario in {"merged_results", "stale_merge_source"} else None,
                        project="10" if provider == "gitlab" else "org/application",
                        report=Path(directory) / "result.json", report_url=URL,
                    )
                    value = report()
                    if scenario == "passing":
                        value["status"] = "PASS"
                    args.report.write_text(json.dumps(value))
                    if scenario != "missing_markdown":
                        args.report.with_suffix(".md").write_text("Full report")
                    head = "a" * 40 if scenario in {"stale_head", "merged_results"} else REVISION
                    body = ci_summary.update_description(original, "Previous failure")
                    metadata = (
                        {"sha": head, "state": "opened", "head_pipeline": {"sha": REVISION, "id": 8 if scenario == "superseded" else 7},
                         "description": body, "lock_version": 3}
                        if provider == "gitlab" else {"head": {"sha": head}, "state": "open", "body": body}
                    )
                    if scenario == "closed":
                        metadata["state"] = "closed"
                    calls = []

                    def call(method, path, data=None):
                        calls.append((method, path, data))
                        return metadata

                    ci_summary.publish(args, call)
                    if scenario in {"stale_head", "closed", "superseded", "stale_merge_source"}:
                        self.assertEqual(len(calls), 1)
                        continue
                    self.assertEqual(len(calls), 2)
                    method, _, payload = calls[1]
                    self.assertEqual(method, "PUT" if provider == "gitlab" else "PATCH")
                    body = payload["description" if provider == "gitlab" else "body"]
                    if provider == "gitlab":
                        self.assertEqual(payload["lock_version"], 3)
                    if scenario == "passing":
                        self.assertEqual(body, original)
                    else:
                        self.assertIn("### Failed checks", body)
                        self.assertIn("### Blocked checks", body)
                        self.assertTrue(body.endswith(original))
                        if scenario == "missing_markdown":
                            self.assertIn(f"[View organization standards job]({URL})", body)
                        else:
                            self.assertIn(f"[View full organization standards report]({URL})", body)
                            self.assertNotIn("/artifacts/file/", body)

    def test_mismatched_report_is_rejected(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "report.json"
            path.write_text(json.dumps(report()))
            with self.assertRaises(ValueError):
                ci_summary.read_report(path, "a" * 40)


if __name__ == "__main__":
    unittest.main()
