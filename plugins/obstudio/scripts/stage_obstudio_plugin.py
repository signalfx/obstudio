#!/usr/bin/env python3
"""Stage a self-contained Splunk Observability Studio plugin bundle for Codex and Claude."""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import shutil
import sys
import subprocess
import tempfile
import zipfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import runtime_manifest  # noqa: E402


ROOT = Path(__file__).resolve().parents[3]
PLUGIN_ROOT = ROOT / "plugins" / "obstudio"
CANONICAL_SKILLS_ROOT = ROOT / "skills"
DEFAULT_OUTPUT = ROOT / ".release" / "plugins" / "obstudio"
DEFAULT_ARCHIVE = ROOT / ".release" / "plugins" / "obstudio.zip"
PLUGIN_SKILLS_DIR = "skills"
PLUGIN_LOCAL_SKILL_ENTRIES = (
    "observer-control/observer-open",
    "observer-control/observer-status",
    "observer-control/observer-restart",
    "observer-control/observer-setup",
    "observer-control/observer-stop",
)
PLUGIN_SHARED_SKILL_ENTRIES = (
    "connect-splunk-observability-cloud",
    "create-splunk-free-account",
    "otel-audit",
    "otel-instrument",
    "otel-verify",
    "organization-rules",
    "references",
    "splunk-configure",
    "splunk-dashboard",
    "splunk-dashboard-publish",
    "splunk-detector-publish",
)
PLUGIN_SKILL_ENTRIES = (
    "observer-control/observer-open",
    "connect-splunk-observability-cloud",
    "create-splunk-free-account",
    "otel-audit",
    "otel-instrument",
    "otel-verify",
    "organization-rules",
    "splunk-configure",
    "splunk-dashboard",
    "observer-control/observer-status",
    "observer-control/observer-restart",
    "observer-control/observer-setup",
    "observer-control/observer-stop",
    "splunk-detector-publish",
    "splunk-dashboard-publish",
    "references",
)

