#!/usr/bin/env python3
"""Validate, scope, and render the structured OTel report workflow."""

from __future__ import annotations

import argparse
from contextlib import contextmanager
import hashlib
import http.client
import http.server
import importlib.util
import json
import os
import re
import secrets
import stat
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path, PurePath
from typing import Any, Iterator
from urllib.parse import quote, urlsplit
from urllib.request import urlopen

if os.name == "nt":
    import msvcrt
else:
    import fcntl


def _load_sibling(filename: str) -> Any:
    path = Path(__file__).resolve().with_name(filename)
    if not path.is_file():
        print(
            f"OpenTelemetry report helper is missing: {path}. "
            "Install or copy the complete Splunk Observability Studio skill bundle.",
            file=sys.stderr,
        )
        raise SystemExit(1)
    name = f"_{path.stem}_{hashlib.sha256(str(path).encode()).hexdigest()[:16]}"
    module = sys.modules.get(name)
    if module is None:
        spec = importlib.util.spec_from_file_location(name, path)
        module = importlib.util.module_from_spec(spec)
        sys.modules[name] = module
        try:
            spec.loader.exec_module(module)
        except BaseException:
            sys.modules.pop(name, None)
            raise
    return module


# Names from the core and html modules are re-exported so callers keep using one module.
# Patching MODULE.X for a name that lives in core or html does not affect that module's own code.
for _module in (
    _load_sibling("observe_report_core.py"),
    _load_sibling("observe_report_html.py"),
):
    globals().update({k: v for k, v in vars(_module).items() if not k.startswith("_")})
del _module


REPORT_SERVER_SCHEMA_VERSION = 6
REPORT_SERVER_IDLE_TIMEOUT_SECONDS = 8 * 60 * 60
REPORT_SERVER_FILES = {
    "otel.html": "text/html; charset=utf-8",
    "otel-instrumentation.html": "text/html; charset=utf-8",
    "otel-audit.json": "application/json; charset=utf-8",
}


def directory_identity(descriptor: int) -> tuple[int, int]:
    status = os.fstat(descriptor)
    return status.st_dev, status.st_ino


def output_directory_matches(
    boundary: Path,
    relative_parts: tuple[str, ...],
    boundary_identity: tuple[int, int],
    parent_identity: tuple[int, int],
) -> bool:
    flags = (
        os.O_RDONLY
        | getattr(os, "O_DIRECTORY", 0)
        | getattr(os, "O_NOFOLLOW", 0)
    )
    try:
        descriptor = os.open(boundary, flags)
    except OSError:
        return False
    try:
        if directory_identity(descriptor) != boundary_identity:
            return False
        for component in relative_parts:
            next_descriptor = os.open(component, flags, dir_fd=descriptor)
            os.close(descriptor)
            descriptor = next_descriptor
        return directory_identity(descriptor) == parent_identity
    except OSError:
        return False
    finally:
        os.close(descriptor)


def open_output_parent(
    path: Path,
    expected_boundary: tuple[Path, tuple[int, int]] | None = None,
) -> tuple[int, Path, tuple[str, ...], tuple[int, int], tuple[int, int]]:
    path = Path(os.path.abspath(path))
    parent = path.parent
    boundary = parent
    if expected_boundary is not None:
        boundary = expected_boundary[0]
    while expected_boundary is None and not os.path.lexists(boundary):
        next_boundary = boundary.parent
        if next_boundary == boundary:
            fail(f"could not find an existing output boundary for {path}")
        boundary = next_boundary
    relative_parts = parent.relative_to(boundary).parts
    flags = (
        os.O_RDONLY
        | getattr(os, "O_DIRECTORY", 0)
        | getattr(os, "O_NOFOLLOW", 0)
    )
    descriptor = os.open(boundary, flags)
    boundary_identity = directory_identity(descriptor)
    try:
        if expected_boundary is not None and boundary_identity != expected_boundary[1]:
            fail("report directory changed before saving")
        for component in relative_parts:
            try:
                next_descriptor = os.open(component, flags, dir_fd=descriptor)
            except FileNotFoundError:
                try:
                    os.mkdir(component, mode=0o755, dir_fd=descriptor)
                except FileExistsError:
                    pass
                next_descriptor = os.open(component, flags, dir_fd=descriptor)
            os.close(descriptor)
            descriptor = next_descriptor
        return (
            descriptor,
            boundary,
            relative_parts,
            boundary_identity,
            directory_identity(descriptor),
        )
    except BaseException:
        os.close(descriptor)
        raise


def descriptor_atomic_writes_supported() -> bool:
    # CPython does not advertise os.replace in supports_dir_fd on every POSIX
    # platform where its signature happens to accept dir_fd. Use the
    # equivalently atomic POSIX rename operation and gate that exact primitive.
    required_dir_fd = {os.open, os.stat, os.mkdir, os.unlink, os.rename}
    required_follow_symlinks = {os.stat}
    return (
        os.name == "posix"
        and hasattr(os, "O_DIRECTORY")
        and hasattr(os, "O_NOFOLLOW")
        and required_dir_fd.issubset(os.supports_dir_fd)
        and required_follow_symlinks.issubset(os.supports_follow_symlinks)
    )


def path_is_link_or_reparse(status: os.stat_result) -> bool:
    reparse_mask = getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0x400)
    attributes = getattr(status, "st_file_attributes", 0)
    return stat.S_ISLNK(status.st_mode) or bool(attributes & reparse_mask)


def portable_parent_chain(parent: Path) -> list[tuple[Path, tuple[int, int]]]:
    lineage: list[Path] = []
    current = parent
    while True:
        lineage.append(current)
        if current.parent == current:
            break
        current = current.parent
    identities: list[tuple[Path, tuple[int, int]]] = []
    for directory in reversed(lineage):
        if identities and not portable_parent_chain_matches(identities):
            fail(
                "output ancestor changed during portable parent creation; this "
                "platform lacks descriptor-relative filesystem operations"
            )
        if not os.path.lexists(directory):
            try:
                directory.mkdir()
            except FileExistsError:
                pass
            if identities and not portable_parent_chain_matches(identities):
                fail(
                    "output ancestor changed while creating a portable parent; "
                    "this platform lacks descriptor-relative filesystem operations"
                )
        status = os.lstat(directory)
        if path_is_link_or_reparse(status) or not stat.S_ISDIR(status.st_mode):
            fail(
                "portable output parent must contain only real directories, "
                f"not symlinks or reparse points: {directory}"
            )
        identities.append((directory, (status.st_dev, status.st_ino)))
    return identities


def portable_parent_chain_matches(
    identities: list[tuple[Path, tuple[int, int]]],
) -> bool:
    for directory, expected in identities:
        try:
            status = os.lstat(directory)
        except OSError:
            return False
        if (
            path_is_link_or_reparse(status)
            or not stat.S_ISDIR(status.st_mode)
            or (status.st_dev, status.st_ino) != expected
        ):
            return False
    return True


def require_portable_regular_target(path: Path) -> None:
    if not os.path.lexists(path):
        return
    status = os.lstat(path)
    if path_is_link_or_reparse(status) or not stat.S_ISREG(status.st_mode):
        fail(
            "portable output target must be a regular file, not a symlink, "
            f"reparse point, or directory: {path}"
        )


def write_text_portable(path: Path, value: str, expected_boundary: tuple[Path, tuple[int, int]] | None = None) -> None:
    """Atomic fallback for platforms without descriptor-relative APIs.

    Python on Windows cannot bind path operations to a retained directory
    handle. Reparse checks plus before/after directory identity checks detect
    namespace replacement, but cannot eliminate the narrow check/use window
    between validation and a path-based open or replace.
    """

    identities = portable_parent_chain(path.parent)
    if expected_boundary is not None and expected_boundary not in identities:
        fail("report directory changed before saving")
    require_portable_regular_target(path)
    temporary = path.with_name(f".{path.name}.{secrets.token_hex(12)}.tmp")
    descriptor: int | None = None
    try:
        descriptor = os.open(
            temporary,
            os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_BINARY", 0),
            0o600,
        )
        payload = value.encode("utf-8")
        offset = 0
        while offset < len(payload):
            offset += os.write(descriptor, payload[offset:])
        os.fsync(descriptor)
        os.close(descriptor)
        descriptor = None
        if not portable_parent_chain_matches(identities):
            fail(
                "output parent changed before portable atomic replace; this "
                "platform lacks descriptor-relative filesystem operations"
            )
        require_portable_regular_target(path)
        os.replace(temporary, path)
        if not portable_parent_chain_matches(identities):
            fail(
                "output parent changed during portable atomic replace; this "
                "platform lacks descriptor-relative filesystem operations"
            )
    finally:
        if descriptor is not None:
            os.close(descriptor)
        # A failed path-based write may have observed a replaced namespace.
        # Leave the mode-0600 random temporary entry rather than risk unlinking
        # an entry substituted by another process.


