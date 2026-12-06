#!/usr/bin/env python3
"""Package an approved Studio binary and policy for CI runners."""

import argparse
import hashlib
import json
from pathlib import Path
import tarfile


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", required=True, type=Path)
    parser.add_argument("--policy", required=True, type=Path)
    parser.add_argument("--output", required=True, type=Path)
    args = parser.parse_args()
    source = Path(__file__).resolve().parent
    files = {"bin/obstudio": args.binary}
    for name in ("run.sh", "run-package.sh", "gitlab-project.sh", "git-askpass"):
        files[name] = source / name
    for name in ("rules.yaml", "configuration.json"):
        path = args.policy / name
        if not path.is_file() or path.is_symlink():
            parser.error("Provide a regular policy file: " + str(path))
        files["policy/" + name] = path
    config = json.loads(files["policy/configuration.json"].read_text())
    if not isinstance(config, dict):
        parser.error("configuration.json must contain an object")
    for name in ("test-inputs.json", "audit-application"):
        path = args.policy / name
        if path.is_file() and not path.is_symlink():
            files["policy/" + name] = path
    if not args.binary.is_file() or args.binary.is_symlink():
        parser.error("Provide a regular Studio binary")
    args.output.parent.mkdir(parents=True, exist_ok=True)
    with tarfile.open(args.output, "w:gz") as archive:
        for name, path in sorted(files.items()):
            info = archive.gettarinfo(str(path), arcname=name)
            info.uid = info.gid = 0
            info.uname = info.gname = ""
            info.mode = 0o755 if name in ("bin/obstudio", "run.sh", "run-package.sh", "gitlab-project.sh", "git-askpass", "policy/audit-application") else 0o644
            with path.open("rb") as data:
                archive.addfile(info, data)
    digest = hashlib.sha256(args.output.read_bytes()).hexdigest()
    args.output.with_name(args.output.name + ".sha256").write_text(digest + "  " + args.output.name + "\n")
    print(json.dumps({"archive": str(args.output), "sha256": digest}))


if __name__ == "__main__":
    main()
