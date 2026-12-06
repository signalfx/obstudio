import os
import json
from pathlib import Path
import subprocess
import tempfile
import unittest


SCRIPT = Path(__file__).with_name("run.sh").resolve()


class RunnerContractTests(unittest.TestCase):
    def test_remote_profile_is_resolved_by_ci_without_a_local_rules_file(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            policy = root / "policy"
            (policy / ".obstudio").mkdir(parents=True)
            (policy / ".obstudio/rules-source.json").write_text(json.dumps({
                "mode": "remote", "repository": "https://example.org/policy.git",
                "branch": "approved", "path": "rules.yaml",
            }))
            (policy / "configuration.json").write_text('{"ciMode":"basic"}')
            binary = root / "obstudio"
            binary.write_text('#!/bin/sh\nprintf "%s\\n" "$@" >> "$CALLS"\n')
            binary.chmod(0o755)
            result = subprocess.run(["bash", str(SCRIPT)], env={
                **os.environ, "OBSTUDIO_BIN": str(binary), "CANDIDATE": str(root / "candidate"),
                "PROTECTED_ROOT": str(policy), "CANDIDATE_SHA": "a" * 40, "CALLS": str(root / "calls"),
            }, capture_output=True, text=True, timeout=10)
            self.assertEqual(result.returncode, 0, result.stderr)
            arguments = (root / "calls").read_text().splitlines()
            self.assertIn("ci", arguments)
            self.assertNotIn("validate", arguments)
            self.assertNotIn("resolve", arguments)

    def test_skill_modes_delegate_fresh_discovery_to_studio(self):
        configurations = [
            {"reviewAgent": "codex"},
            {"ciMode": "agent", "reviewAgent": "codex"},
            {"ciMode": "runtime", "reviewAgent": "codex"},
            {"ciMode": "auto", "skillCommand": ["/installed/agent"]},
        ]
        for config in configurations:
            with self.subTest(config=config), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                policy = root / "policy"
                policy.mkdir()
                (policy / "rules.yaml").write_text("{}")
                (policy / "test-inputs.json").write_text("{}")
                (policy / "configuration.json").write_text(json.dumps(config))
                binary = root / "obstudio"
                binary.write_text('#!/bin/sh\nprintf "%s\\n" "$@" >> "$CALLS"\n')
                binary.chmod(0o755)
                result = subprocess.run(["bash", str(SCRIPT)], env={
                    **os.environ, "OBSTUDIO_BIN": str(binary), "CANDIDATE": str(root / "candidate"),
                    "PROTECTED_ROOT": str(policy), "CANDIDATE_SHA": "a" * 40, "CALLS": str(root / "calls"),
                }, capture_output=True, text=True, timeout=10)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("ci", (root / "calls").read_text().splitlines())
                self.assertFalse((policy / "audit.json").exists())

    def test_agent_modes_require_runtime_inputs(self):
        for config in [{"ciMode": "agent", "reviewAgent": "codex"}, {"ciMode": "auto", "reviewAgent": "codex"}]:
            with self.subTest(config=config), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                policy = root / "policy"
                policy.mkdir()
                (policy / "rules.yaml").write_text("{}")
                (policy / "configuration.json").write_text(json.dumps(config))
                binary = root / "obstudio"
                binary.write_text('#!/bin/sh\nprintf "%s\\n" "$@" >> "$CALLS"\n')
                binary.chmod(0o755)
                result = subprocess.run(["bash", str(SCRIPT)], env={
                    **os.environ, "OBSTUDIO_BIN": str(binary), "CANDIDATE": str(root / "candidate"),
                    "PROTECTED_ROOT": str(policy), "CANDIDATE_SHA": "a" * 40, "CALLS": str(root / "calls"),
                }, capture_output=True, text=True, timeout=10)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("Runtime test inputs are required", result.stderr)
                self.assertNotIn("ci", (root / "calls").read_text().splitlines())

    def test_runtime_uses_prepared_inventory_when_no_adapter_is_installed(self):
        for available in [True, False]:
            with self.subTest(available=available), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                policy = root / "policy"
                policy.mkdir()
                for name in ["rules.yaml", "test-inputs.json", "configuration.json"]:
                    (policy / name).write_text("{}")
                (policy / "configuration.json").write_text('{"ciMode":"runtime"}')
                candidate = root / "candidate"
                (candidate / ".observe").mkdir(parents=True)
                inventory = '{"inventory":{"complete":true,"codeHash":"prepared-code"}}'
                if available:
                    (candidate / ".observe/otel-audit.json").write_text(inventory)
                binary = root / "obstudio"
                binary.write_text('#!/bin/sh\nprintf "%s\\n" "$@" >> "$CALLS"\n')
                binary.chmod(0o755)
                result = subprocess.run(["bash", str(SCRIPT)], env={
                    **os.environ, "OBSTUDIO_BIN": str(binary), "CANDIDATE": str(candidate),
                    "PROTECTED_ROOT": str(policy), "CANDIDATE_SHA": "a" * 40, "CALLS": str(root / "calls"),
                }, capture_output=True, text=True, timeout=10)
                self.assertEqual(result.returncode == 0, available, result.stderr)
                if available:
                    self.assertEqual((policy / "audit.json").read_text(), inventory)
                    self.assertIn("ci", (root / "calls").read_text().splitlines())
                else:
                    self.assertIn("Provide an application audit adapter", result.stderr)
                    self.assertNotIn("ci", (root / "calls").read_text().splitlines())

    def test_basic_and_unconfigured_auto_check_submitted_reports(self):
        for mode in [None, "basic", "auto"]:
            with self.subTest(mode=mode), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                policy = root / "policy"
                policy.mkdir()
                (policy / "rules.yaml").write_text("{}")
                (policy / "configuration.json").write_text(json.dumps({"ciMode": mode} if mode else {}))
                binary = root / "obstudio"
                binary.write_text('#!/bin/sh\nprintf "%s\\n" "$@" >> "$CALLS"\n')
                binary.chmod(0o755)
                result = subprocess.run(["bash", str(SCRIPT)], env={
                    **os.environ, "OBSTUDIO_BIN": str(binary), "CANDIDATE": str(root / "candidate"),
                    "PROTECTED_ROOT": str(policy), "CANDIDATE_SHA": "a" * 40, "CALLS": str(root / "calls"),
                }, capture_output=True, text=True, timeout=10)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("ci", (root / "calls").read_text().splitlines())
                self.assertFalse((policy / "audit.json").exists())

    def test_legacy_and_general_revision_inputs_use_the_same_runner(self):
        for variable, revision, flag in [
            ("CANDIDATE_SHA", "a" * 40, "--commit"),
            ("CANDIDATE_REVISION", "b" * 40, "--revision"),
            ("CANDIDATE_REVISION", "change/4123", "--revision"),
        ]:
            with self.subTest(variable=variable, revision=revision), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                policy = root / "policy"
                policy.mkdir()
                for name in ["rules.yaml", "test-inputs.json", "configuration.json"]:
                    (policy / name).write_text("{}")
                (policy / "configuration.json").write_text('{"ciMode":"runtime"}')
                auditor = policy / "audit-application"
                auditor.write_text('#!/bin/sh\nprintf "%s" "$2" > "$AUDITED_REVISION"\nprintf "{}"\n')
                auditor.chmod(0o755)
                binary = root / "obstudio"
                binary.write_text('#!/bin/sh\nprintf "%s\\n" "$@" >> "$CALLS"\n')
                binary.chmod(0o755)
                environment = {key: value for key, value in os.environ.items() if key not in ["CANDIDATE_SHA", "CANDIDATE_REVISION"]}
                environment.update({"OBSTUDIO_BIN": str(binary), "CANDIDATE": str(root / "candidate"), "PROTECTED_ROOT": str(policy), variable: revision, "CALLS": str(root / "calls"), "AUDITED_REVISION": str(root / "audited")})
                subprocess.run(["bash", str(SCRIPT)], env=environment, check=True, capture_output=True)
                arguments = (root / "calls").read_text().splitlines()
                self.assertEqual((root / "audited").read_text(), revision)
                self.assertEqual(arguments[arguments.index(flag) + 1], revision)
                self.assertIn("ci", arguments)
                self.assertIn("validate", arguments)


if __name__ == "__main__":
    unittest.main()
