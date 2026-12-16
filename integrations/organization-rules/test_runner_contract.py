import os
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


SCRIPT = Path(__file__).with_name("run.sh").resolve()


class RunnerContractTests(unittest.TestCase):
    def test_candidate_policy_overlap_preserves_tracked_reports(self):
        for alias in (False, True):
            with self.subTest(alias=alias), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                candidate = root / "candidate"
                candidate.mkdir()
                subprocess.run(["git", "init", "-q", str(candidate)], check=True, capture_output=True)
                policy = candidate / ".observe"
                policy.mkdir()
                report = policy / "otel-instrumentation.json"
                report.write_text("tracked application report")
                subprocess.run(["git", "-C", str(candidate), "add", "."], check=True, capture_output=True)
                if alias:
                    link = root / "policy-alias"
                    link.symlink_to(policy, target_is_directory=True)
                    policy = link
                result = subprocess.run(["bash", str(SCRIPT)], env={
                    **os.environ, "OBSTUDIO_BIN": str(root / "missing-binary"),
                    "CANDIDATE": str(candidate), "CANDIDATE_SHA": "a" * 40, "PROTECTED_ROOT": str(policy),
                }, capture_output=True, text=True, timeout=10)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("separate", result.stderr)
                self.assertEqual(report.read_text(), "tracked application report")

    def test_policy_checkout_preserves_tracked_outputs_before_cleanup(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            subprocess.run(["git", "init", "-q", str(root)], check=True, capture_output=True)
            policy = root / "policy"
            policy.mkdir()
            report = policy / "otel-instrumentation.json"
            report.write_text("tracked policy report")
            subprocess.run(["git", "-C", str(root), "add", "."], check=True, capture_output=True)
            old = policy / "otel-verify.html"
            old.write_text("prior result")
            result = subprocess.run(["bash", str(SCRIPT)], env={
                **os.environ, "OBSTUDIO_BIN": str(root / "missing-binary"),
                "CANDIDATE": str(root.parent / (root.name + "-candidate")),
                "CANDIDATE_SHA": "a" * 40, "PROTECTED_ROOT": str(policy),
            }, capture_output=True, text=True, timeout=10)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("tracked", result.stderr)
            self.assertEqual(report.read_text(), "tracked policy report")
            self.assertEqual(old.read_text(), "prior result")

    def test_policy_checkout_clears_only_untracked_outputs(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            subprocess.run(["git", "init", "-q", str(root)], check=True, capture_output=True)
            policy = root / "policy"
            policy.mkdir()
            rules = policy / "rules.yaml"
            rules.write_text("approved policy")
            subprocess.run(["git", "-C", str(root), "add", "."], check=True, capture_output=True)
            old = policy / "otel-verify.html"
            old.write_text("prior result")
            result = subprocess.run(["bash", str(SCRIPT)], env={
                **os.environ, "OBSTUDIO_BIN": str(root / "missing-binary"),
                "CANDIDATE": str(root.parent / (root.name + "-candidate")),
                "CANDIDATE_SHA": "invalid", "CANDIDATE_REVISION": "", "PROTECTED_ROOT": str(policy),
            }, capture_output=True, text=True, timeout=10)
            self.assertNotEqual(result.returncode, 0)
            self.assertFalse(old.exists(), result.stderr)
            self.assertEqual(rules.read_text(), "approved policy")

    def test_invalid_revision_removes_all_prior_result_formats(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            policy = root / "policy"
            policy.mkdir()
            for stage in ("otel-verify", "otel-instrumentation"):
                for suffix in ("json", "md", "html"):
                    (policy / (stage + "." + suffix)).write_text("earlier PASS")
            for suffix in ("json", "md"):
                (policy / ("organization-rules-ci." + suffix)).write_text("earlier PASS")
            result = subprocess.run(["bash", str(SCRIPT)], env={
                **os.environ, "OBSTUDIO_BIN": str(root / "missing-binary"), "PROTECTED_ROOT": str(policy),
                "CANDIDATE": str(root / "candidate"), "CANDIDATE_SHA": "invalid", "CANDIDATE_REVISION": "",
            }, capture_output=True, timeout=10)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(list(policy.iterdir()), [])

    def test_explicit_local_mode_replaces_an_installed_remote_profile(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            policy = root / "policy"
            (policy / ".obstudio").mkdir(parents=True)
            profile = policy / ".obstudio/rules-source.json"
            profile.write_text(json.dumps({"mode": "remote", "url": "https://unreachable.example/rules"}))
            (policy / "rules.yaml").write_text("approved local policy")
            (policy / "configuration.json").write_text('{"ciMode":"basic"}')
            binary = root / "obstudio"
            binary.write_text("#!" + sys.executable + "\n" + '''import json, os, sys
from pathlib import Path
args=sys.argv[1:]
profile=Path(os.environ['PROTECTED_ROOT'])/'.obstudio/rules-source.json'
if args[:2] == ['rules','source']:
    assert args[args.index('--mode')+1] == 'local'
    assert Path(args[args.index('--file')+1]).read_text() == 'approved local policy'
    profile.write_text(json.dumps({'mode':'local'}))
elif args[:2] == ['rules','ci']:
    assert json.loads(profile.read_text())['mode'] == 'local'
    Path(os.environ['CHECKED_LOCAL']).write_text('checked')
''')
            binary.chmod(0o755)
            result = subprocess.run(["bash", str(SCRIPT)], env={
                **os.environ, "OBSTUDIO_BIN": str(binary), "CANDIDATE": str(root / "candidate"),
                "PROTECTED_ROOT": str(policy), "CANDIDATE_SHA": "a" * 40,
                "APPROVED_RULES_MODE": "local", "APPROVED_RULES_URL": "", "CHECKED_LOCAL": str(root / "checked"),
            }, capture_output=True, text=True, timeout=10)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual((root / "checked").read_text(), "checked")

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
                gate = "runtime" if config.get("ciMode") == "runtime" else "instrumentation"
                self.assertIn(f"--gate\n{gate}", (root / "calls").read_text())
                self.assertFalse((policy / "audit.json").exists())

    def test_agent_modes_require_runtime_inputs(self):
        for config in [{"ciMode": "agent", "reviewAgent": "codex"}, {"ciMode": "auto", "reviewAgent": "codex"}]:
            with self.subTest(config=config), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                policy = root / "policy"
                policy.mkdir()
                (policy / "rules.yaml").write_text("{}")
                (policy / "configuration.json").write_text(json.dumps({**config, "ciGate": "runtime"}))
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
        for available, gate in [(True, "runtime"), (False, "runtime"), (True, "instrumentation")]:
            with self.subTest(available=available, gate=gate), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                policy = root / "policy"
                policy.mkdir()
                for name in ["rules.yaml", "test-inputs.json", "configuration.json"]:
                    (policy / name).write_text("{}")
                config = {"ciMode": "runtime"}
                if gate == "instrumentation":
                    config["ciGate"] = gate
                    (policy / "test-inputs.json").unlink()
                    auditor = policy / "audit-application"
                    auditor.write_text("#!/bin/sh\nexit 99\n")
                    auditor.chmod(0o755)
                (policy / "configuration.json").write_text(json.dumps(config))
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
                if gate == "instrumentation":
                    self.assertFalse((policy / "audit.json").exists())
                    self.assertIn("--gate\ninstrumentation", (root / "calls").read_text())
                elif available:
                    self.assertEqual((policy / "audit.json").read_text(), inventory)
                    self.assertIn("--gate\nruntime", (root / "calls").read_text())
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
                evidence = root / "runtime evidence.json"
                binary = root / "obstudio"
                binary.write_text('#!/bin/sh\nprintf "%s\\n" "$@" >> "$CALLS"\n')
                binary.chmod(0o755)
                result = subprocess.run(["bash", str(SCRIPT)], env={
                    **os.environ, "OBSTUDIO_BIN": str(binary), "CANDIDATE": str(root / "candidate"),
                    "PROTECTED_ROOT": str(policy), "CANDIDATE_SHA": "a" * 40, "CALLS": str(root / "calls"),
                    "ORG_RULES_RUNTIME_EVIDENCE": str(evidence) if mode == "basic" else "",
                }, capture_output=True, text=True, timeout=10)
                self.assertEqual(result.returncode, 0, result.stderr)
                arguments = (root / "calls").read_text().splitlines()
                self.assertEqual(arguments[arguments.index("--gate") + 1], "instrumentation")
                if mode == "basic":
                    self.assertEqual(arguments[arguments.index("--runtime-evidence") + 1], str(evidence))
                else:
                    self.assertNotIn("--runtime-evidence", arguments)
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
