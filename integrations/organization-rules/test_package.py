import hashlib
import importlib.util
import io
import json
import os
import re
import shutil
from pathlib import Path
import subprocess
import tarfile
import tempfile
import textwrap
import unittest
from unittest.mock import patch


ROOT = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("install_bundle", ROOT / "install.py")
installer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(installer)


class PackageTests(unittest.TestCase):
    def test_component_preserves_files_tracked_after_setup(self):
        template = (ROOT.parents[1] / "templates/organization-rules.yml").read_text()
        script = textwrap.dedent(re.search(r"(?ms)^  script:\n    - \|\n(.*?)(?=^  artifacts:)", template).group(1))
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            project, installation, jobs = (root / name for name in ("project", "installation", "jobs"))
            for path in (project, installation, jobs):
                path.mkdir()
            subprocess.run(["git", "init", "-q", str(project)], check=True, capture_output=True)
            shutil.copyfile(ROOT / "report_directory.py", installation / "report_directory.py")
            (installation / "run-package.sh").write_text('''#!/usr/bin/env bash
set -euo pipefail
mkdir -p "$CANDIDATE/ci/reports" "$ORG_RULES_ARTIFACTS"
printf 'new tracked source' > "$CANDIDATE/ci/reports/source.txt"
git -C "$CANDIDATE" add ci/reports/source.txt
printf '{"status":"PASS"}' > "$ORG_RULES_ARTIFACTS/organization-rules-ci.json"
''')
            result = subprocess.run(["bash", "-c", script], env={
                **os.environ, "CI_PROJECT_DIR": str(project), "CI_COMMIT_SHA": "a" * 40,
                "OBSTUDIO_CI_ROOT": str(installation), "ORG_RULES_JOB_ROOT": str(jobs),
                "ORG_RULES_REPORT_DIRECTORY": "ci/reports",
            }, capture_output=True, text=True, timeout=10)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("tracked", result.stderr)
            self.assertEqual((project / "ci/reports/source.txt").read_text(), "new tracked source")
            self.assertFalse((project / "ci/reports/organization-rules-ci.json").exists())
            self.assertEqual(list(jobs.iterdir()), [])

    def test_component_report_directory_never_removes_tracked_source(self):
        template = (ROOT.parents[1] / "templates/organization-rules.yml").read_text()
        script = textwrap.dedent(re.search(r"(?ms)^  script:\n    - \|\n(.*?)(?=^  artifacts:)", template).group(1))
        for custom in (False, True):
            with self.subTest(custom=custom), tempfile.TemporaryDirectory() as temporary:
                root = Path(temporary)
                project, installation, jobs = (root / name for name in ("project", "installation", "jobs"))
                for path in (project, installation, jobs):
                    path.mkdir()
                subprocess.run(["git", "init", "-q", str(project)], check=True, capture_output=True)
                tracked = project / "organization-rules-artifacts/manifest.json"
                tracked.parent.mkdir()
                tracked.write_text('{"application":"source"}')
                subprocess.run(["git", "-C", str(project), "add", "."], check=True, capture_output=True)
                subprocess.run(["git", "-C", str(project), "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "Application source"], check=True, capture_output=True)
                called = root / "verifier-called"
                (installation / "run-package.sh").write_text('''#!/usr/bin/env bash
set -euo pipefail
touch "$TEST_CALLED"
git -C "$CANDIDATE" diff --exit-code HEAD --
mkdir -p "$ORG_RULES_ARTIFACTS"
printf '{"status":"PASS"}' > "$ORG_RULES_ARTIFACTS/organization-rules-ci.json"
''')
                shutil.copyfile(ROOT / "report_directory.py", installation / "report_directory.py")
                directory = "ci/reports" if custom else "organization-rules-artifacts"
                result = subprocess.run(["bash", "-c", script], env={
                    **os.environ, "CI_PROJECT_DIR": str(project), "CI_COMMIT_SHA": "a" * 40,
                    "OBSTUDIO_CI_ROOT": str(installation), "ORG_RULES_JOB_ROOT": str(jobs),
                    "ORG_RULES_REPORT_DIRECTORY": directory, "TEST_CALLED": str(called),
                }, capture_output=True, text=True, timeout=10)
                self.assertEqual(tracked.read_text() if tracked.exists() else None, '{"application":"source"}')
                subprocess.run(["git", "-C", str(project), "diff", "--exit-code", "HEAD", "--"], check=True, capture_output=True)
                if custom:
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(json.loads((project / directory / "organization-rules-ci.json").read_text())["status"], "PASS")
                    self.assertTrue(called.exists())
                else:
                    self.assertNotEqual(result.returncode, 0)
                    self.assertFalse(called.exists())
                self.assertEqual(list(jobs.iterdir()), [])

    def test_component_publishes_only_current_reports_and_cleans_job_storage(self):
        template = (ROOT.parents[1] / "templates/organization-rules.yml").read_text()
        self.assertRegex(template, r"(?m)^  dependencies: \[\]$")
        match = re.search(r"(?ms)^  script:\n    - \|\n(.*?)(?=^  artifacts:)", template)
        self.assertIsNotNone(match)
        script = textwrap.dedent(match.group(1))
        for kind in ("directory-link", "file-link"):
            for status, produce in ((0, True), (7, True), (7, False)):
                with self.subTest(kind=kind, status=status, produce=produce), tempfile.TemporaryDirectory() as directory:
                    root = Path(directory)
                    project, jobs, installation, outside = [root / name for name in ("project", "jobs", "installation", "outside")]
                    for path in (project, jobs, installation, outside):
                        path.mkdir()
                    shutil.copyfile(ROOT / "report_directory.py", installation / "report_directory.py")
                    sentinel = outside / "organization-rules-ci.json"
                    sentinel.write_text("runner-owned data")
                    publication = project / "organization-rules-artifacts"
                    if kind == "directory-link":
                        publication.symlink_to(outside, target_is_directory=True)
                    else:
                        publication.mkdir()
                        (publication / sentinel.name).symlink_to(sentinel)
                        (publication / "old-pass.json").write_text('{"status":"PASS"}')
                    (installation / "run-package.sh").write_text('''#!/usr/bin/env bash
set -euo pipefail
[[ ! -e "$CANDIDATE/organization-rules-artifacts" && ! -L "$CANDIDATE/organization-rules-artifacts" ]] || exit 91
if [[ "$TEST_PRODUCE" = yes ]]; then
  mkdir -p "$ORG_RULES_ARTIFACTS"
  if [[ "$TEST_EXIT" = 0 ]]; then state=PASS; else state=FAIL; fi
  printf '{"status":"%s"}\\n' "$state" > "$ORG_RULES_ARTIFACTS/organization-rules-ci.json"
fi
exit "$TEST_EXIT"
''')
                    result = subprocess.run(["bash", "-c", script], env={
                        **os.environ, "CI_PROJECT_DIR": str(project), "CI_COMMIT_SHA": "a" * 40,
                        "ORG_RULES_JOB_ROOT": str(jobs), "OBSTUDIO_CI_ROOT": str(installation),
                        "TEST_EXIT": str(status), "TEST_PRODUCE": "yes" if produce else "no",
                    }, capture_output=True, text=True, timeout=10)
                    self.assertEqual(result.returncode, status, result.stderr)
                    self.assertEqual(sentinel.read_text(), "runner-owned data")
                    self.assertFalse(publication.is_symlink())
                    self.assertFalse((publication / "old-pass.json").exists())
                    if produce:
                        self.assertEqual(json.loads((publication / sentinel.name).read_text())["status"], "PASS" if status == 0 else "FAIL")
                    else:
                        self.assertEqual(list(publication.iterdir()), [])
                    self.assertEqual(list(jobs.iterdir()), [])

    def test_component_setup_failures_cannot_publish_a_previous_pass(self):
        template = (ROOT.parents[1] / "templates/organization-rules.yml").read_text()
        script = textwrap.dedent(re.search(r"(?ms)^  script:\n    - \|\n(.*?)(?=^  artifacts:)", template).group(1))
        for failure in ("invalid-root", "mktemp"):
            for linked in (False, True):
                with self.subTest(failure=failure, linked=linked), tempfile.TemporaryDirectory() as directory:
                    root = Path(directory)
                    project, outside, commands = (root / name for name in ("project", "outside", "bin"))
                    for path in (project, outside, commands):
                        path.mkdir()
                    installation = root / "installation"
                    installation.mkdir()
                    shutil.copyfile(ROOT / "report_directory.py", installation / "report_directory.py")
                    publication = project / "organization-rules-artifacts"
                    sentinel = outside / "old-pass.json"
                    sentinel.write_text('{"status":"PASS"}')
                    if linked:
                        publication.symlink_to(outside, target_is_directory=True)
                    else:
                        publication.mkdir()
                        (publication / sentinel.name).write_text(sentinel.read_text())
                    mktemp = commands / "mktemp"
                    mktemp.write_text("#!/bin/sh\nexit 9\n")
                    mktemp.chmod(0o755)
                    result = subprocess.run(["bash", "-c", script], env={
                        **os.environ, "PATH": str(commands) + os.pathsep + os.environ["PATH"],
                        "CI_PROJECT_DIR": str(project), "CI_COMMIT_SHA": "a" * 40,
                        "OBSTUDIO_CI_ROOT": str(installation),
                        "ORG_RULES_JOB_ROOT": "relative" if failure == "invalid-root" else str(root),
                    }, capture_output=True, text=True, timeout=10)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertFalse(publication.exists())
                    self.assertEqual(sentinel.read_text(), '{"status":"PASS"}')

    def test_install_creates_traversable_directories_under_private_umask(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive, digest = self.build(root)
            destination = root / "new-parent" / "versions" / "v1"
            original_mode = root.stat().st_mode & 0o777
            previous = os.umask(0o077)
            try:
                installer.install(archive, digest, destination)
            finally:
                os.umask(previous)
            for path in (destination.parent.parent, destination.parent, destination, destination / "bin", destination / "policy"):
                self.assertEqual(path.stat().st_mode & 0o777, 0o755, path)
            self.assertEqual(root.stat().st_mode & 0o777, original_mode)
            self.assertTrue(os.access(destination / "bin/obstudio", os.X_OK))

    def test_package_rejects_input_output_aliases_without_overwriting(self):
        for output_kind in ["archive", "checksum"]:
            for link_kind in ["same_path", "hardlink", "symlink"]:
                for target in ["binary", "rules.yaml", "configuration.json"]:
                    if output_kind == "checksum" and link_kind == "same_path" and target != "binary":
                        continue  # Policy input filenames do not end in .sha256.
                    with self.subTest(output=output_kind, link=link_kind, target=target), tempfile.TemporaryDirectory() as directory:
                        root = Path(directory)
                        policy = root / "policy"
                        policy.mkdir()
                        binary = root / "binary.sha256"
                        binary.write_text("approved executable")
                        (policy / "rules.yaml").write_text("rules: []\n")
                        (policy / "configuration.json").write_text("{}")
                        inputs = [binary, policy / "rules.yaml", policy / "configuration.json"]
                        source = binary if target == "binary" else policy / target
                        destination = root / ("bundle.tar.gz" + (".sha256" if output_kind == "checksum" else ""))
                        if link_kind == "same_path":
                            destination = source
                        elif link_kind == "hardlink":
                            os.link(source, destination)
                        else:
                            destination.symlink_to(source)
                        archive = destination if output_kind == "archive" else destination.with_name(destination.name.removesuffix(".sha256"))
                        before = {path: path.read_bytes() for path in inputs}
                        result = subprocess.run(["python3", str(ROOT / "package.py"), "--binary", str(binary), "--policy", str(policy), "--output", str(archive)], capture_output=True, text=True)
                        self.assertNotEqual(result.returncode, 0)
                        self.assertIn("must not overwrite", result.stderr)
                        self.assertEqual({path: path.read_bytes() for path in inputs}, before)

    def test_package_rejects_aliases_between_archive_and_checksum(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive, _ = self.build(root)
            checksum = archive.with_name(archive.name + ".sha256")
            checksum.unlink()
            os.link(archive, checksum)
            before = archive.read_bytes()
            result = subprocess.run(["python3", str(ROOT / "package.py"), "--binary", str(root / "binary"), "--policy", str(root / "policy"), "--output", str(archive)], capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("must not overwrite each other", result.stderr)
            self.assertEqual(archive.read_bytes(), before)
            self.assertEqual(checksum.read_bytes(), before)

    def build(self, root, config=None, hardlinked=False):
        (root / "candidate").mkdir()
        policy = root / "policy"
        policy.mkdir()
        (policy / "rules.yaml").write_text("rules: []\n")
        (policy / "configuration.json").write_text(json.dumps(config if config is not None else {"ciMode":"agent","reviewAgent":"codex"}, separators=(",", ":")))
        if hardlinked:
            os.link(policy / "rules.yaml", policy / "test-inputs.json")
        else:
            (policy / "test-inputs.json").write_text("{}")
        (policy / "token").write_text("must not be packaged")
        binary = root / "binary"
        binary.write_text('''#!/usr/bin/env bash
set -eu
if [[ "$2" = ci ]]; then
  printf 'private verifier console output\n' >&2
  if [[ -n "${TEST_FAIL_BEFORE_REPORT:-}" ]]; then exit 19; fi
  jq . "$PROTECTED_ROOT/configuration.json" > "$PROTECTED_ROOT/organization-rules-ci.json"
  printf 'report generated\n' > "$PROTECTED_ROOT/organization-rules-ci.md"
  if [[ "$(jq -r .ciMode "$PROTECTED_ROOT/configuration.json")" = agent ]]; then
    mkdir -p "$PROTECTED_ROOT/skill-workspace-abc"
    printf 'synthetic agent event\n' > "$PROTECTED_ROOT/skill-workspace-abc/otel-audit-agent.jsonl"
    printf 'synthetic agent result\n' > "$PROTECTED_ROOT/skill-workspace-abc/otel-audit-agent.txt"
  fi
  exit "${TEST_EXIT:-0}"
fi
''')
        archive = root / "bundle.tar.gz"
        subprocess.run(["python3", str(ROOT / "package.py"), "--binary", str(binary), "--policy", str(policy), "--output", str(archive)], check=True, capture_output=True)
        return archive, hashlib.sha256(archive.read_bytes()).hexdigest()

    def test_package_and_install_preserve_runner_contract(self):
        with tempfile.TemporaryDirectory(prefix="CI bundle ") as directory:
            root = Path(directory)
            archive, digest = self.build(root)
            destination = root / "installed"
            installer.install(archive, digest, destination)
            self.assertEqual(destination.stat().st_mode & 0o777, 0o755)
            self.assertFalse((destination / "policy/token").exists())
            self.assertTrue(os.access(destination / "bin/obstudio", os.X_OK))
            self.assertEqual((destination / "policy/configuration.json").read_text(), '{"ciMode":"agent","reviewAgent":"codex"}')
            for mode, status in [(mode, status) for mode in ["basic", "agent"] for status in [0, 7]]:
                reports = root / (mode + str(status))
                result = subprocess.run(["bash", str(destination / "run-package.sh")], env={
                    **os.environ, "OBSTUDIO_CI_ROOT": str(destination), "CANDIDATE": str(root / "candidate"),
                    "CANDIDATE_SHA": "a" * 40, "ORG_RULES_ARTIFACTS": str(reports),
                    "ORG_RULES_MODE": mode, "TEST_EXIT": str(status), "ORG_RULES_JOB_ROOT": str(root),
                }, capture_output=True, text=True)
                self.assertEqual(result.returncode, status, result.stderr)
                self.assertEqual(json.loads((reports / "organization-rules-ci.json").read_text())["ciMode"], mode)
                self.assertTrue((reports / "organization-rules-ci.md").is_file())
                self.assertEqual({path.name for path in reports.iterdir()}, {"organization-rules-ci.json", "organization-rules-ci.md"})
                self.assertNotIn("private verifier console output", result.stdout + result.stderr)
                self.assertNotIn("report generated", result.stdout)
            self.assertEqual(json.loads((destination / "policy/configuration.json").read_text())["ciMode"], "agent")

    def test_package_failure_before_report_keeps_console_private(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive, digest = self.build(root)
            destination, reports = root / "installed", root / "reports"
            installer.install(archive, digest, destination)
            result = subprocess.run(["bash", str(destination / "run-package.sh")], env={
                **os.environ, "OBSTUDIO_CI_ROOT": str(destination), "CANDIDATE": str(root / "candidate"),
                "CANDIDATE_SHA": "a" * 40, "ORG_RULES_ARTIFACTS": str(reports),
                "ORG_RULES_JOB_ROOT": str(root), "TEST_FAIL_BEFORE_REPORT": "1",
            }, capture_output=True, text=True, timeout=10)
            self.assertEqual(result.returncode, 19, result.stderr)
            self.assertEqual(list(reports.iterdir()), [])
            self.assertIn("did not produce a report", result.stderr)
            self.assertNotIn("private verifier console output", result.stdout + result.stderr)

    def test_omitted_mode_preserves_installed_configuration(self):
        for config in [{"ciMode": "agent", "reviewAgent": "codex"}, {"ciMode": "basic"}, {}]:
            with self.subTest(config=config), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                archive, digest = self.build(root, config)
                destination = root / "installed"
                installer.install(archive, digest, destination)
                environment = {key: value for key, value in os.environ.items() if key != "ORG_RULES_MODE"}
                environment.update({"OBSTUDIO_CI_ROOT": str(destination), "CANDIDATE": str(root / "candidate"), "CANDIDATE_SHA": "a" * 40, "ORG_RULES_JOB_ROOT": str(root)})
                for index, mode in enumerate([None, ""]):
                    reports = root / f"reports-{index}"
                    current = {**environment, "ORG_RULES_ARTIFACTS": str(reports)}
                    if mode is not None:
                        current["ORG_RULES_MODE"] = mode
                    result = subprocess.run(["bash", str(destination / "run-package.sh")], env=current, capture_output=True, text=True)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(json.loads((reports / "organization-rules-ci.json").read_text()), config)
                    self.assertEqual(json.loads((destination / "policy/configuration.json").read_text()), config)

    def test_install_extracts_the_same_bytes_it_verified(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive, digest = self.build(root)
            expected = (root / "binary").read_bytes()
            make_directory = installer.make_install_directory

            def replace_archive(path):
                if path == root:
                    archive.write_bytes(b"replaced after checksum")
                make_directory(path)

            with patch.object(installer, "make_install_directory", side_effect=replace_archive):
                installer.install(archive, digest, root / "installed")
            self.assertEqual((root / "installed/bin/obstudio").read_bytes(), expected)
            self.assertTrue((root / "installed/ci_summary.py").is_file())

    def test_checksum_failure_preserves_existing_installation(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive, digest = self.build(root)
            destination = root / "installed"
            with self.assertRaisesRegex(ValueError, "checksum"):
                installer.install(archive, "0" * 64, destination)
            self.assertFalse(destination.exists())
            installer.install(archive, digest, destination)
            with self.assertRaisesRegex(ValueError, "new installation"):
                installer.install(archive, digest, destination)
            self.assertTrue((destination / "bin/obstudio").exists())

    def test_unknown_mode_fails_before_running_checks(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive, digest = self.build(root)
            destination = root / "installed"
            installer.install(archive, digest, destination)
            reports = root / "reports"
            result = subprocess.run(["bash", str(destination / "run-package.sh")], env={
                **os.environ, "OBSTUDIO_CI_ROOT": str(destination), "CANDIDATE": str(root / "candidate"),
                "CANDIDATE_SHA": "a" * 40, "ORG_RULES_ARTIFACTS": str(reports),
                "ORG_RULES_MODE": "unknown",
            }, capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("Mode must be basic or agent", result.stderr)
            self.assertFalse(reports.exists())

    def test_install_rejects_bundle_missing_report_directory_helper(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive, _ = self.build(root)
            incomplete = root / "incomplete.tar.gz"
            with tarfile.open(archive, "r:gz") as original, tarfile.open(incomplete, "w:gz") as bundle:
                for member in original.getmembers():
                    if member.name != "report_directory.py":
                        with original.extractfile(member) as source:
                            bundle.addfile(member, source)
            destination = root / "installed"
            digest = hashlib.sha256(incomplete.read_bytes()).hexdigest()
            with self.assertRaisesRegex(ValueError, "missing required runner files"):
                installer.install(incomplete, digest, destination)
            self.assertFalse(destination.exists())

    def test_invalid_archive_members_are_rejected_without_partial_install(self):
        for name, link in [("../escape", False), ("/absolute", False), ("linked", True)]:
            with self.subTest(name=name), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                archive = root / "bundle.tar.gz"
                with tarfile.open(archive, "w:gz") as package:
                    member = tarfile.TarInfo(name)
                    if link:
                        member.type = tarfile.SYMTYPE
                        member.linkname = "/tmp/escape"
                    package.addfile(member, io.BytesIO(b""))
                with self.assertRaisesRegex(ValueError, "invalid file"):
                    installer.install(archive, hashlib.sha256(archive.read_bytes()).hexdigest(), root / "installed")
                self.assertEqual(sorted(p.name for p in root.iterdir()), ["bundle.tar.gz"])



    def test_hardlinked_inputs_are_distributed_as_regular_files(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive, digest = self.build(root, hardlinked=True)
            with tarfile.open(archive, "r:gz") as bundle:
                for name in ("policy/rules.yaml", "policy/test-inputs.json"):
                    self.assertTrue(bundle.getmember(name).isfile(), name)
            installer.install(archive, digest, root / "installed")
            self.assertEqual((root / "installed/policy/rules.yaml").read_bytes(), (root / "installed/policy/test-inputs.json").read_bytes())

    def test_component_accepts_the_packaged_ci_modes(self):
        template = (ROOT.parents[1] / "templates/organization-rules.yml").read_text()
        mode_options = template.split("    mode:\n", 1)[1].split("    rules-url:", 1)[0]
        self.assertRegex(mode_options, r"(?m)^      options: \['', basic, agent\]$")

    def test_composite_action_installs_forwards_inputs_and_keeps_failure_reports(self):
        action = (ROOT / "action.yml").read_text()
        self.assertRegex(action, r"(?m)^    default: \$\{\{ github.sha \}\}$")
        script = textwrap.dedent(action.split("      run: |\n", 1)[1])
        for bundled in (False, True):
            for mode in ("basic", "agent"):
                for status in (0, 7):
                    with self.subTest(bundled=bundled, mode=mode, status=status), tempfile.TemporaryDirectory() as directory:
                        root = Path(directory)
                        archive, digest = self.build(root)
                        installed = root / "installed"
                        if not bundled:
                            installer.install(archive, digest, installed)
                        outputs, summary = root / "outputs", root / "summary"
                        result = subprocess.run(["bash", "-c", script], env={
                            **os.environ, "ACTION_ROOT": str(ROOT), "INSTALLATION": str(installed),
                            "BUNDLE": str(archive) if bundled else "", "BUNDLE_SHA256": digest,
                            "APPLICATION": str(root / "candidate"), "CANDIDATE_SHA": "a" * 40,
                            "ORG_RULES_MODE": mode, "APPROVED_RULES_URL": "", "TEST_EXIT": str(status),
                            "RUNNER_TEMP": str(root), "ORG_RULES_JOB_ROOT": str(root),
                            "GITHUB_OUTPUT": str(outputs), "GITHUB_STEP_SUMMARY": str(summary),
                        }, capture_output=True, text=True, timeout=15)
                        self.assertEqual(result.returncode, status, result.stderr)
                        reports = Path(outputs.read_text().strip().removeprefix("reports="))
                        self.assertEqual(json.loads((reports / "organization-rules-ci.json").read_text())["ciMode"], mode)
                        self.assertEqual(summary.read_text(), "report generated\n")
                        self.assertTrue((reports / "organization-rules-ci.md").is_file())

    def test_composite_action_stops_on_bundle_checksum_failure(self):
        script = textwrap.dedent((ROOT / "action.yml").read_text().split("      run: |\n", 1)[1])
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive, _ = self.build(root)
            outputs = root / "outputs"
            result = subprocess.run(["bash", "-c", script], env={
                **os.environ, "ACTION_ROOT": str(ROOT), "INSTALLATION": str(root / "installed"),
                "BUNDLE": str(archive), "BUNDLE_SHA256": "0" * 64, "RUNNER_TEMP": str(root),
                "GITHUB_OUTPUT": str(outputs),
            }, capture_output=True, text=True, timeout=15)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("checksum", result.stderr)
            self.assertFalse(outputs.exists())


if __name__ == "__main__":
    unittest.main()
