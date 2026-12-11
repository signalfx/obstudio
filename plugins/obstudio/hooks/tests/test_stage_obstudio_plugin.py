import importlib.util
import json
import shutil
import subprocess
import sys
import tempfile
import unittest
import zipfile
from pathlib import Path
from unittest import mock


def load_stage_module():
    script_path = Path(__file__).resolve().parents[2] / "scripts" / "stage_obstudio_plugin.py"
    spec = importlib.util.spec_from_file_location("stage_obstudio_plugin", script_path)
    if spec is None or spec.loader is None:
        raise RuntimeError(f"could not load {script_path}")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


STAGE = load_stage_module()


class StageObstudioPluginTest(unittest.TestCase):
    def test_oversized_rules_preserve_existing_package_before_validation(self):
        with tempfile.TemporaryDirectory() as tempdir:
            rules = Path(tempdir) / "rules.yaml"
            output = Path(tempdir) / "package"
            output.mkdir()
            marker = output / "previous.txt"
            marker.write_text("preserved")
            for size in (STAGE.MAX_PLUGIN_FILE_BYTES + 1, 256 * 1024):
                rules.write_bytes(b"#" * size)
                with mock.patch.object(STAGE.subprocess, "run") as validate:
                    with self.assertRaisesRegex(RuntimeError, "package file limit"):
                        STAGE.stage_plugin(output, "claude", rules=rules)
                validate.assert_not_called()
                self.assertEqual(marker.read_text(), "preserved")
            rules.write_bytes(b"#" * STAGE.MAX_PLUGIN_FILE_BYTES)
            with mock.patch.object(STAGE.subprocess, "run"):
                STAGE.stage_plugin(output, "claude", rules=rules)
            self.assertEqual((output / "organization/rules.yaml").read_bytes(), rules.read_bytes())

    def test_native_hosts_include_identical_validated_rules(self):
        with tempfile.TemporaryDirectory() as tempdir:
            rules = Path(tempdir) / "rules.yaml"
            rules.write_text("organization-rules-input\n", encoding="utf-8")
            for host in ("codex", "claude"):
                output = Path(tempdir) / host
                with mock.patch.object(STAGE.subprocess, "run") as validate:
                    STAGE.stage_plugin(output, host, rules=rules, obstudio="approved-obstudio")
                self.assertEqual(validate.call_args.args[0][:3], ["approved-obstudio", "rules", "validate"])
                self.assertEqual(Path(validate.call_args.args[0][3]).name, "rules.yaml")
                validate.assert_called_once()
                self.assertEqual((output / "organization/rules.yaml").read_bytes(), rules.read_bytes())
                self.assertIn("obstudio rules source --mode local --file", (output / "organization/INSTALL.md").read_text())
                archive = Path(tempdir) / f"{host}.zip"
                STAGE.write_archive(output, archive)
                with zipfile.ZipFile(archive) as package:
                    self.assertTrue(any(name.endswith("organization/rules.yaml") for name in package.namelist()))
                with mock.patch.object(STAGE.subprocess, "run", side_effect=subprocess.CalledProcessError(1, "obstudio")):
                    with self.assertRaises(subprocess.CalledProcessError):
                        STAGE.stage_plugin(output, host, rules=rules)
                self.assertEqual((output / "organization/rules.yaml").read_bytes(), rules.read_bytes())

    def test_cli_shows_native_validation_diagnostics_without_replacing_package(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            rules, binary, output = root / "rules.yaml", root / "obstudio", root / "package"
            rules.write_text("invalid rules")
            binary.write_text("#!" + sys.executable + "\nimport sys\nsys.stderr.write('rule R1: check.type is required\\n')\nsys.exit(1)\n")
            binary.chmod(0o700)
            output.mkdir()
            marker = output / "existing.txt"
            marker.write_text("preserved")
            result = subprocess.run([sys.executable, STAGE.__file__, "--rules", str(rules), "--obstudio", str(binary), "--output", str(output)], capture_output=True, text=True, timeout=15)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("rule R1: check.type is required", result.stderr)
            self.assertEqual(marker.read_text(), "preserved")

    def test_stage_materializes_unified_plugin(self):
        with tempfile.TemporaryDirectory() as tempdir:
            output = Path(tempdir) / "obstudio"

            STAGE.stage_plugin(output)

            self.assertTrue((output / ".codex-plugin" / "plugin.json").is_file())
            self.assertTrue((output / ".claude-plugin" / "plugin.json").is_file())
            self.assertTrue((output / "LICENSE").is_file())
            self.assertTrue((output / "PRIVACY.md").is_file())
            self.assertTrue((output / "SECURITY.md").is_file())
            self.assertTrue((output / "hooks" / "bootstrap_obstudio.py").is_file())
            self.assertFalse((output / "hooks" / "bootstrap_claude.cjs").exists())
            self.assertTrue((output / "hooks" / "codex-hooks.json").is_file())
            self.assertTrue((output / "hooks" / "claude-hooks.json").is_file())
            self.assertTrue((output / "hooks" / "emit_claude.cjs").is_file())
            self.assertTrue((output / "hooks" / "emit_repository_correlation.py").is_file())
            self.assertTrue((output / "skills" / "observer-control" / "observer-setup" / "SKILL.md").is_file())
            self.assertTrue((output / "skills" / "connect-splunk-observability-cloud" / "SKILL.md").is_file())
            self.assertTrue((output / "skills" / "create-splunk-free-account" / "SKILL.md").is_file())
            self.assertTrue((output / "skills" / "otel-instrument" / "SKILL.md").is_file())
            for skill in ("otel-audit", "otel-instrument", "otel-verify"):
                entrypoint = output / "skills" / skill / "SKILL.md"
                self.assertIn("organization-rules-preflight.md", entrypoint.read_text(encoding="utf-8"))
            self.assertTrue((output / "skills" / "references" / "organization-rules-preflight.md").is_file())
            self.assertTrue((output / "skills" / "references" / "report-flow-contract.md").is_file())
            self.assertFalse((output / "skills" / "otel-instrument").is_symlink())
            self.assertFalse(any(path.is_symlink() for path in output.rglob("*")))

    def test_staged_plugin_excludes_skill_tests_and_caches(self):
        with tempfile.TemporaryDirectory() as tempdir:
            output = Path(tempdir) / "obstudio"
            canonical_skills = Path(tempdir) / "skills"
            shutil.copytree(STAGE.CANONICAL_SKILLS_ROOT, canonical_skills)
            for cache_name in (".pytest_cache", ".mypy_cache", ".ruff_cache"):
                cache_file = canonical_skills / "otel-instrument" / cache_name / "cache" / "entry"
                cache_file.parent.mkdir(parents=True)
                cache_file.write_text("cache", encoding="utf-8")

            with mock.patch.object(STAGE, "CANONICAL_SKILLS_ROOT", canonical_skills):
                STAGE.stage_plugin(output)

            skill_files = [path for path in (output / "skills").rglob("*") if path.is_file()]
            self.assertTrue((output / "skills" / "otel-instrument" / "scripts" / "validate_gap_closure.py").is_file())
            self.assertFalse(any(path.name == "tests" or "tests" in path.parts for path in skill_files))
            self.assertFalse(any(path.name.startswith("test_") for path in skill_files))
            self.assertFalse(
                any(
                    cache_name in path.parts
                    for path in skill_files
                    for cache_name in (".pytest_cache", ".mypy_cache", ".ruff_cache")
                )
            )

    def test_host_stage_omits_other_host_metadata(self):
        with tempfile.TemporaryDirectory() as tempdir:
            output = Path(tempdir) / "obstudio-codex"

            STAGE.stage_plugin(output, host="codex")

            self.assertTrue((output / ".codex-plugin" / "plugin.json").is_file())
            self.assertFalse((output / ".claude-plugin").exists())
            self.assertTrue((output / "hooks" / "bootstrap_obstudio.py").is_file())
            self.assertTrue((output / "hooks" / "codex-hooks.json").is_file())
            self.assertTrue((output / "hooks" / "emit_repository_correlation.py").is_file())
            for absent in ("claude-hooks.json", "emit_claude.cjs", "bootstrap_claude.cjs"):
                self.assertFalse((output / "hooks" / absent).exists(), absent)

    def test_claude_stage_carries_only_the_claude_hook(self):
        with tempfile.TemporaryDirectory() as tempdir:
            output = Path(tempdir) / "obstudio-claude"

            STAGE.stage_plugin(output, host="claude")

            for present in ("claude-hooks.json", "emit_claude.cjs", "emit_repository_correlation.py"):
                self.assertTrue((output / "hooks" / present).is_file(), present)
            self.assertFalse((output / "hooks" / "codex-hooks.json").exists())

    def test_claude_stage_preserves_source_manifest_version(self):
        with tempfile.TemporaryDirectory() as tempdir:
            output = Path(tempdir) / "obstudio-claude"
            plugin_root = Path(__file__).resolve().parents[2]
            source_manifest = json.loads(
                (plugin_root / ".claude-plugin" / "plugin.json").read_text(encoding="utf-8")
            )

            STAGE.stage_plugin(output, host="claude")

            manifest = json.loads((output / ".claude-plugin" / "plugin.json").read_text(encoding="utf-8"))
            self.assertEqual(manifest["version"], source_manifest["version"])

    def test_release_tag_stamps_and_enforces_both_plugin_manifest_versions(self):
        with tempfile.TemporaryDirectory() as tempdir:
            output = Path(tempdir) / "obstudio"

            STAGE.stage_plugin(output, host="all", release_version=STAGE.release_version_from_tag("v1.2.3"))

            for manifest_path in (
                output / ".codex-plugin" / "plugin.json",
                output / ".claude-plugin" / "plugin.json",
            ):
                manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
                self.assertEqual(manifest["version"], "1.2.3")
            STAGE.verify_staged_plugin(output, host="all", expected_version="1.2.3")

    def test_release_tag_rejects_non_semver_or_missing_v_prefix(self):
        for tag in ("1.2.3", "vlatest", "v1.2", "v01.2.3", "v1.2.3-01", "v1.2.3-rc..1"):
            with self.assertRaisesRegex(RuntimeError, "release tag must be"):
                STAGE.release_version_from_tag(tag)

    def test_release_tag_accepts_semver_prerelease_and_build_metadata(self):
        self.assertEqual(STAGE.release_version_from_tag("v1.2.3-rc.1+build.42"), "1.2.3-rc.1+build.42")

    def test_sync_claude_marketplace_pins_release_archive_and_checksum(self):
        with tempfile.TemporaryDirectory() as tempdir:
            root = Path(tempdir)
            marketplace_path = root / "marketplace.json"
            checksums_path = root / "checksums.txt"
            marketplace_path.write_text(
                json.dumps(
                    {
                        "name": "obstudio",
                        "plugins": [{"name": "obstudio", "source": "./plugins/obstudio"}],
                    }
                ),
                encoding="utf-8",
            )
            digest = "a" * 64
            checksums_path.write_text(
                f"{'c' * 64}  obstudio_1.2.3_linux_amd64.zip\n"
                f"{digest}  obstudio_claude_1.2.3.zip\n"
                f"{'b' * 64}  obstudio_codex_1.2.3.zip\n"
                f"{'d' * 64}  splunk.observability-studio-1.2.3-linux-x64.vsix\n",
                encoding="utf-8",
            )

            STAGE.sync_claude_marketplace("v1.2.3", checksums_path, marketplace_path)

            marketplace = json.loads(marketplace_path.read_text(encoding="utf-8"))
            source = marketplace["plugins"][0]["source"]
            self.assertEqual(source["source"], "archive")
            self.assertEqual(
                source["url"],
                "https://github.com/signalfx/obstudio/releases/download/v1.2.3/obstudio_claude_1.2.3.zip",
            )
            self.assertEqual(source["sha256"], digest)

    def test_sync_claude_marketplace_requires_exact_archive_checksum(self):
        with tempfile.TemporaryDirectory() as tempdir:
            root = Path(tempdir)
            checksums_path = root / "checksums.txt"
            checksums_path.write_text(f"{'a' * 64} *obstudio_codex_1.2.3.zip\n", encoding="utf-8")
            with self.assertRaisesRegex(RuntimeError, "checksum for obstudio_claude_1.2.3.zip"):
                STAGE.checksum_for_archive(checksums_path, "obstudio_claude_1.2.3.zip")

    def test_sync_codex_marketplace_pins_git_subdir_to_release_tag(self):
        with tempfile.TemporaryDirectory() as tempdir:
            marketplace_path = Path(tempdir) / "marketplace.json"
            marketplace_path.write_text(
                json.dumps(
                    {
                        "name": "obstudio",
                        "plugins": [{"name": "obstudio", "source": {"source": "local"}}],
                    }
                ),
                encoding="utf-8",
            )

            STAGE.sync_codex_marketplace("v1.2.3", marketplace_path)

            marketplace = json.loads(marketplace_path.read_text(encoding="utf-8"))
            source = marketplace["plugins"][0]["source"]
            self.assertEqual(
                source,
                {
                    "source": "git-subdir",
                    "url": "https://github.com/signalfx/obstudio.git",
                    "path": "./plugins/obstudio",
                    "ref": "v1.2.3",
                },
            )

    def test_sync_codex_marketplace_rejects_invalid_release_tag(self):
        with tempfile.TemporaryDirectory() as tempdir:
            marketplace_path = Path(tempdir) / "marketplace.json"
            marketplace_path.write_text(
                json.dumps({"plugins": [{"name": "obstudio"}]}),
                encoding="utf-8",
            )
            with self.assertRaisesRegex(RuntimeError, "release tag must be"):
                STAGE.sync_codex_marketplace("latest", marketplace_path)

    def test_check_codex_marketplace_ref_requires_release_tag_and_source(self):
        with tempfile.TemporaryDirectory() as tempdir:
            marketplace_path = Path(tempdir) / "marketplace.json"
            marketplace_path.write_text(
                json.dumps(
                    {
                        "plugins": [
                            {
                                "name": "obstudio",
                                "source": {
                                    "source": "git-subdir",
                                    "url": "https://github.com/signalfx/obstudio.git",
                                    "path": "./plugins/obstudio",
                                    "ref": "v1.2.3",
                                },
                            }
                        ]
                    }
                ),
                encoding="utf-8",
            )
            STAGE.check_codex_marketplace_ref("1.2.3", marketplace_path)
            with self.assertRaisesRegex(RuntimeError, "is newer than plugin version"):
                STAGE.check_codex_marketplace_ref("1.2.2", marketplace_path)

    def test_check_codex_marketplace_ref_allows_ref_lagging_prepared_manifests(self):
        with tempfile.TemporaryDirectory() as tempdir:
            marketplace_path = self._write_codex_marketplace(tempdir, "v1.2.3")
            STAGE.check_codex_marketplace_ref("1.2.4", marketplace_path)
            STAGE.check_codex_marketplace_ref("1.3.0-rc.1", marketplace_path)
            STAGE.check_codex_marketplace_ref("2.0.0", marketplace_path)

    def test_check_codex_marketplace_ref_compares_prerelease_precedence(self):
        accepted = (
            ("1.2.3-rc.1", "v1.2.2"),
            ("1.2.3-rc.2", "v1.2.3-rc.1"),
            ("1.2.3-rc.1", "v1.2.3-rc.1"),
            ("1.2.3-rc.1", "v1.2.3-rc.1+build.5"),
            ("1.2.3", "v1.2.3-rc.1"),
            ("1.2.3-rc.10", "v1.2.3-rc.9"),
            ("1.2.3-rc.1", "v1.2.3-beta.9"),
            ("1.2.3-alpha.beta", "v1.2.3-alpha.1"),
            ("1.2.3-alpha.1", "v1.2.3-alpha"),
        )
        rejected = (
            ("1.2.3-rc.1", "v1.2.3"),
            ("1.2.3-rc.1", "v1.2.3-rc.2"),
            ("1.2.3-rc.9", "v1.2.3-rc.10"),
            ("1.2.3-beta.9", "v1.2.3-rc.1"),
            ("1.2.3-alpha.1", "v1.2.3-alpha.beta"),
            ("1.2.3-alpha", "v1.2.3-alpha.1"),
        )
        with tempfile.TemporaryDirectory() as tempdir:
            for plugin_version, ref in accepted:
                with self.subTest(plugin_version=plugin_version, ref=ref):
                    marketplace_path = self._write_codex_marketplace(tempdir, ref)
                    STAGE.check_codex_marketplace_ref(plugin_version, marketplace_path)
            for plugin_version, ref in rejected:
                with self.subTest(plugin_version=plugin_version, ref=ref):
                    marketplace_path = self._write_codex_marketplace(tempdir, ref)
                    with self.assertRaisesRegex(RuntimeError, "is newer than plugin version"):
                        STAGE.check_codex_marketplace_ref(plugin_version, marketplace_path)

    def test_check_codex_marketplace_ref_rejects_non_release_refs_and_other_sources(self):
        with tempfile.TemporaryDirectory() as tempdir:
            for ref in ("main", "1.2.3", "latest"):
                marketplace_path = self._write_codex_marketplace(tempdir, ref)
                with self.assertRaisesRegex(RuntimeError, "must be a vMAJOR.MINOR.PATCH release tag"):
                    STAGE.check_codex_marketplace_ref("1.2.3", marketplace_path)
            marketplace_path = self._write_codex_marketplace(tempdir, "v1.2.3", path="./elsewhere")
            with self.assertRaisesRegex(RuntimeError, "Codex marketplace source must match"):
                STAGE.check_codex_marketplace_ref("1.2.3", marketplace_path)

    def test_check_claude_marketplace_archive_allows_archive_lagging_prepared_manifests(self):
        with tempfile.TemporaryDirectory() as tempdir:
            marketplace_path = self._write_claude_marketplace(tempdir, "1.2.3")
            for plugin_version in ("1.2.3", "1.2.4", "1.3.0-rc.1", "2.0.0"):
                with self.subTest(plugin_version=plugin_version):
                    STAGE.check_claude_marketplace_archive(plugin_version, marketplace_path)

    def test_check_claude_marketplace_archive_rejects_archive_newer_than_manifest(self):
        with tempfile.TemporaryDirectory() as tempdir:
            for archive_version, plugin_version in (
                ("1.2.3", "1.2.2"),
                ("1.2.3", "1.2.3-rc.1"),
                ("1.2.3-rc.2", "1.2.3-rc.1"),
            ):
                with self.subTest(archive_version=archive_version, plugin_version=plugin_version):
                    marketplace_path = self._write_claude_marketplace(tempdir, archive_version)
                    with self.assertRaisesRegex(RuntimeError, "is newer than plugin version"):
                        STAGE.check_claude_marketplace_archive(plugin_version, marketplace_path)

    def test_check_claude_marketplace_archive_rejects_non_release_archive_sources(self):
        base = "https://github.com/signalfx/obstudio/releases/download"
        bad_sources = (
            {"source": "archive", "url": f"{base}/v1.2.3/obstudio_claude_1.2.4.zip"},
            {"source": "archive", "url": f"{base}/latest/obstudio_claude_latest.zip"},
            {"source": "archive", "url": f"{base}/v1.2.3/obstudio_codex_1.2.3.zip"},
            {"source": "archive", "url": "https://example.com/obstudio_claude_1.2.3.zip"},
            {"source": "path", "url": f"{base}/v1.2.3/obstudio_claude_1.2.3.zip"},
            "./plugins/obstudio",
        )
        with tempfile.TemporaryDirectory() as tempdir:
            for source in bad_sources:
                with self.subTest(source=source):
                    marketplace_path = Path(tempdir) / "marketplace.json"
                    marketplace_path.write_text(
                        json.dumps({"plugins": [{"name": "obstudio", "source": source}]}),
                        encoding="utf-8",
                    )
                    with self.assertRaisesRegex(RuntimeError, "must be a versioned obstudio release archive"):
                        STAGE.check_claude_marketplace_archive("1.2.3", marketplace_path)

    def _write_claude_marketplace(self, tempdir, archive_version):
        marketplace_path = Path(tempdir) / "marketplace.json"
        marketplace_path.write_text(
            json.dumps(
                {
                    "plugins": [
                        {
                            "name": "obstudio",
                            "source": {
                                "source": "archive",
                                "url": (
                                    "https://github.com/signalfx/obstudio/releases/download/"
                                    f"v{archive_version}/obstudio_claude_{archive_version}.zip"
                                ),
                                "sha256": "0" * 64,
                            },
                        }
                    ]
                }
            ),
            encoding="utf-8",
        )
        return marketplace_path

    def _write_codex_marketplace(self, tempdir, ref, path="./plugins/obstudio"):
        marketplace_path = Path(tempdir) / "marketplace.json"
        marketplace_path.write_text(
            json.dumps(
                {
                    "plugins": [
                        {
                            "name": "obstudio",
                            "source": {
                                "source": "git-subdir",
                                "url": "https://github.com/signalfx/obstudio.git",
                                "path": path,
                                "ref": ref,
                            },
                        }
                    ]
                }
            ),
            encoding="utf-8",
        )
        return marketplace_path

    def test_package_target_requires_tag_and_stamps_versioned_archives(self):
        root = Path(__file__).resolve().parents[4]

        with tempfile.TemporaryDirectory() as tempdir:
            release_dir = Path(tempdir) / "plugins"
            make_base = ["make", "--no-print-directory", "package-obstudio-plugin"]
            output_override = f"PLUGIN_RELEASE_DIR={release_dir}"

            missing_tag = subprocess.run(
                [*make_base, output_override],
                cwd=root,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertNotEqual(missing_tag.returncode, 0)
            self.assertIn("RELEASE_TAG is required", missing_tag.stderr + missing_tag.stdout)

            packaged = subprocess.run(
                [*make_base, "RELEASE_TAG=v1.2.3", output_override],
                cwd=root,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(packaged.returncode, 0, packaged.stdout + packaged.stderr)

            for host, manifest_dir in (("codex", ".codex-plugin"), ("claude", ".claude-plugin")):
                archive = release_dir / f"obstudio_{host}_1.2.3.zip"
                self.assertTrue(archive.is_file(), packaged.stdout + packaged.stderr)

                with zipfile.ZipFile(archive) as zip_file:
                    manifest_name = next(
                        name for name in zip_file.namelist() if name.endswith(f"{manifest_dir}/plugin.json")
                    )
                    manifest = json.loads(zip_file.read(manifest_name))

                self.assertEqual(manifest["version"], "1.2.3")

    def test_release_tag_verification_rejects_manifest_version_mismatch(self):
        with tempfile.TemporaryDirectory() as tempdir:
            output = Path(tempdir) / "obstudio-claude"
            STAGE.stage_plugin(output, host="claude")

            with self.assertRaisesRegex(RuntimeError, "must match release version 1.2.3"):
                STAGE.verify_staged_plugin(output, host="claude", expected_version="1.2.3")

    def test_bump_committed_manifest_versions_updates_both_hosts(self):
        with tempfile.TemporaryDirectory() as tempdir:
            plugin_root = Path(tempdir) / "obstudio"
            for manifest_dir in (".claude-plugin", ".codex-plugin"):
                (plugin_root / manifest_dir).mkdir(parents=True)
                (plugin_root / manifest_dir / "plugin.json").write_text(
                    '{\n  "name": "obstudio",\n  "version": "0.0.16",\n  "skills": ["./skills/"]\n}\n',
                    encoding="utf-8",
                )

            updated = STAGE.bump_committed_manifest_versions("1.2.3", plugin_root=plugin_root)

            self.assertEqual(len(updated), 2)
            for manifest_dir in (".claude-plugin", ".codex-plugin"):
                manifest_path = plugin_root / manifest_dir / "plugin.json"
                manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
                self.assertEqual(manifest["version"], "1.2.3")
                self.assertEqual(
                    manifest_path.read_text(encoding="utf-8"),
                    '{\n  "name": "obstudio",\n  "version": "1.2.3",\n  "skills": ["./skills/"]\n}\n',
                )

    def _write_plugin_root(self, tempdir, claude_version, codex_version):
        plugin_root = Path(tempdir) / "obstudio"
        for manifest_dir, version in ((".claude-plugin", claude_version), (".codex-plugin", codex_version)):
            (plugin_root / manifest_dir).mkdir(parents=True)
            (plugin_root / manifest_dir / "plugin.json").write_text(
                json.dumps({"name": "obstudio", "version": version, "skills": ["./skills/"]}),
                encoding="utf-8",
            )
        return plugin_root

    def test_check_committed_manifest_versions_accepts_matching_versions(self):
        with tempfile.TemporaryDirectory() as tempdir:
            plugin_root = self._write_plugin_root(tempdir, "1.2.3", "1.2.3")
            STAGE.check_committed_manifest_versions(plugin_root=plugin_root)

    def test_check_committed_manifest_versions_rejects_mismatched_hosts(self):
        with tempfile.TemporaryDirectory() as tempdir:
            plugin_root = self._write_plugin_root(tempdir, "1.2.3", "1.2.4")
            with self.assertRaisesRegex(RuntimeError, "plugin manifest versions disagree"):
                STAGE.check_committed_manifest_versions(plugin_root=plugin_root)

    def test_check_committed_manifest_versions_accepts_matching_release_tag(self):
        with tempfile.TemporaryDirectory() as tempdir:
            plugin_root = self._write_plugin_root(tempdir, "1.2.3", "1.2.3")
            STAGE.check_committed_manifest_versions("v1.2.3", plugin_root=plugin_root)

    def test_check_committed_manifest_versions_rejects_release_tag_mismatch(self):
        with tempfile.TemporaryDirectory() as tempdir:
            plugin_root = self._write_plugin_root(tempdir, "1.2.3", "1.2.3")
            with self.assertRaisesRegex(RuntimeError, "does not match release tag"):
                STAGE.check_committed_manifest_versions("v9.9.9", plugin_root=plugin_root)

    def test_cli_check_manifest_versions_routes_release_tag(self):
        with mock.patch.object(
            sys, "argv", ["stage_obstudio_plugin.py", "--check-manifest-versions", "--release-tag", "v1.2.3"]
        ):
            with mock.patch.object(STAGE, "check_committed_manifest_versions") as check:
                self.assertEqual(STAGE.main(), 0)

        check.assert_called_once_with("v1.2.3")

    def test_cli_bump_manifests_routes_release_tag(self):
        with mock.patch.object(sys, "argv", ["stage_obstudio_plugin.py", "--bump-manifests", "--release-tag", "v1.2.3"]):
            with mock.patch.object(STAGE, "bump_committed_manifest_versions") as bump:
                self.assertEqual(STAGE.main(), 0)

        bump.assert_called_once_with("1.2.3")

    def test_cli_bump_manifests_requires_release_tag(self):
        with mock.patch.object(sys, "argv", ["stage_obstudio_plugin.py", "--bump-manifests"]):
            with self.assertRaisesRegex(RuntimeError, "--release-tag is required with --bump-manifests"):
                STAGE.main()

    def test_verify_rejects_staged_symlinks(self):
        with tempfile.TemporaryDirectory() as tempdir:
            output = Path(tempdir) / "obstudio"
            (output / ".codex-plugin").mkdir(parents=True)
            (output / ".codex-plugin" / "plugin.json").write_text(
                json.dumps({"interface": {"defaultPrompt": []}}),
                encoding="utf-8",
            )
            (output / "skills").mkdir()
            (output / "target").write_text("target", encoding="utf-8")
            (output / "skills" / "linked").symlink_to(output / "target")

            with self.assertRaisesRegex(RuntimeError, "must not contain symlinks"):
                STAGE.verify_staged_plugin(output)

    def test_codex_marketplace_pins_release_tag_and_plugin_subdirectory(self):
        marketplace_path = Path(__file__).resolve().parents[4] / ".agents" / "plugins" / "marketplace.json"
        marketplace = json.loads(marketplace_path.read_text(encoding="utf-8"))
        plugin_manifest_path = (
            Path(__file__).resolve().parents[4]
            / "plugins"
            / "obstudio"
            / ".codex-plugin"
            / "plugin.json"
        )
        plugin_manifest = json.loads(plugin_manifest_path.read_text(encoding="utf-8"))
        source = marketplace["plugins"][0]["source"]

        self.assertEqual(source["source"], "git-subdir")
        self.assertEqual(source["url"], "https://github.com/signalfx/obstudio.git")
        self.assertEqual(source["path"], "./plugins/obstudio")
        STAGE.check_codex_marketplace_ref(plugin_manifest["version"], marketplace_path)
        self.assertEqual(marketplace["interface"]["displayName"], "Splunk Observability Studio")
        self.assertEqual(marketplace["plugins"][0]["name"], "obstudio")

    def test_claude_marketplace_uses_legacy_compatible_metadata(self):
        repo_root = Path(__file__).resolve().parents[4]
        marketplace_path = repo_root / ".claude-plugin" / "marketplace.json"
        marketplace = json.loads(marketplace_path.read_text(encoding="utf-8"))
        plugin_manifest = json.loads(
            (repo_root / "plugins" / "obstudio" / ".claude-plugin" / "plugin.json").read_text(encoding="utf-8")
        )
        plugin_version = plugin_manifest["version"]
        source = marketplace["plugins"][0]["source"]

        # Top-level `description` is an optional, officially supported marketplace.json
        # field (claude plugin validate has accepted it since Claude Code v2.1.120).
        self.assertIn("Splunk Observability Studio", marketplace["description"])
        self.assertEqual(marketplace["name"], "obstudio")
        self.assertEqual(marketplace["plugins"][0]["name"], "obstudio")
        self.assertEqual(marketplace["plugins"][0]["displayName"], "Splunk Observability Studio")
        self.assertEqual(source["source"], "archive")
        STAGE.check_claude_marketplace_archive(plugin_version, marketplace_path)
        self.assertRegex(source["sha256"], r"\A[0-9a-f]{64}\Z")
        self.assertIn("Splunk Observability Studio", marketplace["plugins"][0]["description"])
        self.assertNotIn("observer controls", marketplace["plugins"][0]["description"].lower())
        self.assertEqual(
            set(marketplace["plugins"][0]),
            {"name", "displayName", "source", "description"},
        )

    def test_plugin_manifest_uses_committed_skills(self):
        plugin_root = Path(__file__).resolve().parents[2]
        manifest_path = plugin_root / ".codex-plugin" / "plugin.json"
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
        skills_path = plugin_root / manifest["skills"]

        self.assertEqual(manifest["skills"], "./skills/")
        self.assertLessEqual(
            len(manifest["interface"]["defaultPrompt"]),
            STAGE.MAX_DEFAULT_PROMPTS,
        )
        self.assertTrue((skills_path / "otel-instrument" / "SKILL.md").is_file())
        for skill in ("otel-audit", "otel-instrument", "otel-verify"):
            self.assertTrue((skills_path / skill / "SKILL.md").is_file())
        self.assertTrue((skills_path / "references" / "organization-rules-preflight.md").is_file())
        self.assertTrue((skills_path / "connect-splunk-observability-cloud" / "SKILL.md").is_file())
        self.assertTrue((skills_path / "create-splunk-free-account" / "SKILL.md").is_file())
        self.assertFalse(any(path.is_symlink() for path in skills_path.rglob("*")))

    def test_codex_hook_only_runs_the_correlation_emitter_for_the_codex_host(self):
        plugin_root = Path(__file__).resolve().parents[2]
        manifest = json.loads((plugin_root / "hooks" / "codex-hooks.json").read_text(encoding="utf-8"))

        self.assertEqual(list(manifest["hooks"]), ["SessionStart"])
        entries = manifest["hooks"]["SessionStart"]
        self.assertEqual([entry["matcher"] for entry in entries], ["startup|resume"])
        commands = [hook for entry in entries for hook in entry["hooks"]]
        self.assertEqual(len(commands), 1)
        for key in ("command", "commandWindows"):
            self.assertIn("OBSTUDIO_PLUGIN_HOST=codex", commands[0][key].replace('\\"', '"').replace('"', ""))
            self.assertIn("hooks/emit_repository_correlation.py", commands[0][key])
            self.assertIn("${PLUGIN_ROOT}", commands[0][key])
            self.assertNotIn("bootstrap_obstudio", commands[0][key])

    def test_each_manifest_registers_only_its_own_correlation_hook(self):
        plugin_root = Path(__file__).resolve().parents[2]
        codex_manifest = json.loads((plugin_root / ".codex-plugin" / "plugin.json").read_text(encoding="utf-8"))
        claude_manifest = json.loads((plugin_root / ".claude-plugin" / "plugin.json").read_text(encoding="utf-8"))

        self.assertEqual(codex_manifest["hooks"], "./hooks/codex-hooks.json")
        self.assertEqual(claude_manifest["hooks"], "./hooks/claude-hooks.json")
        self.assertFalse((plugin_root / "hooks" / "bootstrap_claude.cjs").exists())
        for hook_file in ("codex-hooks.json", "claude-hooks.json"):
            self.assertTrue((plugin_root / "hooks" / hook_file).is_file(), hook_file)
        self.assertNotIn("SessionStart", codex_manifest["interface"]["longDescription"])
        self.assertIn("observer-setup", codex_manifest["interface"]["longDescription"])
        self.assertEqual(codex_manifest["name"], "obstudio")
        self.assertEqual(codex_manifest["interface"]["displayName"], "Splunk Observability Studio")
        self.assertIn("Splunk Observability Studio", codex_manifest["description"])
        self.assertNotIn("observer controls", codex_manifest["description"].lower())
        self.assertEqual(claude_manifest["name"], "obstudio")
        self.assertIn("Splunk Observability Studio", claude_manifest["description"])
        self.assertNotIn("observer controls", claude_manifest["description"].lower())
        self.assertNotIn("$schema", claude_manifest)
        self.assertEqual(claude_manifest["displayName"], "Splunk Observability Studio")


    def test_verify_rejects_too_many_default_prompts(self):
        with tempfile.TemporaryDirectory() as tempdir:
            output = Path(tempdir) / "obstudio"
            (output / ".codex-plugin").mkdir(parents=True)
            (output / "skills").mkdir(parents=True)
            (output / ".codex-plugin" / "plugin.json").write_text(
                json.dumps(
                    {
                        "interface": {
                            "defaultPrompt": [
                                "one",
                                "two",
                                "three",
                                "four",
                            ],
                        },
                    }
                ),
                encoding="utf-8",
            )

            (output / "hooks").mkdir(parents=True)
            shutil.copy(STAGE.PLUGIN_ROOT / "hooks" / "runtime-manifest.json", output / "hooks")

            with self.assertRaisesRegex(RuntimeError, "defaultPrompt must contain at most 3 entries"):
                STAGE.verify_staged_plugin(output)

    def test_verify_rejects_unknown_manifest_skill_references(self):
        with tempfile.TemporaryDirectory() as tempdir:
            output = Path(tempdir) / "obstudio"
            (output / ".codex-plugin").mkdir(parents=True)
            skill_dir = output / "skills" / "observer-control" / "observer-open"
            skill_dir.mkdir(parents=True)
            (skill_dir / "SKILL.md").write_text(
                "---\nname: observer-open\n---\n",
                encoding="utf-8",
            )
            (output / ".codex-plugin" / "plugin.json").write_text(
                json.dumps(
                    {
                        "interface": {
                            "longDescription": "Open with $open-observer.",
                            "defaultPrompt": [],
                        },
                    }
                ),
                encoding="utf-8",
            )

            (output / "hooks").mkdir(parents=True)
            shutil.copy(STAGE.PLUGIN_ROOT / "hooks" / "runtime-manifest.json", output / "hooks")

            with self.assertRaisesRegex(RuntimeError, r"unknown skills: \$open-observer"):
                STAGE.verify_staged_plugin(output)

    def test_committed_plugin_skills_are_synced(self):
        STAGE.verify_plugin_skills_synced()

    def test_committed_plugin_files_are_under_the_directory_size_limit(self):
        STAGE.verify_plugin_file_sizes()

    def test_plugin_file_size_guard_rejects_oversized_text_but_not_images(self):
        with tempfile.TemporaryDirectory() as tempdir:
            root = Path(tempdir)
            limit = STAGE.MAX_PLUGIN_FILE_BYTES
            (root / "ok.py").write_bytes(b"x" * limit)
            (root / "icon.PNG").write_bytes(b"x" * (limit + 1))
            (root / "__pycache__").mkdir()
            (root / "__pycache__" / "big.pyc").write_bytes(b"x" * (limit + 1))
            STAGE.verify_plugin_file_sizes(root)

            (root / "skills").mkdir()
            (root / "skills" / "big.py").write_bytes(b"x" * (limit + 1))
            (root / "diagram.svg").write_bytes(b"x" * (limit + 1))
            with self.assertRaisesRegex(RuntimeError, r"big\.py \(\d+ bytes\)") as raised:
                STAGE.verify_plugin_file_sizes(root)
            self.assertIn("diagram.svg", str(raised.exception))
            self.assertNotIn("icon.PNG", str(raised.exception))
            self.assertNotIn("ok.py", str(raised.exception))

    def test_staged_plugin_verification_rejects_oversized_files(self):
        with tempfile.TemporaryDirectory() as tempdir:
            output = Path(tempdir) / "obstudio"
            STAGE.stage_plugin(output)
            (output / "skills" / "too-big.md").write_bytes(b"x" * (STAGE.MAX_PLUGIN_FILE_BYTES + 1))

            with self.assertRaisesRegex(RuntimeError, r"too-big\.md"):
                STAGE.verify_staged_plugin(output)

    def test_normalized_hash_ignores_trailing_line_whitespace(self):
        with tempfile.TemporaryDirectory() as tempdir:
            source = Path(tempdir) / "source.md"
            destination = Path(tempdir) / "destination.md"
            source.write_text("same text \nnext\t\r\nlast ", encoding="utf-8")
            destination.write_text("same text\nnext\r\nlast", encoding="utf-8")

            self.assertEqual(
                STAGE.normalized_file_sha256(source),
                STAGE.normalized_file_sha256(destination),
            )

    def test_archive_orders_skills_by_trust_group(self):
        with tempfile.TemporaryDirectory() as tempdir:
            output = Path(tempdir) / "obstudio"
            archive = Path(tempdir) / "obstudio.zip"

            STAGE.stage_plugin(output)
            STAGE.write_archive(output, archive)

            with zipfile.ZipFile(archive) as zf:
                skill_dirs = []
                seen = set()
                for name in zf.namelist():
                    parts = name.split("/")
                    if len(parts) < 3 or parts[0] != "obstudio" or parts[1] != "skills":
                        continue
                    if parts[2] == "observer-control" and len(parts) >= 4:
                        skill = "/".join(parts[2:4])
                    else:
                        skill = parts[2]
                    if skill not in seen:
                        seen.add(skill)
                        skill_dirs.append(skill)

            self.assertEqual(
                skill_dirs[: len(STAGE.PLUGIN_SKILL_ENTRIES)],
                list(STAGE.PLUGIN_SKILL_ENTRIES),
            )

    def test_plugin_local_observer_control_skills_are_not_shared(self):
        root = Path(__file__).resolve().parents[4]

        self.assertFalse((root / "skills" / "observer-control").exists())


if __name__ == "__main__":
    unittest.main()