def write_text_descriptor(path: Path, value: str, expected_boundary: tuple[Path, tuple[int, int]] | None = None) -> None:
    path = Path(os.path.abspath(path))
    (
        parent_descriptor,
        boundary,
        relative_parts,
        boundary_identity,
        parent_identity,
    ) = open_output_parent(path, expected_boundary) if expected_boundary is not None else open_output_parent(path)
    temporary_name = f".{path.name}.{secrets.token_hex(12)}.tmp"
    descriptor: int | None = None
    try:
        try:
            target_status = os.stat(
                path.name, dir_fd=parent_descriptor, follow_symlinks=False
            )
        except FileNotFoundError:
            target_status = None
        if target_status is not None and not stat.S_ISREG(target_status.st_mode):
            fail(f"output target must be a regular file, not a symlink or directory: {path}")
        descriptor = os.open(
            temporary_name,
            os.O_WRONLY
            | os.O_CREAT
            | os.O_EXCL
            | getattr(os, "O_NOFOLLOW", 0),
            0o600,
            dir_fd=parent_descriptor,
        )
        payload = value.encode("utf-8")
        offset = 0
        while offset < len(payload):
            offset += os.write(descriptor, payload[offset:])
        os.fsync(descriptor)
        os.close(descriptor)
        descriptor = None
        os.rename(
            temporary_name,
            path.name,
            src_dir_fd=parent_descriptor,
            dst_dir_fd=parent_descriptor,
        )
        os.fsync(parent_descriptor)
        if not output_directory_matches(
            boundary,
            relative_parts,
            boundary_identity,
            parent_identity,
        ):
            fail(f"output directory namespace changed during write: {path.parent}")
    finally:
        if descriptor is not None:
            os.close(descriptor)
        # Do not unlink a failed temporary name: even under the retained parent
        # fd, another process could have exchanged that directory entry.
        os.close(parent_descriptor)


def write_text(path: Path, value: str, expected_boundary: tuple[Path, tuple[int, int]] | None = None) -> None:
    path = Path(os.path.abspath(path))
    if not path.name:
        fail(f"output path must name a file: {path}")
    if descriptor_atomic_writes_supported():
        write_text_descriptor(path, value, expected_boundary)
    else:
        write_text_portable(path, value, expected_boundary)


def write_json(path: Path, data: dict[str, Any], expected_boundary: tuple[Path, tuple[int, int]] | None = None) -> None:
    write_text(path, json.dumps(data, indent=2, sort_keys=True) + "\n", expected_boundary)


@contextmanager
def selection_write_lock(
    path: Path,
    expected_boundary: tuple[Path, tuple[int, int]] | None = None,
) -> Iterator[tuple[Path, tuple[int, int]]]:
    path = Path(os.path.abspath(path))
    flags = os.O_RDWR | os.O_CREAT | getattr(os, "O_BINARY", 0) | getattr(os, "O_NOFOLLOW", 0)
    if descriptor_atomic_writes_supported():
        parent, _, _, _, parent_identity = open_output_parent(path, expected_boundary)
        try:
            descriptor = os.open(".otel-selection.lock", flags, 0o600, dir_fd=parent)
        finally:
            os.close(parent)
    else:
        parent_identity = portable_parent_chain(path.parent)[-1][1]
        if expected_boundary is not None:
            status = os.lstat(path.parent)
            if (status.st_dev, status.st_ino) != expected_boundary[1]:
                fail("report directory changed before saving")
        lock_path = path.parent / ".otel-selection.lock"
        require_portable_regular_target(lock_path)
        descriptor = os.open(lock_path, flags, 0o600)
    acquired = False
    try:
        if not stat.S_ISREG(os.fstat(descriptor).st_mode):
            fail("selection lock must be a regular file")
        deadline = time.monotonic() + 10
        while not try_acquire_report_server_lock(descriptor):
            if time.monotonic() >= deadline:
                fail("selection is being saved by another process; retry")
            time.sleep(0.025)
        acquired = True
        yield path.parent, parent_identity
    finally:
        if acquired:
            release_report_server_lock(descriptor)
        else:
            os.close(descriptor)


def save_cli_selection(
    path: Path,
    selection: dict[str, Any],
    report: dict[str, Any],
    audit_path: Path,
) -> dict[str, Any]:
    path = Path(os.path.abspath(path))
    with selection_write_lock(path) as boundary:
        require_current_selection_audit(audit_path, selection["audit_sha256"])
        directory, _ = boundary
        descriptor = open_output_parent(path, boundary)[0] if descriptor_atomic_writes_supported() else None
        try:
            current = json.loads(read_report_file(descriptor, directory, path.name))
        except (FileNotFoundError, UnicodeError, json.JSONDecodeError):
            current = None
        finally:
            if descriptor is not None:
                os.close(descriptor)
        if (
            isinstance(current, dict)
            and current.get("kind") == "otel-selection"
            and current.get("audit_id") == selection["audit_id"]
            and current.get("audit_sha256") == selection["audit_sha256"]
            and "organization_values" in current
        ):
            saved_values = as_object(current["organization_values"], f"{path}.organization_values")
            selection["schema_version"] = ORGANIZATION_SELECTION_SCHEMA_VERSION
            selection["organization_values"] = {
                **saved_values, **selection.get("organization_values", {}),
            }
        normalized = normalize_selection(selection, report)
        write_json(path, normalized, boundary)
        return normalized


def load_flow(
    report: dict[str, Any],
    selection_path: Path | None,
    instrumentation_path: Path | None,
    verify_path: Path | None,
) -> tuple[dict[str, Any], dict[str, Any] | None, dict[str, Any] | None]:
    selection = load_selection(selection_path, report)
    instrumentation = (
        normalize_instrumentation(load_json(instrumentation_path), report, selection)
        if instrumentation_path
        else None
    )
    if verify_path and instrumentation is None:
        fail("--verify-json requires --instrumentation-json")
    verify = (
        normalize_verify(load_json(verify_path), report, selection, instrumentation)
        if verify_path and instrumentation is not None
        else None
    )
    return selection, instrumentation, verify


def cmd_validate(args: argparse.Namespace) -> int:
    report = normalize_audit_report(load_json(args.audit_json))
    print(
        f"PASS: {args.audit_json} ({len(report['findings'])} findings, "
        f"{len(report['verification']['scenarios'])} scenarios)"
    )
    return 0


def load_canonical_audit_for_selection(audit_json: Path) -> dict[str, Any]:
    try:
        return normalize_audit_report(load_json(audit_json))
    except ReportError as exc:
        fail(
            "canonical audit is invalid; the selection cannot be used until "
            f"$otel-audit is rerun or the audit JSON is repaired: {exc}"
        )


def require_current_selection_audit(audit_json: Path, expected_digest: str) -> None:
    if audit_digest(load_canonical_audit_for_selection(audit_json)) != expected_digest:
        fail("Audit changed while preparing the selection; retry against the current audit")


