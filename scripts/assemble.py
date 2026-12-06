#!/usr/bin/env python3
"""Assemble the locked WeKnora source, extension and patches into a new directory."""

import argparse
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile


ROOT = Path(__file__).resolve().parents[1]


class AssemblyError(Exception):
    pass


def run(command, *, cwd=None, env=None):
    result = subprocess.run(command, cwd=cwd, env=env, text=True, capture_output=True)
    if result.returncode:
        detail = result.stderr.strip() or result.stdout.strip()
        raise AssemblyError(detail or f"command failed: {command[0]}")
    return result.stdout


def locked_commit(path):
    lines = path.read_text(encoding="utf-8").splitlines()
    values = [line.removeprefix("commit=").strip() for line in lines if line.startswith("commit=")]
    if len(values) != 1 or not re.fullmatch(r"[0-9a-f]{40}", values[0]):
        raise AssemblyError("upstream lock must contain exactly one full commit SHA")
    return values[0]


def archive(upstream, commit, destination):
    producer = subprocess.Popen(
        ["git", "-C", str(upstream), "archive", "--format=tar", commit],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    consumer = subprocess.run(["tar", "-xf", "-", "-C", str(destination)], stdin=producer.stdout, capture_output=True)
    producer.stdout.close()
    _, errors = producer.communicate()
    if producer.returncode or consumer.returncode:
        detail = errors.decode(errors="replace").strip() or consumer.stderr.decode(errors="replace").strip()
        raise AssemblyError(f"could not archive upstream: {detail}")


def assemble(upstream, lock, extension, patches, output):
    upstream = upstream.resolve(strict=True)
    output = output.absolute()
    if output.exists() or output.is_symlink():
        raise AssemblyError("output already exists; choose a new directory")
    if output.resolve().is_relative_to(upstream):
        raise AssemblyError("output must not be inside the upstream checkout")
    repository_root = Path(run(["git", "-C", str(upstream), "rev-parse", "--show-toplevel"]).strip()).resolve()
    if repository_root != upstream:
        raise AssemblyError("upstream must be the root of its checkout")
    commit = locked_commit(lock)
    actual = run(["git", "-C", str(upstream), "rev-parse", "HEAD"]).strip()
    if actual != commit:
        raise AssemblyError(f"upstream commit differs from lock: {actual}")
    if run(["git", "-C", str(upstream), "status", "--porcelain=v1", "--untracked-files=all"]).strip():
        raise AssemblyError("upstream checkout must be clean")
    tracked = run(["git", "-C", str(upstream), "ls-files", "-s"])
    if any(line.startswith("160000 ") for line in tracked.splitlines()):
        raise AssemblyError("nested upstream submodules are not supported by this assembler")
    mappings = {
        "backend": Path("internal/documentacl"),
        "native-adapter": Path("internal/documentacl/native"),
        "frontend": Path("frontend/src/extensions/document-acl"),
        "migrations": Path("extensions/document-acl/migrations"),
    }
    for name in mappings:
        source = extension / name
        if not source.is_dir() or source.is_symlink():
            raise AssemblyError(f"extension directory missing: {source}")
        if any(path.is_symlink() for path in source.rglob("*")):
            raise AssemblyError(f"extension symlinks are not supported: {source}")
        if name == "backend" and any(path.parent != source for path in source.rglob("go.mod")):
            raise AssemblyError("nested backend Go modules are not supported")
    if not patches.is_dir():
        raise AssemblyError(f"patch directory missing: {patches}")
    patch_files = sorted(patches.glob("*.patch"))
    if not patch_files:
        raise AssemblyError("patch set is empty; no extension hooks would be assembled")

    output.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix=".weknora-assemble-", dir=output.parent) as temporary:
        staging = Path(temporary) / "source"
        staging.mkdir()
        archive(upstream, commit, staging)
        for name, target in mappings.items():
            destination = staging / target
            if not destination.resolve().is_relative_to(staging.resolve()):
                raise AssemblyError(f"extension destination escapes staging: {target}")
            destination.parent.mkdir(parents=True, exist_ok=True)
            if destination.exists() or destination.is_symlink():
                raise AssemblyError(f"extension destination already exists: {target}")
            source = extension / name
            # The backend may be tested as a standalone Go module, but inside
            # WeKnora it must belong to the upstream module (not a nested one).
            def ignored(directory, names):
                if name == "backend" and Path(directory) == source:
                    return {item for item in ("go.mod", "go.sum") if item in names}
                return set()

            shutil.copytree(source, destination, ignore=ignored)
        env = os.environ.copy()
        env["GIT_CEILING_DIRECTORIES"] = str(staging.parent.resolve())
        for patch in patch_files:
            try:
                run(["git", "apply", "--check", str(patch.resolve())], cwd=staging, env=env)
                run(["git", "apply", str(patch.resolve())], cwd=staging, env=env)
            except AssemblyError as exc:
                raise AssemblyError(f"patch {patch.name} failed: {exc}") from exc
        if output.exists() or output.is_symlink():
            raise AssemblyError("output appeared during assembly; it was not modified")
        staging.rename(output)
    return commit


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--upstream", type=Path, default=ROOT / "upstream/WeKnora")
    parser.add_argument("--lock", type=Path, default=ROOT / "upstream.lock")
    parser.add_argument("--extension", type=Path, default=ROOT / "extensions/document-acl")
    parser.add_argument("--patches", type=Path, default=ROOT / "patches")
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    try:
        commit = assemble(args.upstream, args.lock, args.extension, args.patches, args.output)
    except (AssemblyError, OSError, subprocess.SubprocessError) as exc:
        print(f"assembly failed: {exc}", file=sys.stderr)
        return 1
    print(f"assembled upstream {commit} into {args.output}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
