import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile
import unittest


ROOT = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("install_bundle", ROOT / "install.py")
installer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(installer)


class PackageTests(unittest.TestCase):
    def build(self, root):
        policy = root / "policy"
        policy.mkdir()
        (policy / "rules.yaml").write_text("rules: []\n")
        (policy / "configuration.json").write_text('{"ciMode":"agent","reviewAgent":"codex"}')
        (policy / "test-inputs.json").write_text("{}")
        (policy / "token").write_text("must not be packaged")
        binary = root / "binary"
        binary.write_text('''#!/usr/bin/env bash
set -eu
if [[ "$2" = ci ]]; then
  jq . "$PROTECTED_ROOT/configuration.json" > "$PROTECTED_ROOT/organization-rules-ci.json"
  printf 'report generated\n' > "$PROTECTED_ROOT/organization-rules-ci.md"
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
            for mode, status in [("basic", 0), ("basic", 7), ("agent", 0), ("agent", 7)]:
                reports = root / (mode + str(status))
                result = subprocess.run(["bash", str(destination / "run-package.sh")], env={
                    **os.environ, "OBSTUDIO_CI_ROOT": str(destination), "CANDIDATE": str(root),
                    "CANDIDATE_SHA": "a" * 40, "ORG_RULES_ARTIFACTS": str(reports),
                    "ORG_RULES_MODE": mode, "TEST_EXIT": str(status), "ORG_RULES_JOB_ROOT": str(root),
                }, capture_output=True, text=True)
                self.assertEqual(result.returncode, status, result.stderr)
                self.assertEqual(json.loads((reports / "organization-rules-ci.json").read_text())["ciMode"], mode)
                self.assertTrue((reports / "organization-rules-ci.md").is_file())
            self.assertEqual(json.loads((destination / "policy/configuration.json").read_text())["ciMode"], "agent")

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
                **os.environ, "OBSTUDIO_CI_ROOT": str(destination), "CANDIDATE": str(root),
                "CANDIDATE_SHA": "a" * 40, "ORG_RULES_ARTIFACTS": str(reports),
                "ORG_RULES_MODE": "unknown",
            }, capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("Mode must be basic or agent", result.stderr)
            self.assertFalse(reports.exists())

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


if __name__ == "__main__":
    unittest.main()