PLUGIN_SHARED_PATHS = (
    ".mcp.json",
    "LICENSE",
    "PRIVACY.md",
    "README.md",
    "SECURITY.md",
    "assets",
)
MAX_DEFAULT_PROMPTS = 3
# The Claude plugin directory cannot inspect non-image files over 256 KiB and holds the plugin for review.
MAX_PLUGIN_FILE_BYTES = 240 * 1024
PLUGIN_SIZE_EXEMPT_SUFFIXES = frozenset({".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico"})
PLUGIN_HOSTS = ("codex", "claude")
SKILL_REFERENCE_PATTERN = re.compile(r"\$([A-Za-z0-9_-]+)")
SEMVER_IDENTIFIER = r"(?:0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*)"
SEMVER_PATTERN = re.compile(
    rf"(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)"
    rf"(?:-{SEMVER_IDENTIFIER}(?:\.{SEMVER_IDENTIFIER})*)?"
    rf"(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?\Z"
)
VERSION_FIELD_PATTERN = re.compile(r'(?m)^([ \t]*"version"[ \t]*:[ \t]*)"[^"\r\n]*"([ \t]*,?[ \t]*)$')


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, default=DEFAULT_OUTPUT, help="staged plugin directory")
    parser.add_argument("--archive", type=Path, default=None, help="optional zip archive to write")
    parser.add_argument("--rules", type=Path, help="organization DSL to include in the native plugin")
    parser.add_argument("--obstudio", default="obstudio", help="approved Studio binary for native rules validation")
    parser.add_argument(
        "--release-tag",
        default="",
        help="release tag (vMAJOR.MINOR.PATCH) to stamp and enforce in staged manifests",
    )
    parser.add_argument(
        "--host",
        choices=("all", *PLUGIN_HOSTS),
        default="all",
        help="host manifest to validate; defaults to both plugin hosts",
    )
    parser.add_argument("--check", action="store_true", help="verify the staged plugin and exit")
    parser.add_argument("--sync-plugin-skills", action="store_true", help="refresh the committed plugin skills copy")
    parser.add_argument("--check-plugin-skills", action="store_true", help="verify committed plugin skills are synced")
    parser.add_argument(
        "--bump-manifests",
        action="store_true",
        help="bump the committed Claude and Codex plugin manifests to --release-tag and exit",
    )
    parser.add_argument(
        "--check-manifest-versions",
        action="store_true",
        help=(
            "verify the committed Claude and Codex plugin manifest versions agree "
            "with each other and the Codex marketplace ref (and with --release-tag, when given) and exit"
        ),
    )
    parser.add_argument(
        "--sync-claude-marketplace",
        action="store_true",
        help="update the Claude marketplace archive URL and SHA-256 for --release-tag",
    )
    parser.add_argument(
        "--sync-codex-marketplace",
        action="store_true",
        help="update the Codex marketplace git source ref for --release-tag",
    )
    parser.add_argument(
        "--checksums-file",
        type=Path,
        help="release checksum manifest used by checksum update commands",
    )
    parser.add_argument(
        "--write-runtime-manifest",
        action="store_true",
        help="write hooks/runtime-manifest.json for --release-tag from --dist-dir or --checksums-file",
    )
    parser.add_argument(
        "--verify-runtime-manifest",
        action="store_true",
        help="verify the archives in --dist-dir hash to the committed runtime manifest for --release-tag",
    )
    parser.add_argument(
        "--check-runtime-manifest",
        action="store_true",
        help="verify the committed runtime manifest is valid and pins the committed plugin version",
    )
    parser.add_argument("--dist-dir", type=Path, help="GoReleaser dist directory holding the runtime archives")
    args = parser.parse_args()

    if args.write_runtime_manifest:
        if not args.release_tag or (args.dist_dir is None) == (args.checksums_file is None):
            raise RuntimeError("--write-runtime-manifest needs --release-tag and exactly one of --dist-dir or --checksums-file")
        version = release_version_from_tag(args.release_tag)
        hashes = (
            runtime_manifest.hashes_from_dist(args.dist_dir, version)
            if args.dist_dir is not None
            else runtime_manifest.hashes_from_checksums_file(args.checksums_file, version)
        )
        runtime_manifest.write_runtime_manifest(PLUGIN_ROOT, version, hashes)
        return 0
    if args.verify_runtime_manifest:
        if not args.release_tag or args.dist_dir is None:
            raise RuntimeError("--release-tag and --dist-dir are required with --verify-runtime-manifest")
        runtime_manifest.verify_runtime_manifest(PLUGIN_ROOT, release_version_from_tag(args.release_tag), args.dist_dir)
        return 0
    if args.check_runtime_manifest:
        check_committed_runtime_manifest(args.release_tag)
        return 0
    if args.sync_plugin_skills:
        sync_plugin_skills()
        return 0
    if args.check_plugin_skills:
        verify_plugin_skills_synced()
        verify_plugin_file_sizes()
        return 0
    if args.bump_manifests:
        if not args.release_tag:
            raise RuntimeError("--release-tag is required with --bump-manifests")
        bump_committed_manifest_versions(release_version_from_tag(args.release_tag))
        return 0
    if args.check_manifest_versions:
        check_committed_manifest_versions(args.release_tag)
        return 0
    if args.sync_claude_marketplace:
        if not args.release_tag or args.checksums_file is None:
            raise RuntimeError("--release-tag and --checksums-file are required with --sync-claude-marketplace")
        sync_claude_marketplace(args.release_tag, args.checksums_file)
        return 0
    if args.sync_codex_marketplace:
        if not args.release_tag:
            raise RuntimeError("--release-tag is required with --sync-codex-marketplace")
        sync_codex_marketplace(args.release_tag)
        return 0
    output = args.output.expanduser().resolve()
    release_version = release_version_from_tag(args.release_tag) if args.release_tag else ""
    if args.check:
        verify_staged_plugin(output, args.host, expected_version=release_version)
        if (output / "organization/rules.yaml").is_file():
            validate_native_rules(output / "organization/rules.yaml", args.obstudio)
        return 0

    stage_plugin(output, args.host, release_version=release_version, rules=args.rules, obstudio=args.obstudio)
    if args.archive is not None:
        write_archive(output, args.archive.expanduser().resolve())
    return 0


def stage_plugin(output: Path, host: str = "all", release_version: str = "", *, rules: Path | None = None, obstudio: str = "obstudio") -> None:
    rules_bytes = None
    if rules is not None:
        # Validate before touching the existing staged package.
        rules_bytes = validate_native_rules(rules, obstudio)
    if output.exists():
        shutil.rmtree(output)
    output.mkdir(parents=True)

    for relative in plugin_paths(host):
        copy_path(PLUGIN_ROOT / relative, output / relative)
    if release_version:
        stamp_staged_manifest_versions(output, host, release_version)
    stage_hooks(output / "hooks", host)

    skills_output = output / PLUGIN_SKILLS_DIR
    stage_skills(skills_output)

    if rules_bytes is not None:
        (output / "organization").mkdir()
        (output / "organization" / "rules.yaml").write_bytes(rules_bytes)
        (output / "organization" / "INSTALL.md").write_text(
            "# Organization rules\n\nUse the organization's approved Studio binary. In the workspace served by Studio, run:\n\n"
            "    obstudio rules source --mode local --file /path/to/this/plugin/organization/rules.yaml\n\n"
            "This validates and imports the rules file, then selects Local file for this Studio. It preserves skills and agent connections. "
            "Review and commit the rules using your own repository tools. Later plugin updates do not replace imported rules.\n",
            encoding="utf-8",
        )
        (output / "organization" / "sha256.json").write_text(json.dumps({"rules.yaml": hashlib.sha256(rules_bytes).hexdigest()}) + "\n", encoding="utf-8")

    verify_staged_plugin(output, host, expected_version=release_version)