def cmd_select(args: argparse.Namespace) -> int:
    report = load_canonical_audit_for_selection(args.audit_json)
    raw_answers: list[dict[str, str]] = []
    for value in args.decision:
        finding_id, separator, option_id = value.partition("=")
        if not separator or not finding_id.strip() or not option_id.strip():
            fail("--decision must use FINDING_ID=OPTION_ID")
        raw_answers.append(
            {"finding_id": finding_id.strip(), "option_id": option_id.strip()}
        )
    if args.all and args.ids.strip():
        fail("select --all cannot be combined with --ids")
    if args.all:
        raw_ids = select_all_requested_ids(report, raw_answers)
        if not raw_ids:
            fail(
                "select --all found no selectable executable findings. "
                "Answer-only selections authorize no instrumentation code edits."
            )
    else:
        raw_ids = [item.strip() for item in args.ids.split(",") if item.strip()]
    if not raw_ids and not raw_answers:
        fail("select requires --ids, --all, and/or at least one --decision answer")
    ao_selectors = {
        key: value
        for key, value in (
            ("project_name", args.ao_project),
            ("project_id", args.ao_project_id),
            ("agent_stream_name", args.ao_agent_stream),
            ("agent_stream_id", args.ao_agent_stream_id),
        )
        if value is not None
    }
    ao_target = (
        {**ao_selectors, "create_if_missing": not args.ao_reuse_only}
        if ao_selectors or args.ao_reuse_only else None
    )
    organization_values = {}
    for value in args.org_value:
        key, separator, supplied = value.partition("=")
        if not separator or key in organization_values:
            fail("--org-value must use a unique KEY=VALUE for each input")
        organization_values[key] = supplied
    selection = save_cli_selection(
        args.output,
        {
            "schema_version": (
                ORGANIZATION_SELECTION_SCHEMA_VERSION
                if organization_values
                else
                CURRENT_SELECTION_SCHEMA_VERSION
                if ao_target is not None
                else DECISION_SELECTION_SCHEMA_VERSION
                if raw_answers
                else OVERLAY_SCHEMA_VERSION
            ),
            "kind": "otel-selection",
            "audit_id": report["meta"]["audit_id"],
            "audit_sha256": audit_digest(report),
            "requested_ids": raw_ids,
            "decision_answers": raw_answers,
            "approved_by": args.approved_by,
            "approved_at": args.approved_at,
            **({"ao_target": ao_target} if ao_target is not None else {}),
            **({"organization_values": organization_values} if organization_values else {}),
        },
        report,
        args.audit_json,
    )
    approved_ids = selection["approved_ids"]
    added = [finding_id for finding_id in approved_ids if finding_id not in raw_ids]
    print(
        f"wrote {args.output} ({len(approved_ids)} findings in scope"
        + (", selected all eligible executable findings" if args.all else "")
        + (f", auto-included dependencies: {','.join(added)}" if added else "")
        + ")"
    )
    return 0


def cmd_required_inputs(args: argparse.Namespace) -> int:
    report = load_canonical_audit_for_selection(args.audit_json)
    selection = normalize_selection(load_json(args.selection_json), report)
    print(json.dumps(required_input_status(required_input_groups(report), selection), indent=2))
    return 0



SOURCE_SETTING_PATTERN = re.compile(
    r"(?<![A-Za-z0-9_])(?:OTEL_[A-Z][A-Z0-9_]*|otel\.[a-z0-9_]+(?:[.-][a-z0-9_]+)*)(?![A-Za-z0-9_])"
)


def source_settings_inventory(sources: list[Path], report_path: Path | None = None) -> dict[str, Any]:
    """Find source spellings without inferring consumption or semantic coverage."""
    report = None
    report_names: set[str] = set()
    if report_path is not None:
        raw_report = report_path.read_bytes()
        try:
            report_text = raw_report.decode("utf-8")
        except UnicodeError:
            fail(f"report must be UTF-8 text: {report_path}")
        report = {"path": str(report_path.resolve()), "sha256": hashlib.sha256(raw_report).hexdigest()}
        report_names = set(SOURCE_SETTING_PATTERN.findall(report_text))
    paths = []
    for source in sources:
        if not source.exists() and not source.is_symlink():
            fail(f"source path does not exist: {source}")
        if source.is_symlink() or source.is_file():
            paths.append(source)
        elif source.is_dir():
            paths.extend(sorted(source.rglob("*")))
        else:
            fail(f"source must be a file or directory: {source}")
    seen = set()
    files, skipped, names = [], [], {}
    scanned = 0
    for path in paths:
        if path.is_symlink():
            skipped.append({"path": str(path), "reason": "symlink_not_followed"})
            continue
        if not path.is_file():
            continue
        resolved = path.resolve()
        if resolved in seen:
            continue
        seen.add(resolved)
        if report is not None and str(resolved) == report["path"]:
            skipped.append({"path": str(path), "reason": "report_input_excluded"})
            continue
        raw = path.read_bytes()
        try:
            text = raw.decode("utf-8")
        except UnicodeError:
            skipped.append({"path": str(path), "reason": "non_utf8_not_scanned"})
            continue
        scanned += 1
        matches: dict[str, list[int]] = {}
        for line_number, line in enumerate(text.splitlines(), 1):
            for name in set(SOURCE_SETTING_PATTERN.findall(line)):
                matches.setdefault(name, []).append(line_number)
        if not matches:
            continue
        source_id = len(files)
        files.append({"id": source_id, "path": str(resolved), "sha256": hashlib.sha256(raw).hexdigest()})
        for name, lines in matches.items():
            names.setdefault(name, []).append({"source_id": source_id, "lines": lines})
    candidates = []
    for name, locations in sorted(names.items()):
        hint = re.sub(r"[.-]", "_", name).upper()
        spellings = sorted({name, hint} & report_names) if report is not None else None
        candidates.append({"name": name, "normalization_hint": hint, "source_locations": locations,
                           "report_spelling_matches": spellings})
    return {
        "inventory_scope": "lexical_source_setting_candidates",
        "consumption_evaluated": False, "owners_resolved": False,
        "normalization_mapping_verified": False, "dynamic_names_resolved": False,
        "coverage_evaluated": False, "runtime_evaluated": False,
        "complete_configuration_inventory": False,
        "report": report, "report_comparison_performed": report is not None,
        "report_match_mode": "exact_source_spelling_or_unverified_separator_normalization",
        "source_roots": [str(source.absolute()) for source in sources],
        "scanned_text_files": scanned, "matching_sources": files, "skipped_paths": skipped,
        "candidates": candidates,
        "unmentioned_names": [c["name"] for c in candidates if c["report_spelling_matches"] == []],
    }


def cmd_source_settings(args: argparse.Namespace) -> int:
    print(json.dumps(source_settings_inventory(args.source, args.report), indent=2))
    return 0


def cmd_required_controls(args: argparse.Namespace) -> int:
    requested_ids = None
    if args.ids is not None:
        requested_ids = [item.strip() for item in args.ids.split(",") if item.strip()]
    inventory = audit_control_inventory(load_json(args.audit_json), requested_ids, view=args.view)
    print(json.dumps(inventory, indent=2))
    return 0


def cmd_adopt_selection(args: argparse.Namespace) -> int:
    if not args.output.parent.is_dir():
        fail(f"selection output parent is not a directory: {args.output.parent}")

    with selection_write_lock(args.output) as boundary:
        report = load_canonical_audit_for_selection(args.audit_json)
        matches: list[tuple[int, int, str, Path, dict[str, Any]]] = []
        rejected: list[str] = []
        for trust_tier, candidate in selection_candidate_paths(
            args.audit_json,
            args.output,
            args.candidate,
            args.search_dir,
        ):
            if not candidate.is_file():
                continue
            selection, reason = try_load_bound_selection(candidate, report)
            if selection is None:
                if reason and candidate.name.startswith(("otel-selection", "otel-audit")):
                    rejected.append(f"{candidate}: {reason}")
                continue
            try:
                modified = candidate.stat().st_mtime_ns
            except OSError:
                modified = 0
            matches.append(
                (trust_tier, modified, os.path.abspath(candidate), candidate, selection)
            )

        if not matches:
            details = ("\nRejected candidates:\n- " + "\n- ".join(rejected[:10])) if rejected else ""
            fail(
                "no saved audit selection matching the canonical audit was found. "
                "Run select with explicit IDs or use the $otel-instrument command "
                "generated by .observe/otel.html."
                + details
            )

        matches.sort(key=lambda item: (item[0], -item[1], item[2]))
        _trust_tier, _modified, _path_key, source, selection = matches[0]
        selected_all_from_empty = False
        if args.all_if_empty and not selection["approved_ids"]:
            expanded = select_all_selection(
                report,
                selection.get("decision_answers", []),
                selection.get("approved_by"),
                selection.get("approved_at"),
                selection.get("ao_target"),
            )
            selection = {
                **selection,
                "schema_version": max(selection["schema_version"], expanded["schema_version"]),
                "requested_ids": expanded["requested_ids"],
                "approved_ids": expanded["approved_ids"],
            }
            selected_all_from_empty = True
        require_current_selection_audit(args.audit_json, selection["audit_sha256"])
        write_json(args.output, selection, boundary)
    auto_added = [
        finding_id
        for finding_id in selection["approved_ids"]
        if finding_id not in selection["requested_ids"]
    ]
    print(
        f"wrote {args.output} from {source} "
        f"({len(selection['approved_ids'])} findings in scope"
        + (
            ", selected all eligible executable findings"
            if selected_all_from_empty
            else ""
        )
        + (
            f", auto-included dependencies: {','.join(auto_added)}"
            if auto_added
            else ""
        )
        + ")"
    )
    return 0


