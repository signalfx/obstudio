#!/usr/bin/env python3
"""Prepare and publish CI reports without removing repository files."""

import argparse
import os
from pathlib import Path, PureWindowsPath
import shutil
import stat
import subprocess
import sys
import unicodedata


class ReportDirectoryError(ValueError):
    pass


def git(project, *arguments):
    context = ("GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_NAMESPACE")
    if any(os.environ.get(name) for name in context):
        raise ReportDirectoryError("Remove Git directory/index overrides before preparing reports")
    environment = {**os.environ, "LC_ALL": "C", "GIT_OPTIONAL_LOCKS": "0"}
    return subprocess.run(
        ["git", "-c", "core.fsmonitor=false", "-C", str(project), *arguments],
        env=environment, capture_output=True, timeout=15,
    )


def repository(project, require_root=True):
    result = git(project, "rev-parse", "--is-inside-work-tree")
    if result.returncode:
        for directory in (project, *project.parents):
            if os.path.lexists(directory / ".git"):
                raise ReportDirectoryError("Cannot inspect Git metadata; report files were preserved")
        if result.stderr.startswith(b"fatal: not a git repository"):
            return None
        raise ReportDirectoryError("Cannot inspect Git metadata; report files were preserved")
    top = git(project, "rev-parse", "--show-toplevel")
    if result.stdout.strip() != b"true" or top.returncode:
        raise ReportDirectoryError("Report project must be the Git working directory root")
    root = Path(os.fsdecode(top.stdout.strip())).resolve()
    if require_root and root != project:
        raise ReportDirectoryError("Report project must be the Git working directory root")
    return root


def path_key(value):
    return unicodedata.normalize("NFC", os.fsdecode(value)).rstrip("/").casefold()


def has_repository_metadata(names):
    names = {name.casefold() for name in names}
    return ".git" in names or {"head", "objects", "config"}.issubset(names)


def protect_tracked(project, *relative_paths):
    index = git(project, "ls-files", "-z", "--cached")
    if index.returncode:
        raise ReportDirectoryError("Cannot read the Git index; report files were preserved")
    head = git(project, "rev-parse", "--verify", "--quiet", "HEAD")
    paths = index.stdout.split(b"\0")
    if head.returncode == 0:
        tree = git(project, "ls-tree", "-rz", "--name-only", "HEAD")
        if tree.returncode:
            raise ReportDirectoryError("Cannot read the Git revision; report files were preserved")
        paths += tree.stdout.split(b"\0")
    else:
        branch = git(project, "symbolic-ref", "--quiet", "HEAD")
        if branch.returncode or git(project, "show-ref", "--verify", "--quiet", os.fsdecode(branch.stdout.strip())).returncode != 1:
            raise ReportDirectoryError("Cannot read the Git revision; report files were preserved")
    targets = [path_key(relative) for relative in relative_paths]
    for raw in paths:
        if raw:
            name = path_key(raw)
            if any(name == target or name.startswith(target + "/") or target.startswith(name + "/") for target in targets):
                raise ReportDirectoryError("Report directory overlaps tracked files; choose another report directory")


def report_path(project, directory):
    project = Path(project).resolve(strict=True)
    parts = directory.rstrip("/").split("/")
    if project == Path(project.anchor) or not project.is_dir():
        raise ReportDirectoryError("Choose a project directory")
    if Path(directory).is_absolute() or PureWindowsPath(directory).drive or any(part in ("", ".", "..") or part.casefold() == ".git" for part in parts):
        raise ReportDirectoryError("Report directory must be a relative folder inside the project")
    target = project.joinpath(*parts)
    for parent in reversed(target.parents):
        if parent == project or project in parent.parents:
            if parent.is_symlink():
                raise ReportDirectoryError("Report directory parents must not be symbolic links")
            if parent != project and parent.exists() and has_repository_metadata(path.name for path in parent.iterdir()):
                raise ReportDirectoryError("Report directory is inside a nested Git repository; files were preserved")
    return project, target, "/".join(parts)


def protect_nested_repositories(target):
    if target.is_symlink() or not target.is_dir():
        return
    for directory, folders, files in os.walk(target, followlinks=False):
        if has_repository_metadata(folders + files):
            raise ReportDirectoryError("Report directory contains a Git repository; files were preserved")


def clear(project, directory):
    project, target, relative = report_path(project, directory)
    tracked = repository(project)
    if tracked:
        protect_tracked(project, relative)
    protect_nested_repositories(target)
    if tracked:
        result = git(project, "clean", "-fdx", "--", ":(literal)" + relative)
        if result.returncode or os.path.lexists(target):
            raise ReportDirectoryError("Report directory could not be cleared safely; files were preserved")
    elif target.is_symlink() or target.is_file():
        target.unlink()
    elif target.exists():
        if not shutil.rmtree.avoids_symlink_attacks:
            raise ReportDirectoryError("This platform does not support safe report-directory cleanup")
        shutil.rmtree(target)
    return target


def prepare(project, directory):
    target = clear(project, directory)
    target.mkdir(parents=True)
    return target


def clear_policy(project, candidate):
    policy = Path(project).resolve(strict=True)
    candidate = Path(candidate).resolve()
    if not policy.is_dir() or policy == Path(policy.anchor) or policy == candidate or candidate in policy.parents or policy in candidate.parents:
        raise ReportDirectoryError("Policy and candidate directories must be separate; files were preserved")
    files = [policy / (stage + "." + suffix)
             for stage in ("otel-verify", "otel-instrumentation")
             for suffix in ("json", "html", "md")]
    files += [policy / ("organization-rules-ci." + suffix) for suffix in ("json", "md")]
    root = repository(policy, require_root=False)
    if root:
        relative = [path.relative_to(root).as_posix() for path in files]
        protect_tracked(root, *relative)
        result = git(root, "clean", "-fx", "--", *(":(literal)" + path for path in relative))
        if result.returncode or any(os.path.lexists(path) for path in files):
            raise ReportDirectoryError("Policy reports could not be cleared safely; files were preserved")
    else:
        for path in files:
            path.unlink(missing_ok=True)
    return policy


def publish(project, directory, source):
    _, target, _ = report_path(project, directory)
    source = Path(source).resolve(strict=True)
    if not source.is_dir() or source == target.resolve() or target.resolve() in source.parents or source in target.resolve().parents:
        raise ReportDirectoryError("Report source and output directories must be separate")
    files = list(source.iterdir())
    if any(not stat.S_ISREG(path.lstat().st_mode) for path in files):
        raise ReportDirectoryError("Published reports must be regular files")
    target = prepare(project, directory)
    descriptor = os.open(target, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        for path in files:
            output = os.open(path.name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o644, dir_fd=descriptor)
            with path.open("rb") as data, os.fdopen(output, "wb") as report:
                shutil.copyfileobj(data, report)
    finally:
        os.close(descriptor)
    return target


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("clear", "prepare", "publish", "clear-policy"))
    parser.add_argument("--project", required=True)
    parser.add_argument("--directory", default="organization-rules-artifacts")
    parser.add_argument("--source")
    parser.add_argument("--candidate")
    args = parser.parse_args()
    try:
        if args.action == "clear-policy":
            if not args.candidate:
                parser.error("clear-policy requires --candidate")
            target = clear_policy(args.project, args.candidate)
        elif args.action == "publish":
            if not args.source:
                parser.error("publish requires --source")
            target = publish(args.project, args.directory, args.source)
        else:
            target = (prepare if args.action == "prepare" else clear)(args.project, args.directory)
        print(target)
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        parser.exit(1, "Report directory: " + str(error) + "\n")


if __name__ == "__main__":
    main()