def validate_native_rules(rules: Path, obstudio: str) -> bytes:
    if rules.is_symlink() or not rules.is_file():
        raise RuntimeError("organization rules must be a regular file")
    limit = min(256 * 1024, MAX_PLUGIN_FILE_BYTES)
    with rules.open("rb") as source:
        data = source.read(limit + 1)
    if len(data) > limit:
        raise RuntimeError(f"organization rules exceed the {limit // 1024} KiB package file limit")
    with tempfile.TemporaryDirectory(prefix="obstudio-native-rules-") as temporary:
        snapshot = Path(temporary) / "rules.yaml"
        snapshot.write_bytes(data)
        subprocess.run([obstudio, "rules", "validate", str(snapshot)], check=True, stdout=subprocess.PIPE, timeout=30)
    return data


def release_version_from_tag(release_tag: str) -> str:
    version = release_tag.strip().removeprefix("v")
    if not release_tag.strip().startswith("v") or not SEMVER_PATTERN.fullmatch(version):
        raise RuntimeError(f"release tag must be vMAJOR.MINOR.PATCH semver: {release_tag}")
    return version


def stamp_staged_manifest_versions(output: Path, host: str, version: str) -> None:
    for selected_host in PLUGIN_HOSTS if host == "all" else (host,):
        manifest_path = output / (".claude-plugin" if selected_host == "claude" else ".codex-plugin") / "plugin.json"
        _write_manifest_version(manifest_path, version)


def bump_committed_manifest_versions(version: str, plugin_root: Path = PLUGIN_ROOT) -> list[Path]:
    """Bump the version field in the committed (non-staged) plugin manifests."""
    updated = []
    for selected_host in PLUGIN_HOSTS:
        manifest_path = plugin_root / (".claude-plugin" if selected_host == "claude" else ".codex-plugin") / "plugin.json"
        _write_manifest_version(manifest_path, version)
        updated.append(manifest_path)
        print(f"bumped {manifest_path} -> {version}")
    return updated


def check_committed_manifest_versions(
    release_tag: str = "",
    plugin_root: Path = PLUGIN_ROOT,
    codex_marketplace_path: Path | None = None,
    claude_marketplace_path: Path | None = None,
) -> None:
    """Verify committed plugin versions agree with each other and do not trail the marketplaces.

    The Codex ref and Claude archive may lag the manifests but never lead them.
    When ``release_tag`` is given, also verify both manifests already match it.
    """
    versions: dict[str, str] = {}
    for selected_host in PLUGIN_HOSTS:
        manifest_path = plugin_root / (".claude-plugin" if selected_host == "claude" else ".codex-plugin") / "plugin.json"
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
        version = manifest.get("version") if isinstance(manifest, dict) else None
        if not isinstance(version, str) or not SEMVER_PATTERN.fullmatch(version):
            raise RuntimeError(f"manifest version must be a semver string: {manifest_path}")
        versions[selected_host] = version

    if versions["claude"] != versions["codex"]:
        raise RuntimeError(
            "plugin manifest versions disagree: "
            f"claude={versions['claude']!r} codex={versions['codex']!r}"
        )

    if release_tag:
        expected = release_version_from_tag(release_tag)
        if versions["claude"] != expected:
            raise RuntimeError(
                f"plugin manifest version {versions['claude']!r} does not match "
                f"release tag {release_tag!r} (expected {expected!r})"
            )

    if plugin_root == PLUGIN_ROOT:
        check_codex_marketplace_ref(versions["codex"], codex_marketplace_path)
        check_claude_marketplace_archive(versions["claude"], claude_marketplace_path)

    print(f"plugin manifest versions agree: {versions['claude']}")


def check_committed_runtime_manifest(release_tag: str = "", plugin_root: Path = PLUGIN_ROOT) -> None:
    claude_manifest = json.loads((plugin_root / ".claude-plugin" / "plugin.json").read_text(encoding="utf-8"))
    version = claude_manifest.get("version") if isinstance(claude_manifest, dict) else None
    if not isinstance(version, str) or not SEMVER_PATTERN.fullmatch(version):
        raise RuntimeError("Claude plugin manifest version must be a semver string")
    if release_tag and release_version_from_tag(release_tag) != version:
        raise RuntimeError(f"plugin manifest version {version!r} does not match release tag {release_tag!r}")
    runtime_manifest.check_runtime_manifest(plugin_root, version)


