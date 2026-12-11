#!/usr/bin/env python3
"""Verify and install a CI bundle into a new version directory."""

import argparse
import hashlib
import io
from pathlib import Path, PurePosixPath
import re
import shutil
import tarfile
import tempfile


def make_install_directory(path):
    missing = []
    current = path
    while not current.exists():
        missing.append(current)
        current = current.parent
    for directory in reversed(missing):
        try:
            directory.mkdir()
        except FileExistsError:
            if not directory.is_dir():
                raise
        else:
            directory.chmod(0o755)


def install(archive, digest, destination):
    if not re.fullmatch(r"[a-fA-F0-9]{64}", digest):
        raise ValueError("Provide the bundle's SHA-256 checksum")
    package_bytes = archive.read_bytes()
    if hashlib.sha256(package_bytes).hexdigest() != digest.lower():
        raise ValueError("Bundle checksum does not match")
    if destination.exists() or destination.is_symlink():
        raise ValueError("Choose a new installation directory for this version")
    make_install_directory(destination.parent)
    staging = Path(tempfile.mkdtemp(prefix=".obstudio-ci-", dir=destination.parent))
    try:
        with tarfile.open(fileobj=io.BytesIO(package_bytes), mode="r:gz") as package:
            names = set()
            for member in package.getmembers():
                path = PurePosixPath(member.name)
                if not member.isfile() or path.is_absolute() or ".." in path.parts or member.name in names:
                    raise ValueError("Bundle contains an invalid file: " + member.name)
                names.add(member.name)
                target = staging / member.name
                make_install_directory(target.parent)
                with package.extractfile(member) as source, target.open("wb") as output:
                    shutil.copyfileobj(source, output)
                target.chmod(member.mode & 0o777)
        required = {
            "bin/obstudio", "run.sh", "run-package.sh", "report_directory.py",
            "policy/rules.yaml", "policy/configuration.json",
        }
        if not required.issubset(names):
            raise ValueError("Bundle is missing required runner files")
        staging.chmod(0o755)
        staging.rename(destination)
    finally:
        if staging.exists():
            shutil.rmtree(staging)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, required=True)
    parser.add_argument("--sha256", required=True)
    parser.add_argument("--destination", type=Path, required=True)
    args = parser.parse_args()
    try:
        install(args.archive, args.sha256, args.destination.absolute())
    except (ValueError, OSError, tarfile.TarError) as error:
        parser.exit(1, str(error) + "\n")


if __name__ == "__main__":
    main()