def infer_source_root(audit_json: Path) -> Path:
    audit_parent = audit_json.resolve().parent
    return audit_parent.parent if audit_parent.name == ".observe" else audit_parent


def cmd_render_html(args: argparse.Namespace) -> int:
    audit_data = load_json(args.audit_json)
    report = normalize_audit_report(audit_data)
    if args.instrumentation_json or args.verify_json:
        fail(
            "audit HTML does not render instrumentation or verification overlays; "
            "use render-instrumentation-html"
        )
    selection = load_selection(args.selection_json, report, audit_data)
    source_root = (args.repo_root or infer_source_root(args.audit_json)).resolve()
    if not source_root.is_dir():
        fail(f"source repository root is not a directory: {source_root}")
    html_text = render_html(
        report,
        selection,
        source_root,
        args.output.resolve().parent,
        include_service_root=not args.omit_service_root,
        selection_is_explicit=args.selection_json is not None or isinstance(audit_data.get("review_selection"), dict),
    )
    write_text(args.output, html_text)
    print(f"wrote {args.output} ({len(report['findings'])} findings)")
    return 0


def audit_finalization_preflight_errors(data: Any) -> list[str]:
    """Return common independent authoring errors in one bounded response."""

    if not isinstance(data, dict):
        return []
    errors: list[str] = []

    row_contracts: tuple[tuple[str, Any, tuple[str, ...]], ...] = (
        (
            "genai_readiness",
            data.get("genai_readiness"),
            (
                "surface",
                "status",
                "evidence",
                "required_signals",
                "owner",
                "acceptance_criteria",
                "impact",
            ),
        ),
        (
            "current_instrumentation.incident_readiness",
            (
                data.get("current_instrumentation", {}).get("incident_readiness")
                if isinstance(data.get("current_instrumentation"), dict)
                else None
            ),
            ("area", "status", "evidence", "required_signals", "impact"),
        ),
    )
    for path, rows, fields in row_contracts:
        if not isinstance(rows, list):
            continue
        for index, row in enumerate(rows):
            if not isinstance(row, dict):
                continue
            for field in fields:
                value = row.get(field)
                try:
                    compact_row_text(value, f"{path}[{index}].{field}")
                except ReportError:
                    errors.append(f"{path}[{index}].{field} must be a string")

    return errors[:50]


def markdown_local_file_link(label: str, path: PurePath) -> str:
    """Return a CommonMark-safe link to one absolute local path."""

    escaped_label = (
        label.replace("\\", "\\\\").replace("[", "\\[").replace("]", "\\]")
    )
    destination = quote(
        path.as_posix(),
        safe="/: ._~!$&'()*+,;=@-",
    )
    return f"[{escaped_label}](<{destination}>)"


def markdown_web_link(label: str, url: str) -> str:
    """Return a CommonMark link to one loopback HTTP report URL."""

    escaped_label = (
        label.replace("\\", "\\\\").replace("[", "\\[").replace("]", "\\]")
    )
    return f"[{escaped_label}]({url})"


def report_server_state_path(report_directory: Path) -> Path:
    identity = hashlib.sha256(
        str(report_directory.resolve()).encode("utf-8")
    ).hexdigest()[:20]
    user_suffix = (
        f"-{os.getuid()}"
        if os.name != "nt" and hasattr(os, "getuid")
        else ""
    )
    state_directory = (
        Path(tempfile.gettempdir()) / f"obstudio-report-servers{user_suffix}"
    )
    state_directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    if os.name != "nt":
        directory_descriptor = os.open(
            state_directory,
            os.O_RDONLY
            | getattr(os, "O_DIRECTORY", 0)
            | getattr(os, "O_NOFOLLOW", 0),
        )
        try:
            directory_status = os.fstat(directory_descriptor)
            if (
                not stat.S_ISDIR(directory_status.st_mode)
                or (
                    hasattr(os, "getuid")
                    and directory_status.st_uid != os.getuid()
                )
            ):
                fail(
                    f"report server state directory is not private: "
                    f"{state_directory}"
                )
            os.fchmod(directory_descriptor, 0o700)
            current_status = os.lstat(state_directory)
            if (
                path_is_link_or_reparse(current_status)
                or (current_status.st_dev, current_status.st_ino)
                != (directory_status.st_dev, directory_status.st_ino)
            ):
                fail(
                    f"report server state directory changed during validation: "
                    f"{state_directory}"
                )
        finally:
            os.close(directory_descriptor)
    else:
        directory_status = os.lstat(state_directory)
        if (
            path_is_link_or_reparse(directory_status)
            or not stat.S_ISDIR(directory_status.st_mode)
        ):
            fail(
                f"report server state directory is not a private directory: "
                f"{state_directory}"
            )
    return state_directory / f"{identity}.json"


def read_report_server_state_file(state_path: Path) -> dict[str, Any] | None:
    """Read private server state without treating an in-progress launch as live."""

    descriptor: int | None = None
    try:
        descriptor = os.open(
            state_path,
            os.O_RDONLY | getattr(os, "O_BINARY", 0) | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0),
        )
        status = os.fstat(descriptor)
        if (
            not stat.S_ISREG(status.st_mode)
            or (os.name != "nt" and status.st_mode & 0o077)
        ):
            return None
        with os.fdopen(descriptor, encoding="utf-8") as state_file:
            descriptor = None
            state = json.load(state_file)
    except (FileNotFoundError, OSError, UnicodeError, json.JSONDecodeError):
        return None
    finally:
        if descriptor is not None:
            os.close(descriptor)
    return state if isinstance(state, dict) else None


def load_report_server_state(
    state_path: Path,
    report_directory: Path,
    expected_token: str | None = None,
) -> dict[str, Any] | None:
    state = read_report_server_state_file(state_path)
    if state is None:
        return None
    try:
        directory_status = report_directory.stat()
    except OSError:
        return None
    if (
        not isinstance(state, dict)
        or state.get("schema_version") != REPORT_SERVER_SCHEMA_VERSION
        or state.get("directory") != str(report_directory.resolve())
        or state.get("directory_device") != directory_status.st_dev
        or state.get("directory_inode") != directory_status.st_ino
        or not isinstance(state.get("pid"), int)
        or state["pid"] <= 0
        or not isinstance(state.get("port"), int)
        or not 1 <= state["port"] <= 65535
        or not isinstance(state.get("token"), str)
        or not state["token"]
        or (expected_token is not None and state["token"] != expected_token)
    ):
        return None
    connection = http.client.HTTPConnection(
        "127.0.0.1",
        state["port"],
        timeout=0.5,
    )
    try:
        connection.request(
            "GET",
            f"/{state['token']}/__obstudio_report_server__",
        )
        response = connection.getresponse()
        healthy = (
            response.status == 200
            and response.read().decode("utf-8") == "ok"
        )
    except (OSError, UnicodeError, http.client.HTTPException):
        return None
    finally:
        connection.close()
    return state if healthy else None


def read_report_file(
    directory_descriptor: int | None,
    report_directory: Path,
    filename: str,
) -> bytes:
    """Read one allowlisted regular file without following a final symlink."""

    flags = os.O_RDONLY | getattr(os, "O_BINARY", 0) | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0)
    descriptor: int | None = None
    source_identity: tuple[int, int] | None = None
    try:
        if directory_descriptor is not None:
            descriptor = os.open(filename, flags, dir_fd=directory_descriptor)
        else:
            source = report_directory / filename
            source_status = os.lstat(source)
            if (
                path_is_link_or_reparse(source_status)
                or not stat.S_ISREG(source_status.st_mode)
            ):
                raise OSError("report is not a regular non-link file")
            source_identity = (source_status.st_dev, source_status.st_ino)
            descriptor = os.open(source, flags)
        status = os.fstat(descriptor)
        if not stat.S_ISREG(status.st_mode):
            raise OSError("report is not a regular file")
        if source_identity is not None and (
            status.st_dev,
            status.st_ino,
        ) != source_identity:
            raise OSError("report changed while it was opened")
        with os.fdopen(descriptor, "rb") as report_file:
            descriptor = None
            return report_file.read()
    finally:
        if descriptor is not None:
            os.close(descriptor)