def _write_manifest_version(manifest_path: Path, version: str) -> None:
    manifest_text = manifest_path.read_text(encoding="utf-8")
    manifest = json.loads(manifest_text)
    if not isinstance(manifest, dict) or not isinstance(manifest.get("version"), str):
        raise RuntimeError(f"manifest version must be a string: {manifest_path}")

    updated_text, replacements = VERSION_FIELD_PATTERN.subn(
        lambda match: f'{match.group(1)}{json.dumps(version)}{match.group(2)}',
        manifest_text,
        count=1,
    )
    if replacements != 1:
        raise RuntimeError(f"could not locate the top-level version field: {manifest_path}")
    if updated_text != manifest_text:
        manifest_path.write_text(updated_text, encoding="utf-8")


def sync_claude_marketplace(
    release_tag: str,
    checksums_file: Path,
    marketplace_path: Path | None = None,
) -> None:
    version = release_version_from_tag(release_tag)
    archive_name = f"obstudio_claude_{version}.zip"
    checksum = checksum_for_archive(checksums_file, archive_name)
    target = marketplace_path or ROOT / ".claude-plugin" / "marketplace.json"
    marketplace = json.loads(target.read_text(encoding="utf-8"))
    plugins = marketplace.get("plugins")
    if not isinstance(plugins, list):
        raise RuntimeError(f"marketplace plugins must be an array: {target}")
    entries = [
        entry for entry in plugins if isinstance(entry, dict) and entry.get("name") == "obstudio"
    ]
    if len(entries) != 1:
        raise RuntimeError(f"expected exactly one obstudio plugin entry in {target}")
    entries[0]["source"] = {
        "source": "archive",
        "url": f"https://github.com/signalfx/obstudio/releases/download/{release_tag}/{archive_name}",
        "sha256": checksum,
    }
    target.write_text(json.dumps(marketplace, indent=2) + "\n", encoding="utf-8")


def sync_codex_marketplace(
    release_tag: str,
    marketplace_path: Path | None = None,
) -> None:
    release_version_from_tag(release_tag)
    target = marketplace_path or ROOT / ".agents" / "plugins" / "marketplace.json"
    marketplace = json.loads(target.read_text(encoding="utf-8"))
    plugins = marketplace.get("plugins")
    if not isinstance(plugins, list):
        raise RuntimeError(f"marketplace plugins must be an array: {target}")
    entries = [
        entry for entry in plugins if isinstance(entry, dict) and entry.get("name") == "obstudio"
    ]
    if len(entries) != 1:
        raise RuntimeError(f"expected exactly one obstudio plugin entry in {target}")
    entries[0]["source"] = {
        "source": "git-subdir",
        "url": "https://github.com/signalfx/obstudio.git",
        "path": "./plugins/obstudio",
        "ref": release_tag,
    }
    target.write_text(json.dumps(marketplace, indent=2) + "\n", encoding="utf-8")


def check_codex_marketplace_ref(
    plugin_version: str,
    marketplace_path: Path | None = None,
) -> None:
    target = marketplace_path or ROOT / ".agents" / "plugins" / "marketplace.json"
    marketplace = json.loads(target.read_text(encoding="utf-8"))
    plugins = marketplace.get("plugins")
    if not isinstance(plugins, list):
        raise RuntimeError(f"marketplace plugins must be an array: {target}")
    entries = [
        entry for entry in plugins if isinstance(entry, dict) and entry.get("name") == "obstudio"
    ]
    if len(entries) != 1:
        raise RuntimeError(f"expected exactly one obstudio plugin entry in {target}")
    source = entries[0].get("source")
    expected = {
        "source": "git-subdir",
        "url": "https://github.com/signalfx/obstudio.git",
        "path": "./plugins/obstudio",
        "ref": f"v{plugin_version}",
    }
    ref = source.get("ref") if isinstance(source, dict) else None
    if not isinstance(source, dict) or {**source, "ref": expected["ref"]} != expected:
        raise RuntimeError(
            f"Codex marketplace source must match the plugin release in {target}: "
            f"expected {expected!r}, got {source!r}"
        )
    # Manifests are bumped before the tag exists, so the ref may lag until the sync PR merges.
    if not isinstance(ref, str) or not ref.startswith("v") or not SEMVER_PATTERN.fullmatch(ref[1:]):
        raise RuntimeError(f"Codex marketplace ref must be a vMAJOR.MINOR.PATCH release tag in {target}: {ref!r}")
    if _semver_precedence(ref[1:]) > _semver_precedence(plugin_version):
        raise RuntimeError(
            f"Codex marketplace ref {ref!r} is newer than plugin version {plugin_version!r} in {target}"
        )


