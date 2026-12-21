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
    def test_optional_route_keeps_passing_runtime_summary(self):
        row = {"ruleId": "R1", "status": "NOT_APPLICABLE", "reason": "No matching route"}
        for outcome in ({"runtime": {"status": "PASS", "checks": [row]}}, {"submittedChecks": [row]}):
            with self.subTest(outcome=outcome):
                report = {"status": "PASS", **outcome}
                text = ci_summary.render_summary(report, "a" * 40, "https://git.example/report")
                self.assertIn("| R1 | Not applicable | No matching route |", text)
        self.assertEqual(ci_summary.render_summary({"status": "PASS"}, "a" * 40, "https://git.example/report"), "")

    def test_optional_route_is_visible_without_a_failure(self):
        report = {
            "status": "PASS",
            "instrumentation": {"status": "PASS", "checks": [
                {"ruleId": "R1", "status": "NOT_APPLICABLE", "reason": "No matching HTTP route"},
            ]},
            "runtime": {"status": "NOT_APPLICABLE"},
        }
        text = ci_summary.render_summary(report, "a" * 40, "https://git.example/report")
        self.assertIn("| R1 | Not applicable | No matching HTTP route |", text)
        self.assertIn("0 passed · 0 failed · 0 blocked · 1 not applicable", text)

    def test_reasons_stay_in_table_content_when_saved_in_a_description(self):
        value = {
            "instrumentation": {"status": "PASS"},
            "runtime": {"status": "BLOCKED", "reason": "/diagnostic\n/next | ~span~ $value$ https://example.invalid @operator"},
        }
        summary = ci_summary.render_summary(value, REVISION, URL)
        body = ci_summary.update_description("Existing description", summary)
        self.assertIn(r"| /diagnostic /next \| \~span\~ \$value\$", body)
        self.assertIn("https:\u200b//example.invalid @\u200boperator", body)
        self.assertFalse(any(line.lstrip().startswith("/") for line in body.splitlines()))
        self.assertIn(f"[View full organization standards report]({URL})", body)
        self.assertTrue(body.endswith("Existing description"))

    def test_totals_and_problems_are_visible_and_passing_checks_are_collapsed(self):
        text = ci_summary.render_summary(report(), REVISION, URL)
        self.assertIn("## Organization standards", text)
        self.assertIn("Runtime checks · 1 passed · 1 failed · 1 blocked", text)
        visible, details = text.split("<details>", 1)
        self.assertIn("| Check | Result | Reason |", visible)
        self.assertIn("| R1 · app · success | Failed | Required deployment attribute missing. |", visible)
        self.assertIn("| R2 · GET /orders · server\\_error | Blocked | Test request is missing. |", visible)
        self.assertIn("Written instruction needs review", visible)
        self.assertNotIn("passing rows", visible)
        self.assertIn("<summary>More organization checks</summary>\n\n", details)
        self.assertIn("| R3 | Passed | Do not display passing rows. |", details)
        self.assertNotIn("| R1 · app", details)
        self.assertNotIn("| R2 · GET /orders", details)
        self.assertIn(f"[View full organization standards report]({URL})", text)
        self.assertNotIn("Duplicated", text)

    def test_large_reports_keep_failed_and_blocked_rows_visible_and_bound_details(self):
        value = report()
        value["issues"] = []
        value["runtime"]["checks"] = [
            {"ruleId": f"R-{status}-{index:02}", "status": status, "reason": "See the job output."}
            for status, count in (("FAIL", 20), ("BLOCKED", 20), ("PASS", 20))
            for index in range(count)
        ]
        visible, details = ci_summary.render_summary(value, REVISION, URL).split("<details>", 1)
        self.assertIn("Runtime checks · 20 passed · 20 failed · 20 blocked", visible)
        self.assertEqual(visible.count("| Failed |"), ci_summary.SUMMARY_LIMIT)
        self.assertEqual(visible.count("| Blocked |"), ci_summary.SUMMARY_LIMIT)
        self.assertNotIn("| Passed |", visible)
        self.assertIn("<summary>More organization checks</summary>", details)
        self.assertEqual(details.count("| Failed |"), 14)
        self.assertEqual(details.count("| Blocked |"), 14)
        self.assertEqual(details.count("| Passed |"), 2)
        self.assertIn("18 more checks in the full report.", details)
        self.assertIn(f"[View full organization standards report]({URL})", details)

    def test_submitted_failures_and_blocks_have_details(self):
        value = report()
        value["submittedChecks"] = value.pop("runtime")["checks"]
        value["status"] = "BLOCKED"
        value["mode"] = "basic"
        value["issues"] = [{"code": "report_invalid", "message": "instrumentation results are missing or unfinished"}]
        text = ci_summary.render_summary(value, REVISION, URL)
        self.assertIn("| Failed |", text)
        self.assertIn("| Blocked |", text)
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
                self.assertIn("| Blocked |", text)
                self.assertIn("Rerun with the current rules and code.", text)
                for stale in ("| Failed |", "<details>", "Runtime checks ·", "deployment attribute missing", "Test request", "Stale review"):
                    self.assertNotIn(stale, text)

    def test_report_text_cannot_insert_markup_or_a_quick_action(self):
        value = report()
        value["runtime"]["checks"][0]["reason"] = "<details>\n/assign @someone [link](bad) | column"
        value["runtime"]["checks"][2]["reason"] = "</details>\n/label @outside | column"
        text = ci_summary.render_summary(value, REVISION, URL)
        self.assertIn("&lt;details&gt;", text)
        self.assertNotIn("\n/assign", text)
        self.assertNotIn("@someone", text)
        self.assertNotIn("[link](bad)", text)
        self.assertNotIn("\n/label", text)
        self.assertNotIn("@outside", text)
        self.assertIn("&lt;/details&gt;", text)
        self.assertIn("\\| column", text)
        self.assertEqual(text.count("</details>"), 1)

    def test_passing_instrumentation_gate_can_report_failed_and_blocked_runtime(self):
        value = report()
        value["status"] = "PASS"
        value["instrumentation"] = {"status": "PASS", "checks": [
            {"ruleId": "R1", "status": "PASS", "reason": "Required attribute is configured in source."},
        ]}
        value["issues"] = []
        text = ci_summary.render_summary(value, REVISION, URL)
        instrumentation, runtime = text.split("### Runtime verification", 1)
        self.assertIn("### Instrumentation gate\n\n🟢 Passed", instrumentation)
        self.assertIn("| 🟢 Passed |", instrumentation)
        self.assertNotIn("| Failed |", instrumentation)
        self.assertIn("Informational", runtime)
        self.assertIn("| Failed |", runtime)
        self.assertIn("| Blocked |", runtime)
        self.assertIn(f"[View full organization standards report]({URL})", runtime)

    def test_instrumentation_failure_and_blocker_have_distinct_icons(self):
        value = report()
        value["issues"] = []
        value["instrumentation"] = {"status": "FAIL", "checks": [
            {"ruleId": "R1", "status": "FAIL", "reason": "Required attribute is missing."},
            {"ruleId": "R2", "status": "BLOCKED", "reason": "Source coverage is incomplete."},
        ]}
        instrumentation, runtime = ci_summary.render_summary(value, REVISION, URL).split("### Runtime verification", 1)
        self.assertIn("### Instrumentation gate\n\n🔴 Failed", instrumentation)
        self.assertIn("| R1 | 🔴 Failed |", instrumentation)
        self.assertIn("| R2 | 🟡 Blocked |", instrumentation)
        self.assertNotIn("🔴", runtime)
        self.assertNotIn("🟡", runtime)
        value["instrumentation"]["status"] = "BLOCKED"
        self.assertIn("### Instrumentation gate\n\n🟡 Blocked", ci_summary.render_summary(value, REVISION, URL))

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
                        self.assertIn("| Failed |", body)
                        self.assertIn("| Blocked |", body)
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