def report_server_handler(
    report_directory: Path,
    token: str,
    directory_descriptor: int | None,
) -> type[http.server.BaseHTTPRequestHandler]:
    selection_lock = threading.Lock()
    initial_status = os.fstat(directory_descriptor) if directory_descriptor is not None else os.lstat(report_directory)
    if path_is_link_or_reparse(initial_status) or not stat.S_ISDIR(initial_status.st_mode):
        fail("report directory must be a real directory")
    initial_identity = (initial_status.st_dev, initial_status.st_ino)

    class ReportHandler(http.server.BaseHTTPRequestHandler):
        def version_string(self) -> str:
            return "ObstudioReport"

        def do_GET(self) -> None:
            request_path = urlsplit(self.path).path
            parts = request_path.removeprefix("/").split("/")
            if len(parts) != 2 or not secrets.compare_digest(parts[0], token):
                self.send_error(404)
                return
            self.server.last_report_access = time.monotonic()  # type: ignore[attr-defined]
            filename = parts[1]
            if filename == "selection":
                try:
                    report = normalize_audit_report(json.loads(read_report_file(directory_descriptor, report_directory, "otel-audit.json")))
                    try:
                        data = json.loads(read_report_file(directory_descriptor, report_directory, "otel-selection.json"))
                    except FileNotFoundError:
                        selection = None
                    else:
                        selection = normalize_selection(data, report) if data.get("audit_id") == report["meta"]["audit_id"] and data.get("audit_sha256") == audit_digest(report) else None
                    self.send_payload(json.dumps({"selection": selection, "selection_sha256": selection_digest(selection) if selection else None, "audit_sha256": audit_digest(report)}).encode(), "application/json")
                except (OSError, ValueError, TypeError, AttributeError, ReportError):
                    self.send_error(400, "Saved values could not be read; check the local selection")
                return
            if filename == "__obstudio_report_server__":
                self.send_payload(b"ok", "text/plain; charset=utf-8")
                return
            if filename not in REPORT_SERVER_FILES:
                self.send_error(404)
                return
            try:
                payload = read_report_file(
                    directory_descriptor,
                    report_directory,
                    filename,
                )
            except FileNotFoundError:
                self.send_error(404)
                return
            except OSError:
                self.send_error(404)
                return
            self.send_payload(payload, REPORT_SERVER_FILES[filename])

        def do_POST(self) -> None:
            parts = urlsplit(self.path).path.removeprefix("/").split("/")
            origin = f"http://127.0.0.1:{self.server.server_port}"
            if len(parts) != 2 or not secrets.compare_digest(parts[0], token) or parts[1] != "selection":
                self.send_error(404)
                return
            if self.headers.get("Origin") != origin or self.headers.get("Host") != origin.removeprefix("http://"):
                self.send_error(403)
                return
            try:
                size = int(self.headers.get("Content-Length", "0"))
                if not 0 < size <= 256 * 1024 or self.headers.get_content_type() != "application/json":
                    self.send_error(400)
                    return
                request = json.loads(self.rfile.read(size))
                with selection_lock, selection_write_lock(report_directory / "otel-selection.json", (report_directory, initial_identity)):
                    status = os.lstat(report_directory)
                    if path_is_link_or_reparse(status) or (status.st_dev, status.st_ino) != initial_identity:
                        raise ReportError("Report directory changed; regenerate the report")
                    raw = json.loads(read_report_file(directory_descriptor, report_directory, "otel-audit.json"))
                    report = normalize_audit_report(raw)
                    selection = normalize_selection(request["selection"], report)
                    stale_selection = None
                    try:
                        current_bytes = read_report_file(directory_descriptor, report_directory, "otel-selection.json")
                    except FileNotFoundError:
                        current = None
                    else:
                        current_data = json.loads(current_bytes)
                        if not isinstance(current_data, dict) or current_data.get("kind") != "otel-selection" or not isinstance(current_data.get("audit_id"), str) or not isinstance(current_data.get("audit_sha256"), str):
                            raise ReportError("Saved selection is malformed")
                        if current_data.get("audit_id") != report["meta"]["audit_id"] or current_data.get("audit_sha256") != audit_digest(report):
                            stale_selection, current = current_bytes.decode("utf-8"), None
                        else:
                            current = normalize_selection(current_data, report)
                    current_digest = selection_digest(current) if current is not None else None
                    if current_digest != request.get("previous_selection_sha256"):
                        self.send_error(409, "Selection changed; regenerate the report before saving")
                        return
                    if stale_selection is not None:
                        history = report_directory / "history" / ("selection-" + secrets.token_hex(12)) / "otel-selection.json"
                        writer = write_text_descriptor if descriptor_atomic_writes_supported() else write_text_portable
                        writer(history, stale_selection, (report_directory, initial_identity))
                    writer = write_text_descriptor if descriptor_atomic_writes_supported() else write_text_portable
                    writer(report_directory / "otel-selection.json", json.dumps(selection, indent=2) + "\n", (report_directory, initial_identity))
                self.server.last_report_access = time.monotonic()  # type: ignore[attr-defined]
                self.send_payload(json.dumps({"selection_sha256": selection_digest(selection)}).encode(), "application/json")
            except (OSError, ValueError, KeyError, TypeError, ReportError):
                self.send_error(400, "Values could not be saved; check the inputs or regenerate the report")

        def send_payload(self, payload: bytes, content_type: str) -> None:
            self.send_response(200)
            self.send_header("Content-Type", content_type)
            self.send_header("Content-Length", str(len(payload)))
            self.send_header("Cache-Control", "no-store")
            self.send_header("X-Content-Type-Options", "nosniff")
            self.send_header("Referrer-Policy", "no-referrer")
            self.send_header(
                "Content-Security-Policy",
                "default-src 'none'; style-src 'unsafe-inline'; "
                "script-src 'unsafe-inline'; img-src data:; connect-src 'self'; "
                "base-uri 'none'; form-action 'none'",
            )
            self.end_headers()
            self.wfile.write(payload)

        def log_message(self, _format: str, *_args: Any) -> None:
            return

    return ReportHandler


def serve_report_until_idle(
    server: http.server.ThreadingHTTPServer,
    idle_timeout_seconds: float = REPORT_SERVER_IDLE_TIMEOUT_SECONDS,
) -> None:
    """Handle requests until the server has received no valid request for the limit."""

    while (
        time.monotonic() - server.last_report_access  # type: ignore[attr-defined]
        < idle_timeout_seconds
    ):
        server.handle_request()


def cmd_serve_report(args: argparse.Namespace) -> int:
    """Serve only generated human HTML and canonical audit JSON on loopback."""

    if args.directory.is_symlink():
        fail(f"report directory must not be a symlink: {args.directory}")
    report_directory = args.directory.resolve()
    if not report_directory.is_dir():
        fail(f"report directory is not a directory: {report_directory}")
    bootstrap_directory_status = report_directory.stat()
    bootstrap = read_report_server_state_file(args.state_file)
    if (
        bootstrap is None
        or bootstrap.get("schema_version") != REPORT_SERVER_SCHEMA_VERSION
        or bootstrap.get("directory") != str(report_directory)
        or bootstrap.get("directory_device") != bootstrap_directory_status.st_dev
        or bootstrap.get("directory_inode") != bootstrap_directory_status.st_ino
        or not isinstance(bootstrap.get("token"), str)
        or not bootstrap["token"]
    ):
        fail("report server launch state is missing or invalid")
    token = bootstrap["token"]
    directory_descriptor: int | None = None
    if os.name != "nt":
        directory_descriptor = os.open(
            report_directory,
            os.O_RDONLY
            | getattr(os, "O_DIRECTORY", 0)
            | getattr(os, "O_NOFOLLOW", 0),
        )
    directory_status = (
        os.fstat(directory_descriptor)
        if directory_descriptor is not None
        else report_directory.stat()
    )
    if (
        bootstrap["directory_device"] != directory_status.st_dev
        or bootstrap["directory_inode"] != directory_status.st_ino
    ):
        if directory_descriptor is not None:
            os.close(directory_descriptor)
        fail("report directory changed during server launch")
    handler = report_server_handler(report_directory, token, directory_descriptor)
    try:
        with http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler) as server:
            server.daemon_threads = True
            server.timeout = 1
            server.last_report_access = time.monotonic()  # type: ignore[attr-defined]
            live_state = {
                "schema_version": REPORT_SERVER_SCHEMA_VERSION,
                "directory": str(report_directory),
                "directory_device": directory_status.st_dev,
                "directory_inode": directory_status.st_ino,
                "pid": os.getpid(),
                "port": server.server_port,
                "token": token,
            }
            write_json(args.state_file, live_state)
            try:
                args.state_file.chmod(0o600)
            except OSError:
                pass
            try:
                serve_report_until_idle(server)
            except KeyboardInterrupt:
                pass
    finally:
        if directory_descriptor is not None:
            os.close(directory_descriptor)
        cleanup_report_server_state(args.state_file, token)
    return 0