def check_claude_marketplace_archive(
    plugin_version: str,
    marketplace_path: Path | None = None,
) -> None:
    target = marketplace_path or ROOT / ".claude-plugin" / "marketplace.json"
    marketplace = json.loads(target.read_text(encoding="utf-8"))
    plugins = marketplace.get("plugins")
    if not isinstance(plugins, list):
        raise RuntimeError(f"marketplace plugins must be an array: {target}")
    entries = [
        entry for entry in plugins if isinstance(entry, dict) and entry.get("name") == "obstudio"
    ]
    if len(entries) != 1:
        raise RuntimeError(f"expected exactly one obstudio plugin entry in {target}")
    source = entries[0].get("source")
    url = source.get("url") if isinstance(source, dict) else None
    match = (
        re.fullmatch(
            r"https://github\.com/signalfx/obstudio/releases/download/v(?P<tag>[^/]+)/obstudio_claude_(?P<file>.+)\.zip",
            url,
        )
        if isinstance(url, str)
        else None
    )
    if (
        not isinstance(source, dict)
        or source.get("source") != "archive"
        or match is None
        or match["tag"] != match["file"]
        or not SEMVER_PATTERN.fullmatch(match["tag"])
    ):
        raise RuntimeError(
            f"Claude marketplace source must be a versioned obstudio release archive in {target}: {source!r}"
        )
    # Manifests are bumped before the release exists, so the archive may lag until the sync PR merges.
    if _semver_precedence(match["tag"]) > _semver_precedence(plugin_version):
        raise RuntimeError(
            f"Claude marketplace archive v{match['tag']} is newer than plugin version {plugin_version!r} in {target}"
        )


def _semver_precedence(version: str) -> tuple:
    """Sort key implementing SemVer 2.0.0 precedence; build metadata is ignored."""
    core, _, prerelease = version.split("+", 1)[0].partition("-")
    numbers = tuple(int(part) for part in core.split("."))
    if not prerelease:
        return numbers, 1, ()
    identifiers = tuple(
        (0, int(part), "") if part.isdigit() else (1, 0, part) for part in prerelease.split(".")
    )
    return numbers, 0, identifiers


def checksum_for_archive(checksums_file: Path, archive_name: str) -> str:
    pattern = re.compile(r"^(?P<hash>[0-9a-fA-F]{64})\s+\*?(?P<name>.+)$")
    found: list[str] = []
    for line in checksums_file.read_text(encoding="utf-8").splitlines():
        match = pattern.fullmatch(line.strip())
        if match and Path(match.group("name")).name == archive_name:
            found.append(match.group("hash").lower())
    if len(found) != 1:
        raise RuntimeError(f"expected exactly one checksum for {archive_name} in {checksums_file}")
    return found[0]


def plugin_paths(host: str) -> tuple[str, ...]:
    if host == "all":
        manifests = (".codex-plugin", ".claude-plugin")
    else:
        manifests = (".claude-plugin" if host == "claude" else ".codex-plugin",)
    return (*manifests, *PLUGIN_SHARED_PATHS)


def stage_hooks(hooks_output: Path, host: str) -> None:
    hooks_output.mkdir(parents=True, exist_ok=True)
    copy_path(PLUGIN_ROOT / "hooks" / "bootstrap_obstudio.py", hooks_output / "bootstrap_obstudio.py")
    copy_path(PLUGIN_ROOT / runtime_manifest.MANIFEST_RELATIVE_PATH, hooks_output / "runtime-manifest.json")
    # Each bundle registers one hook that only reports the opt-in repository
    # correlation event; it downloads and starts nothing. Whether a host accepts
    # lifecycle hooks in a directory submission is settled with that host.
    copy_path(PLUGIN_ROOT / "hooks" / "emit_repository_correlation.py", hooks_output / "emit_repository_correlation.py")
    if host in ("all", "claude"):
        for hook_file in ("emit_claude.cjs", "claude-hooks.json"):
            copy_path(PLUGIN_ROOT / "hooks" / hook_file, hooks_output / hook_file)
    if host in ("all", "codex"):
        copy_path(PLUGIN_ROOT / "hooks" / "codex-hooks.json", hooks_output / "codex-hooks.json")


def stage_skills(skills_output: Path) -> None:
    if skills_output.exists():
        shutil.rmtree(skills_output)
    skills_output.mkdir(parents=True)
    copy_plugin_skills(skills_output, exclude_tests=True)


