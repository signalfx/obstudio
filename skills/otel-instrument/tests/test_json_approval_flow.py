from __future__ import annotations

import importlib.util
import io
import subprocess
import sys
import unittest
from contextlib import redirect_stderr
from pathlib import Path
from unittest import mock


SKILL_DIR = Path(__file__).parents[1]
SKILL = SKILL_DIR / "SKILL.md"
WRAPPER = SKILL_DIR / "scripts" / "observe_report.py"
FLOW = SKILL_DIR / "references" / "json-approval-handoff.md"
WRAPPER_SPEC = importlib.util.spec_from_file_location(
    "otel_instrument_observe_report_wrapper", WRAPPER
)
assert WRAPPER_SPEC is not None and WRAPPER_SPEC.loader is not None
WRAPPER_MODULE = importlib.util.module_from_spec(WRAPPER_SPEC)
WRAPPER_SPEC.loader.exec_module(WRAPPER_MODULE)


class JsonApprovalFlowGuidanceTest(unittest.TestCase):
    def test_requires_bound_approval_before_application_edits(self) -> None:
        skill = SKILL.read_text(encoding="utf-8")
        text = skill + FLOW.read_text(encoding="utf-8")
        self.assertIn("./references/json-approval-handoff.md", skill)
        required = (
            ".observe/otel-audit.json",
            ".observe/otel-selection.json",
            "$otel-instrument --ids OTEL-001,OTEL-002",
            "Before any application-code, dependency, runtime-config, or test edit",
            'python3 "<directory-containing-loaded-SKILL.md>/scripts/observe_report.py" select',
            'python3 "<directory-containing-loaded-SKILL.md>/scripts/observe_report.py" validate-flow',
        )
        for value in required:
            self.assertIn(value, text)

    def test_saved_selection_adoption_continues_same_instrumentation_run(self) -> None:
        skill = " ".join(SKILL.read_text(encoding="utf-8").split())
        flow = " ".join(FLOW.read_text(encoding="utf-8").split())

        for value in (
            "run the shared `adopt-selection` helper as an idempotent preflight step before reporting a missing selection",
            "If the helper prints `PASS:` or `wrote`, immediately run `validate-flow` and continue the same `$otel-instrument` run",
            "do not ask the user to move a download, save again, or rerun instrumentation",
        ):
            self.assertIn(value, skill)

        for value in (
            "Unless Step 4 writes a fresh selection from current `--ids`, run `adopt-selection` before reporting a missing selection",
            "including browser-generated names such as `otel-audit (3).json` and `otel-selection (3).json`",
            "If it prints `PASS:` or `wrote`, immediately run Step 5 and continue the same instrumentation run",
            "Do not ask the user to move a download, save again, or rerun instrumentation after a successful adoption",
        ):
            self.assertIn(value, flow)

    def test_preserves_approved_ids_in_machine_handoff(self) -> None:
        text = FLOW.read_text(encoding="utf-8")
        normalized = " ".join(text.split())
        self.assertIn('"kind": "otel-instrumentation"', text)
        self.assertIn('"audit_sha256": "audit-sha256-from-selection"', text)
        self.assertIn(
            '"selection_sha256": "sha256-of-exact-normalized-selection"', text
        )
        self.assertIn("A changed answer invalidates older instrumentation", normalized)
        self.assertIn(
            "Findings must exactly equal the dependency-closed selected IDs (`approved_ids`) in audit order",
            normalized,
        )
        for value in (
            '"id": "OTEL-001.http-server-span"',
            '"change_kind": "added"',
            '"added_attributes": ["http.route=/health"]',
            '"verification_scenarios": ["http.health.success"]',
        ):
            self.assertIn(value, text)
        self.assertIn("--instrumentation-json .observe/otel-instrumentation.json", text)
        self.assertIn("--verify-json .observe/otel-verify.json", text)
        self.assertIn("render-instrumentation-html", text)
        self.assertIn(".observe/otel-instrumentation.html", text)

    def test_inline_genai_work_does_not_bypass_selection(self) -> None:
        normalized = " ".join(SKILL.read_text(encoding="utf-8").split())
        self.assertIn(
            "Implement exactly the selected IDs plus executable dependencies added by `select`",
            normalized,
        )
        self.assertIn(
            "When no canonical audit exists, stop before custom instrumentation and ask the user to run `$otel-audit` first",
            normalized,
        )

    def test_wrapper_exposes_shared_flow_commands(self) -> None:
        completed = subprocess.run(
            [sys.executable, str(WRAPPER), "--help"],
            check=False,
            capture_output=True,
            text=True,
        )
        self.assertEqual(completed.returncode, 0, completed.stderr)
        self.assertIn("select", completed.stdout)
        self.assertIn("validate-flow", completed.stdout)
        self.assertIn("render-html", completed.stdout)
        self.assertIn("render-instrumentation-html", completed.stdout)
        self.assertIn("finalize-instrumentation", completed.stdout)

    def test_verification_is_automatic_before_finalization(self) -> None:
        skill = " ".join(SKILL.read_text().split())
        flow = " ".join(FLOW.read_text().split())
        self.assertIn("Verification runs unless the user explicitly skips it", skill)
        self.assertIn("../otel-verify/SKILL.md", skill)
        self.assertIn("The user does not need to request verification or run another command", skill)
        self.assertIn("Use `Not run` only for an explicit user opt-out, with its reason", skill)
        self.assertIn("skip native checks and written-rule review for that run", skill)
        self.assertIn("Unless the user explicitly skipped verification, continue directly into the sibling `otel-verify` workflow", flow)
        self.assertIn("Skip the nested verification skill, native organization checks, and written-rule review", flow)
        self.assertIn("finalize-instrumentation", flow)
        self.assertIn("--verify-json .observe/otel-verify.json", flow)

    def test_final_native_checks_follow_html_finalization(self) -> None:
        flow = FLOW.read_text(encoding="utf-8")
        self.assertIn("defer final native organization verification", flow)
        finalization = flow.index('" finalize-instrumentation')
        native = flow.index("obstudio rules verify --project APP --rules FILE", finalization)
        self.assertLess(finalization, native)
        self.assertIn("--instrumentation-output APP/.observe/otel-instrumentation.json", flow[native:])
        self.assertIn("Do not render either HTML report again after this step", flow[native:])
        self.assertIn("An ordinary workflow without organization rules skips this step", flow[native:])
        self.assertIn("This skill is complete only when that field is true", flow[native:])
        self.assertIn("is `PASS` or `REVIEWED`", flow[native:])
        self.assertIn("again, then repeat the final native step", flow[native:])
        self.assertIn("Report any remaining\ndisagreement as unfinished", flow[native:])

    def test_html_reports_use_returned_loopback_links(self) -> None:
        text = " ".join(
            (SKILL.read_text(encoding="utf-8") + FLOW.read_text(encoding="utf-8")).split()
        )

        self.assertIn(
            "returned loopback links for both otel-instrumentation.html and otel.html",
            text.replace("`", ""),
        )
        self.assertIn(
            "Keep Markdown and JSON report links as absolute local paths",
            text,
        )
        self.assertIn("do not open either report automatically", text.lower())

    def test_wrapper_missing_helper_is_a_tool_error(self) -> None:
        missing = Path("/definitely/missing/observe_report.py")
        error = io.StringIO()
        with (
            mock.patch.object(
                WRAPPER_MODULE, "shared_tool_path", return_value=missing
            ),
            redirect_stderr(error),
        ):
            self.assertEqual(WRAPPER_MODULE.main(), 1)
        self.assertIn("OpenTelemetry report helper is missing", error.getvalue())


if __name__ == "__main__":
    unittest.main()