def report_server_url(state: dict[str, Any], filename: str) -> str:
    """Return one allowlisted report URL from validated server state."""

    if filename not in REPORT_SERVER_FILES:
        fail(f"report server does not expose {filename}")
    token = state.get("token")
    if isinstance(token, str) and token:
        return f"http://127.0.0.1:{state['port']}/{token}/{filename}"
    current_url = state.get("url")
    if isinstance(current_url, str) and "/" in current_url:
        return f"{current_url.rsplit('/', 1)[0]}/{filename}"
    fail("report server state does not contain a usable URL")


def try_acquire_report_server_lock(descriptor: int) -> bool:
    """Try to hold the per-directory launch lock until startup completes."""

    try:
        if os.name == "nt":
            if os.fstat(descriptor).st_size == 0:
                os.write(descriptor, b"\0")
            os.lseek(descriptor, 0, os.SEEK_SET)
            msvcrt.locking(descriptor, msvcrt.LK_NBLCK, 1)
        else:
            fcntl.flock(descriptor, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError:
        return False
    return True


def release_report_server_lock(descriptor: int) -> None:
    """Release a launch lock; kernel ownership makes crash recovery automatic."""

    try:
        if os.name == "nt":
            os.lseek(descriptor, 0, os.SEEK_SET)
            msvcrt.locking(descriptor, msvcrt.LK_UNLCK, 1)
        else:
            fcntl.flock(descriptor, fcntl.LOCK_UN)
    finally:
        os.close(descriptor)


def cleanup_report_server_state(state_path: Path, token: str) -> None:
    """Remove owned state only while holding the shared launch lock."""

    lock_descriptor = os.open(
        state_path.with_suffix(".lock"),
        os.O_RDWR
        | os.O_CREAT
        | getattr(os, "O_BINARY", 0)
        | getattr(os, "O_NOFOLLOW", 0),
        0o600,
    )
    if not try_acquire_report_server_lock(lock_descriptor):
        os.close(lock_descriptor)
        return
    try:
        current_state = read_report_server_state_file(state_path)
        if current_state is not None and current_state.get("token") == token:
            try:
                state_path.unlink()
            except FileNotFoundError:
                pass
    finally:
        release_report_server_lock(lock_descriptor)


def start_or_reuse_report_server(
    report_directory: Path,
    report_filename: str = "otel.html",
) -> dict[str, Any]:
    """Return a live loopback URL backed by a detached local report server."""

    if report_directory.is_symlink():
        fail(f"report directory must not be a symlink: {report_directory}")
    report_directory = report_directory.resolve()
    if report_filename not in REPORT_SERVER_FILES:
        fail(f"report server does not expose {report_filename}")
    state_path = report_server_state_path(report_directory)
    state = load_report_server_state(state_path, report_directory)
    if state is not None:
        return {
            "pid": state["pid"],
            "port": state["port"],
            "reused": True,
            "url": report_server_url(state, report_filename),
        }

    lock_path = state_path.with_suffix(".lock")
    lock_descriptor = os.open(
        lock_path,
        os.O_RDWR
        | os.O_CREAT
        | getattr(os, "O_BINARY", 0)
        | getattr(os, "O_NOFOLLOW", 0),
        0o600,
    )
    deadline = time.monotonic() + 5
    while time.monotonic() < deadline:
        if try_acquire_report_server_lock(lock_descriptor):
            break
        state = load_report_server_state(state_path, report_directory)
        if state is not None:
            os.close(lock_descriptor)
            return {
                "pid": state["pid"],
                "port": state["port"],
                "reused": True,
                "url": report_server_url(state, report_filename),
            }
        time.sleep(0.05)
    else:
        os.close(lock_descriptor)
        fail("timed out waiting for the loopback report server launch lock")

    try:
        state = load_report_server_state(state_path, report_directory)
        if state is not None:
            return {
                "pid": state["pid"],
                "port": state["port"],
                "reused": True,
                "url": report_server_url(state, report_filename),
            }

        token = secrets.token_urlsafe(24)
        directory_status = report_directory.stat()
        write_json(
            state_path,
            {
                "schema_version": REPORT_SERVER_SCHEMA_VERSION,
                "directory": str(report_directory),
                "directory_device": directory_status.st_dev,
                "directory_inode": directory_status.st_ino,
                "pid": 0,
                "port": 0,
                "token": token,
            },
        )
        try:
            state_path.chmod(0o600)
        except OSError:
            pass
        command = [
            sys.executable,
            "-I",
            str(Path(__file__).resolve()),
            "serve-report",
            "--directory",
            str(report_directory),
            "--state-file",
            str(state_path),
        ]
        process_options: dict[str, Any] = {
            "stdin": subprocess.DEVNULL,
            "stdout": subprocess.DEVNULL,
            "stderr": subprocess.DEVNULL,
            "close_fds": True,
        }
        if os.name == "nt":
            process_options["creationflags"] = (
                subprocess.CREATE_NEW_PROCESS_GROUP | subprocess.DETACHED_PROCESS
            )
        else:
            process_options["start_new_session"] = True
        process = subprocess.Popen(command, **process_options)
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            state = load_report_server_state(
                state_path,
                report_directory,
                expected_token=token,
            )
            if state is not None:
                return {
                    "pid": state["pid"],
                    "port": state["port"],
                    "reused": False,
                    "url": report_server_url(state, report_filename),
                }
            if process.poll() is not None:
                break
            time.sleep(0.05)
        if process.poll() is None:
            process.terminate()
        fail("could not start the loopback audit report server")
    finally:
        release_report_server_lock(lock_descriptor)


def cmd_finalize_audit(args: argparse.Namespace) -> int:
    """Validate, render, and serve the interactive audit HTML."""

    if args.html.name != "otel.html":
        fail("--html must use the canonical report name otel.html")
    expected_audit = args.html.resolve().parent / "otel-audit.json"
    if args.audit_json.resolve() != expected_audit:
        fail(
            "audit input must be the canonical otel-audit.json beside otel.html"
        )
    raw_report = load_json(args.audit_json)
    preflight_errors = audit_finalization_preflight_errors(raw_report)
    if preflight_errors:
        fail(
            f"audit finalization found {len(preflight_errors)} independent authoring "
            "errors:\n- "
            + "\n- ".join(preflight_errors)
        )
    report = normalize_audit_report(raw_report)
    source_root = (args.repo_root or infer_source_root(args.audit_json)).resolve()
    if not source_root.is_dir():
        fail(f"source repository root is not a directory: {source_root}")
    write_text(
        args.html,
        render_html(
            report,
            load_selection(None, report, audit_data=raw_report),
            source_root,
            args.html.resolve().parent,
            selection_is_explicit=bool(raw_report.get("review_selection")),
        ),
    )
    html_path = args.html.resolve()
    report_server = start_or_reuse_report_server(html_path.parent)
    print(
        json.dumps(
            {
                "result": "PASS",
                "audit_sha256": audit_digest(report),
                "findings": len(report["findings"]),
                "scenarios": len(report["verification"]["scenarios"]),
                "audit": str(args.audit_json.resolve()),
                "html": str(html_path),
                "server": {"requested": True, **report_server},
                "links": {
                    "review_report": markdown_web_link(
                        "otel.html", report_server["url"]
                    ),
                    "machine_report": markdown_local_file_link(
                        "otel-audit.json", args.audit_json.resolve()
                    ),
                },
            },
            sort_keys=True,
            separators=(",", ":"),
        )
    )
    return 0


def cmd_render_instrumentation_html(args: argparse.Namespace) -> int:
    if args.output.name != "otel-instrumentation.html":
        fail("--output must use the canonical report name otel-instrumentation.html")
    expected_audit = args.output.resolve().parent / "otel-audit.json"
    if args.audit_json.resolve() != expected_audit:
        fail(
            "audit input must be the canonical otel-audit.json beside "
            "otel-instrumentation.html"
        )
    report = normalize_audit_report(load_json(args.audit_json))
    selection, instrumentation, verify = load_flow(
        report, args.selection_json, args.instrumentation_json, args.verify_json
    )
    if instrumentation is None:
        fail("render-instrumentation-html requires --instrumentation-json")
    source_root = (args.repo_root or infer_source_root(args.audit_json)).resolve()
    if not source_root.is_dir():
        fail(f"source repository root is not a directory: {source_root}")
    html_text = render_instrumentation_html(
        report,
        selection,
        instrumentation,
        verify,
        source_root,
        args.output.resolve().parent,
    )
    write_text(args.output, html_text)
    html_path = args.output.resolve()
    audit_html_path = html_path.parent / "otel.html"
    if not audit_html_path.exists():
        write_text(
            audit_html_path,
            render_html(report, selection, source_root, html_path.parent),
        )
    report_server = start_or_reuse_report_server(
        html_path.parent,
        "otel-instrumentation.html",
    )
    audit_url = report_server_url(report_server, "otel.html")
    print(
        json.dumps(
            {
                "result": "PASS",
                "findings": len(instrumentation["findings"]),
                "verification": verify["meta"]["result"] if verify else "Not run",
                "operation": getattr(args, "command", "render-instrumentation-html"),
                "verification_present": verify is not None,
                "complete": aggregate_instrumentation_result(instrumentation, verify) == "Pass",
                "html": str(html_path),
                "server": {"requested": True, **report_server},
                "links": {
                    "instrumentation_report": markdown_web_link(
                        "otel-instrumentation.html",
                        report_server["url"],
                    ),
                    "audit_report": markdown_web_link("otel.html", audit_url),
                },
            },
            sort_keys=True,
            separators=(",", ":"),
        )
    )
    return 0


def cmd_validate_flow(args: argparse.Namespace) -> int:
    report = load_canonical_audit_for_selection(args.audit_json)
    selection, instrumentation, verify = load_flow(
        report, args.selection_json, args.instrumentation_json, args.verify_json
    )
    stages = ["audit", "selection"]
    if instrumentation:
        stages.append("instrumentation")
    if verify:
        stages.append("verify")
    print(
        f"PASS: report structure and bindings valid: {' -> '.join(stages)} "
        f"({len(selection['approved_ids'])} findings in scope, audit {report['meta']['audit_id']}); "
        f"instrumentation: {instrumentation['meta']['result'] if instrumentation else 'Missing'}; "
        f"verification: {verify['meta']['result'] if verify else 'Missing'}; "
        f"workflow complete: {'yes' if instrumentation and aggregate_instrumentation_result(instrumentation, verify) == 'Pass' else 'no'}"
    )
    return 0


def cmd_instrumentation_digest(args: argparse.Namespace) -> int:
    """Print the canonical digest for one bound instrumentation overlay."""
    report = normalize_audit_report(load_json(args.audit_json))
    _selection, instrumentation, _verify = load_flow(
        report,
        args.selection_json,
        args.instrumentation_json,
        None,
    )
    if instrumentation is None:
        fail("instrumentation-digest requires instrumentation JSON")
    print(instrumentation_digest(instrumentation))
    return 0


def cmd_evidence_bake(args: argparse.Namespace) -> int:
    if bool(args.report) != bool(args.project_output):
        fail("evidence-bake requires --report and --project-output together")
    if args.check_report and args.check_direct_report:
        fail("--check-report and --check-direct-report are mutually exclusive")
    checked_report = args.check_report or args.check_direct_report
    if args.receipt_output and not checked_report:
        fail("--receipt-output requires --check-report or --check-direct-report for the final report")
    outputs = [p for p in (args.output, args.markdown, args.project_output, args.receipt_output) if p is not None]
    inputs = [p for p in (args.manifest, args.ledger, args.report, checked_report) if p is not None]
    evidence_receipt_paths(inputs, outputs, args.artifact_root, [], strict=bool(args.receipt_output))
    baked = bake_evidence_report(load_json(args.manifest), load_evidence_ledger(args.ledger), args.artifact_root)
    projected = project_evidence_report(load_json(args.report), baked) if args.report else None
    differences = check_evidence_report_projection(load_json(args.check_report), baked) if args.check_report else []
    if args.check_direct_report:
        # Use the same root boundary as the receipt; final report files are inputs,
        # so outputs cannot overwrite a hash-bound narrative or JSON handoff.
        try:
            direct_root = Path(os.path.commonpath([str(p.resolve()) for p in inputs + [args.artifact_root]]))
        except (OSError, RuntimeError, ValueError) as exc:
            fail(f"cannot resolve direct-report inputs: {exc}")
        direct = validate_direct_evidence_index(args.check_direct_report, direct_root, baked)
        # Preserve the caller's platform alias when adding resolved report paths.
        inputs.extend(args.check_direct_report.parent / os.path.relpath(path, args.check_direct_report.parent.resolve())
                      for path in direct["report_paths"])
    # Check input and artifact collisions; output writes are individually atomic.
    observations = [row for c in baked["controls"] for row in c["observations"]]
    evidence = observations + baked["diagnostics"]
    evidence_receipt_paths(inputs, outputs, args.artifact_root, evidence, strict=bool(args.receipt_output))
    # Bind and recheck exact final input bytes before any output is written.
    receipt = create_evidence_receipt(args.manifest, args.ledger, checked_report, args.artifact_root, args.receipt_output) if args.receipt_output and not differences else None
    write_json(args.output, baked)
    # Newly created paths can reveal filesystem aliases missed by preflight.
    written = [args.output]
    evidence_receipt_paths(inputs, written + [args.markdown], args.artifact_root, evidence, strict=False)
    write_text(args.markdown, render_evidence_report_markdown(baked))
    written.append(args.markdown)
    if projected is not None:
        evidence_receipt_paths(inputs, written + [args.project_output], args.artifact_root, evidence, strict=False)
        write_json(args.project_output, projected)
        written.append(args.project_output)
    for difference in differences:
        print("FAIL: " + difference, file=sys.stderr)
    gate_failed = args.require_working and baked["status"] != "working"
    if gate_failed:
        print(
            "FAIL: --require-working requires every declared control to be working; "
            f"baked status is {baked['status']} (truthful outputs written)",
            file=sys.stderr,
        )
    if receipt is not None and not gate_failed:
        evidence_receipt_paths(inputs, written + [args.receipt_output], args.artifact_root, evidence, strict=False)
        # Recheck immediately before the receipt is atomically published last.
        current = create_evidence_receipt(args.manifest, args.ledger, checked_report, args.artifact_root, args.receipt_output)
        if current != receipt:
            fail("evidence receipt inputs changed during output writes")
        write_json(args.receipt_output, receipt)
    if not differences:
        print("Evidence report baked: " + baked["status"])
    return 1 if differences or gate_failed else 0


def cmd_validate_evidence_receipt(args: argparse.Namespace) -> int:
    print(json.dumps(validate_evidence_receipt(args.receipt, args.service_root), sort_keys=True))
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__)
    subparsers = parser.add_subparsers(dest="command", required=True)

    validate = subparsers.add_parser("validate", help="validate canonical OTel audit JSON")
    validate.add_argument("audit_json", type=Path)
    validate.set_defaults(func=cmd_validate)

    required_controls = subparsers.add_parser(
        "required-controls",
        help="list audit promises and acceptance-text hints; no semantic or runtime coverage verdict",
    )
    required_controls.add_argument("audit_json", type=Path)
    required_controls.add_argument("--ids", help="comma-separated finding IDs; defaults to all")
    required_controls.add_argument("--view", choices=("telemetry", "contracts"), default="telemetry",
                                   help="telemetry hints (default), or full saved contracts and prerequisite context; no semantic verdict")
    required_controls.set_defaults(func=cmd_required_controls)

    source_settings = subparsers.add_parser(
        "source-settings", help="find lexical configuration names in selected sources; no consumption or coverage verdict",
    )
    source_settings.add_argument("--source", type=Path, action="append", required=True,
                                 help="implementation file or directory; repeat for selected source roots")
    source_settings.add_argument("--report", type=Path, help="optional existing UTF-8 report for spelling omission hints")
    source_settings.set_defaults(func=cmd_source_settings)

    labels = subparsers.add_parser("finding-labels", help="show human report labels for canonical finding IDs")
    labels.add_argument("audit_json", type=Path)
    labels.set_defaults(func=cmd_finding_labels)

    select = subparsers.add_parser("select", help="validate IDs and write a bound selection")
    select.add_argument("audit_json", type=Path)
    select.add_argument(
        "--ids",
        default="",
        help="comma-separated executable finding IDs",
    )
    select.add_argument(
        "--all",
        action="store_true",
        help=(
            "select every currently eligible executable finding; stops with "
            "manual-decision options when a choice is required"
        ),
    )
    select.add_argument("-o", "--output", type=Path, required=True)
    select.add_argument("--approved-by")
    select.add_argument("--approved-at")
    select.add_argument(
        "--decision",
        action="append",
        default=[],
        metavar="FINDING_ID=OPTION_ID",
        help="record a manual decision answer; repeat for multiple decisions",
    )
    select.add_argument("--ao-project", help="Agent Observability project name; reuse or create if missing")
    select.add_argument("--ao-project-id", help="existing Agent Observability project ID; lookup only")
    select.add_argument("--ao-agent-stream", help="Agent Stream name within the selected project; reuse or create if missing")
    select.add_argument("--ao-agent-stream-id", help="existing Agent Stream ID; lookup only")
    select.add_argument("--ao-reuse-only", action="store_true", help="require existing named AO resources instead of creating missing resources")
    select.add_argument("--org-value", action="append", default=[], metavar="KEY=VALUE", help="set a required organization configuration value; repeat for multiple inputs")
    select.set_defaults(func=cmd_select)

    required_inputs = subparsers.add_parser(
        "required-inputs", help="report missing selected inputs before instrumentation without editing files"
    )
    required_inputs.add_argument("audit_json", type=Path)
    required_inputs.add_argument("--selection-json", type=Path, required=True)
    required_inputs.set_defaults(func=cmd_required_inputs)

    adopt = subparsers.add_parser(
        "adopt-selection",
        help=(
            "copy the highest-trust saved otel-selection*.json or "
            "otel-audit*.json review_selection bound to the audit into "
            ".observe/otel-selection.json"
        ),
    )
    adopt.add_argument("audit_json", type=Path)
    adopt.add_argument("-o", "--output", type=Path, required=True)
    adopt.add_argument(
        "--candidate",
        action="append",
        default=[],
        type=Path,
        help="explicit selection JSON candidate; repeat for multiple files",
    )
    adopt.add_argument(
        "--search-dir",
        action="append",
        default=[],
        type=Path,
        help=(
            "directory to search for otel-selection*.json or saved "
            "otel-audit*.json; repeat as needed"
        ),
    )
    adopt.add_argument(
        "--all-if-empty",
        action="store_true",
        help=(
            "when the adopted selection has only decision answers, select every "
            "eligible executable finding using those answers"
        ),
    )
    adopt.set_defaults(func=cmd_adopt_selection)

    render = subparsers.add_parser("render-html", help="render self-contained audit and scope-planning HTML")
    render.add_argument("audit_json", type=Path)
    render.add_argument("-o", "--output", type=Path, required=True)
    render.add_argument("--selection-json", type=Path)
    render.add_argument("--instrumentation-json", type=Path)
    render.add_argument("--verify-json", type=Path)
    render.add_argument(
        "--repo-root",
        type=Path,
        help="source repository root for portable local-file links (inferred from .observe by default)",
    )
    render.add_argument(
        "--omit-service-root",
        action="store_true",
        help="omit the runnable service root from a published static example",
    )
    render.set_defaults(func=cmd_render_html)

    finalize_audit = subparsers.add_parser(
        "finalize-audit",
        help="validate canonical audit, render interactive HTML, and serve it on loopback",
    )
    finalize_audit.add_argument("audit_json", type=Path)
    finalize_audit.add_argument("--html", type=Path, required=True)
    finalize_audit.add_argument(
        "--repo-root",
        type=Path,
        help="source repository root for portable local-file links (inferred from .observe by default)",
    )
    finalize_audit.set_defaults(func=cmd_finalize_audit)

    serve_report = subparsers.add_parser(
        "serve-report",
        help=argparse.SUPPRESS,
    )
    serve_report.add_argument("--directory", type=Path, required=True)
    serve_report.add_argument("--state-file", type=Path, required=True)
    serve_report.set_defaults(func=cmd_serve_report)

    instrumentation_html = subparsers.add_parser(
        "render-instrumentation-html",
        help="render self-contained instrumentation, product-impact, and proof HTML",
    )
    instrumentation_html.add_argument("audit_json", type=Path)
    instrumentation_html.add_argument("-o", "--output", type=Path, required=True)
    instrumentation_html.add_argument("--selection-json", type=Path, required=True)
    instrumentation_html.add_argument("--instrumentation-json", type=Path, required=True)
    instrumentation_html.add_argument("--verify-json", type=Path)
    instrumentation_html.add_argument(
        "--repo-root",
        type=Path,
        help="source repository root for portable local-file links (inferred from .observe by default)",
    )
    instrumentation_html.set_defaults(func=cmd_render_instrumentation_html)

    finalize_instrumentation = subparsers.add_parser(
        "finalize-instrumentation",
        help="finalize instrumentation HTML only with a bound verification result",
    )
    finalize_instrumentation.add_argument("audit_json", type=Path)
    finalize_instrumentation.add_argument("-o", "--output", type=Path, required=True)
    finalize_instrumentation.add_argument("--selection-json", type=Path, required=True)
    finalize_instrumentation.add_argument("--instrumentation-json", type=Path, required=True)
    finalize_instrumentation.add_argument("--verify-json", type=Path, required=True)
    finalize_instrumentation.add_argument("--repo-root", type=Path)
    finalize_instrumentation.set_defaults(func=cmd_finalize_instrumentation)

    flow = subparsers.add_parser("validate-flow", help="validate bound workflow overlays")
    flow.add_argument("audit_json", type=Path)
    flow.add_argument("--selection-json", type=Path, required=True)
    flow.add_argument("--instrumentation-json", type=Path)
    flow.add_argument("--verify-json", type=Path)
    flow.set_defaults(func=cmd_validate_flow)

    instrumentation_digest_command = subparsers.add_parser(
        "instrumentation-digest",
        help="print the canonical digest of a bound instrumentation overlay",
    )
    instrumentation_digest_command.add_argument("audit_json", type=Path)
    instrumentation_digest_command.add_argument(
        "--selection-json", type=Path, required=True
    )
    instrumentation_digest_command.add_argument(
        "--instrumentation-json", type=Path, required=True
    )
    instrumentation_digest_command.set_defaults(func=cmd_instrumentation_digest)

    evidence_bake = subparsers.add_parser(
        "evidence-bake", help="bake source-bound operation controls; no semantic or runtime judge",
    )
    evidence_bake.add_argument("--manifest", type=Path, required=True)
    evidence_bake.add_argument("--ledger", type=Path, required=True, help="JSON array or JSONL observations")
    evidence_bake.add_argument("--artifact-root", type=Path, required=True)
    evidence_bake.add_argument("-o", "--output", type=Path, required=True)
    evidence_bake.add_argument("--markdown", type=Path, required=True)
    evidence_bake.add_argument("--report", type=Path, help="existing verification overlay to project")
    evidence_bake.add_argument("--project-output", type=Path)
    evidence_bake.add_argument("--check-report", type=Path, help="exit 1 on mechanical projection drift")
    evidence_bake.add_argument("--check-direct-report", type=Path, help="check explicit direct-report scenario index and final Markdown/JSON hashes against baked controls")
    evidence_bake.add_argument("--receipt-output", type=Path, help="write an input-bound receipt after the canonical report or direct-report index check succeeds")
    evidence_bake.add_argument(
        "--require-working", action="store_true",
        help="write reports and exit 1 unless every declared control works; no semantic completeness judgment",
    )
    evidence_bake.set_defaults(func=cmd_evidence_bake)
    receipt_validate = subparsers.add_parser("validate-evidence-receipt", help="read-only rehash, re-bake and final projection check; no semantic completeness claim")
    receipt_validate.add_argument("--receipt", type=Path, required=True)
    receipt_validate.add_argument("--service-root", type=Path, required=True)
    receipt_validate.set_defaults(func=cmd_validate_evidence_receipt)

    return parser



def cmd_finalize_instrumentation(args: argparse.Namespace) -> int:
    if not args.verify_json.is_file():
        fail(
            "verification report is missing; continue this instrumentation run "
            "with the otel-verify workflow and write the bound verification "
            "report, including any blocked checks, before finalizing"
        )
    raw = load_json(args.verify_json)
    if raw.get("kind") != "otel-verify" and ("organization_rules" in raw or "organization_guidance" in raw):
        fail(
            "verification report contains only organization results; continue this "
            "instrumentation run with otel-verify and write the complete bound "
            "verification report before finalizing"
        )
    return cmd_render_instrumentation_html(args)


def cmd_finding_labels(args: argparse.Namespace) -> int:
    report = normalize_audit_report(load_json(args.audit_json))
    print(json.dumps(finding_labels(report), indent=2))
    return 0



def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        return int(args.func(args))
    except (OSError, ReportError) as exc:
        print(f"FAIL: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