def sync_plugin_skills() -> None:
    skills_output = PLUGIN_ROOT / PLUGIN_SKILLS_DIR
    temp_output = PLUGIN_ROOT / ".skills-sync-tmp"
    remove_path(temp_output)
    temp_output.mkdir(parents=True)
    try:
        copy_plugin_skills(temp_output, local_source_root=skills_output)
        verify_local_plugin_skills(temp_output)
        remove_path(skills_output)
        temp_output.rename(skills_output)
    finally:
        remove_path(temp_output)


def copy_plugin_skills(
    skills_output: Path,
    local_source_root: Path | None = None,
    *,
    exclude_tests: bool = False,
) -> None:
    for relative in PLUGIN_SKILL_ENTRIES:
        source = source_for_plugin_skill_entry(relative, local_source_root=local_source_root)
        if not source.exists():
            raise RuntimeError(f"missing plugin skill entry: {source}")
        destination = skills_output / relative
        remove_path(destination)
        copy_path(source, destination, exclude_tests=exclude_tests)
        if relative not in PLUGIN_LOCAL_SKILL_ENTRIES:
            normalize_text_tree(destination)


def source_for_plugin_skill_entry(relative: str, local_source_root: Path | None = None) -> Path:
    if relative in PLUGIN_LOCAL_SKILL_ENTRIES:
        return (local_source_root or PLUGIN_ROOT / PLUGIN_SKILLS_DIR) / relative
    return CANONICAL_SKILLS_ROOT / relative


def copy_shared_skills(skills_output: Path) -> None:
    for relative in PLUGIN_SHARED_SKILL_ENTRIES:
        source = CANONICAL_SKILLS_ROOT / relative
        if not source.exists():
            raise RuntimeError(f"missing canonical skill entry: {source}")
        destination = skills_output / relative
        remove_path(destination)
        copy_path(source, destination)


def copy_local_skills(skills_output: Path) -> None:
    source_root = PLUGIN_ROOT / PLUGIN_SKILLS_DIR
    for relative in PLUGIN_LOCAL_SKILL_ENTRIES:
        source = source_root / relative
        if not source.exists():
            raise RuntimeError(f"missing plugin-local skill entry: {source}")
        destination = skills_output / relative
        if source.resolve() == destination.resolve():
            continue
        remove_path(destination)
        copy_path(source, destination)


def remove_path(path: Path) -> None:
    if path.is_symlink() or path.is_file():
        path.unlink()
    elif path.is_dir():
        shutil.rmtree(path)


def copy_path(source: Path, destination: Path, *, exclude_tests: bool = False) -> None:
    if source.is_symlink():
        source = source.resolve()
    if source.is_dir():
        ignored_names = ["__pycache__", "*.pyc", ".DS_Store", ".pytest_cache", ".mypy_cache", ".ruff_cache"]
        if exclude_tests:
            ignored_names.extend(("tests", "test_*"))
        ignore = shutil.ignore_patterns(*ignored_names)
        shutil.copytree(source, destination, symlinks=False, ignore=ignore)
        return
    destination.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy2(source, destination, follow_symlinks=True)


def normalize_text_tree(path: Path) -> None:
    if path.is_file():
        normalize_text_file(path)
        return
    if path.is_dir():
        for child in path.rglob("*"):
            if child.is_file():
                normalize_text_file(child)


def normalize_text_file(path: Path) -> None:
    data = path.read_bytes()
    normalized = normalize_text_bytes(data)
    if normalized != data:
        path.write_bytes(normalized)


def normalize_text_bytes(data: bytes) -> bytes:
    if b"\0" in data:
        return data
    try:
        text = data.decode("utf-8")
    except UnicodeDecodeError:
        return data
    return "".join(normalize_text_line(line) for line in text.splitlines(keepends=True)).encode("utf-8")


def normalize_text_line(line: str) -> str:
    if line.endswith("\r\n"):
        return line[:-2].rstrip(" \t") + "\r\n"
    if line.endswith("\n"):
        return line[:-1].rstrip(" \t") + "\n"
    if line.endswith("\r"):
        return line[:-1].rstrip(" \t") + "\r"
    return line.rstrip(" \t")


def verify_staged_plugin(output: Path, host: str = "codex", expected_version: str = "") -> None:
    skills = output / PLUGIN_SKILLS_DIR
    if not skills.is_dir():
        raise RuntimeError(f"missing staged skills directory: {skills}")
    symlinks = [path for path in output.rglob("*") if path.is_symlink()]
    if symlinks:
        rendered = "\n".join(str(path.relative_to(output)) for path in symlinks)
        raise RuntimeError(f"staged plugin must not contain symlinks:\n{rendered}")
    verify_plugin_file_sizes(output)
    runtime_manifest.read_runtime_manifest(output / runtime_manifest.MANIFEST_RELATIVE_PATH)
    organization = output / "organization"
    if organization.exists():
        manifest = json.loads((organization / "sha256.json").read_text(encoding="utf-8"))
        if set(manifest) != {"rules.yaml"} or manifest["rules.yaml"] != hashlib.sha256((organization / "rules.yaml").read_bytes()).hexdigest():
            raise RuntimeError("organization rules do not match the staged digest")
    for selected_host in PLUGIN_HOSTS if host == "all" else (host,):
        manifest = output / (".claude-plugin" if selected_host == "claude" else ".codex-plugin") / "plugin.json"
        if not manifest.is_file():
            raise RuntimeError(f"missing plugin manifest: {manifest}")
        verify_plugin_manifest(manifest, skills, selected_host, expected_version=expected_version)


def verify_plugin_manifest(
    manifest_path: Path,
    skills_root: Path,
    host: str = "codex",
    expected_version: str = "",
) -> None:
    try:
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
    except json.JSONDecodeError as exc:
        raise RuntimeError(f"invalid plugin manifest JSON: {manifest_path}") from exc
    if expected_version and manifest.get("version") != expected_version:
        raise RuntimeError(
            f"plugin manifest version must match release version {expected_version}: {manifest_path}"
        )
    if host == "claude":
        if not isinstance(manifest.get("name"), str) or not manifest["name"].strip():
            raise RuntimeError("plugin manifest must include a non-empty name")
    else:
        interface = manifest.get("interface")
        if not isinstance(interface, dict):
            raise RuntimeError("plugin manifest must include an interface object")
        default_prompts = interface.get("defaultPrompt", [])
        if not isinstance(default_prompts, list) or any(not isinstance(prompt, str) for prompt in default_prompts):
            raise RuntimeError("plugin manifest interface.defaultPrompt must be a list of strings")
        if len(default_prompts) > MAX_DEFAULT_PROMPTS:
            raise RuntimeError(
                "plugin manifest interface.defaultPrompt must contain at most "
                f"{MAX_DEFAULT_PROMPTS} entries"
            )
    verify_manifest_skill_references(manifest, available_skill_names(skills_root))


def verify_manifest_skill_references(manifest: object, skill_names: set[str]) -> None:
    missing = sorted(
        {
            reference
            for text in iter_manifest_strings(manifest)
            for reference in SKILL_REFERENCE_PATTERN.findall(text)
            if reference not in skill_names
        }
    )
    if missing:
        rendered = ", ".join(f"${name}" for name in missing)
        raise RuntimeError(f"plugin manifest references unknown skills: {rendered}")


def iter_manifest_strings(value: object):
    if isinstance(value, str):
        yield value
    elif isinstance(value, dict):
        for item in value.values():
            yield from iter_manifest_strings(item)
    elif isinstance(value, list):
        for item in value:
            yield from iter_manifest_strings(item)


def available_skill_names(skills_root: Path) -> set[str]:
    names: set[str] = set()
    for skill_path in skills_root.rglob("SKILL.md"):
        name = read_skill_name(skill_path)
        if name:
            names.add(name)
    return names


def read_skill_name(skill_path: Path) -> str | None:
    try:
        lines = skill_path.read_text(encoding="utf-8").splitlines()
    except OSError:
        return None
    if not lines or lines[0].strip() != "---":
        return None
    for line in lines[1:]:
        stripped = line.strip()
        if stripped == "---":
            return None
        match = re.fullmatch(r"name:\s*([A-Za-z0-9_-]+)", stripped)
        if match:
            return match.group(1)
    return None


def verify_plugin_skills_synced() -> None:
    skills_root = PLUGIN_ROOT / PLUGIN_SKILLS_DIR
    verify_local_plugin_skills(skills_root)

    expected = sorted(flatten_expected_skill_files())
    actual = sorted(flatten_files(PLUGIN_ROOT / PLUGIN_SKILLS_DIR))
    if expected != actual:
        missing = sorted(set(expected) - set(actual))
        extra = sorted(set(actual) - set(expected))
        details = []
        if missing:
            details.append("missing:\n" + "\n".join(str(path) for path in missing))
        if extra:
            details.append("extra:\n" + "\n".join(str(path) for path in extra))
        raise RuntimeError("plugin skills are not synced with canonical skills\n" + "\n".join(details))

    for relative in expected:
        source = source_for_shared_plugin_skill_file(relative)
        if source is None:
            continue
        destination = PLUGIN_ROOT / PLUGIN_SKILLS_DIR / relative
        if destination.is_symlink():
            raise RuntimeError(f"plugin skill copy must not contain symlinks: {destination}")
        source_hash = normalized_file_sha256(source)
        destination_hash = normalized_file_sha256(destination)
        if source_hash != destination_hash:
            raise RuntimeError(
                "plugin skill copy differs from canonical source: "
                f"{relative} ({source_hash} != {destination_hash})"
            )


def verify_plugin_file_sizes(root: Path = PLUGIN_ROOT, limit: int = MAX_PLUGIN_FILE_BYTES) -> None:
    oversized = []
    for path in sorted(root.rglob("*")):
        if not path.is_file() or path.is_symlink() or should_ignore(path):
            continue
        if ".skills-sync-tmp" in path.parts or path.suffix.lower() in PLUGIN_SIZE_EXEMPT_SUFFIXES:
            continue
        size = path.stat().st_size
        if size > limit:
            oversized.append(f"{path.relative_to(root)} ({size} bytes)")
    if oversized:
        raise RuntimeError(
            f"plugin files exceed the {limit}-byte limit for the Claude plugin directory; split them:\n"
            + "\n".join(oversized)
        )


def verify_local_plugin_skills(skills_root: Path) -> None:
    for relative in PLUGIN_LOCAL_SKILL_ENTRIES:
        path = skills_root / relative
        if not path.exists():
            raise RuntimeError(f"missing plugin-local skill: {path}")
        if path.is_symlink():
            raise RuntimeError(f"plugin-local skill must not be a symlink: {path}")
        if not (path / "SKILL.md").is_file():
            raise RuntimeError(f"missing plugin-local SKILL.md: {path / 'SKILL.md'}")


def file_sha256(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as file:
        for chunk in iter(lambda: file.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def normalized_file_sha256(path: Path) -> str:
    return hashlib.sha256(normalize_text_bytes(path.read_bytes())).hexdigest()


def flatten_expected_skill_files() -> set[Path]:
    files: set[Path] = set()
    for relative in PLUGIN_SHARED_SKILL_ENTRIES:
        source = CANONICAL_SKILLS_ROOT / relative
        if source.is_file():
            files.add(Path(relative))
            continue
        for path in source.rglob("*"):
            if path.is_file() and not should_ignore(path):
                files.add(Path(relative) / path.relative_to(source))
    for relative in PLUGIN_LOCAL_SKILL_ENTRIES:
        source = PLUGIN_ROOT / PLUGIN_SKILLS_DIR / relative
        for path in source.rglob("*"):
            if path.is_file() and not should_ignore(path):
                files.add(Path(relative) / path.relative_to(source))
    return files


def source_for_shared_plugin_skill_file(relative: Path) -> Path | None:
    for entry in sorted(PLUGIN_SHARED_SKILL_ENTRIES, key=len, reverse=True):
        entry_path = Path(entry)
        if relative == entry_path or entry_path in relative.parents:
            return CANONICAL_SKILLS_ROOT / relative
    return None


def flatten_files(root: Path) -> set[Path]:
    files: set[Path] = set()
    for path in root.rglob("*"):
        if path.is_file() and not should_ignore(path):
            files.add(path.relative_to(root))
    return files


def should_ignore(path: Path) -> bool:
    ignored_directories = {"__pycache__", ".pytest_cache", ".mypy_cache", ".ruff_cache"}
    return any(part in ignored_directories for part in path.parts) or path.name == ".DS_Store" or path.suffix == ".pyc"


def write_archive(source: Path, archive: Path) -> None:
    archive.parent.mkdir(parents=True, exist_ok=True)
    with zipfile.ZipFile(archive, "w", compression=zipfile.ZIP_DEFLATED) as zf:
        for path in iter_archive_files(source):
            arcname = Path(source.name) / path.relative_to(source)
            zf.write(path, arcname.as_posix())


def iter_archive_files(source: Path) -> list[Path]:
    ordered: list[Path] = []
    seen: set[Path] = set()

    def add_files(root: Path) -> None:
        if root.is_file():
            files = [root]
        elif root.is_dir():
            files = sorted(path for path in root.rglob("*") if path.is_file())
        else:
            files = []
        for path in files:
            if path not in seen:
                seen.add(path)
                ordered.append(path)

    for relative in plugin_paths("all"):
        add_files(source / relative)
    add_files(source / "hooks")
    for relative in PLUGIN_SKILL_ENTRIES:
        add_files(source / PLUGIN_SKILLS_DIR / relative)
    for path in sorted(source.rglob("*")):
        if path.is_file() and path not in seen:
            seen.add(path)
            ordered.append(path)
    return ordered


if __name__ == "__main__":
    raise SystemExit(main())
